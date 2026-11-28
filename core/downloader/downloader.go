// Package downloader implements media downloading from Telegram with
// reliable resume support.
//
// Design notes:
//
//   - Files are fetched with upload.getFile in fixed-size, aligned chunks by
//     several parallel workers, but chunks are COMMITTED to disk strictly in
//     order. The .part file is therefore always a contiguous prefix of the
//     real file, and "resume" simply continues after the last full chunk.
//     (gotd's Parallel()+WriteAt cannot start at an offset: every retry or
//     resume restarted at byte 0, the .part file was sparse, its size said
//     nothing about what was really downloaded, and the progress counter
//     counted rewritten bytes again - e.g. 1.8 GB shown for a 1.6 GB file.)
//   - Like tdl, requests do not go through the one main connection: every
//     file is fetched from its own data center through a DC pool
//     (core/dcpool), and the connection layer (core/middlewares) silently
//     recovers connections, retries server errors and waits out FLOOD_WAIT
//     per request, so each worker waits independently.
//   - There is a per-request timeout instead of one timeout for the whole
//     transfer, so large files can finish.
//   - The .part file name contains the Telegram file ID, so a leftover
//     part of a different file can never be resumed by mistake.
//   - Output paths are reserved per process, so concurrent downloads can
//     not pick the same name.
package downloader

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gotd/td/tg"
	"golang.org/x/time/rate"

	"tg-dlp/core/dcpool"
	"tg-dlp/pkg/fsutil"
	"tg-dlp/pkg/progress"
	"tg-dlp/pkg/runtime"
	"tg-dlp/pkg/telegram"
)

const (
	// chunkSize must be a multiple of 4096 and divide 1 MiB (Telegram rule
	// for upload.getFile). 1 MiB is the maximum: fewest requests.
	chunkSize        = 1024 * 1024
	requestTimeout   = 2 * time.Minute
	maxChunkAttempts = 8
	pageLimit        = 100

	// DefaultThreads / DefaultTasks are tdl's defaults (-t 4, -l 2):
	// threads per file and files downloaded at once in bulk mode.
	DefaultThreads = 4
	DefaultTasks   = 2
	maxThreads     = 32

	// CheckpointFileName is the prefix of the bulk-download checkpoint file.
	CheckpointFileName = ".tg-dlp_checkpoint"
)

// Job controls where and which media is downloaded.
type Job struct {
	OutputDir  string
	FilterExts []string
	SkipSame   bool
	Overwrite  bool
	Template   string // supports {id}, {ext}, {name}

	// PercentOnly (bulk): do not print a line per downloaded / skipped file.
	// Only the files being downloaded right now and the total percentage
	// are shown (warnings and errors are always shown).
	PercentOnly bool
	// TotalHint is the approximate number of media items in the source (0 =
	// unknown). It is only used for the total percentage.
	TotalHint int
}

// Options configures the Downloader.
type Options struct {
	Concurrency int   // max chunk workers per file (0 = DefaultThreads); small files use fewer
	Tasks       int   // files downloaded at once in bulk mode (0 = DefaultTasks)
	LimitRate   int64 // bytes per second for ALL downloads together (0 = unlimited)

	// Pool gives one connection pool per data center. nil = use the main
	// connection (old behaviour).
	Pool dcpool.Pool
	// Takeout sends the file requests inside the pool's takeout session.
	Takeout bool
}

// Downloader downloads media.
type Downloader struct {
	Options Options

	limOnce sync.Once
	lim     *rate.Limiter
}

// New creates a downloader with default options.
func New() *Downloader { return &Downloader{} }

// NewWithConfig creates a downloader with custom options.
func NewWithConfig(opts Options) *Downloader { return &Downloader{Options: opts} }

const mib = 1024 * 1024

// BestThreads is tdl's table: small files do not need many workers.
// max is the user's limit (-c, default 4).
func BestThreads(size int64, max int) int {
	levels := []struct {
		threads int
		size    int64
	}{{1, 1 * mib}, {2, 5 * mib}, {4, 20 * mib}, {8, 50 * mib}}
	for _, l := range levels {
		if size < l.size {
			if l.threads < max {
				return l.threads
			}
			return max
		}
	}
	return max
}

