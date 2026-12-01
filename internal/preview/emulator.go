// Package preview streams a tmux pane's output, or a setup log, through a
// terminal emulator into frames the dashboard draws. The emulator library is
// confined to emulator.go, so swapping it touches nothing else.
package preview

import (
	"errors"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/vt"
)

// ErrClosed is Write's error after Close, the wrapper's own guard. Writing to a
// closed emulator is a pane-lifecycle bug a silent success would hide.
var ErrClosed = errors.New("preview: emulator is closed")

// Frame is a copy of the emulator's screen: visible lines, cursor and geometry, since
// the TUI renders on its own goroutine while a writer feeds bytes.
type Frame struct {
	Lines                []string
	CursorRow, CursorCol int
	Width, Height        int
}

// frameWait bounds both how long awaitFrame waits for mu and how long a Write yields.
const frameWait = 50 * time.Millisecond

// turnPoll is how often either side rechecks while a frame reader waits.
const turnPoll = time.Millisecond

// Emulator feeds a pane's byte stream into a terminal emulator, draining query
// responses Write would hang on. Frame answers from cache while a Write holds the lock
// and awaitFrame waits only a bounded turn, so neither a stuck nor a busy pane freezes it.
type Emulator struct {
	// mu guards every screen call on term. term.Read is excluded: the drain goroutine
	// blocks in it for life, as in vt.SafeEmulator.
	mu   sync.Mutex
	term *vt.Emulator

	// frameWanted is set while awaitFrame waits for mu, so the next Write yields.
	frameWanted atomic.Bool

	stateMu       sync.Mutex // guards cache, scrollback, scrollbackLen, and closed below
	cache         Frame      // the last frame Frame() actually computed
	scrollback    []string   // the last scrollback window Scrollback() actually computed
	scrollbackLen int        // the last length ScrollbackLen() actually computed
	closed        bool
}

// NewEmulator creates an emulator sized w by h. The drain goroutine consumes query
// responses a Write would block on; it touches only term.Read, so needs no lock.
func NewEmulator(w, h int) *Emulator {
	w, h = clampDim(w), clampDim(h)
	term := vt.NewEmulator(w, h)
	e := &Emulator{term: term, cache: emptyFrame(w, h)}
	go func() { _, _ = io.Copy(io.Discard, term) }()
	return e
}

// emptyFrame is a blank screen at the requested size, so a Frame losing the race with
// the first Write still gets a sensible shape.
func emptyFrame(w, h int) Frame {
	lines := make([]string, h)
	for y := range lines {
		lines[y] = strings.Repeat(" ", w)
	}
	return Frame{Lines: lines, Width: w, Height: h}
}

// clampDim floors a dimension at 1, since the library panics on zero or negative sizes.
func clampDim(n int) int { return max(n, 1) }

// Close stops the drain goroutine and is safe to repeat; later Writes fail with
// ErrClosed. It closes InputPipe directly, since the library's Close races the drain's Read.
func (e *Emulator) Close() error {
	e.stateMu.Lock()
	already := e.closed
	e.closed = true
	e.stateMu.Unlock()
	if already {
		return nil
	}
	if pw, ok := e.term.InputPipe().(*io.PipeWriter); ok {
		return pw.CloseWithError(io.EOF)
	}
	return nil
}

func (e *Emulator) isClosed() bool {
	e.stateMu.Lock()
	defer e.stateMu.Unlock()
	return e.closed
}

// tryLive takes mu without blocking, false when closed or held; the caller then uses
// its cache, and on true must unlock mu.
func (e *Emulator) tryLive() bool {
	return !e.isClosed() && e.mu.TryLock()
}

// awaitLive is tryLive waiting up to frameWait for a Write to yield, so heavy output
// cannot starve a reader nor a stuck Write hold one. Closing stop ends the wait.
func (e *Emulator) awaitLive(stop <-chan struct{}) bool {
	if e.tryLive() {
		return true
	}
	e.frameWanted.Store(true)
	defer e.frameWanted.Store(false)
	for deadline := time.Now().Add(frameWait); !e.isClosed() && time.Now().Before(deadline); {
		select {
		case <-stop:
			return false
		case <-time.After(turnPoll):
		}
		if e.tryLive() {
			return true
		}
	}
	return false
}

// yieldToFrame holds a Write off mu, up to frameWait, while awaitLive waits.
func (e *Emulator) yieldToFrame() {
	for deadline := time.Now().Add(frameWait); e.frameWanted.Load() && time.Now().Before(deadline); {
		time.Sleep(turnPoll)
	}
}

