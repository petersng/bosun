package tui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/mattn/go-runewidth"

	"github.com/petersng/bosun/internal/preview"
	"github.com/petersng/bosun/internal/task"
	"github.com/petersng/bosun/internal/tmux"
)

// fakeStream is a previewStream whose frames arrive only when the test sends one.
type fakeStream struct {
	frames chan preview.Frame

	mu            sync.Mutex
	state         preview.State
	err           error
	scrollbackLen int

	closeOnce sync.Once
	closed    chan struct{}
}

func newFakeStream(state preview.State) *fakeStream {
	return &fakeStream{frames: make(chan preview.Frame, 4), state: state, closed: make(chan struct{})}
}

func (f *fakeStream) Frames() <-chan preview.Frame { return f.frames }

func (f *fakeStream) State() preview.State {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.state
}

func (f *fakeStream) Err() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.err
}

func (f *fakeStream) setState(s preview.State, err error) {
	f.mu.Lock()
	f.state, f.err = s, err
	f.mu.Unlock()
}

func (f *fakeStream) Close() error {
	f.closeOnce.Do(func() { close(f.closed) })
	return nil
}

func (f *fakeStream) wasClosed() bool {
	select {
	case <-f.closed:
		return true
	default:
		return false
	}
}

// Scrollback satisfies the interface; tests need only its length.
func (f *fakeStream) Scrollback(offset, height int) []string { return nil }

func (f *fakeStream) ScrollbackLen() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.scrollbackLen
}

// fakeOpener counts calls and returns whatever build produces.
func fakeOpener(build func(t task.Task) (previewStream, error), calls *int) previewOpener {
	var mu sync.Mutex
	return func(ctx context.Context, t task.Task) (previewStream, error) {
		mu.Lock()
		*calls++
		mu.Unlock()
		return build(t)
	}
}

func modelWithFakePreview(open previewOpener) Model {
	m := newTestModel(nilReconcile)
	m.preview = newPreviewModel(open, "")
	return m
}

// Five cursor moves in one debounce window open one stream.
func TestPreviewFollowsCursorWithDebounce(t *testing.T) {
	var calls int
	open := fakeOpener(func(task.Task) (previewStream, error) { return newFakeStream(preview.Live), nil }, &calls)
	p := newPreviewModel(open, "")

	const rows = 5
	for i := 0; i < rows; i++ {
		p.setTarget(task.Task{Slug: taskSlugFor(i), Status: task.StatusRunning})
	}
	if p.seq != rows {
		t.Fatalf("seq = %d, want %d after %d rapid retargets", p.seq, rows, rows)
	}

	for seq := 1; seq <= rows; seq++ {
		if cmd := p.applyDebounce(seq); cmd != nil {
			p.applyOpened(cmd().(previewOpenedMsg))
		}
	}
	if calls != 1 {
		t.Fatalf("opener called %d times, want exactly 1: holding j must not thrash pipe-pane", calls)
	}
}

func taskSlugFor(i int) string { return string(rune('a' + i)) }

// The cached frame shows as stale until the new stream's first frame arrives.
func TestPreviewPaintsCachedFrameImmediatelyThenRefreshes(t *testing.T) {
	var calls int
	open := fakeOpener(func(task.Task) (previewStream, error) { return newFakeStream(preview.Live), nil }, &calls)
	p := newPreviewModel(open, "")

	taskA := task.Task{Slug: "a", Status: task.StatusRunning}
	taskB := task.Task{Slug: "b", Status: task.StatusRunning}

	// First visit to A: connect and receive a real frame.
	p.setTarget(taskA)
	openMsgA := p.applyDebounce(p.seq)().(previewOpenedMsg)
	waitCmd := p.applyOpened(openMsgA)
	streamA := openMsgA.stream.(*fakeStream)
	frameA := preview.Frame{Lines: []string{"hello from A"}}
	streamA.frames <- frameA
	p.applyFrame(waitCmd().(previewFrameMsg))
	if p.state != preview.Live {
		t.Fatalf("state after A's first frame = %v, want Live", p.state)
	}

	// Switch away, then revisit A.
	p.setTarget(taskB)
	p.setTarget(taskA)

	if len(p.frame.Lines) == 0 || p.frame.Lines[0] != "hello from A" {
		t.Fatalf("revisiting A did not immediately show its cached frame, got %+v", p.frame)
	}
	if p.state != preview.Stale {
		t.Fatalf("state immediately on revisit = %v, want Stale until a new frame arrives", p.state)
	}
	if label := p.stateLabel(); !strings.HasPrefix(label, "stale") {
		t.Fatalf("stateLabel() on revisit = %q, want it to start with \"stale\"", label)
	}

	// Still Stale: a stream reports Live before anything has streamed.
	openMsgA2 := p.applyDebounce(p.seq)().(previewOpenedMsg)
	waitCmd2 := p.applyOpened(openMsgA2)
	if p.state != preview.Stale {
		t.Fatalf("state right after reconnecting (no frame yet) = %v, want Stale", p.state)
	}

	streamA2 := openMsgA2.stream.(*fakeStream)
	streamA2.frames <- preview.Frame{Lines: []string{"hello again from A"}}
	p.applyFrame(waitCmd2().(previewFrameMsg))
	if p.state != preview.Live {
		t.Fatalf("state after the fresh stream's first frame = %v, want Live", p.state)
	}
}

