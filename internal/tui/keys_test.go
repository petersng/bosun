package tui

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/charmbracelet/bubbles/key"
	"github.com/charmbracelet/x/ansi"
	"github.com/google/go-cmp/cmp"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/petersng/bosun/internal/git"
	"github.com/petersng/bosun/internal/preview"
	"github.com/petersng/bosun/internal/task"
)

// Pressing k only moves up; it never opens a modal or arms removal.
func TestKUpDoesNotRemove(t *testing.T) {
	m := newTestModel(nilReconcile)
	m, _ = update(m, tasksMsg{tasks: []task.Task{
		{Slug: "alpha", Status: task.StatusIdle},
		{Slug: "bravo", Status: task.StatusIdle},
	}})
	m.selected = "bravo"

	m, _ = update(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("k")})

	if m.selected != "alpha" {
		t.Errorf("selected = %q, want alpha: k must navigate up", m.selected)
	}
	if m.screen != screenDashboard {
		t.Errorf("screen = %v, want screenDashboard: k must not open a modal", m.screen)
	}
	if m.confirm.slug != "" {
		t.Errorf("confirm.slug = %q, want empty: k must not arm removal", m.confirm.slug)
	}
}

// Pressing x opens a confirmation naming the task, and esc backs out.
func TestXOpensRemoveConfirmation(t *testing.T) {
	m := newTestModel(nilReconcile)
	m, _ = update(m, tasksMsg{tasks: []task.Task{{Slug: "alpha", Status: task.StatusRunning}}})

	m, _ = update(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("x")})

	if m.screen != screenConfirm {
		t.Fatalf("screen = %v, want screenConfirm", m.screen)
	}
	if m.confirm.slug != "alpha" {
		t.Errorf("confirm.slug = %q, want alpha", m.confirm.slug)
	}
	if !strings.Contains(m.View(), "alpha") {
		t.Errorf("confirm view does not name the task:\n%s", m.View())
	}

	m, _ = update(m, tea.KeyMsg{Type: tea.KeyEsc})
	if m.screen != screenDashboard || m.confirm.slug != "" {
		t.Errorf("esc did not cancel the confirmation: screen=%v confirm.slug=%q", m.screen, m.confirm.slug)
	}
}

// The escape hint reads from the keymap.
func TestConfirmViewNamesTheReboundEscKey(t *testing.T) {
	m := newTestModel(nilReconcile)
	m.keys.Esc = key.NewBinding(key.WithKeys("esc"), key.WithHelp("q", "cancel"))
	m, _ = update(m, tasksMsg{tasks: []task.Task{{Slug: "alpha", Status: task.StatusRunning}}})

	m, _ = update(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("x")})

	if !strings.Contains(m.View(), "q cancel") {
		t.Errorf("confirm view does not name the rebound esc key:\n%s", m.View())
	}
}

// Enter on a setup row opens progress, rebuilt from task.json when another process started the
// creation.
func TestEnterOnSetupRowOpensProgress(t *testing.T) {
	m := newTestModel(nilReconcile)
	m, _ = update(m, tasksMsg{tasks: []task.Task{{Slug: "alpha", Status: task.StatusSetup, Provisioning: true, File: &task.File{Slug: "alpha"}}}})

	m, _ = update(m, tea.KeyMsg{Type: tea.KeyEnter})

	if m.screen != screenProgress {
		t.Errorf("screen = %v, want screenProgress: enter on a setup row must open it, even for a process that did not start the creation", m.screen)
	}
	if m.progress.slug != "alpha" {
		t.Errorf("progress.slug = %q, want alpha", m.progress.slug)
	}
	if m.creating("alpha") {
		t.Error("creating = true, want false: this process started no goroutine of its own")
	}
}

// Enter on an exited row offers restart, falling back to `bosun restart` when the key is unbound.
func TestEnterOnExitedRowOffersRestart(t *testing.T) {
	m := newTestModel(nilReconcile)
	m.keys.Restart = key.NewBinding(key.WithKeys("z"), key.WithHelp("z", "restart"))
	m, _ = update(m, tasksMsg{tasks: []task.Task{{Slug: "alpha", Status: task.StatusExited}}})

	m, _ = update(m, tea.KeyMsg{Type: tea.KeyEnter})
	if !strings.Contains(m.message, "press z to restart") {
		t.Errorf("message = %q, want it to name the rebound restart key", m.message)
	}

	m.keys.Restart.SetEnabled(false)
	m, _ = update(m, tea.KeyMsg{Type: tea.KeyEnter})
	if !strings.Contains(m.message, "run bosun restart alpha") {
		t.Errorf("message = %q, want the restart command once the key is unbound", m.message)
	}
}

// The first r warns before discarding a preserved screen, the second restarts, and moving rows
// disarms.
func TestRestartArmsBeforeDiscardingAPreservedScreen(t *testing.T) {
	m := newTestModel(nilReconcile)
	m, _ = update(m, tasksMsg{tasks: []task.Task{
		{Slug: "alpha", Status: task.StatusStopped, File: &task.File{Agent: "claude"}},
		{Slug: "bravo", Status: task.StatusStopped, File: &task.File{Agent: "claude"}},
	}})

	m, cmd := update(m, runeMsg("r"))
	if cmd != nil {
		t.Fatal("first r on a stopped task returned a Cmd, want it only to arm the confirmation")
	}
	if !strings.Contains(m.message, "press r again") {
		t.Errorf("message = %q, want the discard warning", m.message)
	}

	m, cmd = update(m, runeMsg("r"))
	if cmd == nil {
		t.Fatal("second r on the same row returned no Cmd, want the restart")
	}
	if m.actions != 1 {
		t.Errorf("actions = %d, want the restart counted in flight", m.actions)
	}

	m.restartArmed = "alpha"
	m.setSelected("bravo")
	if m.restartArmed != "" {
		t.Errorf("restartArmed = %q after moving rows, want cleared", m.restartArmed)
	}
}