// Write feeds bytes into the emulator after yielding to a waiting frame reader. It
// never panics, since a chunk may split an escape sequence. Returns ErrClosed after Close.
func (e *Emulator) Write(p []byte) (n int, err error) {
	if e.isClosed() {
		return 0, ErrClosed
	}
	e.yieldToFrame()

	e.mu.Lock()
	defer e.mu.Unlock()
	defer func() {
		if recover() != nil {
			n, err = len(p), nil
		}
	}()
	return e.term.Write(p)
}

// Frame returns a copy of the current screen, or the last frame when a Write is in
// progress or the emulator is closed.
func (e *Emulator) Frame() Frame {
	if !e.tryLive() {
		return e.cachedFrame()
	}
	return e.liveFrame()
}

// awaitFrame is Frame for pump: it waits up to frameWait and reports whether the frame
// is fresh. Closing stop ends the wait.
func (e *Emulator) awaitFrame(stop <-chan struct{}) (Frame, bool) {
	if !e.awaitLive(stop) {
		return e.cachedFrame(), false
	}
	return e.liveFrame(), true
}

// liveFrame renders and caches the screen. The caller holds mu, which it releases.
func (e *Emulator) liveFrame() Frame {
	defer e.mu.Unlock()

	w, h := e.term.Width(), e.term.Height()
	lines := make([]string, h)
	for y := 0; y < h; y++ {
		lines[y] = renderRow(w, func(x int) *uv.Cell { return e.term.CellAt(x, y) })
	}

	pos := e.term.CursorPosition()
	f := Frame{Lines: lines, CursorRow: pos.Y, CursorCol: pos.X, Width: w, Height: h}

	e.stateMu.Lock()
	e.cache = f
	e.stateMu.Unlock()
	return f
}

func (e *Emulator) cachedFrame() Frame {
	e.stateMu.Lock()
	defer e.stateMu.Unlock()
	return e.cache
}

// ScrollbackLen reports the scrollback lines above the screen, for clamping an offset.
// A stuck Write degrades to the last observed length.
func (e *Emulator) ScrollbackLen() int {
	if !e.tryLive() {
		return e.cachedScrollbackLen()
	}
	defer e.mu.Unlock()

	n := e.term.ScrollbackLen()
	e.stateMu.Lock()
	e.scrollbackLen = n
	e.stateMu.Unlock()
	return n
}

func (e *Emulator) cachedScrollbackLen() int {
	e.stateMu.Lock()
	defer e.stateMu.Unlock()
	return e.scrollbackLen
}

// Scrollback returns up to height scrollback lines, oldest first, ending offset lines
// above the screen. A stuck Write degrades to the last window rendered.
func (e *Emulator) Scrollback(offset, height int) []string {
	if !e.tryLive() {
		return e.cachedScrollback()
	}
	defer e.mu.Unlock()

	w := e.term.Width()
	total := e.term.ScrollbackLen()
	sb := e.term.Scrollback()

	end := min(max(total-offset, 0), total)
	start := max(end-height, 0)

	lines := make([]string, 0, end-start)
	for y := start; y < end; y++ {
		lines = append(lines, renderRow(w, func(x int) *uv.Cell { return sb.CellAt(x, y) }))
	}

	e.stateMu.Lock()
	e.scrollback = lines
	e.stateMu.Unlock()
	return lines
}

func (e *Emulator) cachedScrollback() []string {
	e.stateMu.Lock()
	defer e.stateMu.Unlock()
	return e.scrollback
}

// renderRow renders w cells into a string exactly w cells wide, skipping a wide
// cell's placeholder column so wide characters do not overmeasure.
func renderRow(w int, cellAt func(x int) *uv.Cell) string {
	var b strings.Builder
	var pen uv.Style
	for x := 0; x < w; {
		c := cellAt(x)

		content, width := " ", 1
		var style uv.Style
		if c != nil && c.Width > 0 {
			width = c.Width
			style = c.Style
			if c.Content != "" {
				content = c.Content
			} else {
				content = strings.Repeat(" ", width)
			}
		}

		if !style.Equal(&pen) {
			b.WriteString(style.Diff(&pen))
			pen = style
		}
		b.WriteString(content)
		x += width
	}
	if !pen.IsZero() {
		b.WriteString(ansiResetSGR)
	}
	return b.String()
}
