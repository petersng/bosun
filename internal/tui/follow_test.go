package tui

import (
	"fmt"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/petersng/bosun/internal/preview"
	"github.com/petersng/bosun/internal/task"
)

// followWithFakePreview builds the follow model with a test-controlled stream
// in place of a tmux server.
func followWithFakePreview(open previewOpener, tk task.Task) followModel {
	m := newFollowModel(Deps{Task: task.Deps{Cfg: testConfig(), Paths: testPaths()}}, tk)
	m.preview = newPreviewModel(open, "")
	m.initCmd = m.preview.setTarget(tk)
	return m
}

// followUpdate is followModel.Update with the tea.Model return asserted back.
func followUpdate(m followModel, msg tea.Msg) (followModel, tea.Cmd) {
	next, cmd := m.Update(msg)
	return next.(followModel), cmd
}

// attachFollow drives a frame onto the model so the body has content.
func attachFollow(m followModel, fs *fakeStream, frame preview.Frame) followModel {
	m, _ = followUpdate(m, previewOpenedMsg{seq: m.preview.seq, stream: fs})
	m, _ = followUpdate(m, previewFrameMsg{seq: m.preview.seq, frame: frame, ok: true})
	return m
}

// Follow fills the terminal exactly, with its keymap-driven footer last.
func TestFollowFillsTheTerminalWithTheFooterLast(t *testing.T) {
	fs := newFakeStream(preview.Live)
	tk := task.Task{Slug: "demo", Status: task.StatusRunning}
	m := followWithFakePreview(fakeOpener(func(task.Task) (previewStream, error) { return fs, nil }, new(int)), tk)

	m, _ = followUpdate(m, tea.WindowSizeMsg{Width: 40, Height: 10})
	m = attachFollow(m, fs, preview.Frame{Lines: []string{"agent output"}})

	view := m.View()
	lines := strings.Split(view, "\n")
	if len(lines) != 10 {
		t.Fatalf("view has %d lines, want the whole terminal (10):\n%s", len(lines), view)
	}
	for _, want := range []string{"demo", "live", "agent output"} {
		if !strings.Contains(view, want) {
			t.Errorf("view missing %q:\n%s", want, view)
		}
	}
	footer := lines[len(lines)-1]
	for _, want := range []string{"ctrl-u scroll up", "ctrl-d scroll down", "G live", "enter attach", "esc exit"} {
		if !strings.Contains(footer, want) {
			t.Errorf("footer = %q, want it to name %q", footer, want)
		}
	}
	for _, l := range lines[:len(lines)-1] {
		if got := ansi.StringWidth(l); got != 40 {
			t.Errorf("line %q has width %d, want the whole terminal width (40)", l, got)
		}
	}
}

// Ctrl-u/ctrl-d, G and the wheel all scroll.
func TestFollowScrollbackKeysAndWheelWork(t *testing.T) {
	fs := newFakeStream(preview.Live)
	fs.scrollbackLen = 100
	tk := task.Task{Slug: "demo", Status: task.StatusRunning}
	m := followWithFakePreview(fakeOpener(func(task.Task) (previewStream, error) { return fs, nil }, new(int)), tk)
	m, _ = followUpdate(m, tea.WindowSizeMsg{Width: 80, Height: 24})
	m = attachFollow(m, fs, preview.Frame{Lines: []string{"tail"}})

	m, _ = followUpdate(m, tea.KeyMsg{Type: tea.KeyCtrlU})
	afterUp := m.preview.scrollOffset
	if afterUp == 0 {
		t.Fatal("ctrl-u did not move the scroll offset off live")
	}
	m, _ = followUpdate(m, tea.KeyMsg{Type: tea.KeyCtrlD})
	if m.preview.scrollOffset >= afterUp {
		t.Fatalf("ctrl-d did not move back toward live: offset = %d, was %d", m.preview.scrollOffset, afterUp)
	}
	m, _ = followUpdate(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("G")})
	if m.preview.scrollOffset != 0 {
		t.Fatalf("G did not return to live, offset = %d", m.preview.scrollOffset)
	}

	m, _ = followUpdate(m, tea.MouseMsg(tea.MouseEvent{Button: tea.MouseButtonWheelUp, Action: tea.MouseActionPress}))
	if m.preview.scrollOffset == 0 {
		t.Error("the wheel did not scroll: mouse reporting is on, so its events must do something")
	}
}

func TestFollowStaleLabelCountsSecondsAndNamesTheSetupRepo(t *testing.T) {
	fixed := time.Date(2026, 9, 12, 12, 0, 0, 0, time.UTC)
	fs := newFakeStream(preview.Stale)
	tk := task.Task{Slug: "demo", Status: task.StatusRunning}
	m := followWithFakePreview(fakeOpener(func(task.Task) (previewStream, error) { return fs, nil }, new(int)), tk)
	m.preview.now = func() time.Time { return fixed }
	m.preview.staleSince = fixed.Add(-4 * time.Second)
	m, _ = followUpdate(m, tea.WindowSizeMsg{Width: 60, Height: 8})
	m = attachFollow(m, fs, preview.Frame{Lines: []string{"frozen"}})

	if view := m.View(); !strings.Contains(view, "stale 4s") {
		t.Errorf("view = %q, want a stale label counting seconds", view)
	}

	setup := task.Task{Slug: "demo", Status: task.StatusSetup, File: &task.File{
		Repos: []task.RepoRef{{Name: "repo-b"}},
		Setup: task.Setup{Repos: map[string]task.RepoSetup{"repo-b": {State: task.SetupPending}}},
	}}
	logs := newFakeStream(preview.Setup)
	sm := followWithFakePreview(fakeOpener(func(task.Task) (previewStream, error) { return logs, nil }, new(int)), setup)
	sm, _ = followUpdate(sm, tea.WindowSizeMsg{Width: 60, Height: 8})
	sm = attachFollow(sm, logs, preview.Frame{Lines: []string{"installing"}})
	if view := sm.View(); !strings.Contains(view, "setup repo-b") {
		t.Errorf("view = %q, want the setup label to name the repo being tailed", view)
	}
}

