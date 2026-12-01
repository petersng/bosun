package preview

import (
	"bytes"
	"errors"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/mattn/go-runewidth"
)

// pty width/height the testdata was recorded at (tmux new-session -x 100 -y 30).
const streamCols, streamRows = 100, 30

func mustReadStream(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatalf("read testdata/%s: %v", name, err)
	}
	return data
}

// joinLines flattens a frame for assertions where column position does not matter.
func joinLines(lines []string) string {
	return strings.Join(lines, "\n")
}

func TestEmulatorRendersPlainOutput(t *testing.T) {
	data := mustReadStream(t, "plain.stream")

	e := NewEmulator(streamCols, streamRows)
	if _, err := e.Write(data); err != nil {
		t.Fatalf("Write: %v", err)
	}

	text := joinLines(e.Frame().Lines)
	plainAt := strings.Index(text, "plain")
	boldLabelAt := strings.Index(text, "bold: ")
	boldAt := strings.Index(text, "BOLD")
	moreAt := strings.Index(text, "more output")
	if plainAt < 0 || boldLabelAt < 0 || boldAt < 0 || moreAt < 0 {
		t.Fatalf("expected \"plain\", \"bold: \", \"BOLD\", and \"more output\" all present, got:\n%s", text)
	}
	// BOLD is bold in the source stream, so an SGR escape sits before the word.
	if !strings.Contains(text, "bold: \x1b[1mBOLD") {
		t.Fatalf("expected BOLD to carry its own bold SGR sequence, got:\n%s", text)
	}
	if plainAt >= boldLabelAt || boldLabelAt >= boldAt || boldAt >= moreAt {
		t.Fatalf("expected plain, then bold, then more output in that order, got:\n%s", text)
	}
}

func TestEmulatorRendersAlternateScreen(t *testing.T) {
	plain := mustReadStream(t, "plain.stream")
	alt := mustReadStream(t, "altscreen.stream")

	// Replay scrolled output, then the alt-screen app up to drawing "hello" but before
	// it quits and restores the primary screen.
	helloAt := bytes.Index(alt, []byte("hello"))
	if helloAt < 0 {
		t.Fatal("testdata/altscreen.stream does not contain \"hello\"; was it re-recorded?")
	}

	e := NewEmulator(streamCols, streamRows)
	if _, err := e.Write(plain); err != nil {
		t.Fatalf("Write(plain): %v", err)
	}
	if _, err := e.Write(alt[:helloAt+len("hello")]); err != nil {
		t.Fatalf("Write(alt prefix): %v", err)
	}

	f := e.Frame()
	text := joinLines(f.Lines)
	if strings.Contains(text, "plain") || strings.Contains(text, "bold: BOLD") {
		t.Fatalf("alt screen should hide the earlier scrolled plain output, got:\n%s", text)
	}
	if !strings.Contains(f.Lines[0], "hello") {
		t.Fatalf("expected the editor's first line to show \"hello\", got %q", f.Lines[0])
	}
	if f.CursorRow != 0 || f.CursorCol != 5 {
		t.Errorf("cursor = (row %d, col %d), want (0, 5) right after typing \"hello\"", f.CursorRow, f.CursorCol)
	}
}

func TestEmulatorHandlesAMidFrameCut(t *testing.T) {
	alt := mustReadStream(t, "altscreen.stream")

	// Cut two bytes into the first CSI introducer, truncating the sequence mid-escape.
	escAt := bytes.Index(alt, []byte("\x1b["))
	if escAt < 0 {
		t.Fatal("testdata/altscreen.stream has no CSI sequence to truncate")
	}
	cut := alt[:escAt+2]

	e := NewEmulator(streamCols, streamRows)
	if _, err := e.Write(cut); err != nil {
		t.Fatalf("Write must not error on a truncated escape sequence: %v", err)
	}

	f := e.Frame()
	if f.Width != streamCols || f.Height != streamRows {
		t.Fatalf("Frame geometry = %dx%d, want %dx%d", f.Width, f.Height, streamCols, streamRows)
	}
	if len(f.Lines) != streamRows {
		t.Fatalf("len(Lines) = %d, want %d", len(f.Lines), streamRows)
	}
}