// threads returns the number of chunk workers for one file.
func (d *Downloader) threads(size int64) int {
	n := d.Options.Concurrency
	if n <= 0 {
		n = DefaultThreads
	}
	if n > maxThreads {
		n = maxThreads
	}
	return BestThreads(size, n)
}

// tasks returns how many files are downloaded at the same time.
func (d *Downloader) tasks() int {
	if d.Options.Tasks > 0 {
		return d.Options.Tasks
	}
	return DefaultTasks
}

// fileClient returns the API client for a file stored in data center dc.
func (d *Downloader) fileClient(ctx context.Context, dc int, fallback *tg.Client) *tg.Client {
	if d.Options.Pool == nil || dc <= 0 {
		return fallback
	}
	if d.Options.Takeout {
		return d.Options.Pool.Takeout(ctx, dc)
	}
	return d.Options.Pool.Client(ctx, dc)
}

// limiter returns the shared rate limiter (nil when unlimited). One limiter
// is shared by all files, so --limit-rate is a global limit.
func (d *Downloader) limiter() *rate.Limiter {
	d.limOnce.Do(func() {
		if d.Options.LimitRate > 0 {
			burst := int(d.Options.LimitRate)
			if burst < chunkSize {
				burst = chunkSize // WaitN(n) fails when n > burst
			}
			d.lim = rate.NewLimiter(rate.Limit(d.Options.LimitRate), burst)
		}
	})
	return d.lim
}

var outMu sync.Mutex

// activeLive is the live progress area of a running bulk download (nil
// otherwise). While it is set every log line must go through it, so the
// progress rows stay at the bottom and are not overwritten or duplicated.
var activeLive atomic.Pointer[progress.Live]

func logf(format string, a ...any) {
	if l := activeLive.Load(); l != nil {
		l.Logf(format, a...)
		return
	}
	outMu.Lock()
	defer outMu.Unlock()
	fmt.Printf(format+"\n", a...)
}

// ---------- media description ----------

type mediaInfo struct {
	loc       tg.InputFileLocationClass
	size      int64
	exactSize bool // documents: size is authoritative and verified
	ext       string
	origName  string
	fileID    int64
	isPhoto   bool
	dc        int // data center that stores the file
}

// describeMedia returns nil and a human readable reason when the media
// cannot (or should not) be downloaded.
func describeMedia(m tg.MessageMediaClass) (*mediaInfo, string) {
	switch media := m.(type) {
	case *tg.MessageMediaDocument:
		// Document is nil for expired / self-destructing media.
		if media.Document == nil {
			return nil, "document unavailable (expired or self-destructed)"
		}
		doc, ok := media.Document.AsNotEmpty()
		if !ok {
			return nil, "empty document"
		}
		return &mediaInfo{
			loc: &tg.InputDocumentFileLocation{
				ID: doc.ID, AccessHash: doc.AccessHash, FileReference: doc.FileReference,
			},
			size:      doc.Size,
			exactSize: true,
			ext:       telegram.GetFileExt(doc),
			origName:  telegram.GetOriginalName(doc),
			fileID:    doc.ID,
			dc:        doc.DCID,
		}, ""

	case *tg.MessageMediaPhoto:
		if media.Photo == nil {
			return nil, "photo unavailable (expired or self-destructed)"
		}
		photo, ok := media.Photo.AsNotEmpty()
		if !ok {
			return nil, "empty photo"
		}
		largest, size := telegram.PickLargestPhotoSize(photo.Sizes)
		if largest == nil {
			return nil, "photo size not found"
		}
		var thumb string
		switch v := largest.(type) {
		case *tg.PhotoSize:
			thumb = v.Type
		case *tg.PhotoSizeProgressive:
			thumb = v.Type
		default:
			return nil, "unsupported photo size type"
		}
		return &mediaInfo{
			loc: &tg.InputPhotoFileLocation{
				ID: photo.ID, AccessHash: photo.AccessHash,
				FileReference: photo.FileReference, ThumbSize: thumb,
			},
			size:    int64(size),
			ext:     ".jpg",
			fileID:  photo.ID,
			isPhoto: true,
			dc:      photo.DCID,
		}, ""
	}
	return nil, "unsupported media type"
}

func isDownloadable(msg *tg.Message) bool {
	switch msg.Media.(type) {
	case *tg.MessageMediaDocument, *tg.MessageMediaPhoto:
		return true
	}
	return false
}

// ---------- filters / names ----------