// A first visit does not claim live, though a fresh stream reports Live before any frame.
func TestPreviewDoesNotClaimLiveBeforeAFrameArrives(t *testing.T) {
	var calls int
	open := fakeOpener(func(task.Task) (previewStream, error) { return newFakeStream(preview.Live), nil }, &calls)
	p := newPreviewModel(open, "")

	p.setTarget(task.Task{Slug: "a", Status: task.StatusRunning})
	openMsg := p.applyDebounce(p.seq)().(previewOpenedMsg)
	waitCmd := p.applyOpened(openMsg)

	if p.state == preview.Live {
		t.Fatalf("state right after Open returns (no frame yet) = %v, want anything but Live", p.state)
	}
	if label := p.stateLabel(); !strings.HasPrefix(label, "stale") {
		t.Fatalf("stateLabel() before any frame = %q, want it to start with \"stale\"", label)
	}

	streamA := openMsg.stream.(*fakeStream)
	streamA.frames <- preview.Frame{Lines: []string{"hello from A"}}
	p.applyFrame(waitCmd().(previewFrameMsg))
	if p.state != preview.Live {
		t.Fatalf("state after the first frame arrives = %v, want Live", p.state)
	}
}

func TestPreviewClosesAStreamThatArrivesOutOfOrder(t *testing.T) {
	streamA := newFakeStream(preview.Live)
	var calls int
	open := fakeOpener(func(task.Task) (previewStream, error) { return streamA, nil }, &calls)
	p := newPreviewModel(open, "")

	p.setTarget(task.Task{Slug: "a", Status: task.StatusRunning})
	seqA := p.seq

	// The user moves on before A's open completes.
	p.setTarget(task.Task{Slug: "b", Status: task.StatusRunning})

	// A's open now arrives, out of order.
	closeCmd := p.applyOpened(previewOpenedMsg{seq: seqA, stream: streamA})
	if p.stream == streamA {
		t.Fatal("an out-of-order stream must never become the displayed one")
	}
	if closeCmd == nil {
		t.Fatal("an out-of-order stream must be closed on arrival, not left dangling")
	}
	closeCmd()
	if !streamA.wasClosed() {
		t.Fatal("the out-of-order stream was never actually closed")
	}
}

func TestPreviewHeaderLabelsState(t *testing.T) {
	fixedNow := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)

	cases := []struct {
		name string
		p    previewModel
		want string
	}{
		{"live", previewModel{state: preview.Live}, "live"},
		{
			"stale with elapsed time",
			previewModel{state: preview.Stale, staleSince: fixedNow.Add(-4 * time.Second)},
			"stale 4s",
		},
		{"final", previewModel{state: preview.Final}, "final screen"},
		{
			"setup names the repo",
			previewModel{
				state: preview.Setup,
				task: task.Task{Slug: "demo", File: &task.File{
					Repos: []task.RepoRef{{Name: "repo-a"}},
				}},
			},
			"setup repo-a",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := c.p
			p.now = func() time.Time { return fixedNow }
			if got := p.stateLabel(); got != c.want {
				t.Errorf("stateLabel() = %q, want %q", got, c.want)
			}
		})
	}

	// A stale stream's reason is named.
	p := previewModel{state: preview.Stale, staleSince: fixedNow, err: preview.ErrPipeClosed, now: func() time.Time { return fixedNow }}
	if got := p.stateLabel(); !strings.Contains(got, preview.ErrPipeClosed.Error()) {
		t.Errorf("stateLabel() = %q, want it to include the stale reason %q", got, preview.ErrPipeClosed)
	}

	// Once the stream reports Stale, the label must follow.
	fs := newFakeStream(preview.Live)
	live := previewModel{now: func() time.Time { return fixedNow }, stream: fs}
	live.applyStreamState()
	if got := live.stateLabel(); got != "live" {
		t.Fatalf("setup: stateLabel() = %q, want live", got)
	}
	fs.setState(preview.Stale, preview.ErrPipeClosed)
	live.applyStreamState()
	if got := live.stateLabel(); strings.Contains(got, "live") {
		t.Fatalf("stateLabel() after the stream went stale = %q, must never still claim live", got)
	}
}

// The opener never boxes a nil stream, which applyOpened's stale path would close and panic on.
func TestNewPreviewOpenerNeverBoxesANilStream(t *testing.T) {
	open := newPreviewOpener(preview.Source{}, "")
	stream, err := open(context.Background(), task.Task{Status: task.StatusRunning})
	if err == nil {
		t.Fatal("setup: want OpenForTask to fail for a task with no agent pane, got nil error")
	}
	if stream != nil {
		t.Fatalf("stream = %#v, want a literal nil interface, not a typed nil *preview.Stream boxed into one", stream)
	}
}

func TestPreviewForBrokenTaskExplainsTheState(t *testing.T) {
	var calls int
	open := fakeOpener(func(task.Task) (previewStream, error) { return newFakeStream(preview.Live), nil }, &calls)

	for _, c := range []struct {
		status task.Status
		want   string
	}{
		{task.StatusBroken, "unreadable"},
		{task.StatusOrphan, "no task directory"},
	} {
		p := newPreviewModel(open, "")
		p.setTarget(task.Task{Slug: "sick", Status: c.status})

		if calls != 0 {
			t.Fatalf("%s: opener called %d times, want 0 (no stream is ever attempted)", c.status, calls)
		}
		view := p.view(4, 80, false)
		if !strings.Contains(view, "sick") {
			t.Errorf("%s: view does not name the task:\n%s", c.status, view)
		}
		if !strings.Contains(view, c.want) {
			t.Errorf("%s: view does not explain the state (want %q):\n%s", c.status, c.want, view)
		}
	}
}

