// Package progress provides an io.Writer that writes to a file while
// (optionally) drawing a single-line progress bar on a terminal.
package progress

import (
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"golang.org/x/term"
)

// Writer writes to file and keeps track of progress.
//
// It never truncates or swallows data: the caller decides how many bytes
// are written. total is only used for display (percent / ETA).
type Writer struct {
	file  *os.File
	name  string
	total int64
	quiet bool
	tty   bool
	live  *Live // non-nil: rendered as one row of a multi-line live area

	mu              sync.Mutex
	current         int64
	lastDraw        time.Time
	lastSample      time.Time
	lastSampleBytes int64
	speed           float64 // smoothed bytes/second
}

// New creates a progress writer. current is the number of bytes that are
// already on disk (resume offset). When quiet is true nothing is printed.
// Nothing is printed either when stdout is not a terminal, so logs and
// pipes are not flooded with carriage-return updates.
func New(file *os.File, name string, total, current int64, quiet bool) *Writer {
	now := time.Now()
	return &Writer{
		file:            file,
		name:            name,
		total:           total,
		quiet:           quiet,
		tty:             term.IsTerminal(int(os.Stdout.Fd())),
		current:         current,
		lastSample:      now,
		lastSampleBytes: current,
	}
}

// NewRow creates a progress writer that is drawn as one row of l (used for
// parallel downloads). The row appears immediately, even before the first
// byte arrives, and disappears when Finish is called.
func NewRow(l *Live, file *os.File, name string, total, current int64) *Writer {
	w := New(file, name, total, current, false)
	w.live = l
	l.add(w)
	return w
}

// Current returns the number of bytes written so far (including the resume offset).
func (w *Writer) Current() int64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.current
}

// Total returns the expected total size (0 if unknown).
func (w *Writer) Total() int64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.total
}

// Write implements io.Writer.
func (w *Writer) Write(p []byte) (int, error) {
	n, err := w.file.Write(p)

	w.mu.Lock()
	w.current += int64(n)
	if w.live == nil {
		w.draw(false)
	}
	w.mu.Unlock()

	return n, err
}