func extMatches(filterExts []string, ext string) bool {
	if len(filterExts) == 0 {
		return true
	}
	clean := strings.TrimPrefix(ext, ".")
	for _, f := range filterExts {
		if strings.EqualFold(clean, strings.TrimPrefix(strings.TrimSpace(f), ".")) {
			return true
		}
	}
	return false
}

// photoMatches: Telegram photos are always JPEG files.
func photoMatches(filterExts []string) bool {
	if len(filterExts) == 0 {
		return true
	}
	return extMatches(filterExts, "jpg") || extMatches(filterExts, "jpeg")
}

func filterReason(mi *mediaInfo, exts []string) string {
	if len(exts) == 0 {
		return ""
	}
	if mi.isPhoto {
		if !photoMatches(exts) {
			return "photo not in filter"
		}
		return ""
	}
	if !extMatches(exts, mi.ext) {
		return fmt.Sprintf("file type %s not in filter", mi.ext)
	}
	return ""
}

func generateFilename(tmpl string, msgID int, mi *mediaInfo) string {
	if tmpl == "" {
		return fsutil.SanitizeFilename(fmt.Sprintf("media_%d%s", msgID, mi.ext))
	}
	orig := mi.origName
	if orig == "" {
		orig = fmt.Sprintf("media_%d", msgID)
	}
	name := strings.NewReplacer(
		"{id}", strconv.Itoa(msgID),
		"{ext}", strings.TrimPrefix(mi.ext, "."),
		"{name}", orig,
	).Replace(tmpl)
	if !strings.HasSuffix(strings.ToLower(name), strings.ToLower(mi.ext)) {
		name += mi.ext
	}
	return fsutil.SanitizeFilename(name)
}

// planOutput decides the final path (reserved for this process) or a skip reason.
func planOutput(opts Job, safeName string, mi *mediaInfo) (outputPath string, release func(), skipReason string) {
	noop := func() {}
	target := filepath.Join(opts.OutputDir, safeName)

	switch {
	case opts.Overwrite:
		// The old file is replaced only after the new one is complete.
	case opts.SkipSame:
		if info, err := os.Stat(target); err == nil {
			if info.Size() == mi.size {
				return target, noop, "same file & size"
			}
			// Different size: never clobber a file the user did not ask us to overwrite.
			path, rel := fsutil.ReserveUnique(opts.OutputDir, safeName)
			return path, rel, ""
		}
	default:
		path, rel := fsutil.ReserveUnique(opts.OutputDir, safeName)
		return path, rel, ""
	}

	if rel, ok := fsutil.ReserveExact(target); ok {
		return target, rel, ""
	}
	// Another download in this process already uses that exact name.
	path, rel := fsutil.ReserveUnique(opts.OutputDir, safeName)
	return path, rel, ""
}

// openPart opens (or creates) the part file and returns the offset to
// resume from. The offset is aligned down to a chunk boundary and the file
// is truncated to it, so a half-written tail can never leak into the result.
func openPart(partPath string, mi *mediaInfo) (*os.File, int64, error) {
	f, err := os.OpenFile(partPath, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return nil, 0, fmt.Errorf("cannot open part file: %w", err)
	}
	st, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, 0, err
	}
	offset := st.Size() / chunkSize * chunkSize
	if mi.exactSize && mi.size > 0 && st.Size() > mi.size {
		offset = 0 // part is larger than the real file: it is garbage
	}
	if err := f.Truncate(offset); err != nil {
		_ = f.Close()
		return nil, 0, err
	}
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		_ = f.Close()
		return nil, 0, err
	}
	return f, offset, nil
}

// ---------- low level fetching ----------

// source holds the current file location. File references expire after a
// while (FILE_REFERENCE_EXPIRED); renew() refreshes it from the message.
type source struct {
	mu      sync.RWMutex
	loc     tg.InputFileLocationClass
	refresh func(ctx context.Context) (tg.InputFileLocationClass, error)
}

func (s *source) location() tg.InputFileLocationClass {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.loc
}

func (s *source) renew(ctx context.Context, stale tg.InputFileLocationClass) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.loc != stale {
		return nil // another worker already renewed it
	}
	if s.refresh == nil {
		return errors.New("no way to refresh the file reference")
	}
	loc, err := s.refresh(ctx)
	if err != nil {
		return err
	}
	s.loc = loc
	return nil
}