// A setup task's preview tails the failed repo's log, else the first unfinished one.
func TestPreviewForSetupTaskTailsTheRunningRepoLog(t *testing.T) {
	worktrees := t.TempDir()

	running := task.Task{Slug: "demo", Status: task.StatusSetup, File: &task.File{
		Repos: []task.RepoRef{{Name: "repo-a"}, {Name: "repo-b"}},
		Setup: task.Setup{Repos: map[string]task.RepoSetup{
			"repo-a": {State: task.SetupDone},
			"repo-b": {State: task.SetupPending},
		}},
	}}
	if _, repo := preview.SetupTailTarget(worktrees, running); repo != "repo-b" {
		t.Fatalf("repo = %q, want repo-b (repo-a already finished)", repo)
	}

	failed := task.Task{Slug: "demo", File: &task.File{
		Repos: []task.RepoRef{{Name: "repo-a"}, {Name: "repo-b"}},
		Setup: task.Setup{Repos: map[string]task.RepoSetup{
			"repo-a": {State: task.SetupFailed},
			"repo-b": {State: task.SetupPending},
		}},
	}}
	if _, repo := preview.SetupTailTarget(worktrees, failed); repo != "repo-a" {
		t.Fatalf("repo = %q, want repo-a (a failed repo wins over one still pending)", repo)
	}

	// The opener actually tails the computed path.
	slugDir := filepath.Join(worktrees, "demo")
	if err := os.MkdirAll(slugDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(slugDir, "setup-repo-b.log"), []byte("installing repo-b\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	open := newPreviewOpener(preview.Source{}, worktrees)
	stream, err := open(context.Background(), running)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer stream.Close()
	if got := stream.State(); got != preview.Setup {
		t.Fatalf("State() = %v, want Setup", got)
	}

	deadline := time.After(2 * time.Second)
	for {
		select {
		case f := <-stream.Frames():
			if strings.Contains(strings.Join(f.Lines, "\n"), "installing repo-b") {
				return
			}
		case <-deadline:
			t.Fatal("timed out waiting for the tail to show setup-repo-b.log's content")
		}
	}
}

// Maximize uses the whole terminal and esc returns, with mouse reporting toggled both ways.
func TestMaximizeUsesTheWholeTerminalAndEscReturns(t *testing.T) {
	var calls int
	open := fakeOpener(func(task.Task) (previewStream, error) { return newFakeStream(preview.Live), nil }, &calls)
	m := modelWithFakePreview(open)
	m, _ = update(m, tea.WindowSizeMsg{Width: 80, Height: 24})
	m, _ = update(m, tasksMsg{tasks: []task.Task{{Slug: "alpha", Status: task.StatusRunning}}})

	m, cmd := update(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("f")})
	if m.screen != screenPreviewMax {
		t.Fatalf("screen = %v, want screenPreviewMax after f", m.screen)
	}
	if cmd == nil {
		t.Fatal("maximizing must enable mouse reporting")
	}

	view := m.View()
	if lines := strings.Split(view, "\n"); len(lines) != 24 {
		t.Fatalf("maximized view has %d lines, want the whole terminal (24):\n%s", len(lines), view)
	}

	m, cmd = update(m, tea.KeyMsg{Type: tea.KeyEsc})
	if m.screen != screenDashboard {
		t.Fatalf("screen after esc = %v, want screenDashboard", m.screen)
	}
	if cmd == nil {
		t.Fatal("returning from maximize must disable mouse reporting")
	}
}

func TestMaximizeEnterEscalatesToAttach(t *testing.T) {
	var calls int
	open := fakeOpener(func(task.Task) (previewStream, error) { return newFakeStream(preview.Live), nil }, &calls)
	m := modelWithFakePreview(open)
	m, _ = update(m, tea.WindowSizeMsg{Width: 80, Height: 24})
	m, _ = update(m, tasksMsg{tasks: []task.Task{{Slug: "alpha", Status: task.StatusRunning}}})
	m, _ = update(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("f")})
	if m.screen != screenPreviewMax {
		t.Fatalf("setup: f did not maximize")
	}

	m, cmd := update(m, tea.KeyMsg{Type: tea.KeyEnter})
	if m.screen != screenDashboard {
		t.Fatalf("screen after enter = %v, want screenDashboard", m.screen)
	}
	if cmd == nil {
		t.Fatal("enter must escalate to a real attach")
	}
	batch, ok := cmd().(tea.BatchMsg)
	if !ok || len(batch) != 2 {
		t.Fatalf("enter's command = %#v, want a batch of (disable mouse, attach)", cmd())
	}
}

// Mouse reporting is off on every way out, keeping native text selection.
func TestMaximizeTogglesMouseReporting(t *testing.T) {
	var calls int
	open := fakeOpener(func(task.Task) (previewStream, error) { return newFakeStream(preview.Live), nil }, &calls)

	enter := func(t *testing.T) Model {
		m := modelWithFakePreview(open)
		m, _ = update(m, tea.WindowSizeMsg{Width: 80, Height: 24})
		m, _ = update(m, tasksMsg{tasks: []task.Task{{Slug: "alpha", Status: task.StatusRunning}}})
		m, cmd := update(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("f")})
		if m.screen != screenPreviewMax {
			t.Fatalf("setup: f did not maximize")
		}
		// Compared against bubbletea's own command so an internal rename cannot break it.
		if cmd == nil || cmd() != tea.EnableMouseCellMotion() {
			t.Fatalf("maximizing must enable mouse reporting, got %#v", cmd)
		}
		return m
	}

	t.Run("esc disables it", func(t *testing.T) {
		m := enter(t)
		_, cmd := update(m, tea.KeyMsg{Type: tea.KeyEsc})
		if cmd == nil || cmd() != tea.DisableMouse() {
			t.Fatalf("esc must disable mouse reporting, got %#v", cmd)
		}
	})

	t.Run("enter disables it too", func(t *testing.T) {
		m := enter(t)
		_, cmd := update(m, tea.KeyMsg{Type: tea.KeyEnter})
		if cmd == nil {
			t.Fatal("enter must return a command")
		}
		batch, ok := cmd().(tea.BatchMsg)
		if !ok || len(batch) != 2 {
			t.Fatalf("enter's command = %#v, want a batch of (disable mouse, attach)", cmd())
		}
		if batch[0]() != tea.DisableMouse() {
			t.Fatalf("enter's batch does not disable mouse reporting, first = %#v", batch[0]())
		}
	})
}