// A placeholder continuation column must not render as an extra space.
func TestEmulatorFrameRendersWideCharactersAtTrueWidth(t *testing.T) {
	data := mustReadStream(t, "wide.stream")
	const width = 20

	e := NewEmulator(width, 3)
	if _, err := e.Write(data); err != nil {
		t.Fatalf("Write: %v", err)
	}

	line := e.Frame().Lines[0]
	if !strings.Contains(line, "文字abcdefgh") {
		t.Fatalf("row does not contain the expected content, got %q", line)
	}
	if got := runewidth.StringWidth(line); got != width {
		t.Fatalf("row true display width = %d, want the emulator's own width %d:\n%q", got, width, line)
	}
}

// A row ending with a style still open must close it with a reset.
func TestEmulatorFrameCarriesSGRStyling(t *testing.T) {
	// Line 0 is styled then plain text; line 1 is styled text filling the row exactly.
	e := NewEmulator(20, 2)
	if _, err := e.Write([]byte("\x1b[31mred\x1b[0m plain\r\n\x1b[32m" + strings.Repeat("g", 20))); err != nil {
		t.Fatalf("Write: %v", err)
	}
	lines := e.Frame().Lines

	if !strings.Contains(lines[0], "\x1b[31mred") {
		t.Fatalf("line 0 missing the red SGR sequence before \"red\": %q", lines[0])
	}
	if !strings.Contains(lines[0], "red\x1b[m plain") && !strings.Contains(lines[0], "red\x1b[0m plain") {
		t.Fatalf("line 0 does not transition back to plain text after \"red\": %q", lines[0])
	}

	if !strings.Contains(lines[1], "\x1b[32m"+strings.Repeat("g", 20)) {
		t.Fatalf("line 1 missing the green SGR sequence before its content: %q", lines[1])
	}
	if !strings.HasSuffix(lines[1], ansiResetSGR) {
		t.Fatalf("line 1 leaves green open at the end with no trailing reset: %q", lines[1])
	}
}

func TestEmulatorScrollbackReturnsOldestFirstWithinBounds(t *testing.T) {
	e := NewEmulator(20, 3)
	for i := 0; i < 5; i++ {
		if _, err := e.Write([]byte("line" + string(rune('0'+i)) + "\r\n")); err != nil {
			t.Fatalf("Write: %v", err)
		}
	}

	// Five lines through a 3-row screen scroll line0..line2 off the top.
	if got := e.ScrollbackLen(); got != 3 {
		t.Fatalf("ScrollbackLen = %d, want 3 (five lines on a 3-row screen scrolls three into history)", got)
	}

	// offset 0 asks for the two scrollback lines nearest the screen, oldest first.
	got := e.Scrollback(0, 2)
	if len(got) != 2 {
		t.Fatalf("Scrollback(0, 2) returned %d lines, want 2: %v", len(got), got)
	}
	if !strings.Contains(got[0], "line1") || !strings.Contains(got[1], "line2") {
		t.Fatalf("Scrollback(0, 2) = %q, want [\"line1...\", \"line2...\"] oldest first", got)
	}

	// Asking for more than exists must clamp rather than pad with garbage.
	if got := e.Scrollback(0, 10); len(got) != 3 {
		t.Fatalf("Scrollback(0, 10) returned %d lines, want 3 (bounded to what actually exists)", len(got))
	}
}

// Negative dimensions are clamped, since the underlying library panics on them.
func TestNewEmulatorClampsDimensions(t *testing.T) {
	e := NewEmulator(-5, -5)
	defer e.Close()
	if f := e.Frame(); f.Width < 1 || f.Height < 1 {
		t.Fatalf("Frame after NewEmulator(-5,-5) = %dx%d, want dimensions clamped to at least 1x1", f.Width, f.Height)
	}
}