// Restart acts at once on a running row, which has no preserved screen to lose.
func TestRestartOnARunningRowActsAtOnce(t *testing.T) {
	m := newTestModel(nilReconcile)
	m, _ = update(m, tasksMsg{tasks: []task.Task{{Slug: "alpha", Status: task.StatusRunning, File: &task.File{Agent: "claude"}}}})

	m, cmd := update(m, runeMsg("r"))
	if cmd == nil {
		t.Fatalf("r on a running task returned no Cmd: %q", m.message)
	}
	m, _ = update(m, restartDoneMsg{t: task.Task{Slug: "alpha"}, err: errors.New("boom")})
	if m.actions != 0 || m.message != "restart alpha: boom" {
		t.Errorf("actions = %d, message = %q, want 0 and the failure named", m.actions, m.message)
	}
}

// A restart attaches once done, unless the user has left the dashboard.
func TestRestartAttachesOnceDone(t *testing.T) {
	tk := task.Task{Slug: "alpha", Status: task.StatusRunning, Session: task.SessionName("alpha"), File: &task.File{Agent: "claude"}}

	m := newTestModel(nilReconcile)
	m.deps.Launcher.Tmux.Socket, m.deps.Launcher.Tmux.Runner = "bosun-test", hasSessionRunner(true)
	m, _ = update(m, tasksMsg{tasks: []task.Task{tk}})
	m, _ = update(m, runeMsg("r"))
	m, cmd := update(m, restartDoneMsg{t: tk})
	if cmd == nil || m.inFlight {
		t.Fatalf("cmd = %v, inFlight = %v, want an attach rather than a poll", cmd != nil, m.inFlight)
	}
	if done, ok := cmd().(attachDoneMsg); ok {
		t.Fatalf("restart refused the attach: %v", done.err)
	}
	if m.message != "" || m.actions != 0 {
		t.Errorf("message = %q, actions = %d, want both cleared", m.message, m.actions)
	}

	m = newTestModel(nilReconcile)
	m, _ = update(m, tasksMsg{tasks: []task.Task{tk}})
	m, _ = update(m, runeMsg("r"))
	m.screen = screenSetupLog
	m, _ = update(m, restartDoneMsg{t: tk})
	if !m.inFlight {
		t.Error("restart off the dashboard did not refresh instead of attaching")
	}
}

func TestRestartRefusals(t *testing.T) {
	for _, tc := range []struct {
		name string
		tk   task.Task
		want string
	}{
		{"broken", task.Task{Slug: "alpha", Status: task.StatusBroken}, "nothing to restart"},
		{"orphan", task.Task{Slug: "alpha", Status: task.StatusOrphan}, "nothing to restart"},
		{"stale", task.Task{Slug: "alpha", Status: task.StatusRunning, Prunable: true, File: &task.File{}}, "worktrees are stale"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := newTestModel(nilReconcile)
			m, _ = update(m, tasksMsg{tasks: []task.Task{tc.tk}})
			m, cmd := update(m, runeMsg("r"))
			if cmd != nil || m.message != tc.want {
				t.Errorf("cmd = %v, message = %q, want no Cmd and %q", cmd != nil, m.message, tc.want)
			}
		})
	}
}

// Restart on an interrupted row reruns setup, since the agent never launched.
func TestRestartOnAnInterruptedRowRerunsSetup(t *testing.T) {
	m := newTestModel(nilReconcile)
	m, _ = update(m, tasksMsg{tasks: []task.Task{{Slug: "alpha", Status: task.StatusInterrupted, File: &task.File{Agent: "claude"}}}})

	m, cmd := update(m, runeMsg("r"))
	if cmd == nil {
		t.Fatal("r on an interrupted row returned no command, want a setup rerun")
	}
	if !m.setupRuns["alpha"] || m.restartArmed != "" {
		t.Errorf("setupRuns = %v, restartArmed = %q, want the rerun recorded without arming", m.setupRuns, m.restartArmed)
	}
}

// Enter on a stopped row offers restart, since stopped and exited both mean no session.
func TestEnterOnStoppedRowOffersRestart(t *testing.T) {
	m := newTestModel(nilReconcile)
	m, _ = update(m, tasksMsg{tasks: []task.Task{{Slug: "alpha", Status: task.StatusStopped}}})

	m, _ = update(m, tea.KeyMsg{Type: tea.KeyEnter})

	if !strings.Contains(m.message, "stopped") || !strings.Contains(m.message, "restart") {
		t.Errorf("message = %q, want it to mention stopped and restart", m.message)
	}
}

// A rebound attach key opens progress on a setup row.
func TestSetupAttachRebindOpensProgress(t *testing.T) {
	m := newTestModel(nilReconcile)
	m.keys.Attach = key.NewBinding(key.WithKeys("z"), key.WithHelp("z", "attach"))
	m, _ = update(m, tasksMsg{tasks: []task.Task{{Slug: "alpha", Status: task.StatusSetup, Provisioning: true, File: &task.File{Slug: "alpha"}}}})

	m, _ = update(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("z")})

	if m.screen != screenProgress {
		t.Errorf("screen = %v, want screenProgress after the rebound attach key", m.screen)
	}
}

// Gating reasons reach the footer, not just the return value.
func TestGatingReasonsReachTheFooter(t *testing.T) {
	cases := []struct {
		name   string
		status task.Status
		key    rune // 0 means enter
		want   string
	}{
		{"attach on broken", task.StatusBroken, 0, "no session to attach to"},
		{"attach on orphan", task.StatusOrphan, 0, "no session to attach to"},
		{"rerun setup on broken", task.StatusBroken, 'u', "task.json unreadable"},
		{"rerun setup on orphan", task.StatusOrphan, 'u', "no task directory"},
		{"diff on broken", task.StatusBroken, 'd', "no worktrees to diff"},
		{"diff on orphan", task.StatusOrphan, 'd', "no worktrees to diff"},
		{"setup log on orphan", task.StatusOrphan, 'S', "no task directory"},
		{"rename on broken", task.StatusBroken, 'N', "task.json unreadable"},
		{"rename on orphan", task.StatusOrphan, 'N', "no task directory"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m := newTestModel(nilReconcile)
			m, _ = update(m, tasksMsg{tasks: []task.Task{{Slug: "alpha", Status: c.status}}})

			msg := tea.KeyMsg{Type: tea.KeyEnter}
			if c.key != 0 {
				msg = tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{c.key}}
			}
			m, _ = update(m, msg)

			if m.message != c.want {
				t.Errorf("message = %q, want %q", m.message, c.want)
			}
			if !strings.Contains(m.View(), c.want) {
				t.Errorf("view does not surface the reason:\n%s", m.View())
			}
		})
	}
}