func TestMaximizedPreviewMouseWheelScrolls(t *testing.T) {
	fs := newFakeStream(preview.Live)
	fs.scrollbackLen = 100

	m := modelWithFakePreview(nil)
	m, _ = update(m, tea.WindowSizeMsg{Width: 80, Height: 24})
	m, _ = update(m, tasksMsg{tasks: []task.Task{{Slug: "alpha", Status: task.StatusRunning}}})
	m.preview.stream = fs
	m.preview.targetSlug, m.preview.targetKind = "alpha", kindLive

	m, _ = update(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("f")})
	if m.screen != screenPreviewMax {
		t.Fatalf("setup: f did not maximize")
	}

	m, _ = update(m, tea.MouseMsg{Button: tea.MouseButtonWheelUp})
	afterUp := m.preview.scrollOffset
	if afterUp == 0 {
		t.Fatal("wheel up did not move the scroll offset off live")
	}

	m, _ = update(m, tea.MouseMsg{Button: tea.MouseButtonWheelDown})
	if m.preview.scrollOffset >= afterUp {
		t.Fatalf("wheel down did not move back toward live: offset = %d, was %d", m.preview.scrollOffset, afterUp)
	}
}

// Scrollback keys work without a mouse, since mouse reporting over SSH is not guaranteed.
func TestScrollbackKeysWorkWithoutAMouse(t *testing.T) {
	fs := newFakeStream(preview.Live)
	fs.scrollbackLen = 100

	m := modelWithFakePreview(nil)
	m, _ = update(m, tea.WindowSizeMsg{Width: 80, Height: 24})
	m, _ = update(m, tasksMsg{tasks: []task.Task{{Slug: "alpha", Status: task.StatusRunning}}})
	m.preview.stream = fs
	m.preview.targetSlug, m.preview.targetKind = "alpha", kindLive

	m, _ = update(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("f")})
	if m.screen != screenPreviewMax {
		t.Fatalf("setup: f did not maximize")
	}

	m, _ = update(m, tea.KeyMsg{Type: tea.KeyCtrlU})
	afterUp := m.preview.scrollOffset
	if afterUp == 0 {
		t.Fatal("ctrl-u did not move the scroll offset off live")
	}

	m, _ = update(m, tea.KeyMsg{Type: tea.KeyCtrlD})
	if m.preview.scrollOffset >= afterUp {
		t.Fatalf("ctrl-d did not move back toward live: offset = %d, was %d", m.preview.scrollOffset, afterUp)
	}

	m, _ = update(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("G")})
	if m.preview.scrollOffset != 0 {
		t.Fatalf("G did not return to live, offset = %d", m.preview.scrollOffset)
	}
}

func linesNumbered(n int) []string {
	lines := make([]string, n)
	for i := range lines {
		lines[i] = fmt.Sprintf("line %02d", i)
	}
	return lines
}

// A 200x50 pane crops to its bottom near the cursor, where a full-screen agent's input box lives.
func TestPreviewCropIncludesCursorRow(t *testing.T) {
	t.Run("line-printing agent: cursor near the bottom of a tall frame", func(t *testing.T) {
		lines := linesNumbered(50)
		lines[48], lines[49] = "        ", "        " // unused blank rows below the cursor
		p := previewModel{frame: preview.Frame{Lines: lines, CursorRow: 47}}
		got := p.bodyLines(13)
		if len(got) != 13 {
			t.Fatalf("len(bodyLines) = %d, want 13", len(got))
		}
		if got[len(got)-1] != "line 47" {
			t.Fatalf("window does not end at the cursor row: last = %q, window = %v", got[len(got)-1], got)
		}
	})

	t.Run("full-screen agent: prompt on the very last row", func(t *testing.T) {
		p := previewModel{frame: preview.Frame{Lines: linesNumbered(50), CursorRow: 49}}
		got := p.bodyLines(13)
		if got[len(got)-1] != "line 49" {
			t.Fatalf("window does not reach the last row: window = %v", got)
		}
	})

	t.Run("cursor mid-screen with real content trailing below it", func(t *testing.T) {
		lines := linesNumbered(50)
		for i := 31; i < 49; i++ {
			lines[i] = strings.Repeat(" ", 8) // blank: no signal here
		}
		lines[49] = "status  " // the only non-blank line after the cursor
		p := previewModel{frame: preview.Frame{Lines: lines, CursorRow: 30}}
		got := p.bodyLines(13)
		if got[len(got)-1] != "status  " {
			t.Fatalf("window does not extend to the later of cursor row and last non-blank row: window = %v", got)
		}
	})

	t.Run("frame no taller than the region is returned whole", func(t *testing.T) {
		p := previewModel{frame: preview.Frame{Lines: linesNumbered(10), CursorRow: 2}}
		got := p.bodyLines(13)
		if len(got) != 10 {
			t.Fatalf("len(bodyLines) = %d, want the whole 10-line frame", len(got))
		}
	})
}