var retryableMarkers = []string{
	"timeout", "timed out", "connection reset", "broken pipe", "connection refused",
	"no route to host", "network is unreachable", "transport is closing",
	"use of closed network connection", "engine was closed", "connection closed",
	"eof", "-503", "rpc_call_fail", "rpc_mcget_fail", "worker_busy_too_long_retry",
	"internal",
}

func isRetryable(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) {
		return true
	}
	var ne net.Error
	if errors.As(err, &ne) {
		return true
	}
	s := strings.ToLower(err.Error())
	for _, m := range retryableMarkers {
		if strings.Contains(s, m) {
			return true
		}
	}
	return false
}

func isFileReferenceError(err error) bool {
	s := err.Error()
	return strings.Contains(s, "FILE_REFERENCE_EXPIRED") ||
		strings.Contains(s, "FILE_REFERENCE_INVALID") ||
		strings.Contains(s, "FILE_REFERENCE_EMPTY")
}

// fetchChunk downloads one chunk, retrying transient failures. With strict
// set, a chunk shorter than expect is treated as a (retryable) failure.
func (d *Downloader) fetchChunk(ctx context.Context, api *tg.Client, src *source, offset, expect int64, strict bool) ([]byte, error) {
	backoff := time.Second
	for attempt := 1; ; attempt++ {
		loc := src.location()
		reqCtx, cancel := context.WithTimeout(ctx, requestTimeout)
		res, err := api.UploadGetFile(reqCtx, &tg.UploadGetFileRequest{
			Location: loc,
			Offset:   offset,
			Limit:    chunkSize,
		})
		cancel()

		if err == nil {
			file, ok := res.(*tg.UploadFile)
			if !ok {
				return nil, fmt.Errorf("unsupported server response %T (CDN redirect?)", res)
			}
			if !strict || int64(len(file.Bytes)) >= expect {
				return file.Bytes, nil
			}
			err = fmt.Errorf("short chunk at offset %d: got %d of %d bytes: %w", offset, len(file.Bytes), expect, io.ErrUnexpectedEOF)
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		// FLOOD_WAIT, server errors and dropped connections are handled by
		// the middlewares (core/middlewares) before the error gets here.
		if isFileReferenceError(err) {
			if rerr := src.renew(ctx, loc); rerr != nil {
				return nil, fmt.Errorf("file reference expired and refresh failed: %w", rerr)
			}
			continue
		}
		if !isRetryable(err) || attempt >= maxChunkAttempts {
			return nil, err
		}
		runtime.DebugLog("chunk @%d failed (attempt %d): %v - retrying in %v", offset, attempt, err, backoff)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(backoff):
		}
		if backoff < 10*time.Second {
			backoff *= 2
		}
	}
}

type chunkResult struct {
	idx  int64
	data []byte
	err  error
}

// writeChunk writes data to pw and verifies the write was complete.
func writeChunk(pw *progress.Writer, data []byte) error {
	n, err := pw.Write(data)
	if err != nil {
		return fmt.Errorf("write error: %w", err)
	}
	if n != len(data) {
		return io.ErrShortWrite
	}
	return nil
}

