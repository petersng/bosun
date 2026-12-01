package tui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/petersng/bosun/internal/prstatus"
	"github.com/petersng/bosun/internal/task"
	"github.com/petersng/bosun/internal/tmux"
	"github.com/petersng/bosun/internal/xexec"
)

// earlyLaunchModel is a live creation of email showing on the progress screen.
func earlyLaunchModel(t *testing.T) Model {
	t.Helper()
	m := newTestModel(nilReconcile)
	m = markCreating(m, "email")
	m.progress = newProgressModel("email")
	m.screen = screenProgress
	return m
}

// earlyRequested reports whether esc closed email's LaunchEarly channel.
func earlyRequested(m Model) bool { return m.creations["email"].earlyRequested() }

// Esc launches the agent ahead of setup and attaches once it runs.
func TestProgressEscStartsTheAgentAndAttaches(t *testing.T) {
	m := earlyLaunchModel(t)
	if footer := m.progress.View(m.keys.ProgressKeys, 0); !strings.Contains(footer, "esc start agent") || !strings.Contains(footer, "b background") {
		t.Errorf("footer does not offer the early start and background:\n%s", footer)
	}

	m, _ = update(m, escMsg())
	if !earlyRequested(m) {
		t.Fatal("esc did not ask Create to launch early")
	}
	if m.screen != screenProgress {
		t.Fatalf("screen = %v, want the progress screen until the agent is up", m.screen)
	}
	if view := m.View(); !strings.Contains(view, "starting the agent") {
		t.Errorf("progress screen does not say the agent is starting:\n%s", view)
	}

	m, cmd := update(m, launchedMsg{slug: "email"})
	if m.screen != screenDashboard {
		t.Errorf("screen = %v, want the dashboard behind the attach", m.screen)
	}
	if cmd == nil {
		t.Error("launch did not attach to the agent")
	}
}

// A second esc drops the pending attach.
func TestProgressSecondEscReturnsWithoutAttaching(t *testing.T) {
	m := earlyLaunchModel(t)
	m, _ = update(m, escMsg())
	m, _ = update(m, escMsg())
	if m.screen != screenDashboard {
		t.Fatalf("screen = %v, want the dashboard after a second esc", m.screen)
	}
	if _, cmd := update(m, launchedMsg{slug: "email"}); cmd != nil {
		t.Error("a launch after the second esc still attached")
	}
}

func TestProgressBackgroundKeyNeverLaunchesEarly(t *testing.T) {
	m := earlyLaunchModel(t)
	m, _ = update(m, runeMsg("b"))
	if earlyRequested(m) {
		t.Error("the background key asked for an early launch")
	}
	if _, cmd := update(m, launchedMsg{slug: "email"}); cmd != nil {
		t.Error("a launch after backgrounding attached")
	}
}

// A failed early launch goes to the message line, with no attach.
func TestProgressEarlyLaunchFailureIsReported(t *testing.T) {
	m := earlyLaunchModel(t)
	m, _ = update(m, escMsg())
	m, cmd := update(m, launchedMsg{slug: "email", err: errors.New("boom")})
	if cmd != nil {
		t.Error("a failed launch still attached")
	}
	if m.screen != screenDashboard || !strings.Contains(m.message, "boom") {
		t.Errorf("screen %v message %q, want the dashboard naming the failure", m.screen, m.message)
	}
}

// Esc closes a creation started elsewhere, which has no launch to ask for.
func TestProgressEscOnObservedCreationCloses(t *testing.T) {
	m := newTestModel(nilReconcile)
	m.progress = diskProgressModel("", &task.File{Slug: "email", Setup: task.Setup{State: task.SetupRunning}})
	m.screen = screenProgress
	m, _ = update(m, escMsg())
	if m.screen != screenDashboard || m.progress.attaching {
		t.Errorf("screen %v attaching %v, want the dashboard with nothing pending", m.screen, m.progress.attaching)
	}
}

// Esc launches through a real task.Create while setup is still running.
func TestProgressEscLaunchesThroughCreateBeforeSetupEnds(t *testing.T) {
	m := progressFixture(t, "")
	launched := make(chan struct{})
	m.deps.Task.Launch = func(context.Context, *task.File, string) error {
		close(launched)
		return nil
	}
	var setupSawLaunch atomic.Bool
	m.deps.Task.RunSetup = func(context.Context, string, []string, io.Writer, func(string)) (string, int, error) {
		select {
		case <-launched:
			setupSawLaunch.Store(true)
		case <-time.After(5 * time.Second):
		}
		return "", 0, nil
	}

	m, cmd := submitNewTaskForm(t, m, "email")
	m, _ = update(m, escMsg())
	var msgs []tea.Msg
	for _, msg := range runCmd(cmd) {
		msgs = append(msgs, msg)
		m, _ = update(m, msg)
	}

	if !setupSawLaunch.Load() {
		t.Error("setup finished before the agent launched")
	}
	if !slices.ContainsFunc(msgs, func(msg tea.Msg) bool { l, ok := msg.(launchedMsg); return ok && l.err == nil }) {
		t.Errorf("no successful launchedMsg among %v", msgs)
	}
	if m.screen != screenDashboard || m.progress.attaching {
		t.Errorf("screen %v attaching %v, want the dashboard with the attach handed off", m.screen, m.progress.attaching)
	}
}