func TestJumpToNextWaitingWraps(t *testing.T) {
	m := newTestModel(nilReconcile)
	m, _ = update(m, tasksMsg{tasks: []task.Task{
		{Slug: "alpha", Status: task.StatusWaiting},
		{Slug: "bravo", Status: task.StatusIdle},
		{Slug: "charlie", Status: task.StatusIdle},
		{Slug: "delta", Status: task.StatusWaiting},
	}})
	m.selected = "delta"

	m, _ = update(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("w")})

	if m.selected != "alpha" {
		t.Errorf("selected = %q, want alpha: w must wrap around", m.selected)
	}
}

func TestJumpToNextWaitingWithNoneStaysPutAndSaysWhy(t *testing.T) {
	m := newTestModel(nilReconcile)
	m, _ = update(m, tasksMsg{tasks: []task.Task{
		{Slug: "alpha", Status: task.StatusIdle},
		{Slug: "bravo", Status: task.StatusRunning},
	}})
	m.selected = "alpha"

	m, _ = update(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("w")})

	if m.selected != "alpha" {
		t.Errorf("selected = %q, want alpha: w must stay put with no waiting tasks", m.selected)
	}
	if m.message != "no waiting tasks" {
		t.Errorf("message = %q, want an explanation in the footer", m.message)
	}
}

// With the only waiting row already selected, the jump stays put and says so, since silence would
// read as a broken key.
func TestJumpToNextWaitingSoleMatchAlreadySelectedStaysPut(t *testing.T) {
	m := newTestModel(nilReconcile)
	m, _ = update(m, tasksMsg{tasks: []task.Task{
		{Slug: "alpha", Status: task.StatusIdle},
		{Slug: "bravo", Status: task.StatusWaiting},
	}})
	m.selected = "bravo"

	m, _ = update(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("w")})

	if m.selected != "bravo" {
		t.Errorf("selected = %q, want bravo: the only waiting task, already selected", m.selected)
	}
	if m.message == "" {
		t.Error("message is empty; want an explanation symmetric with \"no waiting tasks\"")
	}
	if !strings.Contains(m.View(), m.message) {
		t.Errorf("footer does not show the explanation:\n%s", m.View())
	}
}

// The jump follows the "!" marker on any status and skips an unmarked waiting row.
func TestJumpToNextFlaggedFollowsTheMarker(t *testing.T) {
	m := newTestModel(nilReconcile)
	m, _ = update(m, tasksMsg{tasks: []task.Task{
		{Slug: "alpha", Status: task.StatusIdle},
		{Slug: "bravo", Status: task.StatusWaiting},
		{Slug: "charlie", Status: task.StatusRunning, Repos: []task.RepoState{{Name: "api", Err: errors.New("unreadable")}}},
		{Slug: "delta", Status: task.StatusIdle, File: &task.File{SuggestedName: "renamed"}},
	}})
	m.selected = "alpha"

	for _, want := range []string{"charlie", "delta", "charlie"} {
		m, _ = update(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("a")})
		if m.selected != want {
			t.Fatalf("selected = %q, want %q", m.selected, want)
		}
	}
}

func TestJumpToNextFlaggedWithNoneSaysWhy(t *testing.T) {
	m := newTestModel(nilReconcile)
	m, _ = update(m, tasksMsg{tasks: []task.Task{
		{Slug: "alpha", Status: task.StatusIdle},
		{Slug: "bravo", Status: task.StatusWaiting},
	}})
	m.selected = "alpha"

	m, _ = update(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("a")})

	if m.selected != "alpha" {
		t.Errorf("selected = %q, want alpha: a must stay put with nothing flagged", m.selected)
	}
	if m.message != "no flagged tasks" {
		t.Errorf("message = %q, want an explanation in the footer", m.message)
	}
}

func TestTopAndBottomJumpToListEnds(t *testing.T) {
	m := newTestModel(nilReconcile)
	m, _ = update(m, tasksMsg{tasks: manyTasks(5)})
	m.selected = "t2"

	m, _ = update(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("G")})
	if m.selected != "t4" {
		t.Errorf("selected = %q, want t4 after G", m.selected)
	}

	m, _ = update(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("g")})
	if m.selected != "t0" {
		t.Errorf("selected = %q, want t0 after g", m.selected)
	}
}

// R forces a poll, and a second R while one is in flight does not stack.
func TestRefreshForcesAPoll(t *testing.T) {
	var count int32
	reconcile := func(context.Context) ([]task.Task, error) {
		atomic.AddInt32(&count, 1)
		return []task.Task{}, nil
	}
	m := newTestModel(reconcile)

	m, cmd := update(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("R")})
	if !m.inFlight {
		t.Fatal("R did not mark a reconcile in flight")
	}
	runCmd(cmd)
	if got := atomic.LoadInt32(&count); got != 1 {
		t.Fatalf("reconcile ran %d times, want 1", got)
	}

	_, cmd2 := update(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("R")})
	if cmd2 != nil {
		t.Error("R while a poll and a rescan are in flight returned a command; want nil")
	}
	if got := atomic.LoadInt32(&count); got != 1 {
		t.Fatalf("reconcile ran %d times while already in flight, want still 1", got)
	}
}