func TestEmulatorFrameIsAStableSnapshot(t *testing.T) {
	e := NewEmulator(20, 3)
	if _, err := e.Write([]byte("first")); err != nil {
		t.Fatalf("Write: %v", err)
	}

	first := e.Frame()
	snapshot := append([]string(nil), first.Lines...)

	if _, err := e.Write([]byte("\x1b[Hsecond, and completely different")); err != nil {
		t.Fatalf("Write: %v", err)
	}
	second := e.Frame()

	if diff := cmp.Diff(snapshot, first.Lines); diff != "" {
		t.Fatalf("the frame taken before the later write changed after it (-before +after):\n%s", diff)
	}
	if cmp.Equal(first.Lines, second.Lines) {
		t.Fatal("second frame is identical to the first; the write had no visible effect, so this test cannot tell a copy from a view")
	}
}

// pipe-pane delivers arbitrary chunks, so a split escape must render as if whole.
func TestEmulatorHandlesSplitWriteMidEscape(t *testing.T) {
	data := mustReadStream(t, "plain.stream")
	boldAt := bytes.Index(data, []byte("\x1b[1m"))
	if boldAt < 0 {
		t.Fatal("testdata/plain.stream has no bold SGR sequence to split")
	}
	split := boldAt + 2 // inside "\x1b[1m", after ESC '[' but before "1m"

	whole := NewEmulator(streamCols, streamRows)
	if _, err := whole.Write(data); err != nil {
		t.Fatalf("Write (whole): %v", err)
	}

	inParts := NewEmulator(streamCols, streamRows)
	if _, err := inParts.Write(data[:split]); err != nil {
		t.Fatalf("Write (first part): %v", err)
	}
	if _, err := inParts.Write(data[split:]); err != nil {
		t.Fatalf("Write (second part): %v", err)
	}

	if diff := cmp.Diff(whole.Frame(), inParts.Frame()); diff != "" {
		t.Fatalf("splitting the write mid-escape changed the rendered frame (-whole +split):\n%s", diff)
	}
}

// Writing output while frames are read stays race free under `go test -race`.
func TestEmulatorConcurrentWriteAndFrame(t *testing.T) {
	data := mustReadStream(t, "altscreen.stream")
	e := NewEmulator(streamCols, streamRows)

	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < len(data); i += 7 {
			end := i + 7
			if end > len(data) {
				end = len(data)
			}
			if _, err := e.Write(data[i:end]); err != nil {
				t.Errorf("Write: %v", err)
				return
			}
		}
	}()

	for i := 0; i < 200; i++ {
		e.Frame()
	}
	<-done
}

// Locked screen calls run while the lock-free drain goroutine reads the response
// pipe; DSR and DA1 make every Write answer into it.
func TestEmulatorDrainsResponsesWhileScreenCallsHoldTheLock(t *testing.T) {
	e := NewEmulator(40, 10)
	defer e.Close()

	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 200; i++ {
			if _, err := e.Write([]byte("q\x1b[6n\x1b[c")); err != nil {
				t.Errorf("Write: %v", err)
				return
			}
		}
	}()

	for i := 0; i < 200; i++ {
		e.Frame()
		e.ScrollbackLen()
		e.Scrollback(0, 4)
	}
	<-done
}

// pathologicalWrite holds Write's lock for about a second under -race, far past the
// 50ms a Frame beside it may take.
var pathologicalWrite = []byte("x\x1b[250000b")

// waitForLockHeld spins until mu is held elsewhere, so a test knows a concurrent
// Write took the lock before timing a call.
func waitForLockHeld(t *testing.T, e *Emulator) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if !e.mu.TryLock() {
			return
		}
		e.mu.Unlock()
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for a concurrent Write to take the lock")
		}
		runtime.Gosched()
	}
}