// A styled wide cursor row survives both the cursor window and CropANSI's right-edge cut.
func TestPreviewCropIncludesStyledWideCharacterCursorRow(t *testing.T) {
	lines := linesNumbered(50)
	lines[47] = "\x1b[31m" + strings.Repeat("文", 60) // styled, wider than any real region
	lines[48], lines[49] = "        ", "        "    // unused blank rows below the cursor
	p := previewModel{frame: preview.Frame{Lines: lines, CursorRow: 47, Width: 120, Height: 50}, now: time.Now}

	got := p.view(14, 20, false) // 13 body rows + 1 rule row, 20 columns wide
	visible := strings.Split(got, "\n")
	if len(visible) != 14 {
		t.Fatalf("len(view) = %d, want 14", len(visible))
	}
	last := visible[len(visible)-1]
	if !strings.HasPrefix(last, "\x1b[31m") {
		t.Fatalf("cursor row lost its style: %q", last)
	}
	if !strings.HasSuffix(last, "\x1b[0m") { // preview.CropANSI's own SGR reset
		t.Fatalf("cursor row cropped at the region edge does not end with a reset: %q", last)
	}
}

// A styled wide frame taller than the region keeps TermRows lines, the status lines, and the
// cursor row visible.
func TestDashboardExactGeometryWithStyledWideTallerThanRegionFrame(t *testing.T) {
	m := modelWithFakePreview(nil)
	m, _ = update(m, tea.WindowSizeMsg{Width: 80, Height: 30})
	m, _ = update(m, tasksMsg{tasks: []task.Task{{Slug: "alpha", Status: task.StatusRunning}}})
	if !m.layout.ShowPreview {
		t.Fatal("setup: preview should show at 30 rows")
	}

	lines := linesNumbered(50)
	lines[47] = "\x1b[31m" + strings.Repeat("文", 60) // styled, wider than any real region
	lines[48], lines[49] = "        ", "        "    // unused blank rows below the cursor
	m.preview.targetSlug, m.preview.targetKind = "alpha", kindLive
	m.preview.state = preview.Live
	m.preview.frame = preview.Frame{Lines: lines, CursorRow: 47, Width: 120, Height: 50}

	view := m.View()
	got := strings.Split(view, "\n")
	if len(got) != 30 {
		t.Fatalf("dashboard view has %d lines, want exactly TermRows (30):\n%s", len(got), view)
	}
	assertStatusLines(t, m, got)
	if !strings.Contains(view, "文") {
		t.Fatalf("the cursor row's own content is missing from the dashboard view:\n%s", view)
	}
}

// A tall frame still leaves the body's last row blank above the bar.
func TestDashboardPreviewKeepsAPadRowAboveTheBar(t *testing.T) {
	m := modelWithFakePreview(nil)
	m, _ = update(m, tea.WindowSizeMsg{Width: 80, Height: 30})
	m, _ = update(m, tasksMsg{tasks: []task.Task{{Slug: "alpha", Status: task.StatusRunning}}})
	if !m.layout.ShowPreview {
		t.Fatal("setup: preview should show at 30 rows")
	}

	m.preview.targetSlug, m.preview.targetKind = "alpha", kindLive
	m.preview.state = preview.Live
	m.preview.frame = preview.Frame{Lines: linesNumbered(50), CursorRow: 49, Width: 80, Height: 50}

	got := strings.Split(m.View(), "\n")
	pad := got[m.layout.PreviewRows] // line 0 is the titled rule, so the body ends here
	if strings.TrimSpace(pad) != "" {
		t.Errorf("last preview row = %q, want a blank pad row", pad)
	}
	if last := got[m.layout.PreviewRows-1]; strings.TrimSpace(last) == "" {
		t.Errorf("row above the pad = %q, want the frame's last line", last)
	}
}

// drivePreview feeds cmd's debounce and open messages back into p. It never
// runs the frame read, which would block on a fake stream with no frame queued.
func drivePreview(p *previewModel, cmd tea.Cmd) {
	for _, msg := range runCmd(cmd) {
		switch m := msg.(type) {
		case previewDebounceMsg:
			drivePreview(p, p.applyDebounce(m.seq))
		case previewOpenedMsg:
			p.applyOpened(m)
		}
	}
}

// A same-kind refresh for the same task keeps the pipe.
func TestPreviewDoesNotReopenTheStreamForTheSameTask(t *testing.T) {
	var calls int
	fs := newFakeStream(preview.Live)
	open := fakeOpener(func(task.Task) (previewStream, error) { return fs, nil }, &calls)
	p := newPreviewModel(open, "")

	tk := task.Task{Slug: "alpha", Status: task.StatusRunning}
	drivePreview(&p, p.setTarget(tk))
	if calls != 1 || p.stream == nil {
		t.Fatalf("setup: opener called %d times and stream = %v, want one open stream", calls, p.stream)
	}

	// Both need the same kind of stream, so neither may reopen.
	for _, again := range []task.Task{tk, {Slug: "alpha", Status: task.StatusIdle}} {
		drivePreview(&p, p.setTarget(again))
	}

	if calls != 1 {
		t.Errorf("opener called %d times, want exactly 1: the same task must keep its stream", calls)
	}
	if fs.wasClosed() {
		t.Error("the stream was closed and reopened for the same task")
	}
	if p.stream != previewStream(fs) {
		t.Error("the model is no longer holding the original stream")
	}
}

// A change in stream kind reopens, since an exited task needs a dead pane's screen.
func TestPreviewStillReopensWhenTheKindOfStreamChanges(t *testing.T) {
	var calls int
	open := fakeOpener(func(task.Task) (previewStream, error) { return newFakeStream(preview.Live), nil }, &calls)
	p := newPreviewModel(open, "")

	drivePreview(&p, p.setTarget(task.Task{Slug: "alpha", Status: task.StatusRunning}))
	drivePreview(&p, p.setTarget(task.Task{Slug: "alpha", Status: task.StatusExited}))

	if calls != 2 {
		t.Errorf("opener called %d times, want 2: a live pipe and a dead pane are different streams", calls)
	}
}