// Neither a resize nor a reconcile resets the preview toggle.
func TestPreviewToggleSurvivesResize(t *testing.T) {
	m := newTestModel(nilReconcile)
	m, _ = update(m, tasksMsg{tasks: manyTasks(5)})
	m, _ = update(m, tea.WindowSizeMsg{Width: 80, Height: 40})
	if !m.layout.ShowPreview {
		t.Fatal("setup assumption: preview should show on a tall terminal before toggling")
	}

	m, _ = update(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("p")})
	if m.layout.ShowPreview {
		t.Fatal("p did not hide the preview")
	}

	m, _ = update(m, tea.WindowSizeMsg{Width: 100, Height: 45})
	if m.layout.ShowPreview {
		t.Error("preview reappeared after a resize; the manual toggle must survive it")
	}

	m, _ = update(m, tasksMsg{tasks: manyTasks(6)})
	if m.layout.ShowPreview {
		t.Error("preview reappeared after a reconcile; setTasks must not reset the toggle")
	}
}

// Opening the filter clears a stale message, so a filter matching nothing shows only "no tasks
// match".
func TestFilterActivationClearsAStaleMessage(t *testing.T) {
	m := newTestModel(nilReconcile)
	m, _ = update(m, tasksMsg{tasks: []task.Task{{Slug: "alpha", Status: task.StatusSetup, Provisioning: true}}})
	m, _ = update(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("u")})
	if m.message != "setup is already running" {
		t.Fatalf("setup assumption: message = %q, want \"setup is already running\"", m.message)
	}

	m, _ = update(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("/")})
	if m.message != "" {
		t.Errorf("message = %q, want cleared the moment the filter activates", m.message)
	}

	m, _ = update(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("zzz")})
	got := m.View()
	if !strings.Contains(got, `no tasks match "zzz"`) {
		t.Errorf("view does not explain the empty filtered list:\n%s", got)
	}
	if strings.Contains(got, "setup is already running") {
		t.Errorf("view still carries the stale gating message underneath the filter:\n%s", got)
	}
}

func TestHelpActivationClearsAStaleMessage(t *testing.T) {
	m := newTestModel(nilReconcile)
	m, _ = update(m, tasksMsg{tasks: []task.Task{{Slug: "alpha", Status: task.StatusSetup, Provisioning: true}}})
	m, _ = update(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("u")})
	if m.message != "setup is already running" {
		t.Fatalf("setup assumption: message = %q, want \"setup is already running\"", m.message)
	}

	m, _ = update(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("?")})
	if m.message != "" {
		t.Errorf("message = %q, want cleared the moment help opens", m.message)
	}

	m, _ = update(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("?")})
	if strings.Contains(m.View(), "setup is already running") {
		t.Errorf("stale message reappeared after returning from help:\n%s", m.View())
	}
}

// Moving the cursor clears a stale message, since the old row's reason would read as the new
// row's.
func TestCursorMoveClearsAStaleMessage(t *testing.T) {
	m := newTestModel(nilReconcile)
	m, _ = update(m, tasksMsg{tasks: []task.Task{
		{Slug: "alpha", Status: task.StatusSetup, Provisioning: true},
		{Slug: "bravo", Status: task.StatusRunning},
	}})
	m, _ = update(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("u")})
	if m.message != "setup is already running" {
		t.Fatalf("setup assumption: message = %q, want \"setup is already running\"", m.message)
	}

	m, _ = update(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("j")})

	if m.message != "" {
		t.Errorf("message = %q, want cleared once the cursor moved off the row it described", m.message)
	}
	if strings.Contains(m.View(), "setup is already running") {
		t.Errorf("view still carries the stale message after moving to a different row:\n%s", m.View())
	}
}

// A reconcile that keeps the selection keeps the message.
func TestCursorMoveToTheSameTaskKeepsTheMessage(t *testing.T) {
	m := newTestModel(nilReconcile)
	m, _ = update(m, tasksMsg{tasks: []task.Task{{Slug: "alpha", Status: task.StatusSetup, Provisioning: true}}})
	m, _ = update(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("u")})
	if m.message != "setup is already running" {
		t.Fatalf("setup assumption: message = %q, want \"setup is already running\"", m.message)
	}

	m, _ = update(m, tasksMsg{tasks: []task.Task{{Slug: "alpha", Status: task.StatusSetup, Provisioning: true}}})

	if m.message != "setup is already running" {
		t.Errorf("message = %q, want kept: the selection did not actually change", m.message)
	}
}

// Every action key types into the filter while filtering.
func TestFilterInputSwallowsActionKeys(t *testing.T) {
	m := newTestModel(nilReconcile)
	m, _ = update(m, tasksMsg{tasks: []task.Task{
		{Slug: "alpha", Status: task.StatusRunning},
		{Slug: "bravo", Status: task.StatusStopped},
	}})

	m, _ = update(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("/")})
	if !m.filtering {
		t.Fatal("/ did not activate the filter")
	}

	actionRunes := []rune{'k', 'j', 'g', 'G', 'w', 'f', 'p', 'd', 'S', 's', 'r', 'x', 'R', 'n', 'q', '?'}
	selectedBefore, screenBefore := m.selected, m.screen

	for _, r := range actionRunes {
		var cmd tea.Cmd
		m, cmd = update(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
		if cmd != nil {
			t.Errorf("key %q returned a command while filtering; want nil (no action dispatched)", r)
		}
	}

	if want := string(actionRunes); m.filter != want {
		t.Errorf("filter = %q, want %q: every action key should have typed instead of firing", m.filter, want)
	}
	if m.selected != selectedBefore {
		t.Errorf("selected changed to %q while filtering; action keys must not navigate", m.selected)
	}
	if m.screen != screenBefore {
		t.Errorf("screen changed to %v while filtering; action keys must not open anything", m.screen)
	}
	if !m.filtering {
		t.Error("filtering turned off unexpectedly")
	}
}

