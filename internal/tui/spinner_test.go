package tui

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/petersng/bosun/internal/task"
)

// Init fires a full git poll immediately.
func TestInitPollsAtOnceWithGit(t *testing.T) {
	var gitCalls int32
	m := New(Deps{
		Task: task.Deps{Cfg: testConfig(), Paths: testPaths()},
		Reconcile: func(context.Context) ([]task.Task, error) {
			atomic.AddInt32(&gitCalls, 1)
			return []task.Task{{Slug: "alpha", Status: task.StatusIdle}}, nil
		},
		ReconcileStatus: func(context.Context) ([]task.Task, error) {
			t.Error("the first poll ran the status-only query, so git state stays blank until git_interval")
			return nil, nil
		},
	})

	msgs := runCmd(m.Init())
	var fired bool
	for _, msg := range msgs {
		if _, ok := msg.(tickGitMsg); ok {
			fired = true
		}
	}
	if !fired {
		t.Fatalf("Init asked for no first poll: %v", msgs)
	}

	m, cmd := update(m, tickGitMsg(m.now()))
	if !m.inFlight {
		t.Fatal("the first poll did not arm the in-flight guard: a tick could start a second one")
	}
	if got := findTasksMsg(t, runCmd(cmd)); got.statusOnly {
		t.Error("the first poll was status-only, want git included")
	}
	if got := atomic.LoadInt32(&gitCalls); got != 1 {
		t.Errorf("full reconcile ran %d times, want 1", got)
	}
}

// The list shows a spinner, not "no tasks yet", until the first poll lands.
func TestListSpinsUntilTheFirstPollLands(t *testing.T) {
	m := sizedTestModel(80, 24)

	view := m.View()
	if !strings.Contains(view, m.loadingLine()) {
		t.Errorf("view does not spin before the first poll:\n%s", view)
	}
	if strings.Contains(view, "no tasks yet") {
		t.Errorf("view claims there are no tasks before any poll has looked:\n%s", view)
	}
	if got := m.headerView(); !strings.Contains(got, loadingText) || strings.Contains(got, "0 tasks") {
		t.Errorf("header = %q, want the spinner rather than a count of nothing", got)
	}

	m, _ = update(m, tasksMsg{})

	view = m.View()
	if strings.Contains(view, loadingText) {
		t.Errorf("view still spins after the first poll landed:\n%s", view)
	}
	if !strings.Contains(view, "no tasks yet") {
		t.Errorf("view does not fall back to the empty state:\n%s", view)
	}
	if got := m.headerView(); !strings.Contains(got, "0 tasks") {
		t.Errorf("header = %q, want the task count once the poll landed", got)
	}
}

func TestSpinnerAdvancesThenStops(t *testing.T) {
	m := sizedTestModel(80, 24)

	before := m.loadingLine()
	m, cmd := update(m, spinnerTickMsg(m.now()))
	if cmd == nil {
		t.Fatal("the spinner stopped ticking while the first poll was still running")
	}
	if m.loadingLine() == before {
		t.Errorf("spinner frame stayed %q, want the next one", before)
	}

	m, _ = update(m, tasksMsg{})
	if _, cmd = update(m, spinnerTickMsg(m.now())); cmd != nil {
		t.Error("the spinner is still ticking after the first poll landed")
	}
}

func TestFailedFirstPollStopsTheSpinner(t *testing.T) {
	m := sizedTestModel(80, 24)

	m, _ = update(m, errMsg{err: errors.New("tmux: no server running")})

	if _, cmd := update(m, spinnerTickMsg(time.Now())); cmd != nil {
		t.Error("the spinner is still ticking after the first poll failed")
	}
	if view := m.View(); strings.Contains(view, loadingText) {
		t.Errorf("view still spins after the first poll failed:\n%s", view)
	}
}

func TestSpinnerRunsWhileARemovalIsBusy(t *testing.T) {
	m := sizedTestModel(80, 24)
	m, _ = update(m, tasksMsg{tasks: []task.Task{{Slug: "alpha", Status: task.StatusIdle}}})
	m, cmd := update(m, spinnerTickMsg(m.now()))
	if cmd != nil || m.spinnerTicking {
		t.Fatal("the spinner kept ticking after the first poll landed")
	}

	m, _ = update(m, runeMsg("x"))
	m, cmd = update(m, runeMsg("y"))
	var ticked bool
	var recheck tea.Msg
	for _, msg := range runCmd(cmd) {
		switch msg.(type) {
		case spinnerTickMsg:
			ticked = true
		case confirmRegatheredMsg:
			recheck = msg
		}
	}
	if !ticked {
		t.Fatal("y started no spinner, so the popup would not animate")
	}
	if m.startSpinner() != nil {
		t.Error("a second start ran a second tick chain beside the first")
	}

	before := m.spinnerGlyph()
	m, cmd = update(m, spinnerTickMsg(m.now()))
	if cmd == nil || m.spinnerGlyph() == before {
		t.Error("the spinner did not advance while the recheck ran")
	}

	m, _ = update(m, recheck)
	m, _ = update(m, tea.KeyMsg{Type: tea.KeyEsc})
	if _, cmd = update(m, spinnerTickMsg(m.now())); cmd == nil {
		t.Error("the spinner stopped while a hidden removal still runs")
	}

	m, _ = update(m, removalDoneMsg{row: "alpha", slug: "alpha"})
	if _, cmd = update(m, spinnerTickMsg(m.now())); cmd != nil {
		t.Error("the spinner is still ticking with nothing left running")
	}
}