// A resized live pane is recaptured once, since the emulator cannot reflow; a dead pane's screen
// is already final.
func TestPreviewReopensALivePaneThatChangedSize(t *testing.T) {
	for _, c := range []struct {
		name   string
		status task.Status
		opens  int
	}{
		{"live pane reopens once", task.StatusRunning, 2},
		{"dead pane keeps its final screen", task.StatusExited, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			var calls int
			var streams []*fakeStream
			p := newPreviewModel(recordingOpener(&calls, &streams), "")

			tk := task.Task{Slug: "alpha", Status: c.status, Pane: tmux.Pane{Width: 200, Height: 50}}
			drivePreview(&p, p.setTarget(tk))
			tk.Pane.Width, tk.Pane.Height = 213, 69
			for i := 0; i < 3; i++ {
				drivePreview(&p, p.setTarget(tk))
			}

			if calls != c.opens {
				t.Fatalf("opener called %d times over three polls at the new size, want %d", calls, c.opens)
			}
			if got, want := streams[0].wasClosed(), c.opens > 1; got != want {
				t.Errorf("first stream closed = %v, want %v", got, want)
			}
			if p.stream != previewStream(streams[len(streams)-1]) {
				t.Error("the model is not holding the newest stream")
			}
		})
	}
}

// The stream keeps its opened size, so a resize mid-open still shows as a mismatch on the next
// poll.
func TestPreviewReopensWhenThePaneResizesMidOpen(t *testing.T) {
	var calls int
	open := fakeOpener(func(task.Task) (previewStream, error) { return newFakeStream(preview.Live), nil }, &calls)
	p := newPreviewModel(open, "")

	tk := task.Task{Slug: "alpha", Status: task.StatusRunning, Pane: tmux.Pane{Width: 200, Height: 50}}
	p.setTarget(tk)
	openCmd := p.applyDebounce(p.seq)

	tk.Pane.Width, tk.Pane.Height = 213, 69
	p.setTarget(tk)
	p.applyOpened(openCmd().(previewOpenedMsg))
	drivePreview(&p, p.setTarget(tk))

	if calls != 2 {
		t.Fatalf("opener called %d times, want 2: the stream opened at 200x50 must be reopened at 213x69", calls)
	}
}

// A reopen closes the old stream first, since closing beside the new open would kill its pipe.
// The header counts staleness from the reopen.
func TestPreviewReopenClosesTheOldStreamFirst(t *testing.T) {
	var streams []*fakeStream
	closedFirst := true
	open := fakeOpener(func(task.Task) (previewStream, error) {
		if n := len(streams); n > 0 && !streams[n-1].wasClosed() {
			closedFirst = false
		}
		fs := newFakeStream(preview.Live)
		streams = append(streams, fs)
		return fs, nil
	}, new(int))
	now := time.Now()
	p := newPreviewModel(open, "")
	p.now = func() time.Time { return now }

	tk := task.Task{Slug: "alpha", Status: task.StatusRunning, Pane: tmux.Pane{Width: 200, Height: 50}}
	drivePreview(&p, p.setTarget(tk))
	streams[0].frames <- preview.Frame{Lines: []string{"live output"}}
	p.applyFrame(waitPreviewFrameCmd(p.seq, p.stream)().(previewFrameMsg))

	now = now.Add(time.Minute)
	tk.Pane.Width = 131
	cmd := p.setTarget(tk)
	if got := p.headerLine(); !strings.Contains(got, "stale 0s") {
		t.Errorf("header while the resize reopen is in flight = %q, want stale 0s", got)
	}
	msgs := runCmd(cmd)
	if len(msgs) != 1 {
		t.Fatalf("reopen produced %d messages, want one command that closes then opens", len(msgs))
	}
	opened, ok := msgs[0].(previewOpenedMsg)
	if !ok {
		t.Fatalf("reopen produced %T, want previewOpenedMsg", msgs[0])
	}
	p.applyOpened(opened)
	if len(streams) != 2 || !closedFirst {
		t.Errorf("opened %d streams, old one closed before the reopen = %v, want 2 and true", len(streams), closedFirst)
	}
}

// recordingOpener opens a Live fakeStream per call and keeps each one.
func recordingOpener(calls *int, streams *[]*fakeStream) previewOpener {
	return fakeOpener(func(task.Task) (previewStream, error) {
		fs := newFakeStream(preview.Live)
		*streams = append(*streams, fs)
		return fs, nil
	}, calls)
}

// A stolen pipe is reopened on the next poll.
func TestPreviewReopensAStreamThatWentStale(t *testing.T) {
	var calls int
	var streams []*fakeStream
	p := newPreviewModel(recordingOpener(&calls, &streams), "")

	tk := task.Task{Slug: "alpha", Status: task.StatusRunning}
	drivePreview(&p, p.setTarget(tk))
	if calls != 1 {
		t.Fatalf("setup: opener called %d times, want 1", calls)
	}

	first := streams[0]
	first.setState(preview.Stale, preview.ErrPipeClosed)
	first.frames <- preview.Frame{Lines: []string{"frozen"}}
	p.applyFrame(waitPreviewFrameCmd(p.seq, p.stream)().(previewFrameMsg))

	drivePreview(&p, p.setTarget(tk))
	if calls != 2 {
		t.Fatalf("opener called %d times, want 2: a stale stream must be reopened", calls)
	}
	if !first.wasClosed() {
		t.Error("the stale stream was not closed")
	}
	if p.stream != previewStream(streams[1]) {
		t.Error("the model is not holding the reopened stream")
	}
}

