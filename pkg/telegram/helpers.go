package telegram

import (
	"context"
	"fmt"
	"mime"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gotd/td/tg"

	"tg-dlp/pkg/runtime"
)

// gotd formats flood errors as "FLOOD_WAIT (30)", the raw API uses
// "FLOOD_WAIT_30"; accept both (and the premium variant).
var floodWaitRe = regexp.MustCompile(`FLOOD_(?:PREMIUM_)?WAIT[_\s(]*(\d+)`)

var (
	floodMu        sync.Mutex
	skipFloodShown bool
)

// IsFloodWait reports whether err is a Telegram FLOOD_WAIT error.
func IsFloodWait(err error) bool {
	if err == nil {
		return false
	}
	s := err.Error()
	return strings.Contains(s, "FLOOD_WAIT") || strings.Contains(s, "FLOOD_PREMIUM_WAIT")
}

// FloodWaitDuration extracts the wait time from a FLOOD_WAIT error
// (30s if it cannot be parsed).
func FloodWaitDuration(err error) time.Duration {
	if err != nil {
		if m := floodWaitRe.FindStringSubmatch(err.Error()); len(m) > 1 {
			if secs, convErr := strconv.Atoi(m[1]); convErr == nil && secs > 0 {
				return time.Duration(secs) * time.Second
			}
		}
	}
	return 30 * time.Second
}