func TestEscClearsFilterThenDoesNothing(t *testing.T) {
	m := newTestModel(nilReconcile)
	m, _ = update(m, tasksMsg{tasks: []task.Task{{Slug: "alpha", Status: task.StatusIdle}}})

	m, _ = update(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("/")})
	m, _ = update(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("al")})
	if m.filter != "al" {
		t.Fatalf("filter = %q, want \"al\"", m.filter)
	}

	m, _ = update(m, tea.KeyMsg{Type: tea.KeyEsc})
	if m.filtering || m.filter != "" {
		t.Fatalf("esc did not clear the filter: filtering=%v filter=%q", m.filtering, m.filter)
	}

	screenBefore, filterBefore, filteringBefore, selectedBefore := m.screen, m.filter, m.filtering, m.selected
	m, cmd := update(m, tea.KeyMsg{Type: tea.KeyEsc})
	if cmd != nil {
		t.Error("second esc returned a command")
	}
	if m.screen != screenBefore || m.filter != filterBefore || m.filtering != filteringBefore || m.selected != selectedBefore {
		t.Errorf("second esc changed the model: screen=%v filter=%q filtering=%v selected=%q",
			m.screen, m.filter, m.filtering, m.selected)
	}
}

// Esc clears a filter committed with enter, since once enter stops capturing only the dashboard
// can clear it.
func TestEscClearsAFilterCommittedWithEnter(t *testing.T) {
	m := newTestModel(nilReconcile)
	m, _ = update(m, tasksMsg{tasks: []task.Task{
		{Slug: "alpha", Status: task.StatusIdle},
		{Slug: "bravo", Status: task.StatusIdle},
	}})

	m, _ = update(m, runeMsg("/"))
	m, _ = update(m, runeMsg("al"))
	m, _ = update(m, enterMsg())
	if m.filtering || m.filter != "al" {
		t.Fatalf("setup: enter should keep the filter and stop capturing, got filtering=%v filter=%q", m.filtering, m.filter)
	}

	m, _ = update(m, escMsg())
	if m.filter != "" {
		t.Errorf("filter = %q after esc on the dashboard, want it cleared", m.filter)
	}
	if got := len(m.filteredTasks()); got != 2 {
		t.Errorf("filtered tasks = %d after esc, want every row back", got)
	}
}

// Quit closes the preview stream first; batched, quit would win and leave pipe-pane writing to a
// fifo nobody reads.
func TestQuitClosesThePreviewStreamBeforeQuitting(t *testing.T) {
	stream := newFakeStream(preview.Live)
	m := newTestModel(nilReconcile)
	m.preview.stream = stream

	_, cmd := update(m, runeMsg("q"))
	if cmd == nil {
		t.Fatal("q returned no command")
	}
	msg := cmd()

	if !stream.wasClosed() {
		t.Error("q returned its quit without closing the stream first")
	}
	if _, ok := msg.(tea.QuitMsg); !ok {
		t.Fatalf("q produced %T, want the quit from the same command that closed the stream", msg)
	}
}

// The rerun setup key reruns every repo of the selected task, and the row spins until the result
// lands.
func TestRerunSetupKeyRerunsEveryRepoOfTheSelectedTask(t *testing.T) {
	m := newTestModel(nilReconcile)
	tk := task.Task{Slug: "alpha", Status: task.StatusIdle, File: &task.File{Slug: "alpha"}}
	m, _ = update(m, tasksMsg{tasks: []task.Task{tk}})

	m, cmd := update(m, runeMsg("u"))
	if cmd == nil {
		t.Fatal("u returned no command, want a setup rerun")
	}
	if !m.setupRuns["alpha"] {
		t.Error("u did not record the rerun in flight")
	}
	if row := m.rowView(tk); !strings.Contains(row, m.spinnerGlyph()+" setup") {
		t.Errorf("row does not spin while setup reruns:\n%s", row)
	}

	var done setupRerunDoneMsg
	for _, msg := range runCmd(cmd) {
		if d, ok := msg.(setupRerunDoneMsg); ok {
			done = d
		}
	}
	if done.slug != "alpha" || done.repoFilter != "" {
		t.Fatalf("rerun asked for slug %q filter %q, want alpha and every repo", done.slug, done.repoFilter)
	}
	m, _ = update(m, done)
	if m.setupRuns["alpha"] {
		t.Error("the in-flight guard is still set after the rerun finished")
	}
	if !strings.Contains(m.message, "alpha") {
		t.Errorf("message = %q, want the rerun's result for alpha", m.message)
	}
}

// The rerun setup key refuses while setup runs, so no second run starts in the same worktree.
func TestRerunSetupKeyRefusesWhileSetupRuns(t *testing.T) {
	m := newTestModel(nilReconcile)
	m, _ = update(m, tasksMsg{tasks: []task.Task{{Slug: "alpha", Status: task.StatusSetup, Provisioning: true, File: &task.File{Slug: "alpha"}}}})

	m, cmd := update(m, runeMsg("u"))
	if cmd != nil {
		t.Error("u on a row in setup returned a command, want it refused")
	}
	if m.message != "setup is already running" {
		t.Errorf("message = %q, want the refusal", m.message)
	}
}

// A failed rerun names the repo and points at the setup log key.
func TestSetupRerunResultNamesTheFailedRepo(t *testing.T) {
	m := newTestModel(nilReconcile)
	m, _ = update(m, tasksMsg{tasks: []task.Task{{Slug: "alpha", Status: task.StatusIdle}}})
	m.setupRuns["alpha"] = true

	f := failedSetupTask("pnpm install").File
	m, _ = update(m, setupRerunDoneMsg{slug: "alpha", file: f})
	for _, want := range []string{"setup failed for alpha in shared", `"pnpm install" exited 1`, "press S"} {
		if !strings.Contains(m.message, want) {
			t.Errorf("message = %q, want it to contain %q", m.message, want)
		}
	}
}