// Finish draws the final state and moves to a new line.
func (w *Writer) Finish() {
	if w.live != nil {
		w.live.remove(w)
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.quiet || !w.tty {
		return
	}
	w.draw(true)
	fmt.Println()
}

// draw must be called with w.mu held.
func (w *Writer) draw(force bool) {
	if w.quiet || !w.tty {
		return
	}
	now := time.Now()
	if !force && now.Sub(w.lastDraw) < 100*time.Millisecond {
		return
	}
	w.lastDraw = now

	w.sampleSpeed(now, force)

	width, _, err := term.GetSize(int(os.Stdout.Fd()))
	if err != nil || width <= 20 {
		width = 80
	}

	segs := w.barSegments()

	// The file name is already printed in the "File:" header line, so it
	// is not repeated here.
	fmt.Printf("\033[2K\r%s", renderSegments(segs, width))
}

// sampleSpeed updates the smoothed speed. w.mu must be held.
//
// Exponential moving average over >=500ms windows (less jittery than a raw
// 100ms sample).
func (w *Writer) sampleSpeed(now time.Time, force bool) {
	if dt := now.Sub(w.lastSample).Seconds(); dt >= 0.5 || (force && dt > 0) {
		inst := float64(w.current-w.lastSampleBytes) / dt
		if w.speed == 0 {
			w.speed = inst
		} else {
			w.speed = 0.7*w.speed + 0.3*inst
		}
		w.lastSample = now
		w.lastSampleBytes = w.current
	}
}

// barSegments returns the coloured "[###---] 53.2% | size | speed | ETA"
// part of the line. w.mu must be held.
func (w *Writer) barSegments() []segment {
	if w.total <= 0 {
		return []segment{
			{"Downloading ", ""},
			{FormatSize(w.current), colBlue},
			{" | ", ""},
			{FormatSize(int64(w.speed)) + "/s", colPurple},
		}
	}
	percent := float64(w.current) / float64(w.total) * 100
	if percent > 100 {
		percent = 100
	}
	const barLen = 20
	filled := int(percent / 100 * barLen)
	return []segment{
		{"[", ""},
		{strings.Repeat("#", filled), colGreen},
		{strings.Repeat("-", barLen-filled) + "] ", ""},
		{fmt.Sprintf("%5.1f%%", percent), colGreen},
		{" | ", ""},
		{FormatSize(w.current) + " / " + FormatSize(w.total), colBlue},
		{" | ", ""},
		{FormatSize(int64(w.speed)) + "/s", colPurple},
		{" | ETA ", ""},
		{formatETA(w.total-w.current, w.speed), colYellow},
	}
}

// renderSegments joins segments, adding colour codes. Segments that do not
// fit into width-1 columns are dropped from the end, so a line can never
// wrap (a wrapped line breaks the redraw) and colour codes are never cut.
// Rune count is a safe upper bound for the display width of combining
// scripts (Burmese, Thai ...).
func renderSegments(segs []segment, width int) string {
	var sb strings.Builder
	used := 0
	for _, sg := range segs {
		n := len([]rune(sg.text))
		if used+n > width-1 {
			break
		}
		used += n
		switch {
		case sg.text == "":
		case sg.color != "":
			sb.WriteString(sg.color + sg.text + colReset)
		default:
			sb.WriteString(sg.text)
		}
	}
	return sb.String()
}

// ANSI colours used by the progress line.
const (
	colGreen  = "\033[32m"
	colBlue   = "\033[36m"
	colPurple = "\033[35m"
	colYellow = "\033[33m"
	colCyan   = "\033[36m"
	colReset  = "\033[0m"
)

type segment struct {
	text  string
	color string
}

func formatETA(remaining int64, speed float64) string {
	if remaining <= 0 {
		return "0s"
	}
	if speed <= 0 {
		return "--"
	}
	secs := int64(float64(remaining) / speed)
	h, m, s := secs/3600, secs%3600/60, secs%60
	switch {
	case h > 0:
		return fmt.Sprintf("%dh %dm", h, m)
	case m > 0:
		return fmt.Sprintf("%dm %ds", m, s)
	default:
		return fmt.Sprintf("%ds", s)
	}
}

// FormatSize renders a byte count in IEC units.
func FormatSize(b int64) string {
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%d B", b)
	}
	div, exp := int64(unit), 0
	for n := b / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.2f %ciB", float64(b)/float64(div), "KMGTPE"[exp])
}

// ---------- Live: several progress rows under a scrolling log ----------

// Live draws one progress row per active download at the bottom of the
// terminal while normal log lines keep scrolling above it. All output
// during a live session must go through Logf, otherwise the rows cannot be
// redrawn in the right place.
//
// When stdout is not a terminal no rows are drawn and Logf is a plain
// Printf, so logs and pipes stay clean.
type Live struct {
	mu    sync.Mutex
	out   io.Writer
	tty   bool
	rows  []*Writer
	drawn int // number of rows currently on screen (incl. the total row)

	// Optional "Total" row drawn under the file rows (see SetTotal).
	hasTotal  bool
	totalDone int
	totalAll  int // 0 = unknown
	stop  chan struct{}
	done  chan struct{}
}

// NewLiveArea creates a Live area and starts its refresh ticker. Call Stop when
// the session is over.
func NewLiveArea() *Live {
	l := &Live{
		out:  os.Stdout,
		tty:  term.IsTerminal(int(os.Stdout.Fd())),
		stop: make(chan struct{}),
		done: make(chan struct{}),
	}
	go l.loop()
	return l
}

// loop refreshes the rows a few times per second, so speed and ETA keep
// moving even while no data arrives (a stalled or slow download).
func (l *Live) loop() {
	defer close(l.done)
	t := time.NewTicker(200 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-l.stop:
			return
		case <-t.C:
			l.mu.Lock()
			l.redraw()
			l.mu.Unlock()
		}
	}
}

