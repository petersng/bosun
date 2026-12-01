package tui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/petersng/bosun/internal/config"
	"github.com/petersng/bosun/internal/events"
	"github.com/petersng/bosun/internal/git"
	"github.com/petersng/bosun/internal/paths"
	"github.com/petersng/bosun/internal/task"
	"github.com/petersng/bosun/internal/testutil"
	"github.com/petersng/bosun/internal/tmux"
)

// openConfirm presses x on tk, returning the model on screenConfirm.
func openConfirm(t *testing.T, tk task.Task) Model {
	t.Helper()
	return openConfirmOn(t, newTestModel(nilReconcile), tk)
}

// openConfirmOn is openConfirm on a model wired to real task deps.
func openConfirmOn(t *testing.T, m Model, tk task.Task) Model {
	t.Helper()
	m, _ = update(m, tasksMsg{tasks: []task.Task{tk}})
	m, _ = update(m, runeMsg("x"))
	if m.screen != screenConfirm {
		t.Fatalf("screen = %v, want screenConfirm", m.screen)
	}
	return m
}

// removeFixture creates a real two-repo task, so the modal's keys drive the
// real task.Remove.
func removeFixture(t *testing.T) (Model, task.Deps, *task.File) {
	t.Helper()
	root := t.TempDir()
	var repos []config.Repo
	for _, name := range []string{"backend", "shared"} {
		dir := filepath.Join(root, name)
		testutil.NewGitRepo(t, dir, map[string]string{"go.mod": "module x\n"})
		repos = append(repos, config.Repo{Name: name, Path: dir, Declared: true})
	}
	cfg := testConfig()
	cfg.BranchPrefix, cfg.DefaultBase, cfg.DefaultAgent = "you/", "main", "claude"
	cfg.Repos = repos
	cfg.Workspaces = []config.Workspace{{Name: "app", Repos: []string{"backend", "shared"}, Primary: "backend"}}
	cfg.Agents = map[string]config.Agent{"claude": {Cmd: "true"}}

	deps := task.Deps{
		Runner:   testutil.GitRunner(),
		Cfg:      cfg,
		Paths:    paths.Paths{Worktrees: filepath.Join(root, "worktrees")},
		Events:   events.New(filepath.Join(root, "events.jsonl"), 1<<20, time.Now),
		Now:      time.Now,
		LookPath: lookPathFound,
	}
	f, err := task.Create(context.Background(), deps, task.CreateRequest{
		Workspace: "app", Slug: "email", SkipSetup: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	m := New(Deps{Task: deps, Reconcile: nilReconcile, ReconcileStatus: nilReconcile})
	return m, deps, f
}

// openRemoveConfirm shows f's gathered task on the dashboard and presses x.
func openRemoveConfirm(t *testing.T, m Model, deps task.Deps, f *task.File) Model {
	t.Helper()
	states, _ := task.Gather(context.Background(), deps, f)
	return openConfirmOn(t, m, task.Task{Slug: f.Slug, Status: task.StatusIdle, File: f, Repos: states})
}

// writeIn writes one file into dir, as an agent's edit would.
func writeIn(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// branchLives reports whether branch still exists in repoPath.
func branchLives(t *testing.T, deps task.Deps, repoPath, branch string) bool {
	t.Helper()
	exists, err := git.BranchExists(context.Background(), deps.Runner, repoPath, branch)
	if err != nil {
		t.Fatal(err)
	}
	return exists
}

// gone reports whether path no longer exists.
func gone(t *testing.T, path string) bool {
	t.Helper()
	_, err := os.Stat(path)
	return os.IsNotExist(err)
}

// runRemoval runs a removal command, returning the model just after
// handleRemovalDone and before the refresh repaints the footer.
func runRemoval(t *testing.T, m Model, cmd tea.Cmd) Model {
	t.Helper()
	var done []removalDoneMsg
	for _, msg := range runCmd(cmd) {
		if d, ok := msg.(removalDoneMsg); ok {
			done = append(done, d)
		}
	}
	if len(done) != 1 {
		t.Fatalf("the removal produced %d results, want exactly 1", len(done))
	}
	m, _ = update(m, done[0])
	return m
}

// confirmKey presses a confirming key and drives its recheck, returning the
// removal command, or nil when the modal refused.
func confirmKey(t *testing.T, m Model, k string) (Model, tea.Cmd) {
	t.Helper()
	m, cmd := update(m, runeMsg(k))
	var out tea.Cmd
	for _, msg := range runCmd(cmd) {
		if _, ok := msg.(confirmRegatheredMsg); ok {
			m, out = update(m, msg)
		}
	}
	return m, out
}

// The popup lists the repos, the branch's fate and the session.
func TestConfirmListsWorktreesAndBranchFate(t *testing.T) {
	tk := task.Task{
		Slug:   "email-notifications",
		Status: task.StatusIdle,
		File:   &task.File{Slug: "email-notifications", Branch: "you/email-notifications"},
		Repos: []task.RepoState{
			{Name: "acme-api", Status: git.Status{}},
			{Name: "acme-shared", Status: git.Status{}},
		},
	}
	m := openConfirm(t, tk)

	view := m.View()
	for _, want := range []string{
		"acme-api", "acme-shared", "clean - nothing unpushed",
		"deletes 2 worktrees and the task directory",
		"keeps branch you/email-notifications",
		"kills sessions bosun/email-notifications and bosun/email-notifications/shell",
		"y remove", "shift-B remove and delete branch", "esc cancel",
	} {
		if !strings.Contains(view, want) {
			t.Errorf("confirm view missing %q:\n%s", want, view)
		}
	}
}

func TestConfirmBlockedNamesTheRepoAndOffersDiff(t *testing.T) {
	tk := task.Task{
		Slug:   "email-notifications",
		Status: task.StatusIdle,
		File: &task.File{
			Slug: "email-notifications", Branch: "you/email-notifications", Base: "main",
			Repos: []task.RepoRef{{Name: "acme-shared", Worktree: "/w/acme-shared"}},
		},
		Repos: []task.RepoState{
			{Name: "acme-shared", Status: git.Status{Staged: 2, AheadBase: 1}},
		},
	}
	m := openConfirm(t, tk)

	view := m.View()
	for _, want := range []string{"blocked by acme-shared", "d review diff", "shift-F force", "esc cancel"} {
		if !strings.Contains(view, want) {
			t.Errorf("confirm view missing %q:\n%s", want, view)
		}
	}

	m, _ = update(m, runeMsg("d"))
	if m.screen != screenDiff {
		t.Fatalf("screen = %v, want screenDiff after d on a blocked repo", m.screen)
	}
}

// An unreadable repo blocks removal by name and never reads as "clean".
func TestConfirmRendersUnreadableRepoAsUnknownNotClean(t *testing.T) {
	tk := task.Task{
		Slug:   "alpha",
		Status: task.StatusIdle,
		File:   &task.File{Slug: "alpha", Branch: "you/alpha"},
		Repos: []task.RepoState{
			{Name: "backend", Status: git.Status{}},
			{Name: "shared", Err: errors.New("exit 128: dubious ownership")},
		},
	}
	m := openConfirm(t, tk)
	if m.confirm.blocked == nil {
		t.Fatal("blocked = nil: a repo nobody could read is not a repo known to be safe")
	}

	view := m.View()
	for _, line := range strings.Split(view, "\n") {
		if strings.Contains(line, "shared") && strings.Contains(line, "clean - nothing unpushed") {
			t.Errorf("the unreadable repo's own line rendered as a false clean: %q", line)
		}
	}
	for _, want := range []string{
		"shared", "? exit 128: dubious ownership",
		"blocked by shared", "shift-F force",
	} {
		if !strings.Contains(view, want) {
			t.Errorf("confirm view missing %q:\n%s", want, view)
		}
	}
	if strings.Contains(view, "deletes 2 worktrees") {
		t.Errorf("the modal summarized a removal it will refuse:\n%s", view)
	}
}

// Shift-F still forces past an unreadable repo, since the recheck compares error text, not
// identity.
func TestConfirmOnAnUnreadableRepoCanStillBeForced(t *testing.T) {
	tk := task.Task{
		Slug: "alpha", Status: task.StatusIdle,
		File:  &task.File{Slug: "alpha", Branch: "you/alpha"},
		Repos: []task.RepoState{{Name: "shared", Err: errors.New("exit 128: dubious ownership")}},
	}
	m := openConfirm(t, tk)
	// A fresh error value per call, as git.Stat's wrapped ExitError gives.
	m.confirm.regather = func() []task.RepoState {
		return []task.RepoState{{Name: "shared", Err: fmt.Errorf("exit 128: %s", "dubious ownership")}}
	}

	m, cmd := confirmKey(t, m, "y")
	if cmd != nil {
		t.Error("y removed a task whose repo state nobody could read")
	}
	for _, want := range []string{"shared", "dubious ownership", "shift-F"} {
		if !strings.Contains(m.confirm.note, want) {
			t.Errorf("note = %q, want it to name %q", m.confirm.note, want)
		}
	}

	if _, cmd = confirmKey(t, m, "F"); cmd == nil {
		t.Fatal("shift-F never reached the removal: the recheck called two identical gathers different")
	}
}

// Shift-F removes a task whose worktree git no longer knows, through the
// real recheck: an unreadable repo is the blocker, not a failed recheck.
func TestConfirmShiftFRemovesATaskWithAStaleWorktree(t *testing.T) {
	m, deps, f := removeFixture(t)
	shared, _ := f.Repo("shared")
	if err := git.Remove(context.Background(), deps.Runner, shared.Source, shared.Worktree, true); err != nil {
		t.Fatal(err)
	}
	// A dev server recreates its cache after the worktree is gone.
	if err := os.MkdirAll(filepath.Join(shared.Worktree, ".next"), 0o755); err != nil {
		t.Fatal(err)
	}
	m = openRemoveConfirm(t, m, deps, f)
	if m.confirm.blocked == nil {
		t.Fatal("blocked = nil: a worktree git cannot read must block a plain removal")
	}

	m, cmd := confirmKey(t, m, "F")
	if cmd == nil {
		t.Fatalf("shift-F started no removal; note = %q", m.confirm.note)
	}
	runRemoval(t, m, cmd)

	if !gone(t, filepath.Join(deps.Paths.Worktrees, "email")) {
		t.Error("the task directory survived shift-F")
	}
}

func TestConfirmYRemovesTheTaskAndKeepsTheBranch(t *testing.T) {
	m, deps, f := removeFixture(t)
	m = openRemoveConfirm(t, m, deps, f)

	m, cmd := confirmKey(t, m, "y")
	if cmd == nil {
		t.Fatal("y on a clean task started no removal")
	}
	m = runRemoval(t, m, cmd)

	if m.screen != screenDashboard {
		t.Errorf("screen = %v, want screenDashboard once the removal finishes", m.screen)
	}
	if !strings.Contains(m.message, "removed email") {
		t.Errorf("message = %q, want it to report the removal", m.message)
	}
	if !gone(t, filepath.Join(deps.Paths.Worktrees, "email")) {
		t.Error("the task directory survived y")
	}
	for _, r := range f.Repos {
		if !gone(t, r.Worktree) {
			t.Errorf("%s's worktree survived y", r.Name)
		}
		if !branchLives(t, deps, r.Source, f.Branch) {
			t.Errorf("%s's branch was deleted by y; only shift-B may delete it", r.Name)
		}
	}
}

func TestConfirmShiftBDeletesTheBranch(t *testing.T) {
	m, deps, f := removeFixture(t)
	m = openRemoveConfirm(t, m, deps, f)

	m, cmd := confirmKey(t, m, "B")
	if cmd == nil {
		t.Fatal("shift-B started no removal")
	}
	runRemoval(t, m, cmd)

	if !gone(t, filepath.Join(deps.Paths.Worktrees, "email")) {
		t.Error("the task directory survived shift-B")
	}
	for _, r := range f.Repos {
		if branchLives(t, deps, r.Source, f.Branch) {
			t.Errorf("%s still has branch %s after shift-B", r.Name, f.Branch)
		}
	}
}

func TestConfirmRefusesUncommittedWorkUntilShiftF(t *testing.T) {
	m, deps, f := removeFixture(t)
	dirty := f.Repos[1].Worktree
	writeIn(t, dirty, "dirty.txt", "uncommitted work\n")
	m = openRemoveConfirm(t, m, deps, f)
	if m.confirm.blocked == nil {
		t.Fatal("setup assumption: the modal must open blocked on the uncommitted file")
	}

	m, cmd := confirmKey(t, m, "y")
	if cmd != nil {
		t.Error("y removed a task with uncommitted work")
	}
	if !strings.Contains(m.confirm.note, "uncommitted file") {
		t.Errorf("note = %q, want the refusal to say what blocks it", m.confirm.note)
	}
	if gone(t, filepath.Join(dirty, "dirty.txt")) {
		t.Fatal("the uncommitted work was deleted by a refused y")
	}

	// shift-B is refused the same way, naming the key that gets past it.
	m, cmd = confirmKey(t, m, "B")
	if cmd != nil {
		t.Error("shift-B removed a task with uncommitted work")
	}
	for _, want := range []string{"uncommitted file", "shift-F"} {
		if !strings.Contains(m.confirm.note, want) {
			t.Errorf("note = %q, want shift-B's refusal to mention %q", m.confirm.note, want)
		}
	}

	m, cmd = confirmKey(t, m, "F")
	if cmd == nil {
		t.Fatal("shift-F did not force the removal")
	}
	m = runRemoval(t, m, cmd)
	if !gone(t, filepath.Join(deps.Paths.Worktrees, "email")) {
		t.Error("the task directory survived shift-F")
	}
}

func TestConfirmEscCancelsWithoutRemoving(t *testing.T) {
	m, deps, f := removeFixture(t)
	m = openRemoveConfirm(t, m, deps, f)

	m, cmd := update(m, escMsg())
	if cmd != nil {
		t.Errorf("esc produced %T, want it to cancel outright", cmd)
	}
	if m.screen != screenDashboard {
		t.Fatalf("screen = %v, want screenDashboard after esc", m.screen)
	}
	if m.confirm.slug != "" {
		t.Errorf("confirm slug = %q, want a cancelled modal to keep nothing", m.confirm.slug)
	}
	if gone(t, filepath.Join(deps.Paths.Worktrees, "email")) {
		t.Fatal("esc removed the task it was cancelling")
	}
	for _, r := range f.Repos {
		if gone(t, r.Worktree) {
			t.Errorf("%s's worktree was removed by esc", r.Name)
		}
	}
}

// Work written after opening blocks y.
func TestConfirmRegatherRefusesWorkWrittenWhileOpen(t *testing.T) {
	m, deps, f := removeFixture(t)
	m = openRemoveConfirm(t, m, deps, f)
	if m.confirm.blocked != nil {
		t.Fatalf("setup assumption: the modal must open clean, got %v", m.confirm.blocked)
	}

	writeIn(t, f.Repos[1].Worktree, "late.txt", "written while the modal was open\n")

	m, cmd := confirmKey(t, m, "y")
	if cmd != nil {
		t.Fatal("a keypress whose recheck found new work must remove nothing")
	}
	if m.confirm.blocked == nil {
		t.Error("the modal did not adopt the work its recheck found")
	}
	if !strings.Contains(m.confirm.note, "changed") {
		t.Errorf("note = %q, want it to say the state changed", m.confirm.note)
	}
	if !strings.Contains(m.View(), "uncommitted file") {
		t.Errorf("the modal does not show the work it found:\n%s", m.View())
	}
	if gone(t, filepath.Join(deps.Paths.Worktrees, "email")) {
		t.Fatal("the task was removed by the keypress that found new work")
	}

	// Pressing again does not wear the refusal down.
	m, cmd = confirmKey(t, m, "y")
	if cmd != nil {
		t.Error("a second y removed a task that is genuinely blocked")
	}
	if !strings.Contains(m.confirm.note, "uncommitted file") {
		t.Errorf("note = %q, want the second refusal to name what blocks it", m.confirm.note)
	}
}

// A state change found by the keypress recheck refuses once, then the next press proceeds.
func TestConfirmRegathersOnKeypressAndAbortsIfStateChanged(t *testing.T) {
	tk := task.Task{
		Slug: "alpha", Status: task.StatusIdle,
		File:  &task.File{Slug: "alpha", Branch: "you/alpha"},
		Repos: []task.RepoState{{Name: "backend", Status: git.Status{Staged: 1}}},
	}
	m := openConfirm(t, tk)
	if m.confirm.blocked == nil {
		t.Fatal("setup assumption: confirm should open blocked")
	}

	// The state changed while open, so this press updates and refuses.
	cleaned := []task.RepoState{{Name: "backend", Status: git.Status{}}}
	m.confirm.regather = func() []task.RepoState { return cleaned }

	m, cmd := confirmKey(t, m, "y")
	if cmd != nil {
		t.Error("a keypress that found stale state must not start a removal")
	}
	if m.screen != screenConfirm {
		t.Fatalf("screen = %v, want screenConfirm: a stale regather must not close the modal", m.screen)
	}
	if m.confirm.blocked != nil {
		t.Error("confirm did not adopt the regathered (now clean) state")
	}
	if !strings.Contains(m.confirm.note, "changed") {
		t.Errorf("note = %q, want it to say the state changed", m.confirm.note)
	}

	// Nothing changed since, so this press proceeds.
	m.confirm.regather = func() []task.RepoState { return cleaned }
	_, cmd = confirmKey(t, m, "y")
	if cmd == nil {
		t.Error("a second, unchanged regather must proceed with the removal")
	}
}

// A plain f never forces a removal.
func TestConfirmForceKeyIsShiftF(t *testing.T) {
	tk := task.Task{
		Slug: "alpha", Status: task.StatusIdle,
		File:  &task.File{Slug: "alpha", Branch: "you/alpha"},
		Repos: []task.RepoState{{Name: "backend", Status: git.Status{Staged: 1}}},
	}
	m := openConfirm(t, tk)
	same := m.confirm.states
	m.confirm.regather = func() []task.RepoState { return same }
	if m.confirm.blocked == nil {
		t.Fatal("setup assumption: confirm should open blocked")
	}

	m, cmd := update(m, runeMsg("f"))
	if cmd != nil {
		t.Fatal("plain f must not force a removal")
	}
	if m.confirm.blocked == nil {
		t.Fatal("still blocked after a plain f, as expected, but check it was not otherwise disturbed")
	}
	m.confirm.regather = func() []task.RepoState { return same }

	_, cmd = confirmKey(t, m, "F")
	if cmd == nil {
		t.Error("shift-F must force the removal through even while blocked")
	}
}

// Only y, shift-B or shift-F recheck.
func TestConfirmDoesNotRegatherBeforeAConfirmingKeypress(t *testing.T) {
	tk := task.Task{
		Slug: "alpha", Status: task.StatusIdle,
		File:  &task.File{Slug: "alpha", Branch: "you/alpha"},
		Repos: []task.RepoState{{Name: "backend"}},
	}

	var calls int
	regather := func() []task.RepoState {
		calls++
		return tk.Repos
	}

	c := newConfirmModel(tk, regather)
	if calls != 0 {
		t.Fatalf("regather was called %d times by newConfirmModel alone, want 0", calls)
	}

	m := newTestModel(nilReconcile)
	m, _ = update(m, tasksMsg{tasks: []task.Task{tk}})
	m.confirm = c
	m.screen = screenConfirm

	m, _ = update(m, tea.KeyMsg{Type: tea.KeyCtrlD})
	if calls != 0 {
		t.Fatalf("regather was called %d times after a non-confirming key (scroll), want 0", calls)
	}

	m, cmd := update(m, runeMsg("y"))
	if calls != 0 {
		t.Fatalf("regather was called %d times inside Update, want it deferred to a command", calls)
	}
	runCmd(cmd)
	if calls != 1 {
		t.Errorf("regather was called %d times after the confirming keypress, want exactly 1", calls)
	}
}

// An unknown ahead count blocks y.
func TestConfirmShowsUnknownRatherThanClean(t *testing.T) {
	tk := task.Task{
		Slug:   "stacked",
		Status: task.StatusIdle,
		File:   &task.File{Slug: "stacked", Branch: "you/stacked"},
		Repos:  []task.RepoState{{Name: "backend", Status: git.Status{Unknown: true}}},
	}
	m := openConfirm(t, tk)

	view := m.View()
	if strings.Contains(view, "nothing unpushed") {
		t.Errorf("modal claims nothing is unpushed for an unknown count:\n%s", view)
	}
	if !strings.Contains(view, "?") {
		t.Errorf("modal does not mark the count unknown:\n%s", view)
	}
	if !strings.Contains(view, "blocked by backend") {
		t.Errorf("modal does not block on the unknown repo:\n%s", view)
	}

	same := m.confirm.states
	m.confirm.regather = func() []task.RepoState { return same }
	m, cmd := confirmKey(t, m, "y")
	if cmd != nil {
		t.Error("y removed a task whose unpushed commit count nobody could establish")
	}
	for _, want := range []string{"commit count unknown", "shift-F"} {
		if !strings.Contains(m.confirm.note, want) {
			t.Errorf("note = %q, want the refusal to mention %q", m.confirm.note, want)
		}
	}
}

func TestConfirmOnAnOrphanUsesTheSlugInsideItsSessionName(t *testing.T) {
	tk := task.Task{Slug: "bosun/alpha", Status: task.StatusOrphan, Session: "bosun/alpha"}
	m := openConfirm(t, tk)

	if m.confirm.slug != "alpha" {
		t.Errorf("confirm slug = %q, want %q", m.confirm.slug, "alpha")
	}
	if m.confirm.session != "bosun/alpha" {
		t.Errorf("confirm session = %q, want %q", m.confirm.session, "bosun/alpha")
	}
}

// A recheck on an unreadable task does not refuse, leaving the gate to task.Remove.
func TestConfirmRegatherOnAnUnreadableTaskDoesNotRefuse(t *testing.T) {
	m := newTestModel(nilReconcile)
	regather := confirmRegather(m.deps.Task, "corrupt")
	if states := regather(); states != nil {
		t.Errorf("states = %+v, want none to compare", states)
	}

	m.confirm = confirmModel{slug: "corrupt", regather: regather}
	m.screen = screenConfirm
	if _, cmd := confirmKey(t, m, "y"); cmd == nil {
		t.Error("the confirming keypress was refused for a task that has nothing to gather")
	}
}

func TestAltYInTheRemoveConfirmationDoesNotRemove(t *testing.T) {
	m := openConfirm(t, task.Task{Slug: "alpha", Status: task.StatusIdle})

	m, cmd := update(m, altRuneMsg("y"))
	if cmd != nil || m.confirm.busy() {
		t.Fatalf("alt+y started a removal (command %v, busy %v), want it ignored", cmd != nil, m.confirm.busy())
	}
	if m.screen != screenConfirm {
		t.Fatalf("screen = %v after alt+y, want the modal still open", m.screen)
	}

	if _, cmd := update(m, runeMsg("y")); cmd == nil {
		t.Error("plain y returned no command, want the confirming recheck")
	}
}

// The shell session is named beside the agent's.
func TestConfirmNamesBothSessionsARemovalKills(t *testing.T) {
	for _, tk := range []task.Task{
		{Slug: "alpha", Status: task.StatusIdle},
		{Slug: "bosun/alpha", Status: task.StatusOrphan, Session: "bosun/alpha"},
	} {
		m := openConfirm(t, tk)
		if want := "kills sessions bosun/alpha and bosun/alpha/shell"; !strings.Contains(m.View(), want) {
			t.Errorf("%s: confirm view missing %q:\n%s", tk.Slug, want, m.View())
		}
	}
}

// On an orphan shell, y goes through task.RemoveShell alone.
func TestConfirmOnAnOrphanShellOnlyKillsTheShell(t *testing.T) {
	var killed []string
	runner := func(_ context.Context, _, _ string, args ...string) ([]byte, error) {
		for i, a := range args {
			if a == "kill-session" && i+2 < len(args) {
				killed = append(killed, args[i+2])
			}
		}
		return nil, nil
	}
	m := New(Deps{
		Task: task.Deps{
			Cfg: testConfig(), Paths: paths.Paths{Worktrees: t.TempDir()},
			HasSession: func(context.Context, string) (bool, error) { return true, nil },
		},
		Launcher:  task.Launcher{Tmux: tmux.Client{Socket: "bosun-test", ConfPath: "/dev/null", Runner: runner}},
		Reconcile: nilReconcile, ReconcileStatus: nilReconcile,
	})
	session := task.ShellSessionName("x")
	m = openConfirmOn(t, m, task.Task{Slug: session, Status: task.StatusOrphan, Session: session})

	view := m.View()
	for _, want := range []string{"kill shell", "bosun/x/shell", "y kill   esc cancel"} {
		if !strings.Contains(view, want) {
			t.Errorf("confirm view missing %q:\n%s", want, view)
		}
	}
	for _, absent := range []string{"remove", "shift-B", "worktree"} {
		if strings.Contains(view, absent) {
			t.Errorf("confirm view offers %q for a lone shell session:\n%s", absent, view)
		}
	}
	if _, cmd := update(m, runeMsg("B")); cmd != nil {
		t.Error("shift-B on an orphan shell returned a command, want y to be its only action")
	}

	m, cmd := update(m, runeMsg("y"))
	if _, again := update(m, runeMsg("y")); again != nil {
		t.Error("a second y while the kill runs started another")
	}
	m = runRemoval(t, m, cmd)
	if len(killed) != 1 || killed[0] != tmux.SessionTarget(session) {
		t.Errorf("killed sessions = %q, want only %q", killed, tmux.SessionTarget(session))
	}
	if m.screen != screenDashboard || m.message != "killed bosun/x/shell" {
		t.Errorf("screen = %v, message = %q, want the dashboard saying killed bosun/x/shell", m.screen, m.message)
	}
}

func TestHandleRemovalDoneNamesTheShellSessionOnAFailedKill(t *testing.T) {
	m := newTestModel(nilReconcile)
	m, _ = update(m, removalDoneMsg{slug: "x", shell: true, err: errors.New("boom")})

	want := "killing " + task.ShellSessionName("x") + " failed: boom"
	if m.screen != screenDashboard || m.message != want {
		t.Errorf("screen = %v, message = %q, want the dashboard saying %q", m.screen, m.message, want)
	}
}

// removingModel drives y on alpha through its recheck, leaving the removal unrun.
func removingModel(t *testing.T) Model {
	t.Helper()
	m := openConfirm(t, task.Task{Slug: "alpha", Status: task.StatusIdle})
	m, cmd := confirmKey(t, m, "y")
	if cmd == nil || m.confirm.phase != confirmRemoving {
		t.Fatalf("y left phase %v with command %v, want a removal running", m.confirm.phase, cmd != nil)
	}
	return m
}

func TestConfirmIsAPopupOverTheDashboard(t *testing.T) {
	m := sizedTestModel(80, 30)
	m, _ = update(m, tasksMsg{tasks: []task.Task{{Slug: "alpha", Status: task.StatusIdle}}})
	dash := strings.Split(m.dashboardView(), "\n")

	m, _ = update(m, runeMsg("x"))
	out := m.View()
	view := strings.Split(out, "\n")

	if len(view) != len(dash) {
		t.Fatalf("confirm view is %d rows, want the dashboard's %d", len(view), len(dash))
	}
	if !strings.Contains(out, "┏━━ remove task ━") || !strings.Contains(out, "┃ alpha ") {
		t.Errorf("confirm is not a box naming the task it removes:\n%s", out)
	}
	if view[len(view)-1] != dash[len(dash)-1] || view[0] != dash[0] {
		t.Errorf("the rows around the box are not the dashboard's:\n%s", out)
	}
}

// Each step shows until the removal finishes, and a taken key spins and ignores repeats.
func TestConfirmShowsEachStepUntilTheRemovalFinishes(t *testing.T) {
	m, deps, f := removeFixture(t)
	m = openRemoveConfirm(t, m, deps, f)

	m, recheck := update(m, runeMsg("y"))
	view := m.View()
	if !strings.Contains(view, "checking repo state") || strings.Contains(view, "y remove") {
		t.Errorf("y did not swap the keys for the recheck:\n%s", view)
	}
	if _, again := update(m, runeMsg("y")); again != nil {
		t.Error("a second y during the recheck started another")
	}

	msgs := runCmd(recheck)
	if len(msgs) != 1 {
		t.Fatalf("the recheck produced %d messages, want 1", len(msgs))
	}
	m, remove := update(m, msgs[0])
	view = m.View()
	for _, want := range []string{"removing email", "esc background"} {
		if !strings.Contains(view, want) {
			t.Errorf("popup missing %q while the removal runs:\n%s", want, view)
		}
	}
	if !strings.Contains(m.dashboardView(), "removing") {
		t.Errorf("the row does not say it is being removed:\n%s", m.dashboardView())
	}
	for _, k := range []string{"y", "B"} {
		if _, again := update(m, runeMsg(k)); again != nil {
			t.Errorf("%s during the removal started another", k)
		}
	}

	m = runRemoval(t, m, remove)
	if m.screen != screenDashboard || !strings.Contains(m.message, "removed email") {
		t.Errorf("screen = %v, message = %q, want the dashboard reporting the removal", m.screen, m.message)
	}
	if len(m.removals) != 0 {
		t.Errorf("removals = %v after the removal landed, want none", m.removals)
	}
}

// Esc mid-removal only hides the popup.
func TestConfirmEscHidesARemovalThatKeepsRunning(t *testing.T) {
	m := removingModel(t)

	m, _ = update(m, tea.KeyMsg{Type: tea.KeyEsc})
	if m.screen != screenDashboard || m.message != "removing alpha in the background" {
		t.Errorf("screen = %v, message = %q, want the dashboard saying the removal runs on", m.screen, m.message)
	}
	if !strings.Contains(m.dashboardView(), "removing") {
		t.Errorf("the hidden removal's row does not say it is going:\n%s", m.dashboardView())
	}

	m, _ = update(m, runeMsg("x"))
	if m.screen != screenDashboard || m.message != "already removing alpha" {
		t.Errorf("screen = %v, message = %q, want x refused while the removal runs", m.screen, m.message)
	}

	m, _ = update(m, runeMsg("?"))
	m, _ = update(m, removalDoneMsg{row: "alpha", slug: "alpha"})
	if m.screen != screenHelp {
		t.Errorf("screen = %v, want help left open when a hidden removal lands", m.screen)
	}
	if len(m.removals) != 0 || !strings.Contains(m.message, "removed alpha") {
		t.Errorf("removals = %v, message = %q, want the row released and the removal reported", m.removals, m.message)
	}
}

// A failure shows in the popup with the keys back.
func TestFailedRemovalStaysInThePopup(t *testing.T) {
	m := removingModel(t)

	m, _ = update(m, removalDoneMsg{row: "alpha", slug: "alpha", err: errors.New("worktree locked")})
	if m.screen != screenConfirm || m.confirm.busy() {
		t.Fatalf("screen = %v, busy = %v, want the popup open and ready again", m.screen, m.confirm.busy())
	}
	view := m.View()
	for _, want := range []string{"removing alpha failed: worktree locked", "y remove"} {
		if !strings.Contains(view, want) {
			t.Errorf("popup missing %q after a failed removal:\n%s", want, view)
		}
	}
	if len(m.removals) != 0 {
		t.Errorf("removals = %v after the removal failed, want none", m.removals)
	}
}

func TestStaleRecheckDoesNotRemoveFromAReopenedPopup(t *testing.T) {
	m := openConfirm(t, task.Task{Slug: "alpha", Status: task.StatusIdle})
	m, recheck := update(m, runeMsg("y"))
	m, _ = update(m, tea.KeyMsg{Type: tea.KeyEsc})
	m, _ = update(m, runeMsg("x"))

	for _, msg := range runCmd(recheck) {
		var cmd tea.Cmd
		if m, cmd = update(m, msg); cmd != nil {
			t.Error("the old recheck started a removal nobody confirmed in the reopened popup")
		}
	}
	if m.confirm.busy() {
		t.Errorf("phase = %v, want the reopened popup still waiting for a key", m.confirm.phase)
	}
}

// On a small terminal the key line is the last row cut.
func TestConfirmKeepsItsKeysOnASmallTerminal(t *testing.T) {
	for _, note := range []string{"", strings.Repeat("git said no ", 30)} {
		for height := 4; height <= 12; height++ {
			m := openConfirm(t, task.Task{Slug: "alpha", Status: task.StatusIdle})
			m.color = false
			m, _ = update(m, tea.WindowSizeMsg{Width: 50, Height: height})
			m.confirm.note = note

			view := m.View()
			if rows := strings.Count(view, "\n") + 1; rows != height {
				t.Errorf("height %d, note %v: view is %d rows", height, note != "", rows)
			}
			if !strings.Contains(view, "esc cancel") {
				t.Errorf("height %d, note %v: key line is off screen:\n%s", height, note != "", view)
			}
		}
	}
}

func TestFailedRemovalWithAMultiLineErrorKeepsItsBox(t *testing.T) {
	m := removingModel(t)
	m.color = false
	m, _ = update(m, tea.WindowSizeMsg{Width: 80, Height: 24})

	m, _ = update(m, removalDoneMsg{row: "alpha", slug: "alpha", err: errors.New("exit 128\nfatal: bad object")})
	view := m.View()
	if rows := strings.Count(view, "\n") + 1; rows != 24 {
		t.Fatalf("view is %d rows, want 24:\n%s", rows, view)
	}
	if !strings.Contains(view, "┃ fatal: bad object") {
		t.Errorf("the error's second line is not inside the box:\n%s", view)
	}
}

// The removal message outlives the cursor move the refresh makes.
func TestRemovalMessageSurvivesTheRefresh(t *testing.T) {
	m := removingModel(t)

	m, _ = update(m, removalDoneMsg{row: "alpha", slug: "alpha"})
	m, _ = update(m, tasksMsg{})
	if !strings.Contains(m.message, "removed alpha") {
		t.Errorf("message = %q after the refresh, want the removal still reported", m.message)
	}
}

func TestQuitWarnsWhileARemovalRuns(t *testing.T) {
	m := removingModel(t)
	m, _ = update(m, tea.KeyMsg{Type: tea.KeyEsc})

	m, cmd := update(m, runeMsg("q"))
	if cmd != nil || !strings.Contains(m.message, "press q again") {
		t.Fatalf("first q: command %v, message %q, want a warning and no quit", cmd != nil, m.message)
	}
	if _, cmd = update(m, runeMsg("q")); cmd == nil {
		t.Fatal("second q returned no command")
	}
	if _, ok := cmd().(tea.QuitMsg); !ok {
		t.Error("second q did not quit")
	}
}

// Each confirming key records its own flags, so a refused shift-B leaves y plain.
func TestEachConfirmingKeyChoosesItsOwnFlags(t *testing.T) {
	m, deps, f := removeFixture(t)
	m = openRemoveConfirm(t, m, deps, f)
	stray := filepath.Join(f.Repos[0].Worktree, "stray.txt")
	writeIn(t, f.Repos[0].Worktree, "stray.txt", "x\n")

	m, cmd := confirmKey(t, m, "B")
	if cmd != nil {
		t.Fatal("shift-B removed a task whose state changed since the popup opened")
	}
	if err := os.Remove(stray); err != nil {
		t.Fatal(err)
	}
	if m, cmd = confirmKey(t, m, "y"); cmd != nil {
		t.Fatal("y removed on a state that changed back without another press")
	}
	if m, cmd = confirmKey(t, m, "y"); cmd == nil {
		t.Fatal("y on a clean, unchanged state started no removal")
	}
	runRemoval(t, m, cmd)

	for _, r := range f.Repos {
		if !branchLives(t, deps, r.Source, f.Branch) {
			t.Errorf("%s's branch was deleted by y after a refused shift-B", r.Name)
		}
	}
}

func TestHiddenRemovalLeavesAnotherPopupAlone(t *testing.T) {
	for _, err := range []error{nil, errors.New("boom")} {
		m := newTestModel(nilReconcile)
		m, _ = update(m, tasksMsg{tasks: []task.Task{
			{Slug: "alpha", Status: task.StatusIdle}, {Slug: "beta", Status: task.StatusIdle},
		}})
		m, _ = update(m, runeMsg("x"))
		m, _ = confirmKey(t, m, "y")
		m, _ = update(m, tea.KeyMsg{Type: tea.KeyEsc})
		m, _ = update(m, runeMsg("j"))
		m, _ = update(m, runeMsg("x"))

		m, _ = update(m, removalDoneMsg{row: "alpha", slug: "alpha", err: err})
		if m.screen != screenConfirm || m.confirm.row != "beta" || m.confirm.note != "" {
			t.Errorf("err %v: screen = %v, row = %q, note = %q, want beta's popup untouched",
				err, m.screen, m.confirm.row, m.confirm.note)
		}
	}
}

func TestRemovingRowSaysSo(t *testing.T) {
	m := removingModel(t)
	m.color = false
	m, _ = update(m, tea.KeyMsg{Type: tea.KeyEsc})

	row := m.rowView(m.tasks[0])
	if !strings.Contains(row, m.spinnerGlyph()+" removing") {
		t.Errorf("row = %q, want its STATUS to spin removing", row)
	}
}

// Only a force-able refusal offers shift-F.
func TestRefusedRemovalOffersForce(t *testing.T) {
	m := removingModel(t)
	m, _ = update(m, removalDoneMsg{row: "alpha", slug: "alpha", err: &task.Unowned{Slug: "alpha", Entries: []string{"notes.txt"}}})
	if view := m.View(); !strings.Contains(view, "shift-F force") {
		t.Errorf("a refused removal does not offer shift-F:\n%s", view)
	}
	if _, cmd := update(m, runeMsg("F")); cmd == nil {
		t.Error("shift-F after a refusal started no removal")
	}

	m = removingModel(t)
	m, _ = update(m, removalDoneMsg{row: "alpha", slug: "alpha", err: errors.New("disk full")})
	if _, cmd := update(m, runeMsg("F")); cmd != nil || strings.Contains(m.View(), "shift-F") {
		t.Error("shift-F is offered for a failure --force cannot get past")
	}
}

// Only the newest press's recheck acts.
func TestRecheckActsOnlyForItsOwnPress(t *testing.T) {
	m := openConfirm(t, task.Task{Slug: "alpha", Status: task.StatusIdle})
	m, first := update(m, runeMsg("y"))
	m, _ = update(m, tea.KeyMsg{Type: tea.KeyEsc})
	m, _ = update(m, runeMsg("x"))
	m, second := update(m, runeMsg("y"))

	var cmd tea.Cmd
	m, cmd = update(m, runCmd(first)[0])
	if cmd != nil || m.confirm.phase != confirmChecking {
		t.Fatalf("the closed popup's recheck acted: command %v, phase %v", cmd != nil, m.confirm.phase)
	}
	if m, cmd = update(m, runCmd(second)[0]); cmd == nil || m.confirm.phase != confirmRemoving {
		t.Errorf("the open popup's own recheck did not remove: phase %v", m.confirm.phase)
	}
}

func TestConfirmStaysClearOfTheSelectedRow(t *testing.T) {
	for height := 20; height <= 40; height++ {
		m := sizedTestModel(80, height)
		m, _ = update(m, tasksMsg{tasks: []task.Task{{Slug: "alpha", Status: task.StatusIdle}}})
		m, _ = update(m, runeMsg("x"))

		row := m.rowView(m.tasks[0])
		if !slices.Contains(strings.Split(m.View(), "\n"), row) {
			t.Errorf("height %d: the popup covers the row it removes:\n%s", height, m.View())
		}
	}
}

// The box sits above the kept row, else below it, else centered.
func TestBoxTopMovesOffTheKeptRow(t *testing.T) {
	for _, c := range []struct{ rows, height, keep, want int }{
		{20, 6, -1, 7},
		{20, 6, 2, 7},
		{20, 6, 10, 4},
		{12, 6, 3, 4},
		{10, 6, 4, 2},
	} {
		if got := boxTop(c.rows, c.height, c.keep); got != c.want {
			t.Errorf("boxTop(%d, %d, %d) = %d, want %d", c.rows, c.height, c.keep, got, c.want)
		}
	}
}

func TestXOnAnOrphanBeingRemovedNamesTheTask(t *testing.T) {
	m := newTestModel(nilReconcile)
	m, _ = update(m, tasksMsg{tasks: []task.Task{{Slug: "bosun/alpha", Status: task.StatusOrphan, Session: "bosun/alpha"}}})
	m.removals["bosun/alpha"] = true

	m, _ = update(m, runeMsg("x"))
	if m.screen != screenDashboard || m.message != "already removing alpha" {
		t.Errorf("screen = %v, message = %q, want x refused naming alpha", m.screen, m.message)
	}
}

func TestOrphanShellKillSaysSoAndSpins(t *testing.T) {
	m := newTestModel(nilReconcile)
	m.spinnerTicking = false
	session := task.ShellSessionName("x")
	m = openConfirmOn(t, m, task.Task{Slug: session, Status: task.StatusOrphan, Session: session})

	m, cmd := update(m, runeMsg("y"))
	if !strings.Contains(m.View(), "killing "+session) {
		t.Errorf("the popup does not say the kill runs:\n%s", m.View())
	}
	if _, ok := cmd().(tea.BatchMsg); !ok || !m.spinnerTicking {
		t.Error("y on an orphan shell started no spinner beside the kill")
	}
}

// Esc during the recheck removes nothing and marks nothing as going.
func TestEscDuringTheRecheckRemovesNothing(t *testing.T) {
	m := openConfirm(t, task.Task{Slug: "alpha", Status: task.StatusIdle})
	m, _ = update(m, runeMsg("y"))
	m, _ = update(m, tea.KeyMsg{Type: tea.KeyEsc})

	if m.screen != screenDashboard || m.message != "" || len(m.removals) != 0 {
		t.Errorf("screen = %v, message = %q, removals = %v, want a plain cancel", m.screen, m.message, m.removals)
	}
}

// The popup still scrolls while busy; only the confirming keys are ignored.
func TestConfirmScrollsWhileBusy(t *testing.T) {
	var repos []task.RepoState
	for i := range 30 {
		repos = append(repos, task.RepoState{Name: fmt.Sprintf("repo-%02d", i)})
	}
	m := openConfirm(t, task.Task{Slug: "alpha", Status: task.StatusIdle, File: &task.File{Slug: "alpha"}, Repos: repos})
	m, _ = update(m, tea.WindowSizeMsg{Width: 80, Height: 15})
	m, _ = update(m, runeMsg("y"))

	m, _ = update(m, tea.KeyMsg{Type: tea.KeyCtrlD})
	if !m.confirm.busy() || m.confirm.scroll == 0 {
		t.Errorf("busy = %v, scroll = %d, want ctrl-d to scroll the checking popup", m.confirm.busy(), m.confirm.scroll)
	}
}