// Enter, unlike esc, keeps the filter text and stops capturing.
func TestFilterEnterKeepsTextAndStopsCapturing(t *testing.T) {
	m := newTestModel(nilReconcile)
	m, _ = update(m, tasksMsg{tasks: []task.Task{
		{Slug: "alpha", Status: task.StatusIdle},
		{Slug: "bravo", Status: task.StatusIdle},
	}})

	m, _ = update(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("/")})
	m, _ = update(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("al")})
	m, _ = update(m, tea.KeyMsg{Type: tea.KeyEnter})

	if m.filtering {
		t.Error("enter did not stop capturing keys")
	}
	if m.filter != "al" {
		t.Errorf("filter = %q, want \"al\" kept after enter", m.filter)
	}
}

// The filter leaves layout heights alone, since layout uses the full task count.
func TestFilterDoesNotChangeLayoutHeights(t *testing.T) {
	m := newTestModel(nilReconcile)
	m, _ = update(m, tea.WindowSizeMsg{Width: 80, Height: 30})
	m, _ = update(m, tasksMsg{tasks: manyTasks(20)})
	before := m.layout

	m, _ = update(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("/")})
	m, _ = update(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("9")})

	if got := len(m.filteredTasks()); got != 2 {
		t.Fatalf("setup assumption: filter %q should match 2 of manyTasks(20) (t9, t19), got %d", m.filter, got)
	}
	if diff := cmp.Diff(before, m.layout); diff != "" {
		t.Errorf("layout changed while filtering (-before +after):\n%s", diff)
	}
}

// A poll mid-search does not resize the regions.
func TestFilterLayoutSurvivesAReconcile(t *testing.T) {
	m := newTestModel(nilReconcile)
	m, _ = update(m, tea.WindowSizeMsg{Width: 80, Height: 30})
	m, _ = update(m, tasksMsg{tasks: manyTasks(20)})
	before := m.layout

	m, _ = update(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("/")})
	m, _ = update(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("9")})
	m, _ = update(m, tasksMsg{tasks: manyTasks(20)})

	if before != m.layout {
		t.Errorf("layout changed after a reconcile while filtering: before=%+v after=%+v", before, m.layout)
	}
}

func TestFilterHidingSelectionLandsOnFirstVisibleRow(t *testing.T) {
	m := newTestModel(nilReconcile)
	m, _ = update(m, tasksMsg{tasks: []task.Task{
		{Slug: "alpha", Status: task.StatusIdle},
		{Slug: "bravo", Status: task.StatusIdle},
		{Slug: "charlie", Status: task.StatusIdle},
	}})
	m.selected = "bravo"

	m, _ = update(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("/")})
	m, _ = update(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("ch")})

	if got := len(m.filteredTasks()); got != 1 {
		t.Fatalf("setup assumption: \"ch\" should match only charlie, got %d", got)
	}
	if m.selected != "charlie" {
		t.Errorf("selected = %q, want charlie (the first visible row)", m.selected)
	}
}

func TestFilterMatchingNothingKeepsSelectionForWhenItClears(t *testing.T) {
	m := newTestModel(nilReconcile)
	m, _ = update(m, tasksMsg{tasks: []task.Task{
		{Slug: "alpha", Status: task.StatusIdle},
		{Slug: "bravo", Status: task.StatusIdle},
	}})
	m.selected = "bravo"

	m, _ = update(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("/")})
	m, _ = update(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("zzz")})
	if got := len(m.filteredTasks()); got != 0 {
		t.Fatalf("setup assumption: \"zzz\" should match nothing, got %d", got)
	}
	if m.selected != "bravo" {
		t.Errorf("selected = %q, want bravo kept while nothing matches", m.selected)
	}

	m, _ = update(m, tea.KeyMsg{Type: tea.KeyEsc})
	if m.selected != "bravo" {
		t.Errorf("selected = %q, want bravo restored once the filter clears", m.selected)
	}
}

// reposFor builds n repos, each with one staged file so none read "clean".
func reposFor(n int) []task.RepoState {
	repos := make([]task.RepoState, n)
	for i := range repos {
		repos[i] = task.RepoState{
			Name:   fmt.Sprintf("repo%d", i),
			Status: git.Status{Staged: i + 1},
		}
	}
	return repos
}

// An expanded row shows a "v " cursor to tell it from a selected one.
func TestExpandedRowShowsVCursorGlyph(t *testing.T) {
	m := newTestModel(nilReconcile)
	m, _ = update(m, tasksMsg{tasks: []task.Task{
		{Slug: "alpha", Status: task.StatusRunning, Repos: reposFor(1)},
	}})

	if row := ansi.Strip(m.rowView(m.tasks[0])); !strings.HasPrefix(row, "> ") {
		t.Fatalf("setup assumption: selected but not expanded should show \"> \": %q", row)
	}

	m, _ = update(m, tea.KeyMsg{Type: tea.KeyTab})

	if row := ansi.Strip(m.rowView(m.tasks[0])); !strings.HasPrefix(row, "v ") {
		t.Errorf("expanded row does not show the v cursor glyph in place of \"> \": %q", row)
	}
}

// Expanding toggles the detail lines without disturbing other rows.
func TestExpandTogglesDetailLines(t *testing.T) {
	m := newTestModel(nilReconcile)
	m, _ = update(m, tasksMsg{tasks: []task.Task{
		{Slug: "alpha", Status: task.StatusRunning, Repos: reposFor(2)},
		{Slug: "bravo", Status: task.StatusIdle},
	}})
	m.selected = "alpha"

	before := m.View()
	if strings.Contains(before, "repo0") {
		t.Fatalf("setup assumption: detail not yet shown:\n%s", before)
	}

	m, _ = update(m, tea.KeyMsg{Type: tea.KeyTab})
	if !m.expanded {
		t.Fatal("tab did not expand the selected row")
	}
	got := m.View()
	if !strings.Contains(got, "repo0") || !strings.Contains(got, "repo1") {
		t.Errorf("view does not show both repo detail lines:\n%s", got)
	}
	if !strings.Contains(got, "bravo") {
		t.Errorf("view lost the other row while expanded:\n%s", got)
	}

	m, _ = update(m, tea.KeyMsg{Type: tea.KeyTab})
	if m.expanded {
		t.Fatal("second tab did not collapse the row")
	}
	if strings.Contains(m.View(), "repo0") {
		t.Errorf("detail still shown after collapsing:\n%s", m.View())
	}
}