// Stop removes the rows from the screen and stops the refresh ticker.
// It is safe to call more than once.
func (l *Live) Stop() {
	l.mu.Lock()
	select {
	case <-l.stop:
		l.mu.Unlock()
		return
	default:
		close(l.stop)
	}
	l.rows = nil
	l.hasTotal = false
	l.clear()
	l.mu.Unlock()
	<-l.done
}

// Logf prints a permanent line above the live rows.
func (l *Live) Logf(format string, a ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.clear()
	fmt.Fprintf(l.out, format+"\n", a...)
	l.redraw()
}

// IsTTY reports whether the live rows are really drawn (stdout is a terminal).
func (l *Live) IsTTY() bool { return l.tty }

// SetTotal shows (and updates) the overall progress row at the bottom:
// done of total files processed. total <= 0 means the total is unknown and
// only the processed count is shown.
func (l *Live) SetTotal(done, total int) {
	l.mu.Lock()
	l.hasTotal, l.totalDone, l.totalAll = true, done, total
	l.redraw()
	l.mu.Unlock()
}

// totalSegments builds the "Total" row. l.mu must be held.
func (l *Live) totalSegments() []segment {
	if l.totalAll <= 0 {
		return []segment{{"  Total  ", colCyan}, {fmt.Sprintf("%d files processed", l.totalDone), colBlue}}
	}
	all := l.totalAll
	if l.totalDone > all {
		all = l.totalDone // the server count is only approximate
	}
	percent := float64(l.totalDone) / float64(all) * 100
	const barLen = 20
	filled := int(percent / 100 * barLen)
	return []segment{
		{"  Total  ", colCyan},
		{"[", ""},
		{strings.Repeat("#", filled), colGreen},
		{strings.Repeat("-", barLen-filled) + "] ", ""},
		{fmt.Sprintf("%5.1f%%", percent), colGreen},
		{" | ", ""},
		{fmt.Sprintf("%d / %d files", l.totalDone, all), colBlue},
	}
}

func (l *Live) add(w *Writer) {
	l.mu.Lock()
	l.rows = append(l.rows, w)
	l.redraw()
	l.mu.Unlock()
}

func (l *Live) remove(w *Writer) {
	l.mu.Lock()
	for i, r := range l.rows {
		if r == w {
			l.rows = append(l.rows[:i], l.rows[i+1:]...)
			break
		}
	}
	l.redraw()
	l.mu.Unlock()
}

// clear erases the rows from the screen. l.mu must be held.
func (l *Live) clear() {
	if !l.tty || l.drawn == 0 {
		return
	}
	fmt.Fprintf(l.out, "\033[%dA\r\033[J", l.drawn)
	l.drawn = 0
}

// redraw replaces the rows on screen with the current state. l.mu must be
// held. Lock order is always Live.mu -> Writer.mu.
func (l *Live) redraw() {
	if !l.tty {
		return
	}
	l.clear()
	if len(l.rows) == 0 && !l.hasTotal {
		return
	}
	width, _, err := term.GetSize(int(os.Stdout.Fd()))
	if err != nil || width <= 20 {
		width = 80
	}
	now := time.Now()
	var sb strings.Builder
	for _, w := range l.rows {
		w.mu.Lock()
		w.sampleSpeed(now, false)
		bar := w.barSegments()
		name := w.name
		w.mu.Unlock()

		// Row: "  <name>  <bar...>". Only the name is shortened (with an
		// ellipsis) so the coloured part always stays complete.
		fixed := 4
		for _, sg := range bar {
			fixed += len([]rune(sg.text))
		}
		r := []rune(name)
		if room := width - 1 - fixed; room < len(r) {
			switch {
			case room >= 2:
				r = append(r[:room-1], '…')
			case room > 0:
				r = r[:room]
			default:
				r = nil
			}
		}
		segs := append([]segment{{"  ", ""}, {string(r), colCyan}, {"  ", ""}}, bar...)
		sb.WriteString("\033[2K" + renderSegments(segs, width) + "\n")
	}
	l.drawn = len(l.rows)
	if l.hasTotal {
		sb.WriteString("\033[2K" + renderSegments(l.totalSegments(), width) + "\n")
		l.drawn++
	}
	fmt.Fprint(l.out, sb.String())
}