// Both exits close the stream and only enter attaches.
func TestFollowEnterEscalatesAndEscExits(t *testing.T) {
	for _, c := range []struct {
		name       string
		key        tea.KeyMsg
		wantAttach bool
	}{
		{"enter escalates", tea.KeyMsg{Type: tea.KeyEnter}, true},
		{"esc exits", tea.KeyMsg{Type: tea.KeyEsc}, false},
		{"ctrl-c exits", tea.KeyMsg{Type: tea.KeyCtrlC}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			fs := newFakeStream(preview.Live)
			tk := task.Task{Slug: "demo", Status: task.StatusRunning}
			m := followWithFakePreview(fakeOpener(func(task.Task) (previewStream, error) { return fs, nil }, new(int)), tk)
			m, _ = followUpdate(m, tea.WindowSizeMsg{Width: 40, Height: 10})
			m = attachFollow(m, fs, preview.Frame{Lines: []string{"output"}})

			m, cmd := followUpdate(m, c.key)
			if m.attach != c.wantAttach {
				t.Errorf("attach = %v, want %v", m.attach, c.wantAttach)
			}
			if cmd == nil {
				t.Fatal("the key did not quit")
			}
			assertQuits(t, cmd)
			if !fs.wasClosed() {
				t.Error("the stream was left open on the way out")
			}
		})
	}
}

// A broken task opens no stream and says what is wrong.
func TestFollowExplainsABrokenTask(t *testing.T) {
	var calls int
	open := fakeOpener(func(task.Task) (previewStream, error) { return newFakeStream(preview.Live), nil }, &calls)
	m := followWithFakePreview(open, task.Task{Slug: "sick", Status: task.StatusBroken})
	m, _ = followUpdate(m, tea.WindowSizeMsg{Width: 60, Height: 8})

	if cmd := m.Init(); cmd != nil {
		runCmd(cmd)
	}
	if calls != 0 {
		t.Fatalf("opener called %d times for a broken task, want 0", calls)
	}
	view := m.View()
	if !strings.Contains(view, "sick") || !strings.Contains(view, "unreadable") {
		t.Errorf("view does not explain the broken state:\n%s", view)
	}
}

// A smaller terminal crops to the pane's bottom, where a full-screen agent's prompt lives.
func TestFollowShowsThePaneBottomOnASmallerTerminal(t *testing.T) {
	fs := newFakeStream(preview.Live)
	tk := task.Task{Slug: "demo", Status: task.StatusRunning}
	m := followWithFakePreview(fakeOpener(func(task.Task) (previewStream, error) { return fs, nil }, new(int)), tk)
	m, _ = followUpdate(m, tea.WindowSizeMsg{Width: 80, Height: 24})

	lines := make([]string, 50)
	for i := range lines {
		lines[i] = fmt.Sprintf("output line %02d", i)
	}
	m = attachFollow(m, fs, preview.Frame{Lines: lines, CursorRow: 49})

	view := m.View()
	if !strings.Contains(view, "output line 49") {
		t.Fatalf("view does not show the pane's bottom (the cursor's own row):\n%s", view)
	}
	if strings.Contains(view, "output line 00") {
		t.Fatalf("view still shows the pane's top instead of cropping to the bottom:\n%s", view)
	}
}

// The retry tick recovers a stream whose pipe was taken, with no task poller.
func TestFollowRetryTickReopensAStaleStream(t *testing.T) {
	var calls int
	var streams []*fakeStream
	tk := task.Task{Slug: "demo", Status: task.StatusRunning}
	m := followWithFakePreview(recordingOpener(&calls, &streams), tk)
	m, _ = followUpdate(m, tea.WindowSizeMsg{Width: 40, Height: 10})

	fs := newFakeStream(preview.Live)
	m = attachFollow(m, fs, preview.Frame{Lines: []string{"output"}})
	fs.setState(preview.Stale, preview.ErrPipeClosed)
	m, _ = followUpdate(m, previewFrameMsg{seq: m.preview.seq, frame: preview.Frame{Lines: []string{"frozen"}}, ok: true})

	m, cmd := followUpdate(m, tickStatusMsg(time.Now()))
	rescheduled := false
	for _, msg := range runCmd(cmd) {
		switch msg := msg.(type) {
		case tickStatusMsg:
			rescheduled = true
		case previewOpenedMsg:
			m, _ = followUpdate(m, msg)
		}
	}

	if !rescheduled {
		t.Error("the retry tick did not reschedule itself")
	}
	if calls != 1 {
		t.Fatalf("opener called %d times, want 1: the stale stream must be reopened", calls)
	}
	if !fs.wasClosed() {
		t.Error("the stale stream was not closed")
	}
	if m.preview.stream != previewStream(streams[0]) {
		t.Error("the model is not holding the reopened stream")
	}
}

// assertQuits fails unless cmd, or any command in its batch, is tea.QuitMsg.
func assertQuits(t *testing.T, cmd tea.Cmd) {
	t.Helper()
	if !quits(cmd) {
		t.Fatal("command did not quit")
	}
}