func TestExpandSingleRepoTask(t *testing.T) {
	m := newTestModel(nilReconcile)
	m, _ = update(m, tasksMsg{tasks: []task.Task{
		{Slug: "alpha", Status: task.StatusRunning, Repos: reposFor(1)},
	}})

	m, _ = update(m, tea.KeyMsg{Type: tea.KeyTab})

	_, _, detail, more := m.renderWindow()
	if len(detail) != 1 {
		t.Fatalf("detail = %d lines, want exactly 1", len(detail))
	}
	if more != 0 {
		t.Errorf("more = %d, want 0: nothing was truncated", more)
	}
	if !strings.Contains(m.View(), "repo0") {
		t.Errorf("view does not show the single repo's detail line:\n%s", m.View())
	}
}

// With more repos than the window holds, the cursor row stays, one row goes to "+N more", and the
// total never exceeds ListRows.
func TestExpandRepoCountExceedsWindow(t *testing.T) {
	m := newTestModel(nilReconcile)
	m, _ = update(m, tasksMsg{tasks: []task.Task{
		{Slug: "alpha", Status: task.StatusRunning, Repos: reposFor(10)},
	}})
	// ListRows 5: a 3-row task window plus the thin rule and column header.
	m.layout = screenLayout{ListRows: 5}

	m, _ = update(m, tea.KeyMsg{Type: tea.KeyTab})

	visible, _, detail, more := m.renderWindow()
	markerLine := 0
	if more > 0 {
		markerLine = 1
	}
	total := len(visible) + len(detail) + markerLine
	if total != 3 {
		t.Fatalf("rendered %d lines (1 row + %d detail + %d marker), want exactly taskRowBudget (3)", total, len(detail), markerLine)
	}
	if len(visible) != 1 || visible[0].Slug != "alpha" {
		t.Errorf("the cursor's own row was dropped to make room: visible = %v", visible)
	}
	if len(detail) != 1 {
		t.Errorf("detail = %d lines, want 1 (the row and the marker take the other two)", len(detail))
	}
	if more != 9 {
		t.Errorf("more = %d, want 9 (10 repos, 1 shown)", more)
	}
	if !strings.Contains(m.View(), "+9 more") {
		t.Errorf("view does not show the truncation marker:\n%s", m.View())
	}
}

// Rows above the cursor scroll out so its detail fits below it.
func TestExpandWhileCursorOnLastVisibleRow(t *testing.T) {
	m := newTestModel(nilReconcile)
	tasks := manyTasks(6)
	tasks[2].Repos = reposFor(2) // t2
	m, _ = update(m, tasksMsg{tasks: tasks})
	// A 3-row task window plus the thin rule and column header.
	m.layout = screenLayout{ListRows: 5}

	m.moveCursor(1) // t1
	m.moveCursor(1) // t2, the window's last row (window is still t0,t1,t2)
	if diff := cmp.Diff([]string{"t0", "t1", "t2"}, visibleSlugs(m)); diff != "" {
		t.Fatalf("setup assumption, window before expanding (-want +got):\n%s", diff)
	}

	m, _ = update(m, tea.KeyMsg{Type: tea.KeyTab})

	visible, offset, detail, more := m.renderWindow()
	if diff := cmp.Diff([]string{"t2"}, slugOrder(visible)); diff != "" {
		t.Errorf("window did not scroll to keep the cursor's row and its detail visible (-want +got):\n%s", diff)
	}
	if offset != 2 {
		t.Errorf("offset = %d, want 2 (t0 and t1 pushed out, farthest from the cursor)", offset)
	}
	if len(detail) != 2 {
		t.Fatalf("detail = %d lines, want 2", len(detail))
	}
	if more != 0 {
		t.Errorf("more = %d, want 0: both repos fit, nothing truncated", more)
	}
	if len(visible)+len(detail) != 3 {
		t.Errorf("rendered %d lines, want exactly taskRowBudget (3)", len(visible)+len(detail))
	}
}

// With generous slack exactly the repo count shows, since avail must cap at len(repos) or the
// slice goes out of range.
func TestExpandUnderGenerousSlackShowsExactlyTheRepoCount(t *testing.T) {
	m := newTestModel(nilReconcile)
	m, _ = update(m, tasksMsg{tasks: []task.Task{
		{Slug: "alpha", Status: task.StatusRunning, Repos: reposFor(2)},
	}})
	m.layout = screenLayout{ListRows: 10} // far more slack than the 2 repos need

	m, _ = update(m, tea.KeyMsg{Type: tea.KeyTab})

	_, _, detail, more := m.renderWindow()
	if len(detail) != 2 {
		t.Fatalf("detail = %d lines, want exactly 2", len(detail))
	}
	if more != 0 {
		t.Errorf("more = %d, want 0: nothing was truncated", more)
	}
	if !strings.Contains(m.View(), "repo1") {
		t.Errorf("view does not show the second repo's detail line:\n%s", m.View())
	}
}

// Rows below the cursor go before rows above it.
func TestExpandDropsRowsAfterTheCursorFirst(t *testing.T) {
	m := newTestModel(nilReconcile)
	tasks := manyTasks(6)
	tasks[3].Repos = reposFor(1) // t3
	m, _ = update(m, tasksMsg{tasks: tasks})
	// A 5-row task window plus the thin rule and column header.
	m.layout = screenLayout{ListRows: 7}
	m.listOffset = 1
	m.selected = "t3"

	visibleBefore, offsetBefore, _, _ := m.renderWindow()
	if diff := cmp.Diff([]string{"t1", "t2", "t3", "t4", "t5"}, slugOrder(visibleBefore)); diff != "" {
		t.Fatalf("setup assumption, window before expanding (-want +got):\n%s", diff)
	}
	if offsetBefore != 1 {
		t.Fatalf("setup assumption: offset = %d, want 1", offsetBefore)
	}

	m, _ = update(m, tea.KeyMsg{Type: tea.KeyTab})

	visible, offset, detail, more := m.renderWindow()
	if diff := cmp.Diff([]string{"t1", "t2", "t3", "t4"}, slugOrder(visible)); diff != "" {
		t.Errorf("rows after the cursor should be pushed out first (-want +got):\n%s", diff)
	}
	if offset != 1 {
		t.Errorf("offset = %d, want 1: nothing before the cursor should move while room remains after it", offset)
	}
	if len(detail) != 1 {
		t.Fatalf("detail = %d lines, want 1", len(detail))
	}
	if more != 0 {
		t.Errorf("more = %d, want 0: the one repo fits, nothing truncated", more)
	}
}