// fetchAll downloads [offset, size) into pw.
//
// Several workers fetch chunks in parallel, but results are written to the
// file strictly in order (a bounded reorder window keeps memory small), so
// at any moment the file is a contiguous prefix of the real file. If a chunk
// fails for good, everything before it is already on disk and the next
// attempt resumes exactly there. Progress counts every byte exactly once.
func (d *Downloader) fetchAll(ctx context.Context, api *tg.Client, src *source, pw *progress.Writer, offset int64, mi *mediaInfo) error {
	total := mi.size
	if total <= 0 {
		if mi.exactSize {
			return nil // empty document: nothing to fetch
		}
		return d.fetchSequential(ctx, api, src, pw, offset)
	}

	startIdx := offset / chunkSize
	endIdx := (total + chunkSize - 1) / chunkSize // exclusive
	if startIdx >= endIdx {
		return nil
	}

	threads := d.threads(total)
	if rem := int(endIdx - startIdx); threads > rem {
		threads = rem
	}
	window := threads * 2
	lim := d.limiter()

	var wg sync.WaitGroup
	defer wg.Wait() // runs after cancel() below (LIFO): workers exit first
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	slots := make(chan struct{}, window) // held from "chunk scheduled" until "chunk committed"
	jobs := make(chan int64)
	results := make(chan chunkResult, window) // never blocks: at most `window` chunks are outstanding

	wg.Add(1)
	go func() {
		defer wg.Done()
		defer close(jobs)
		for idx := startIdx; idx < endIdx; idx++ {
			select {
			case slots <- struct{}{}:
			case <-ctx.Done():
				return
			}
			select {
			case jobs <- idx:
			case <-ctx.Done():
				return
			}
		}
	}()

	expectLen := func(idx int64) int64 {
		if rest := total - idx*chunkSize; rest < chunkSize {
			return rest
		}
		return chunkSize
	}

	for w := 0; w < threads; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for idx := range jobs {
				want := expectLen(idx)
				if lim != nil {
					if err := lim.WaitN(ctx, int(want)); err != nil {
						results <- chunkResult{idx: idx, err: err}
						continue
					}
				}
				data, err := d.fetchChunk(ctx, api, src, idx*chunkSize, want, mi.exactSize)
				results <- chunkResult{idx: idx, data: data, err: err}
			}
		}()
	}

	pending := make(map[int64]chunkResult, window)
	for next := startIdx; next < endIdx; {
		r, ok := pending[next]
		if !ok {
			select {
			case got := <-results:
				pending[got.idx] = got
			case <-ctx.Done():
				return ctx.Err()
			}
			continue
		}
		delete(pending, next)
		if r.err != nil {
			return r.err // all chunks before `next` are already committed
		}

		data := r.data
		want := expectLen(next)
		if int64(len(data)) > want {
			data = data[:want]
		}
		if err := writeChunk(pw, data); err != nil {
			return err
		}
		if int64(len(data)) < want {
			// Only reachable for photos (documents are strict and retried):
			// the declared size was larger than the real file.
			return nil
		}
		<-slots
		next++
	}
	return nil
}

// fetchSequential is used when the size is unknown: read until a short chunk.
func (d *Downloader) fetchSequential(ctx context.Context, api *tg.Client, src *source, pw *progress.Writer, offset int64) error {
	lim := d.limiter()
	for pos := offset; ; pos += chunkSize {
		if lim != nil {
			if err := lim.WaitN(ctx, chunkSize); err != nil {
				return err
			}
		}
		data, err := d.fetchChunk(ctx, api, src, pos, 0, false)
		if err != nil {
			return err
		}
		if len(data) > 0 {
			if err := writeChunk(pw, data); err != nil {
				return err
			}
		}
		if len(data) < chunkSize {
			return nil
		}
	}
}

// ---------- single message ----------