// HandleFloodWaitCtx waits out a FLOOD_WAIT (honouring ctx) and returns
// true if the caller should retry the request.
//
// With --skip-flood it does NOT wait and returns false, so the caller gives
// up on that item instead of hammering the API in a hot retry loop.
func HandleFloodWaitCtx(ctx context.Context, err error) bool {
	if !IsFloodWait(err) {
		return false
	}

	if runtime.SkipFlood {
		floodMu.Lock()
		shown := skipFloodShown
		skipFloodShown = true
		floodMu.Unlock()
		if !shown {
			fmt.Println("\n⏩ FLOOD_WAIT received - skipping as requested (--skip-flood).")
		}
		return false
	}

	wait := FloodWaitDuration(err) + time.Second
	fmt.Printf("\n⚠ Telegram requested a wait. Sleeping for %v...\n", wait)
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// HandleFloodWait is HandleFloodWaitCtx without cancellation support.
func HandleFloodWait(err error) bool {
	return HandleFloodWaitCtx(context.Background(), err)
}

// ---------- messages ----------

// ExtractMessages returns the raw messages (and total count) of any
// messages.Messages variant.
func ExtractMessages(res tg.MessagesMessagesClass) ([]tg.MessageClass, int) {
	switch m := res.(type) {
	case *tg.MessagesChannelMessages:
		return m.Messages, m.Count
	case *tg.MessagesMessagesSlice:
		return m.Messages, m.Count
	case *tg.MessagesMessages:
		return m.Messages, len(m.Messages)
	}
	return nil, 0
}

// MessageID returns the ID of any message variant (0 if unknown).
func MessageID(m tg.MessageClass) int {
	switch v := m.(type) {
	case *tg.Message:
		return v.ID
	case *tg.MessageService:
		return v.ID
	case *tg.MessageEmpty:
		return v.ID
	}
	return 0
}

// LowestMessageID returns the smallest message ID in list (0 if empty).
// Use it as the next OffsetID: it covers service/empty messages as well,
// so a page without media can never stop pagination early.
func LowestMessageID(list []tg.MessageClass) int {
	lowest := 0
	for _, m := range list {
		if id := MessageID(m); id > 0 && (lowest == 0 || id < lowest) {
			lowest = id
		}
	}
	return lowest
}

// NormalizeChannelID converts Bot-API style IDs (-1001234567890) and plain
// IDs to the bare channel ID that MTProto expects.
func NormalizeChannelID(id int64) int64 {
	if id >= 0 {
		return id
	}
	s := strconv.FormatInt(-id, 10)
	if strings.HasPrefix(s, "100") && len(s) > 3 {
		if v, err := strconv.ParseInt(s[3:], 10, 64); err == nil {
			return v
		}
	}
	return -id
}

// ---------- file names / extensions ----------

var mimeExt = map[string]string{
	"video/mp4": ".mp4", "video/x-matroska": ".mkv", "video/webm": ".webm",
	"video/quicktime": ".mov", "video/x-msvideo": ".avi", "video/mpeg": ".mpg",
	"video/3gpp": ".3gp", "video/x-flv": ".flv",

	"audio/mpeg": ".mp3", "audio/mp3": ".mp3", "audio/ogg": ".ogg",
	"audio/opus": ".opus", "audio/x-opus+ogg": ".ogg", "audio/mp4": ".m4a",
	"audio/x-m4a": ".m4a", "audio/aac": ".aac", "audio/flac": ".flac",
	"audio/wav": ".wav", "audio/x-wav": ".wav", "audio/webm": ".weba",

	"image/jpeg": ".jpg", "image/png": ".png", "image/webp": ".webp",
	"image/gif": ".gif", "image/heic": ".heic", "image/avif": ".avif",
	"image/bmp": ".bmp", "image/svg+xml": ".svg", "image/tiff": ".tiff",

	"application/pdf": ".pdf", "application/zip": ".zip",
	"application/x-rar-compressed": ".rar", "application/vnd.rar": ".rar",
	"application/x-7z-compressed": ".7z", "application/gzip": ".gz",
	"application/x-tar": ".tar", "application/json": ".json",
	"application/vnd.android.package-archive": ".apk",
	"application/x-tgsticker":                 ".tgs",
	"application/x-bittorrent":                ".torrent",
	"application/epub+zip":                    ".epub",
	"application/msword":                      ".doc",
	"application/vnd.openxmlformats-officedocument.wordprocessingml.document":   ".docx",
	"application/vnd.openxmlformats-officedocument.spreadsheetml.sheet":         ".xlsx",
	"application/vnd.openxmlformats-officedocument.presentationml.presentation": ".pptx",
	"text/plain": ".txt", "text/html": ".html", "text/csv": ".csv",
}

// validExt accepts ".abc123" (1-10 alphanumerics). filepath.Ext on a name
// like "Report v1.2 final draft" returns garbage such as ".2 final draft".
func validExt(ext string) bool {
	if len(ext) < 2 || len(ext) > 11 || ext[0] != '.' {
		return false
	}
	for _, r := range ext[1:] {
		isAlnum := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')
		if !isAlnum {
			return false
		}
	}
	return true
}

func documentFileName(doc *tg.Document) string {
	for _, attr := range doc.Attributes {
		if fn, ok := attr.(*tg.DocumentAttributeFilename); ok && fn.FileName != "" {
			return fn.FileName
		}
	}
	return ""
}

// GetFileExt derives a file extension from a document's attributes or MIME type.
func GetFileExt(doc *tg.Document) string {
	if ext := filepath.Ext(documentFileName(doc)); validExt(ext) {
		return strings.ToLower(ext)
	}

	mt := strings.ToLower(strings.TrimSpace(doc.MimeType))
	if i := strings.IndexByte(mt, ';'); i >= 0 {
		mt = strings.TrimSpace(mt[:i])
	}
	if ext, ok := mimeExt[mt]; ok {
		return ext
	}
	if exts, err := mime.ExtensionsByType(mt); err == nil {
		for _, e := range exts {
			if validExt(e) {
				return strings.ToLower(e)
			}
		}
	}
	switch {
	case strings.HasPrefix(mt, "video/"):
		return ".mp4"
	case strings.HasPrefix(mt, "audio/"):
		return ".mp3"
	case strings.HasPrefix(mt, "image/"):
		return ".jpg"
	}
	return ".bin"
}

// GetOriginalName returns the original file name of a document without its
// extension ("" when Telegram did not provide one).
func GetOriginalName(doc *tg.Document) string {
	name := documentFileName(doc)
	if name == "" {
		return ""
	}
	if ext := filepath.Ext(name); validExt(ext) {
		name = strings.TrimSuffix(name, ext)
	}
	return name
}

// PickLargestPhotoSize returns the largest downloadable PhotoSizeClass and
// its byte size. Stripped/cached thumbnails cannot be fetched with
// upload.getFile, so they are ignored; (nil, 0) is returned if none is left.
func PickLargestPhotoSize(sizes []tg.PhotoSizeClass) (tg.PhotoSizeClass, int) {
	maxSize := 0
	var largest tg.PhotoSizeClass
	for _, s := range sizes {
		var sz int
		switch v := s.(type) {
		case *tg.PhotoSize:
			sz = v.Size
		case *tg.PhotoSizeProgressive:
			for _, p := range v.Sizes {
				if p > sz {
					sz = p
				}
			}
		default:
			continue
		}
		if sz > maxSize {
			maxSize = sz
			largest = s
		}
	}
	return largest, maxSize
}

// ParseExtensions turns "jpg, png,.gif" into a set of lowercase extensions.
func ParseExtensions(s string) map[string]bool {
	result := make(map[string]bool)
	if s == "" {
		return result
	}
	for _, ext := range strings.Split(s, ",") {
		ext = strings.ToLower(strings.TrimSpace(ext))
		ext = strings.TrimPrefix(ext, ".")
		if ext != "" {
			result[ext] = true
		}
	}
	return result
}