// Moving the cursor collapses the row, since expansion belongs to the selection, not the task.
func TestExpandCollapsesOnCursorMove(t *testing.T) {
	m := newTestModel(nilReconcile)
	m, _ = update(m, tasksMsg{tasks: []task.Task{
		{Slug: "alpha", Status: task.StatusRunning, Repos: reposFor(2)},
		{Slug: "bravo", Status: task.StatusIdle},
	}})
	m.selected = "alpha"
	m, _ = update(m, tea.KeyMsg{Type: tea.KeyTab})
	if !m.expanded {
		t.Fatal("setup assumption: tab should have expanded alpha")
	}

	m, _ = update(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("j")})

	if m.expanded {
		t.Error("expanded is still true after moving to a different row")
	}
	if strings.Contains(m.View(), "repo0") {
		t.Errorf("detail lines still rendered after the cursor moved away:\n%s", m.View())
	}
}

// When no repo line fits, the marker still counts every repo as more.
func TestExpandMarkerWhenNoRepoLineFits(t *testing.T) {
	m := newTestModel(nilReconcile)
	m, _ = update(m, tasksMsg{tasks: []task.Task{
		{Slug: "alpha", Status: task.StatusRunning, Repos: reposFor(5)},
	}})
	// ListRows 4: taskRowBudget 2, the row plus one line.
	m.layout = screenLayout{ListRows: 4}

	m, _ = update(m, tea.KeyMsg{Type: tea.KeyTab})

	visible, _, detail, more := m.renderWindow()
	if len(detail) != 0 {
		t.Errorf("detail = %d lines, want 0: no room for even one repo line", len(detail))
	}
	if more != 5 {
		t.Errorf("more = %d, want 5: every repo is unshown", more)
	}
	if len(visible)+len(detail)+1 != 2 {
		t.Errorf("rendered %d lines (row + detail + marker), want exactly taskRowBudget (2)", len(visible)+len(detail)+1)
	}
	got := m.View()
	if !strings.Contains(got, "+5 more") {
		t.Errorf("view does not show the marker:\n%s", got)
	}
	if strings.Contains(got, "repo0") {
		t.Errorf("view shows a repo detail line where none should fit:\n%s", got)
	}
}

// With no slack, neither the detail nor the marker shows.
func TestExpandNoRoomEvenForTheMarker(t *testing.T) {
	m := newTestModel(nilReconcile)
	m, _ = update(m, tasksMsg{tasks: []task.Task{
		{Slug: "alpha", Status: task.StatusRunning, Repos: reposFor(5)},
	}})
	// ListRows 3: taskRowBudget 1, the cursor's row only.
	m.layout = screenLayout{ListRows: 3}

	m, _ = update(m, tea.KeyMsg{Type: tea.KeyTab})

	visible, _, detail, more := m.renderWindow()
	if len(detail) != 0 || more != 0 {
		t.Errorf("detail = %d, more = %d, want 0 and 0: no room for either", len(detail), more)
	}
	if len(visible) != 1 {
		t.Errorf("visible = %d rows, want 1: the cursor's own row is never dropped", len(visible))
	}
	if strings.Contains(m.View(), "more") {
		t.Errorf("view shows a marker that does not fit the row budget:\n%s", m.View())
	}
}

// Expanding only shares rows and never changes the budget.
func TestExpandDoesNotChangeListRows(t *testing.T) {
	m := newTestModel(nilReconcile)
	m, _ = update(m, tea.WindowSizeMsg{Width: 80, Height: 30})
	m, _ = update(m, tasksMsg{tasks: []task.Task{
		{Slug: "alpha", Status: task.StatusRunning, Repos: reposFor(3)},
	}})
	before := m.layout

	m, _ = update(m, tea.KeyMsg{Type: tea.KeyTab})

	if diff := cmp.Diff(before, m.layout); diff != "" {
		t.Errorf("layout changed while expanding (-before +after):\n%s", diff)
	}
}

func TestAltRunesDoNotTypeIntoTheFilter(t *testing.T) {
	m := newTestModel(nilReconcile)
	m, _ = update(m, tasksMsg{tasks: []task.Task{{Slug: "alpha", Status: task.StatusIdle}}})
	m, _ = update(m, runeMsg("/"))

	m, _ = update(m, altRuneMsg("t"))
	if m.filter != "" {
		t.Errorf("filter = %q after alt+t, want it unchanged", m.filter)
	}
	m, _ = update(m, runeMsg("t"))
	if m.filter != "t" {
		t.Errorf("filter = %q after a plain t, want %q", m.filter, "t")
	}
}

// The dashboard has no shell key; terminal_key's popup is the only way to a shell.
func TestDashboardHasNoShellKey(t *testing.T) {
	m := newTestModel(nilReconcile)
	m.color = false
	m, _ = update(m, tasksMsg{tasks: []task.Task{{Slug: "alpha", Status: task.StatusIdle}}})

	m, cmd := update(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'t'}})

	if cmd != nil {
		t.Error("t returned a command, want nil since the dashboard has no shell key")
	}
	if m.message != "" {
		t.Errorf("message = %q after t, want empty", m.message)
	}
	if menu := m.keyMenu(); strings.Contains(menu, "shell") {
		t.Errorf("menu = %q, want no shell entry", menu)
	}
}