// announceRecorder is a tmux runner with one client on email's session,
// recording every display-message.
func announceRecorder(shown *[]string) xexec.Runner {
	var mu sync.Mutex
	return func(_ context.Context, _, _ string, args ...string) ([]byte, error) {
		switch {
		case slices.Contains(args, "list-clients"):
			return []byte("/dev/pts/9|" + task.SessionName("email") + "\n"), nil
		case slices.Contains(args, "display-message"):
			mu.Lock()
			*shown = append(*shown, args[len(args)-1])
			mu.Unlock()
		}
		return nil, nil
	}
}

// A creation launched after setup announces nothing.
func TestCreationAnnouncesSetupOnlyAfterEsc(t *testing.T) {
	for _, tc := range []struct {
		name string
		key  tea.KeyMsg
		want []string
	}{
		{"esc", escMsg(), []string{"bosun: setup done for email"}},
		{"background", runeMsg("b"), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := progressFixture(t, "")
			var shown []string
			m.deps.Launcher.Tmux = tmux.Client{Socket: "test", Runner: announceRecorder(&shown)}

			m, cmd := submitNewTaskForm(t, m, "email")
			m, _ = update(m, tc.key)
			runCmd(cmd)

			if !slices.Equal(shown, tc.want) {
				t.Errorf("announced %q, want %q", shown, tc.want)
			}
		})
	}
}

// Quitting warns rather than silently killing a running setup.
func TestQuitWarnsWhileATaskIsBeingSetUp(t *testing.T) {
	m := earlyLaunchModel(t)
	m.screen = screenDashboard

	m, cmd := update(m, runeMsg("q"))
	if cmd != nil || !strings.Contains(m.message, "being set up") {
		t.Fatalf("first q: command %v, message %q, want a warning and no quit", cmd != nil, m.message)
	}
	if _, cmd = update(m, runeMsg("q")); cmd == nil {
		t.Fatal("second q returned no command")
	}
	if _, ok := cmd().(tea.QuitMsg); !ok {
		t.Error("second q did not quit")
	}
}

// A setup cut short when its dashboard quit mid-setup reads as interrupted.
func TestSetupWordNamesASetupWhoseOwnerDied(t *testing.T) {
	f := &task.File{Setup: task.Setup{State: task.SetupRunning}}
	if got := setupWord(task.Task{File: f, Status: task.StatusRunning}); got != "interrupted" {
		t.Errorf("setupWord = %q, want interrupted", got)
	}
	if got := setupWord(task.Task{File: f, Status: task.StatusRunning, Provisioning: true}); got != "running" {
		t.Errorf("setupWord = %q, want running while its owner lives", got)
	}
}

// A taken generated name retried after esc still launches early.
func TestRetryKeepsTheEarlyStart(t *testing.T) {
	m := progressFixture(t, "")
	m, _ = submitGeneratedForm(t, m, "app-sunny-robot-0912", "app-calm-otter-0912")
	m, _ = update(m, escMsg())
	m, _ = update(m, creationDoneMsg{
		slug: "app-sunny-robot-0912",
		err:  fmt.Errorf("%w: %q", task.ErrBranchExists, "you/app-sunny-robot-0912"),
	})

	if !m.creations["app-calm-otter-0912"].earlyRequested() {
		t.Error("the retry dropped the early start esc asked for")
	}
	if !m.progress.attaching {
		t.Error("the retry dropped the pending attach")
	}
}

// The attach still happens when Create's result lands before its launch message.
func TestCreationDoneAheadOfItsLaunchStillAttaches(t *testing.T) {
	m := earlyLaunchModel(t)
	m, _ = update(m, escMsg())
	m, _ = update(m, creationDoneMsg{slug: "email", file: &task.File{Slug: "email"}, launched: true})
	if m.screen != screenProgress {
		t.Fatalf("screen = %v, want the progress screen until the launch lands", m.screen)
	}
	m, cmd := update(m, launchedMsg{slug: "email"})
	if m.screen != screenDashboard || cmd == nil {
		t.Errorf("screen %v attach %v, want the dashboard behind an attach", m.screen, cmd != nil)
	}
}

func TestCreationDoneWithNoLaunchStopsWaiting(t *testing.T) {
	m := earlyLaunchModel(t)
	m, _ = update(m, escMsg())
	m, _ = update(m, creationDoneMsg{slug: "email", file: &task.File{Slug: "email"}, err: errors.New("disk full")})
	if m.screen != screenDashboard || m.progress.attaching {
		t.Errorf("screen %v attaching %v, want the dashboard with nothing pending", m.screen, m.progress.attaching)
	}
}

// The bar's setup badge follows the task poll, not the PR reload.
func TestPRBarShowsSetupFromTheLivePoll(t *testing.T) {
	m := newTestModel(nilReconcile)
	m.color = false
	m, _ = update(m, tasksMsg{tasks: []task.Task{{Slug: "alpha", Status: task.StatusRunning, Provisioning: true, File: &task.File{Slug: "alpha"}}}})
	m.prBar, m.prBarKey = prstatus.Bar{Workspace: "acme"}, "alpha"
	if line := m.prBarLine(); !strings.Contains(line, "setup running") {
		t.Errorf("bar = %q, want the running setup from the task poll", line)
	}
}