// downloadMessage downloads the media of one message. path is non-empty
// only when a file was downloaded; otherwise skipReason says why not.
func (d *Downloader) downloadMessage(ctx context.Context, api *tg.Client, ch *tg.InputChannel, msg *tg.Message, opts Job, verbose bool) (path, skipReason string, err error) {
	if msg.Media == nil {
		return "", "no media", nil
	}
	mi, why := describeMedia(msg.Media)
	if mi == nil {
		return "", why, nil
	}
	if reason := filterReason(mi, opts.FilterExts); reason != "" {
		return "", reason, nil
	}
	if err := os.MkdirAll(opts.OutputDir, 0o755); err != nil {
		return "", "", err
	}

	safeName := generateFilename(opts.Template, msg.ID, mi)
	outputPath, release, skip := planOutput(opts, safeName, mi)
	defer release()
	if skip != "" {
		return "", fmt.Sprintf("%s (%s)", skip, filepath.Base(outputPath)), nil
	}

	partPath := fmt.Sprintf("%s.%d.part", outputPath, mi.fileID)
	file, offset, err := openPart(partPath, mi)
	if err != nil {
		return "", "", err
	}
	closed := false
	defer func() {
		if !closed {
			_ = file.Close()
		}
	}()

	name := filepath.Base(outputPath)
	if verbose {
		logf("📥 File: %s | Size: %s", name, progress.FormatSize(mi.size))
		if offset > 0 {
			logf("🔄 Resuming from %s", progress.FormatSize(offset))
		}
	}
	runtime.DebugLog("download msg=%d file=%d size=%d offset=%d -> %s", msg.ID, mi.fileID, mi.size, offset, outputPath)

	msgID := msg.ID
	src := &source{
		loc: mi.loc,
		refresh: func(ctx context.Context) (tg.InputFileLocationClass, error) {
			res, err := api.ChannelsGetMessages(ctx, &tg.ChannelsGetMessagesRequest{
				Channel: ch,
				ID:      []tg.InputMessageClass{&tg.InputMessageID{ID: msgID}},
			})
			if err != nil {
				return nil, err
			}
			list, _ := telegram.ExtractMessages(res)
			for _, mc := range list {
				if m, ok := mc.(*tg.Message); ok && m.ID == msgID && m.Media != nil {
					fresh, why := describeMedia(m.Media)
					if fresh == nil {
						return nil, errors.New(why)
					}
					return fresh.loc, nil
				}
			}
			return nil, errors.New("message not found while refreshing the file reference")
		},
	}

	start := time.Now()
	// Single download: one "\r" progress line. Bulk download (several files
	// in parallel): one live row per file, so you can always see which
	// files are being downloaded right now.
	var pw *progress.Writer
	if live := activeLive.Load(); !verbose && live != nil {
		pw = progress.NewRow(live, file, name, mi.size, offset)
	} else {
		pw = progress.New(file, name, mi.size, offset, !verbose)
	}
	fileAPI := d.fileClient(ctx, mi.dc, api)
	if err := d.fetchAll(ctx, fileAPI, src, pw, offset, mi); err != nil {
		pw.Finish()
		return "", "", fmt.Errorf("download error (%s): %w", name, err)
	}
	pw.Finish()

	if mi.exactSize && pw.Current() != mi.size {
		return "", "", fmt.Errorf("size mismatch for %s: got %d, expected %d", name, pw.Current(), mi.size)
	}
	if err := file.Sync(); err != nil {
		return "", "", fmt.Errorf("cannot flush %s: %w", name, err)
	}
	closed = true
	if err := file.Close(); err != nil {
		return "", "", fmt.Errorf("cannot close %s: %w", name, err)
	}
	if err := fsutil.ReplaceFile(partPath, outputPath); err != nil {
		return "", "", fmt.Errorf("error renaming file: %w", err)
	}
	if verbose {
		logf("✅ Downloaded: %s (in %s)", name, time.Since(start).Round(time.Millisecond))
	}
	return outputPath, "", nil
}

// SingleMedia downloads one message's media with full progress output.
func (d *Downloader) SingleMedia(ctx context.Context, api *tg.Client, ch *tg.InputChannel, msg *tg.Message, opts Job) (bool, error) {
	path, reason, err := d.downloadMessage(ctx, api, ch, msg, opts, true)
	if err != nil {
		return false, err
	}
	if path == "" {
		logf("⏭ Skipped: %s", reason)
		return false, nil
	}
	return true, nil
}

// ---------- bulk ----------

type bulkStats struct {
	mu                          sync.Mutex
	downloaded, skipped, failed int
	failedIDs                   []int

	base  int // media already handled by an earlier (checkpointed) run
	total int // approximate media count of the source, 0 = unknown
}

// processed is the number of media items handled so far, resumed ones included.
func (s *bulkStats) processed() int {
	return s.base + s.downloaded + s.skipped + s.failed
}

func (s *bulkStats) add(downloaded, skipped bool, failedID int) {
	s.mu.Lock()
	switch {
	case failedID != 0:
		s.failed++
		s.failedIDs = append(s.failedIDs, failedID)
	case downloaded:
		s.downloaded++
	case skipped:
		s.skipped++
	}
	done, total := s.processed(), s.total
	s.mu.Unlock()
	if l := activeLive.Load(); l != nil {
		l.SetTotal(done, total)
	}
}