func TestEmulatorFrameDoesNotBlockBehindWrite(t *testing.T) {
	t.Parallel()
	e := NewEmulator(80, 24)
	if _, err := e.Write([]byte("primed")); err != nil {
		t.Fatalf("Write: %v", err)
	}
	primed := e.Frame()

	writeDone := make(chan struct{})
	go func() {
		defer close(writeDone)
		if _, err := e.Write(pathologicalWrite); err != nil {
			t.Errorf("Write: %v", err)
		}
	}()
	waitForLockHeld(t, e)

	start := time.Now()
	f := e.Frame()
	elapsed := time.Since(start)

	if elapsed > 50*time.Millisecond {
		t.Fatalf("Frame took %v while a write held the lock, want well under 50ms", elapsed)
	}
	if diff := cmp.Diff(primed, f); diff != "" {
		t.Fatalf("Frame during the stuck write did not return the cached frame (-want +got):\n%s", diff)
	}

	<-writeDone
}

func TestEmulatorCloseStopsDrainGoroutine(t *testing.T) {
	runtime.GC()
	baseline := runtime.NumGoroutine()

	const cycles = 50
	for i := 0; i < cycles; i++ {
		e := NewEmulator(80, 24)
		if _, err := e.Write([]byte("hello")); err != nil {
			t.Fatalf("Write: %v", err)
		}
		if err := e.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		if err := e.Close(); err != nil { // safe to call twice
			t.Fatalf("second Close: %v", err)
		}
	}

	deadline := time.Now().Add(2 * time.Second)
	for {
		runtime.GC()
		if n := runtime.NumGoroutine(); n <= baseline+5 {
			break
		} else if time.Now().After(deadline) {
			t.Fatalf("goroutine count grew from %d to %d after %d create/close cycles; the drain goroutine is leaking", baseline, n, cycles)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestEmulatorFrameAfterClose(t *testing.T) {
	e := NewEmulator(80, 24)
	if _, err := e.Write([]byte("hi")); err != nil {
		t.Fatalf("Write: %v", err)
	}
	want := e.Frame()

	if err := e.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	got := e.Frame()
	if diff := cmp.Diff(want, got); diff != "" {
		t.Fatalf("Frame after Close changed (-before +after):\n%s", diff)
	}

	// Write after Close must fail with the sentinel, not panic.
	if n, err := e.Write([]byte("more")); !errors.Is(err, ErrClosed) {
		t.Fatalf("Write after Close = (%d, %v), want (0, ErrClosed)", n, err)
	}

	// Frame must still return the cached frame after Close.
	if diff := cmp.Diff(want, e.Frame()); diff != "" {
		t.Fatalf("Frame after a post-Close Write changed (-before +after):\n%s", diff)
	}
}

func TestEmulatorWriteAfterCloseReturnsSentinel(t *testing.T) {
	e := NewEmulator(80, 24)
	if err := e.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	n, err := e.Write([]byte("more"))
	if !errors.Is(err, ErrClosed) {
		t.Fatalf("Write after Close err = %v, want errors.Is(err, ErrClosed)", err)
	}
	if n != 0 {
		t.Fatalf("Write after Close n = %d, want 0", n)
	}
}

// A Write running when Close is called must finish without panic and stay invisible.
func TestEmulatorInFlightWriteSurvivesClose(t *testing.T) {
	t.Parallel()
	e := NewEmulator(80, 24)
	if _, err := e.Write([]byte("primed")); err != nil {
		t.Fatalf("Write: %v", err)
	}
	primed := e.Frame()

	writeDone := make(chan struct{})
	var writeErr error
	go func() {
		defer close(writeDone)
		_, writeErr = e.Write(pathologicalWrite)
	}()
	waitForLockHeld(t, e)

	if err := e.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	f := e.Frame()
	if diff := cmp.Diff(primed, f); diff != "" {
		t.Fatalf("Frame right after Close, while the write was still in flight, changed (-want +got):\n%s", diff)
	}

	<-writeDone
	if writeErr != nil {
		t.Fatalf("the in-flight write, started before Close, returned an error: %v", writeErr)
	}

	if diff := cmp.Diff(primed, e.Frame()); diff != "" {
		t.Fatalf("Frame after the in-flight write finished changed (-want +got):\n%s", diff)
	}
}