// pipeOwner models the one pipe two viewers share: each open takes it and the
// displaced stream goes Stale, since Source.Open passes no -o.
type pipeOwner struct{ current *fakeStream }

func (o *pipeOwner) take() previewStream {
	if o.current != nil {
		o.current.setState(preview.Stale, preview.ErrPipeClosed)
	}
	o.current = newFakeStream(preview.Live)
	return o.current
}

// Each viewer reclaims a stolen pipe once, then stays quiet instead of reopening every poll.
func TestTwoViewersOfOneTaskDoNotSpinStealingThePipe(t *testing.T) {
	var pipe pipeOwner
	now := time.Now()
	tk := task.Task{Slug: "alpha", Status: task.StatusRunning}

	var dashboard, follow int
	viewer := func(calls *int) previewModel {
		p := newPreviewModel(fakeOpener(func(task.Task) (previewStream, error) { return pipe.take(), nil }, calls), "")
		p.now = func() time.Time { return now }
		return p
	}
	a, b := viewer(&dashboard), viewer(&follow)
	drivePreview(&a, a.setTarget(tk))
	drivePreview(&b, b.setTarget(tk)) // b's open takes the pipe from a

	const polls = 20
	for i := 0; i < polls; i++ {
		drivePreview(&a, a.setTarget(tk))
		drivePreview(&b, b.setTarget(tk))
	}

	for _, c := range []struct {
		name  string
		calls int
	}{{"the dashboard", dashboard}, {"bosun follow", follow}} {
		if c.calls != 2 {
			t.Errorf("%s opened %d streams over %d polls, want 2: its first, then exactly one reclaim of a stolen pipe per %v",
				c.name, c.calls, polls, previewRetryAfter)
		}
	}
}

// The failure reason stays visible across a retry, since an open can take previewOpenTimeout.
func TestPreviewKeepsTheReasonVisibleAcrossARetry(t *testing.T) {
	tk := task.Task{Slug: "alpha", Status: task.StatusRunning}

	t.Run("a failed open keeps its explanation", func(t *testing.T) {
		failure := errors.New("tmux: server busy")
		var calls int
		open := fakeOpener(func(task.Task) (previewStream, error) { return nil, failure }, &calls)

		now := time.Now()
		p := newPreviewModel(open, "")
		p.now = func() time.Time { return now }

		drivePreview(&p, p.setTarget(tk))
		if !strings.Contains(p.headerLine(), failure.Error()) {
			t.Fatalf("setup: header does not explain the failure: %q", p.headerLine())
		}

		// The retry is armed but has not returned yet.
		now = now.Add(previewRetryAfter)
		p.setTarget(tk)
		if got := p.headerLine(); !strings.Contains(got, failure.Error()) {
			t.Errorf("header while the retry is in flight = %q, want it to still explain %q", got, failure)
		}
	})

	t.Run("a reopened stale stream keeps its reason and its age", func(t *testing.T) {
		var calls int
		var streams []*fakeStream
		now := time.Now()
		p := newPreviewModel(recordingOpener(&calls, &streams), "")
		p.now = func() time.Time { return now }

		drivePreview(&p, p.setTarget(tk))
		streams[0].frames <- preview.Frame{Lines: []string{"live output"}}
		p.applyFrame(waitPreviewFrameCmd(p.seq, p.stream)().(previewFrameMsg))

		now = now.Add(2 * time.Second)
		streams[0].setState(preview.Stale, preview.ErrPipeClosed)
		streams[0].frames <- preview.Frame{Lines: []string{"frozen"}}
		p.applyFrame(waitPreviewFrameCmd(p.seq, p.stream)().(previewFrameMsg))

		now = now.Add(7 * time.Second)
		p.setTarget(tk)
		got := p.headerLine()
		if !strings.Contains(got, preview.ErrPipeClosed.Error()) {
			t.Errorf("header while the reopen is in flight = %q, want it to still name the reason", got)
		}
		if !strings.Contains(got, "stale 7s") {
			t.Errorf("header = %q, want the age to keep counting from the pipe closing, not restart at 0s", got)
		}
	})
}

// A failed open is retried once the backoff has elapsed.
func TestPreviewRetriesAnOpenThatFailed(t *testing.T) {
	var calls int
	fail := true
	open := fakeOpener(func(task.Task) (previewStream, error) {
		if fail {
			return nil, errors.New("tmux timed out")
		}
		return newFakeStream(preview.Live), nil
	}, &calls)

	now := time.Now()
	p := newPreviewModel(open, "")
	p.now = func() time.Time { return now }

	tk := task.Task{Slug: "alpha", Status: task.StatusRunning}
	drivePreview(&p, p.setTarget(tk))
	if calls != 1 || p.stream != nil {
		t.Fatalf("setup: opener called %d times and stream = %v, want one failed open", calls, p.stream)
	}

	fail = false
	now = now.Add(previewRetryAfter)
	drivePreview(&p, p.setTarget(tk))
	if calls != 2 {
		t.Fatalf("opener called %d times, want 2: a failed open must be retried", calls)
	}
	if p.stream == nil {
		t.Error("the retried open's stream was not installed")
	}
	if p.explanation != "" {
		t.Errorf("explanation = %q after a successful retry, want the stream's own header", p.explanation)
	}
}