func (d *Downloader) processBatch(ctx context.Context, api *tg.Client, ch *tg.InputChannel, msgs []*tg.Message, opts Job, st *bulkStats) {
	var wg sync.WaitGroup
	sem := make(chan struct{}, d.tasks())

	for _, msg := range msgs {
		if ctx.Err() != nil {
			break
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(msg *tg.Message) {
			defer wg.Done()
			defer func() { <-sem }()
			defer func() {
				// A panic in one download must not kill the whole bulk run.
				if r := recover(); r != nil {
					st.add(false, false, msg.ID)
					logf("⚠ Internal error on message %d: %v", msg.ID, r)
				}
			}()

			path, reason, err := d.downloadMessage(ctx, api, ch, msg, opts, false)
			switch {
			case err != nil:
				if ctx.Err() == nil {
					logf("⚠ Message %d: %v", msg.ID, err)
				}
				st.add(false, false, msg.ID)
			case path != "":
				if !opts.PercentOnly {
					logf("✅ Downloaded: %s", filepath.Base(path))
				}
				st.add(true, false, 0)
			default:
				if !opts.PercentOnly {
					logf("⏭ Skipped (message %d): %s", msg.ID, reason)
				}
				st.add(false, true, 0)
			}
		}(msg)
	}
	wg.Wait()
}

type fetchFunc func(ctx context.Context, offsetID int) ([]tg.MessageClass, error)

func fetchPage(ctx context.Context, fetch fetchFunc, offsetID int) ([]tg.MessageClass, error) {
	netFailures := 0
	for {
		list, err := fetch(ctx, offsetID)
		if err == nil {
			return list, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if telegram.HandleFloodWaitCtx(ctx, err) {
			continue
		}
		if isRetryable(err) && netFailures < 5 {
			netFailures++
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(time.Duration(netFailures) * 2 * time.Second):
			}
			continue
		}
		return nil, err
	}
}

func sleepCtx(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

// signature identifies the settings a checkpoint belongs to, so a stale
// checkpoint from a run with different filters/template is not reused.
func signature(opts Job) string {
	exts := make([]string, 0, len(opts.FilterExts))
	for _, e := range opts.FilterExts {
		exts = append(exts, strings.ToLower(strings.TrimPrefix(strings.TrimSpace(e), ".")))
	}
	sort.Strings(exts)
	h := fnv.New32a()
	_, _ = h.Write([]byte(strings.Join(exts, ",") + "|" + opts.Template))
	return fmt.Sprintf("%08x", h.Sum32())
}

func readCheckpoint(path, sig string) (offsetID, scanned int, ok bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, 0, false
	}
	parts := strings.Split(strings.TrimSpace(string(data)), ",")
	if len(parts) != 3 || parts[2] != sig {
		return 0, 0, false
	}
	id, err1 := strconv.Atoi(parts[0])
	n, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil || id <= 0 {
		return 0, 0, false
	}
	return id, n, true
}

func writeCheckpoint(path string, offsetID, scanned int, sig string) {
	tmp := path + ".tmp"
	content := fmt.Sprintf("%d,%d,%s", offsetID, scanned, sig)
	if err := os.WriteFile(tmp, []byte(content), 0o644); err != nil {
		return
	}
	_ = fsutil.ReplaceFile(tmp, path)
}

// bulk walks message pages (newest to oldest) and downloads the media in them.
func (d *Downloader) bulk(ctx context.Context, api *tg.Client, ch *tg.InputChannel, opts Job, fetch fetchFunc, checkpointPath string) error {
	sig := signature(opts)
	offsetID, scanned := 0, 0
	if checkpointPath != "" {
		if id, n, ok := readCheckpoint(checkpointPath, sig); ok {
			offsetID, scanned = id, n
			logf("🔄 Found checkpoint. Resuming below message ID %d (media seen so far: %d)", offsetID, scanned)
		}
	}

	st := bulkStats{base: scanned, total: opts.TotalHint}

	live := progress.NewLiveArea()
	activeLive.Store(live)
	live.SetTotal(st.processed(), st.total) // show the total row right away
	stopLive := func() {
		activeLive.Store(nil)
		live.Stop()
	}
	defer stopLive() // also covers errors and Ctrl+C

	for {
		list, err := fetchPage(ctx, fetch, offsetID)
		if err != nil {
			return fmt.Errorf("error fetching messages: %w", err)
		}
		if len(list) == 0 {
			break // really the end of the history
		}
		// The next page starts below the lowest ID of the WHOLE page, not
		// just of the messages that have media.
		next := telegram.LowestMessageID(list)

		var batch []*tg.Message
		for _, mc := range list {
			if m, ok := mc.(*tg.Message); ok && isDownloadable(m) {
				batch = append(batch, m)
			}
		}
		if len(batch) > 0 {
			d.processBatch(ctx, api, ch, batch, opts, &st)
			scanned += len(batch)
		}
		if err := ctx.Err(); err != nil {
			return err // keep the checkpoint: this page is not finished
		}

		// With a terminal and --show-percentage-only the live "Total" row
		// already says it all; pipes/log files still get one line per page.
		if !(opts.PercentOnly && live.IsTTY()) {
			pct := ""
			if st.total > 0 {
				p := float64(st.processed()) / float64(st.total) * 100
				if p > 100 {
					p = 100
				}
				pct = fmt.Sprintf(" | %.1f%%", p)
			}
			logf("📊 Scanned down to message ID %d | media seen: %d | ✅ %d  ⏭ %d  ❌ %d%s",
				next, scanned, st.downloaded, st.skipped, st.failed, pct)
		}

		if next <= 0 || (offsetID != 0 && next >= offsetID) {
			break // no progress possible
		}
		offsetID = next
		// Written only after the whole page finished, so a crash can never
		// skip files that were still downloading.
		if checkpointPath != "" {
			writeCheckpoint(checkpointPath, offsetID, scanned, sig)
		}
		sleepCtx(ctx, 300*time.Millisecond)
	}

	if checkpointPath != "" {
		_ = os.Remove(checkpointPath)
	}
	stopLive() // remove the progress rows before the final summary
	logf("\n🎉 Download finished!")
	logf("📊 Media seen: %d", st.downloaded+st.skipped+st.failed)
	logf("✅ Downloaded: %d", st.downloaded)
	logf("⏭ Skipped: %d", st.skipped)
	logf("❌ Failed: %d", st.failed)
	if st.failed > 0 {
		sort.Ints(st.failedIDs)
		return fmt.Errorf("%d download(s) failed (message IDs: %v) - run the same command again to retry them", st.failed, st.failedIDs)
	}
	return nil
}

// ChannelMedia downloads all media from a channel.
func (d *Downloader) ChannelMedia(ctx context.Context, api *tg.Client, ch *tg.InputChannel, opts Job) error {
	logf("📥 Searching for media in channel...")
	peer := &tg.InputPeerChannel{ChannelID: ch.ChannelID, AccessHash: ch.AccessHash}
	if err := os.MkdirAll(opts.OutputDir, 0o755); err != nil {
		return err
	}

	logf("🔍 Fetching media count from server...")
	filters := []tg.MessagesFilterClass{
		&tg.InputMessagesFilterPhotos{},
		&tg.InputMessagesFilterVideo{},
		&tg.InputMessagesFilterDocument{},
	}
	if counters, err := api.MessagesGetSearchCounters(ctx, &tg.MessagesGetSearchCountersRequest{Peer: peer, Filters: filters}); err == nil {
		total := 0
		for _, c := range counters {
			total += c.Count
		}
		opts.TotalHint = total
		logf("📊 About %d photos/videos/files on the server (voice, music and GIFs are not counted)", total)
	} else {
		logf("⚠ Could not fetch media count: %v", err)
	}

	fetch := func(ctx context.Context, offsetID int) ([]tg.MessageClass, error) {
		res, err := api.MessagesGetHistory(ctx, &tg.MessagesGetHistoryRequest{Peer: peer, OffsetID: offsetID, Limit: pageLimit})
		if err != nil {
			return nil, err
		}
		list, _ := telegram.ExtractMessages(res)
		return list, nil
	}
	cp := filepath.Join(opts.OutputDir, fmt.Sprintf("%s_%d", CheckpointFileName, ch.ChannelID))
	return d.bulk(ctx, api, ch, opts, fetch, cp)
}

// ThreadMedia downloads all media from a forum thread / comment thread.
func (d *Downloader) ThreadMedia(ctx context.Context, api *tg.Client, ch *tg.InputChannel, threadID int, opts Job) error {
	logf("💬 Fetching replies from thread (MsgID: %d)...", threadID)
	peer := &tg.InputPeerChannel{ChannelID: ch.ChannelID, AccessHash: ch.AccessHash}

	fetch := func(ctx context.Context, offsetID int) ([]tg.MessageClass, error) {
		res, err := api.MessagesGetReplies(ctx, &tg.MessagesGetRepliesRequest{Peer: peer, MsgID: threadID, OffsetID: offsetID, Limit: pageLimit})
		if err != nil {
			return nil, err
		}
		list, _ := telegram.ExtractMessages(res)
		return list, nil
	}
	return d.bulk(ctx, api, ch, opts, fetch, "")
}
