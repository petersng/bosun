package tui

import (
	"os"
	"syscall"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/petersng/bosun/internal/task"
)

// SIGHUP arrives as hangupMsg instead of killing the process.
func TestCatchHangupSurvivesTheSignal(t *testing.T) {
	got := make(chan tea.Msg, 1)
	stop := catchHangup(func(msg tea.Msg) { got <- msg })
	defer stop()

	if err := syscall.Kill(os.Getpid(), syscall.SIGHUP); err != nil {
		t.Fatal(err)
	}
	select {
	case msg := <-got:
		if _, ok := msg.(hangupMsg); !ok {
			t.Errorf("sent %T, want hangupMsg", msg)
		}
	case <-time.After(5 * time.Second):
		t.Error("SIGHUP never arrived as hangupMsg")
	}
}

func TestHangupQuitsAnIdleDashboard(t *testing.T) {
	m := newTestModel(nilReconcile)
	if _, cmd := update(m, hangupMsg{}); !quits(cmd) {
		t.Error("hangup with nothing in flight did not quit")
	}
}

// A hangup mid-removal quits only after task.Remove finishes.
func TestHangupWaitsOutARemoval(t *testing.T) {
	m := removingModel(t)

	m, cmd := update(m, hangupMsg{})
	if quits(cmd) {
		t.Fatal("hangup quit with a removal still running")
	}
	if _, cmd = update(m, removalDoneMsg{row: "alpha", slug: "alpha"}); !quits(cmd) {
		t.Error("the last removal landed after a hangup and the dashboard did not quit")
	}
}

func TestHangupWaitsOutARename(t *testing.T) {
	m := openRename(t, newTestModel(nilReconcile), renameTask(t, "alpha", ""))
	m, done := submitRename(t, m)
	m, cmd := update(m, hangupMsg{})
	if quits(cmd) {
		t.Fatal("hangup quit with a rename still running")
	}
	if _, cmd = update(m, done); !quits(cmd) {
		t.Error("the rename landed after a hangup and the dashboard did not quit")
	}
}

// A finished mutation alone never quits.
func TestNoQuitWithoutHangup(t *testing.T) {
	m := removingModel(t)
	if _, cmd := update(m, removalDoneMsg{row: "alpha", slug: "alpha"}); quits(cmd) {
		t.Error("a removal landing quit a dashboard whose terminal is still there")
	}
}

func TestHangupWaitsOutCreationsAndSetupRuns(t *testing.T) {
	for name, busy := range map[string]func(*Model){
		"creation":  func(m *Model) { m.creations["alpha"] = creation{} },
		"setup run": func(m *Model) { m.setupRuns["alpha"] = true },
	} {
		m := newTestModel(nilReconcile)
		busy(&m)
		if _, cmd := update(m, hangupMsg{}); quits(cmd) {
			t.Errorf("hangup quit with a %s still running", name)
		}
	}
}

// A restart counts as in flight until its result lands.
func TestHangupWaitsOutARestart(t *testing.T) {
	m := newTestModel(nilReconcile)
	m, _ = update(m, tasksMsg{tasks: []task.Task{{Slug: "alpha", Status: task.StatusRunning, File: &task.File{Agent: "claude"}}}})
	m, cmd := update(m, runeMsg("r"))
	if cmd == nil {
		t.Fatalf("r returned no command: %q", m.message)
	}

	m, cmd = update(m, hangupMsg{})
	if quits(cmd) {
		t.Fatal("hangup quit with a restart still running")
	}
	if _, cmd = update(m, restartDoneMsg{t: task.Task{Slug: "alpha"}}); !quits(cmd) {
		t.Error("the restart landed after a hangup and the dashboard did not quit")
	}
}