// A debouncing open is left alone rather than reopened.
func TestPreviewDoesNotReopenOverAnOpenInFlight(t *testing.T) {
	var calls int
	var streams []*fakeStream
	p := newPreviewModel(recordingOpener(&calls, &streams), "")

	tk := task.Task{Slug: "alpha", Status: task.StatusRunning}
	p.setTarget(tk)
	seq := p.seq
	if cmd := p.setTarget(tk); cmd != nil {
		t.Error("a poll during the debounce returned a command, want none")
	}
	if p.seq != seq {
		t.Errorf("seq = %d, want %d: a pending open must not be superseded", p.seq, seq)
	}
}

// A failed open is retried, though an unchanged slug and kind would otherwise short-circuit every
// later sync.
func TestPreviewRetriesAfterAFailedOpen(t *testing.T) {
	var calls int
	failure := errors.New("tmux: server busy")
	open := fakeOpener(func(task.Task) (previewStream, error) { return nil, failure }, &calls)

	now := time.Now()
	p := newPreviewModel(open, "")
	p.now = func() time.Time { return now }

	tk := task.Task{Slug: "alpha", Status: task.StatusRunning}
	drivePreview(&p, p.setTarget(tk))
	if calls != 1 {
		t.Fatalf("setup: opener called %d times on the first sync, want 1", calls)
	}
	if !strings.Contains(p.headerLine(), failure.Error()) {
		t.Fatalf("setup: header does not explain the failure: %q", p.headerLine())
	}

	// Polls inside the backoff window must not hammer a wedged tmux.
	for i := 0; i < 3; i++ {
		drivePreview(&p, p.setTarget(tk))
	}
	if calls != 1 {
		t.Errorf("opener called %d times inside the %v backoff, want 1", calls, previewRetryAfter)
	}

	now = now.Add(previewRetryAfter)
	drivePreview(&p, p.setTarget(tk))
	if calls != 2 {
		t.Errorf("opener called %d times after the backoff elapsed, want a retry", calls)
	}

	// A successful retry installs the stream and stops retrying.
	fs := newFakeStream(preview.Live)
	open = fakeOpener(func(task.Task) (previewStream, error) { return fs, nil }, &calls)
	p.open = open
	now = now.Add(previewRetryAfter)
	drivePreview(&p, p.setTarget(tk))
	if p.stream != previewStream(fs) {
		t.Fatalf("stream = %v after a successful retry, want the new stream", p.stream)
	}
	before := calls
	now = now.Add(10 * previewRetryAfter)
	drivePreview(&p, p.setTarget(tk))
	if calls != before {
		t.Errorf("opener called again with a working stream: %d then %d", before, calls)
	}
}

// A broken row is explained once, in headerLine, never again in the body.
func TestPreviewExplainsABrokenRowOnlyOnce(t *testing.T) {
	p := newPreviewModel(nil, "")
	p.setTarget(task.Task{Slug: "sick", Status: task.StatusBroken})

	view := p.view(6, 60, false)
	if got := strings.Count(view, "unreadable"); got != 1 {
		t.Errorf("explanation appears %d times, want once:\n%s", got, view)
	}
}

// Long titles are cut, and too narrow a width gives a bare rule.
func TestTitledRuleFitsTheWidth(t *testing.T) {
	if got := titledRule("alpha  ·  running  ·  live", 12, false); runewidth.StringWidth(got) != 12 || !strings.HasPrefix(got, "━━ alpha") {
		t.Errorf("titledRule with a long title at 12 columns = %q, want it cut to exactly 12 cells", got)
	}
	if got := titledRule("alpha", 3, false); got != "━━━" {
		t.Errorf("titledRule with no room for its title = %q, want a bare heavy rule", got)
	}

	p := newPreviewModel(nil, "")
	p.setTarget(task.Task{Slug: "sick", Status: task.StatusBroken})
	if got, want := strings.Split(p.view(6, 60, false), "\n")[0], titledRule(p.headerLine(), 60, false); got != want {
		t.Errorf("view's first line = %q, want the titled rule %q", got, want)
	}
}

// The cached rule escapes match ruleStyle.Render byte for byte.
func TestPaintRuleMatchesRuleStyle(t *testing.T) {
	if got := rulePaint.Render(""); got == "" {
		t.Fatal("ruleStyle rendered no escapes")
	}
	for _, s := range []string{strings.Repeat("━", 200), "━━ ", strings.Repeat("─", 80), "┃"} {
		if got, want := paintRule(true, s), ruleStyle.Render(s); got != want {
			t.Errorf("paintRule(%q) = %q, want %q", s, got, want)
		}
		if got := paintRule(false, s); got != s {
			t.Errorf("paintRule without color = %q, want %q unchanged", got, s)
		}
	}
}

func TestPreviewSaysWhenTheFilterMatchesNothing(t *testing.T) {
	m := newTestModel(nilReconcile)
	m, _ = update(m, tea.WindowSizeMsg{Width: 80, Height: 30})
	m, _ = update(m, tasksMsg{tasks: []task.Task{{Slug: "alpha", Status: task.StatusIdle}}})

	m, _ = update(m, runeMsg("/"))
	m, _ = update(m, runeMsg("zzz"))
	if got := len(m.filteredTasks()); got != 0 {
		t.Fatalf("setup assumption: %q should match nothing, got %d", m.filter, got)
	}

	if got := m.preview.headerLine(); !strings.Contains(got, "no tasks match") || !strings.Contains(got, "zzz") {
		t.Errorf("preview header = %q, want it to name the filter that matched nothing", got)
	}

	// Clearing the filter restores an ordinary target.
	m, _ = update(m, escMsg())
	if got := m.preview.headerLine(); strings.Contains(got, "no tasks match") {
		t.Errorf("preview header = %q after clearing the filter, want the selected task", got)
	}
}
