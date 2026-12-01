package tui

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/petersng/bosun/internal/command"
	"github.com/petersng/bosun/internal/config"
	"github.com/petersng/bosun/internal/render"
	"github.com/petersng/bosun/internal/task"
	"github.com/petersng/bosun/internal/testutil"
	"github.com/petersng/bosun/internal/tmux"
	"github.com/petersng/bosun/internal/xexec"
)

// countingReconcile counts calls, proving a poll ran rather than was scheduled.
func countingReconcile(count *int32) func(context.Context) ([]task.Task, error) {
	return func(context.Context) ([]task.Task, error) {
		atomic.AddInt32(count, 1)
		return []task.Task{}, nil
	}
}

// Attach goes through tea.ExecProcess and re-polls on return.
func TestAttachSuspendsAndResumes(t *testing.T) {
	tk := task.Task{Slug: "alpha", Status: task.StatusIdle, Session: task.SessionName("alpha")}
	deps := Deps{
		Task:     task.Deps{Cfg: testConfig()},
		Launcher: task.Launcher{Tmux: tmux.Client{Socket: "bosun-test", Runner: hasSessionRunner(true)}},
	}

	cmd := attachCmd(deps, tk)
	if cmd == nil {
		t.Fatal("attachCmd returned a nil Cmd")
	}
	msg := cmd()
	if msg == nil {
		t.Fatal("attachCmd's Cmd produced no message")
	}
	// tea.ExecProcess's message is unexported, so assert by exclusion.
	if done, ok := msg.(attachDoneMsg); ok {
		t.Fatalf("attachCmd refused the attach instead of handing off: %v", done.err)
	}

	var count int32
	m := New(Deps{Task: task.Deps{Cfg: testConfig(), Paths: testPaths()}, Reconcile: countingReconcile(&count), ReconcileStatus: countingReconcile(&count)})
	m, refresh := update(m, attachDoneMsg{})
	if !m.inFlight {
		t.Fatal("attachDoneMsg did not start an immediate poll")
	}
	runCmd(refresh)
	if got := atomic.LoadInt32(&count); got != 1 {
		t.Fatalf("reconcile ran %d times after returning from attach, want 1", got)
	}
}

// hasSessionRunner fakes tmux has-session, failing like tmux when !found.
func hasSessionRunner(found bool) xexec.Runner {
	return func(_ context.Context, _, name string, args ...string) ([]byte, error) {
		if name != "tmux" {
			return nil, fmt.Errorf("unexpected command %q", name)
		}
		if found {
			return nil, nil
		}
		return nil, &xexec.ExitError{Cmd: "tmux has-session", Code: 1, Stderr: "can't find session"}
	}
}

// An attach to a session that died since the last poll is refused, shown, and the row re-polled.
func TestAttachRefusedWhenSessionDiedSinceLastPoll(t *testing.T) {
	deps := Deps{
		Task:     task.Deps{Cfg: testConfig()},
		Launcher: task.Launcher{Tmux: tmux.Client{Socket: "bosun-test", Runner: hasSessionRunner(false)}},
	}
	tk := task.Task{Slug: "alpha", Status: task.StatusWaiting, Session: task.SessionName("alpha")}

	msg := attachCmd(deps, tk)()
	done, ok := msg.(attachDoneMsg)
	if !ok {
		t.Fatalf("attachCmd produced %T, want attachDoneMsg (refused before ever building an execMsg)", msg)
	}
	if done.err == nil {
		t.Fatal("attachDoneMsg.err is nil, want a refusal naming the dead session")
	}
	// The CLI refuses the same thing; one spelling, so the two cannot drift.
	if want := command.NoLiveSession(tk.Slug); done.err.Error() != want.Error() {
		t.Errorf("refusal = %q, want the wording bosun attach uses: %q", done.err, want)
	}

	var count int32
	m := New(Deps{Task: task.Deps{Cfg: testConfig(), Paths: testPaths()}, Reconcile: countingReconcile(&count), ReconcileStatus: countingReconcile(&count)})
	m, refresh := update(m, done)
	if m.message == "" {
		t.Error("m.message is empty, want the refusal reason in the footer")
	}
	if !m.inFlight {
		t.Fatal("a refused attach did not start an immediate poll to catch the row up")
	}
	runCmd(refresh)
	if got := atomic.LoadInt32(&count); got != 1 {
		t.Fatalf("reconcile ran %d times after a refused attach, want 1", got)
	}
}

// missingLookPath fails every lookup.
func missingLookPath(name string) (string, error) {
	return "", fmt.Errorf("%s: not found", name)
}

// An interrupted task with a live session can be attached, since task.Allow leaves the check to
// tmux.
func TestAttachAllowedOnInterruptedTaskWithLiveSession(t *testing.T) {
	if ok, reason := task.Allow(task.ActionAttach, task.Task{Status: task.StatusInterrupted}); !ok {
		t.Fatalf("ActionAttach refused for interrupted (%q), want allowed: a live session may still exist", reason)
	}

	// A real session, so attachCmd's own live check actually finds it.
	socket, runner := testutil.NewTmuxSocket(t)
	c := tmux.Client{Socket: socket, ConfPath: "/dev/null", Runner: runner}
	target := task.SessionName("alpha")
	if _, err := c.NewSession(context.Background(), tmux.NewSessionOptions{
		Name: target, Dir: t.TempDir(), Argv: []string{"cat"}, Width: 80, Height: 24,
	}); err != nil {
		t.Fatal(err)
	}
	has, err := c.HasSession(context.Background(), target)
	if err != nil || !has {
		t.Fatalf("setup: HasSession = %v, %v, want a genuinely live session", has, err)
	}

	tk := task.Task{Slug: "alpha", Status: task.StatusInterrupted, Session: target}
	deps := Deps{
		Task:     task.Deps{Cfg: testConfig()},
		Launcher: task.Launcher{Tmux: c},
	}
	msg := attachCmd(deps, tk)()
	if done, ok := msg.(attachDoneMsg); ok {
		t.Fatalf("attachCmd refused an interrupted task with a genuinely live session: %v", done.err)
	}
	if msg == nil {
		t.Fatal("attachCmd produced no message for an interrupted task with a live session")
	}
}

// A stale task refuses attach and setup reruns, since the handlers gate on Prunable, not only
// Status.
func TestStaleTaskRefusesAttachAndRerunSetup(t *testing.T) {
	tk := task.Task{
		Slug: "alpha", Status: task.StatusRunning, Prunable: true,
		File: &task.File{Agent: "claude"}, Session: task.SessionName("alpha"),
	}
	m := newTestModel(nilReconcile)
	m, _ = update(m, tasksMsg{tasks: []task.Task{tk}})

	m, cmd := update(m, tea.KeyMsg{Type: tea.KeyEnter})
	if cmd != nil {
		t.Error("enter returned a Cmd for a stale task, want a refusal instead")
	}
	if m.message == "" {
		t.Error("enter on a stale task produced no message")
	}

	m.message = ""
	m, cmd = update(m, runeMsg("u"))
	if cmd != nil {
		t.Error("u returned a Cmd for a stale task, want a refusal instead")
	}
	if m.message == "" {
		t.Error("u on a stale task produced no message")
	}
}

// menuFor returns the plain key menu of a model holding only tk.
func menuFor(tk task.Task) string {
	m := newTestModel(nilReconcile)
	m.color = false
	m, _ = update(m, tasksMsg{tasks: []task.Task{tk}})
	return m.menuView()
}

// assertMenu checks menu holds every present entry and no absent one.
func assertMenu(t *testing.T, menu string, present, absent []string) {
	t.Helper()
	for _, p := range present {
		if !strings.Contains(menu, p) {
			t.Errorf("menu missing %q:\n%s", p, menu)
		}
	}
	for _, a := range absent {
		if strings.Contains(menu, a) {
			t.Errorf("menu unexpectedly offers %q:\n%s", a, menu)
		}
	}
}

// Each degraded row state renders its own label and menu.
func TestDegradedRowRendering(t *testing.T) {
	t.Run("interrupted setup owner died", func(t *testing.T) {
		tk := task.Task{Slug: "alpha", Status: task.StatusInterrupted}
		r := render.RowFor(tk)
		if r.Label != "interrupted" {
			t.Errorf("label = %q, want interrupted", r.Label)
		}
		// A setup rerun can leave the original session alive, so attach stays.
		assertMenu(t, menuFor(tk),
			[]string{"enter attach", "x remove", "d diff", "S setup log", "u rerun setup"},
			nil)
	})

	t.Run("interrupted with an unreadable repo shows ? not clean", func(t *testing.T) {
		// An unreadable repo must never render as a fabricated "clean".
		tk := task.Task{
			Slug: "alpha", Status: task.StatusInterrupted,
			File:  &task.File{Repos: []task.RepoRef{{Name: "svc"}}},
			Repos: []task.RepoState{{Name: "svc", Err: errors.New("exit 128: dubious ownership")}},
		}
		r := render.RowFor(tk)
		if r.Label != "interrupted" {
			t.Errorf("label = %q, want interrupted", r.Label)
		}
		if r.Git != "?" {
			t.Errorf("git = %q, want a bare ?, not a fabricated clean", r.Git)
		}
	})

	t.Run("broken task.json unreadable", func(t *testing.T) {
		tk := task.Task{Slug: "alpha", Status: task.StatusBroken}
		r := render.RowFor(tk)
		if r.Label != "broken" {
			t.Errorf("label = %q, want broken", r.Label)
		}
		if r.Git != "?" {
			t.Errorf("git = %q, want a bare ?: a broken task has no known git state", r.Git)
		}
		assertMenu(t, menuFor(tk),
			[]string{"x remove"},
			[]string{"enter attach", "s stop", "r restart", "d diff", "S setup log"})
	})

	t.Run("orphan session with no task directory", func(t *testing.T) {
		tk := task.Task{Slug: "bosun/alpha", Status: task.StatusOrphan, Session: "bosun/alpha"}
		r := render.RowFor(tk)
		if r.Label != "orphan" {
			t.Errorf("label = %q, want orphan", r.Label)
		}
		assertMenu(t, menuFor(tk),
			[]string{"x remove"},
			[]string{"enter attach", "s stop", "r restart", "d diff", "S setup log"})
	})

	t.Run("stale worktrees prunable or gone", func(t *testing.T) {
		tk := task.Task{Slug: "alpha", Status: task.StatusRunning, Prunable: true}
		r := render.RowFor(tk)
		if r.Label != "stale" {
			t.Errorf("label = %q, want stale even though the derived status is %q", r.Label, tk.Status)
		}
		// Prunable refuses attach, stop and restart whatever the status.
		assertMenu(t, menuFor(tk),
			[]string{"d diff", "S setup log", "x remove"},
			[]string{"enter attach", "s stop", "r restart"})
	})

	t.Run("stale with an unreadable repo shows ? not clean", func(t *testing.T) {
		tk := task.Task{
			Slug: "alpha", Status: task.StatusRunning, Prunable: true,
			File:  &task.File{Repos: []task.RepoRef{{Name: "svc"}}},
			Repos: []task.RepoState{{Name: "svc", Err: errors.New("exit 128: dubious ownership")}},
		}
		r := render.RowFor(tk)
		if r.Label != "stale" {
			t.Errorf("label = %q, want stale", r.Label)
		}
		if r.Git != "?" {
			t.Errorf("git = %q, want a bare ?, not a fabricated clean", r.Git)
		}
	})

	t.Run("unreachable repo keeps status and shows a bare question mark", func(t *testing.T) {
		tk := task.Task{
			Slug: "alpha", Status: task.StatusIdle,
			File: &task.File{Repos: []task.RepoRef{{Name: "svc"}}},
			// Gather keeps healthy siblings, so the error is per repo.
			Repos: []task.RepoState{{Name: "svc", Err: errors.New("exit 128: dubious ownership")}},
		}
		r := render.RowFor(tk)
		if r.Label != "idle" {
			t.Errorf("label = %q, want idle: status is kept", r.Label)
		}
		if r.Git != "?" {
			t.Errorf("git = %q, want a bare ?", r.Git)
		}
		if got := render.RepoError(tk.Repos); got != "svc: exit 128: dubious ownership" {
			t.Errorf("RepoError = %q, want it to name the repo and the reason", got)
		}
	})

	t.Run("missing agent binary shows as exited with a note", func(t *testing.T) {
		tk := task.Task{
			Slug: "alpha", Status: task.StatusExited,
			File: &task.File{Agent: "ghost"},
		}
		r := render.RowFor(tk)
		if r.Label != "exited" {
			t.Errorf("label = %q, want exited", r.Label)
		}
		m := New(Deps{
			Task: task.Deps{
				Cfg:      &config.Config{Agents: map[string]config.Agent{"ghost": {Cmd: "ghost-cli"}}},
				LookPath: missingLookPath,
			},
		})
		m.setTasks([]task.Task{tk})
		if !m.notes[tk.Key()].binaryMissing {
			t.Error("binaryMissing = false, want true: ghost-cli is nowhere on PATH")
		}
	})

	t.Run("an exited task's row and menu offer restart, not stop", func(t *testing.T) {
		// The same row shows whether the agent exited or no tmux server ran.
		tk := task.Task{Slug: "alpha", Status: task.StatusExited, File: &task.File{}}
		r := render.RowFor(tk)
		if r.Label != "exited" {
			t.Errorf("label = %q, want exited", r.Label)
		}
		assertMenu(t, menuFor(tk), []string{"enter attach", "r restart"}, []string{"s stop"})
	})

	t.Run("workspace missing from config keeps status and warns", func(t *testing.T) {
		tk := task.Task{
			Slug: "alpha", Status: task.StatusRunning,
			File: &task.File{Workspace: "ghost-workspace", Agent: "claude"},
		}
		r := render.RowFor(tk)
		if r.Label != "running" {
			t.Errorf("label = %q, want running: status is kept", r.Label)
		}
		m := New(Deps{Task: task.Deps{Cfg: &config.Config{}}})
		m.setTasks([]task.Task{tk})
		if warn := m.notes[tk.Key()].warning; warn == "" {
			t.Error("warning is empty, want a reason naming the missing workspace")
		}
		m.color = false
		if row := m.rowView(tk); markerCell(row) != "!" {
			t.Errorf("row = %q, want it to lead with the attention marker", row)
		}
		if note := m.selectedRowNote(); !strings.Contains(note, "ghost-workspace") {
			t.Errorf("selectedRowNote = %q, want it to name the missing workspace", note)
		}
	})
}

// An unreadable repo reaches the banner.
func TestReconcilePollRaisesRepoGatherErrorInBanner(t *testing.T) {
	reconcile := func(context.Context) ([]task.Task, error) {
		return []task.Task{{
			Slug: "alpha", Status: task.StatusIdle,
			File:  &task.File{Repos: []task.RepoRef{{Name: "svc"}}},
			Repos: []task.RepoState{{Name: "svc", Err: errors.New("exit 128: dubious ownership")}},
		}}, nil
	}
	m := New(Deps{Task: task.Deps{Cfg: testConfig(), Paths: testPaths()}, Reconcile: reconcile, ReconcileStatus: reconcile})

	msg := runCmd(m.reconcileCmd(true))
	tm := findTasksMsg(t, msg)
	if tm.err == nil {
		t.Fatal("tasksMsg.err is nil, want the repo gather failure surfaced")
	}
	if !strings.Contains(tm.err.Error(), "alpha") || !strings.Contains(tm.err.Error(), "svc") {
		t.Errorf("err = %q, want it to name both the task and the repo", tm.err)
	}

	m, _ = update(m, tm)
	if !m.errVisible() {
		t.Fatal("errVisible = false after a repo gather failure, want true")
	}
	if len(m.tasks) != 1 {
		t.Fatalf("tasks = %d, want 1: the real row must survive alongside the error", len(m.tasks))
	}
}

func TestMessageAndPollErrorBothStayVisible(t *testing.T) {
	m := newTestModel(nilReconcile)
	m, _ = update(m, tea.WindowSizeMsg{Width: 100, Height: 24})
	pollErr := fmt.Errorf("acme-app: git status exit 128, dubious ownership")
	m, _ = update(m, tasksMsg{
		tasks: []task.Task{{Slug: "alpha", Status: task.StatusStopped}},
		err:   pollErr,
	})
	if !m.errVisible() {
		t.Fatal("setup: errVisible = false right after a poll error")
	}

	// enter on a stopped task only sets m.message.
	m, _ = update(m, tea.KeyMsg{Type: tea.KeyEnter})
	if m.message == "" {
		t.Fatal("setup: enter on a stopped task produced no gating message")
	}

	view := m.View()
	if !strings.Contains(view, m.message) {
		t.Errorf("gating message not visible with a poll error pending:\n%s", view)
	}
	if !strings.Contains(view, pollErr.Error()) {
		t.Errorf("poll error not visible alongside a gating message:\n%s", view)
	}
}

// The banner names each repo's error and keeps the rows, and x dismisses it.
func TestBannerErrorIsPerRepoAndDismissable(t *testing.T) {
	m := newTestModel(nilReconcile)
	m, _ = update(m, tea.WindowSizeMsg{Width: 100, Height: 24})
	pollErr := fmt.Errorf("acme-app: git status exit 128, dubious ownership")
	m, _ = update(m, tasksMsg{
		tasks: []task.Task{{Slug: "alpha", Status: task.StatusIdle}},
		err:   pollErr,
	})

	if len(m.tasks) != 1 {
		t.Fatalf("tasks = %d, want 1: one failing repo must not blank the dashboard", len(m.tasks))
	}
	view := m.View()
	if !strings.Contains(view, "alpha") {
		t.Errorf("view lost the real task row:\n%s", view)
	}
	if !m.errVisible() {
		t.Fatal("errVisible = false right after a poll error, want true")
	}
	if !strings.Contains(view, pollErr.Error()) {
		t.Errorf("error text not shown without a keypress:\n%s", view)
	}

	// e gives the reason the whole line.
	m, _ = update(m, runeMsg("e"))
	if !m.errDetail {
		t.Fatal("e did not toggle detail on")
	}
	if got := m.errLine(); strings.Contains(got, "x dismiss") {
		t.Errorf("errLine = %q, want the hints dropped so the reason gets the width", got)
	}

	m, _ = update(m, runeMsg("x"))
	if m.errVisible() {
		t.Fatal("errVisible = true after x, want dismissed")
	}
	if strings.Contains(m.View(), pollErr.Error()) {
		t.Errorf("dismissed error still rendered:\n%s", m.View())
	}
	if len(m.tasks) != 1 {
		t.Fatalf("tasks = %d after dismissing the error, want 1: dismissing must not touch real rows", len(m.tasks))
	}

	// With the banner gone, x means remove again.
	m, _ = update(m, runeMsg("x"))
	if m.screen != screenConfirm {
		t.Fatalf("screen = %v after x once the error is dismissed, want screenConfirm", m.screen)
	}
}

// diffTestTask builds a two-repo task for the diff-screen tests.
func diffTestTask(runner xexec.Runner) (task.Task, Deps) {
	tk := task.Task{
		Slug: "alpha", Status: task.StatusIdle,
		File: &task.File{Base: "main", Repos: []task.RepoRef{
			{Name: "one", Worktree: "/repo/one"},
			{Name: "two", Worktree: "/repo/two"},
		}},
	}
	deps := Deps{Task: task.Deps{Cfg: testConfig(), Paths: testPaths(), Runner: runner}, Reconcile: nilReconcile, ReconcileStatus: nilReconcile}
	return tk, deps
}

func TestDiffEnterFetchesOnlyTheCycledRepo(t *testing.T) {
	var calls []string
	runner := serialized(func(_ context.Context, dir, name string, args ...string) ([]byte, error) {
		calls = append(calls, dir)
		return []byte("+1 -0\n"), nil
	})
	tk, deps := diffTestTask(runner)
	m := New(deps)
	m, _ = update(m, tasksMsg{tasks: []task.Task{tk}})
	m, cmd := update(m, runeMsg("d"))
	m = drainAll(m, cmd)
	m, _ = update(m, tea.KeyMsg{Type: tea.KeyTab})

	// Only the calls enter itself makes matter.
	calls = nil
	_, cmd = update(m, tea.KeyMsg{Type: tea.KeyEnter})
	runCmd(cmd)

	if len(calls) != 1 || calls[0] != "/repo/two" {
		t.Fatalf("git calls after enter = %v, want exactly one against /repo/two", calls)
	}
}

func TestDiffEnterNamesAFailingRepoRatherThanNoChanges(t *testing.T) {
	runner := func(_ context.Context, dir, name string, args ...string) ([]byte, error) {
		return nil, &xexec.ExitError{Cmd: "git diff", Code: 128, Stderr: "fatal: detected dubious ownership"}
	}
	tk, deps := diffTestTask(runner)
	m := New(deps)
	m, _ = update(m, tasksMsg{tasks: []task.Task{tk}})
	m, cmd := update(m, runeMsg("d"))
	m = drainAll(m, cmd)

	_, cmd = update(m, tea.KeyMsg{Type: tea.KeyEnter})
	m = drainAll(m, cmd)

	// Assert on enter's own fallback, not the whole View.
	fallback := strings.Join(m.diffFallback, "\n")
	if strings.Contains(fallback, "no changes") {
		t.Errorf("a failed gather rendered as no changes: %q", fallback)
	}
	if !strings.Contains(fallback, "one") || !strings.Contains(fallback, "dubious ownership") {
		t.Errorf("fallback = %q, want it to name the failing repo and reason", fallback)
	}
}

func TestDiffPagerErrorSurfacesInline(t *testing.T) {
	m := newTestModel(nilReconcile)
	m.screen = screenDiff

	m, _ = update(m, diffPagerDoneMsg{err: fmt.Errorf("exit status 1")})

	if !strings.Contains(m.View(), "exit status 1") {
		t.Errorf("pager error not surfaced in the diff screen:\n%s", m.View())
	}
}

func TestRepoGatherErrReportsBranchWarningAfterUnreadableRepos(t *testing.T) {
	drifted := task.Task{Slug: "beta", BranchWarning: "svc on feature-x, web on you/beta; task.json records you/beta"}
	if err := repoGatherErr([]task.Task{drifted}); err == nil || err.Error() != "beta: svc on feature-x, web on you/beta; task.json records you/beta" {
		t.Errorf("err = %v, want the drifted task named with its drift", err)
	}

	unreadable := task.Task{Slug: "alpha", Repos: []task.RepoState{{Name: "svc", Err: errors.New("exit 128")}}}
	if err := repoGatherErr([]task.Task{drifted, unreadable}); err == nil || err.Error() != "alpha/svc: exit 128" {
		t.Errorf("err = %v, want an unreadable repo reported ahead of drift", err)
	}
}

func TestMergeGitFromPreviousCarriesBranchWarning(t *testing.T) {
	m := Model{tasks: []task.Task{{Slug: "alpha", BranchWarning: "svc on feature-x; task.json records you/alpha"}}}
	merged := m.mergeGitFromPrevious([]task.Task{{Slug: "alpha"}})
	if merged[0].BranchWarning != m.tasks[0].BranchWarning {
		t.Errorf("BranchWarning = %q, want the git poll's %q carried onto a status-only poll", merged[0].BranchWarning, m.tasks[0].BranchWarning)
	}
}

func TestErrLineLabelsABranchWarningDistinctlyFromAPollError(t *testing.T) {
	m := newTestModel(nilReconcile)
	tasks := []task.Task{{Slug: "alpha", BranchWarning: "backend on feature-x, shared on you/alpha; task.json records you/alpha"}}
	m, _ = update(m, tasksMsg{tasks: tasks, err: repoGatherErr(tasks)})

	view := m.View()
	if !strings.Contains(view, "branch warning") {
		t.Errorf("view = %q, want the branch warning label", view)
	}
	if !strings.Contains(view, tasks[0].BranchWarning) {
		t.Errorf("view = %q, want the drift named inline, not behind a keypress", view)
	}

	failed := newTestModel(nilReconcile)
	failed, _ = update(failed, tasksMsg{
		tasks: []task.Task{{Slug: "alpha", Status: task.StatusIdle}},
		err:   errors.New("acme-app: git status exit 128"),
	})
	if line := failed.errLine(); strings.Contains(line, "branch warning") || !strings.Contains(line, "git status exit 128") {
		t.Errorf("errLine = %q, want a poll failure's own reason and no branch warning label", line)
	}
}

// shellTask is a live task whose primary worktree is worktree.
func shellTask(worktree string) task.Task {
	return task.Task{
		Slug: "alpha", Status: task.StatusIdle, Session: task.SessionName("alpha"),
		File: &task.File{
			Slug: "alpha", Primary: "backend",
			Repos: []task.RepoRef{{Name: "backend", Worktree: worktree}},
		},
	}
}

// Help prints what `bosun shell` runs.
func TestTaskShellPlanBuildsTheArgvHelpPrints(t *testing.T) {
	worktree := t.TempDir()
	tk := shellTask(worktree)
	session, argv, err := taskShellPlan("bosun", tk)
	if err != nil {
		t.Fatalf("taskShellPlan returned %v, want no error for a task with a worktree", err)
	}
	wantSession := task.ShellSessionName("alpha")
	if session != wantSession {
		t.Errorf("session = %q, want %q", session, wantSession)
	}
	wantArgv := command.ShellPlan("bosun", wantSession, worktree)
	if strings.Join(argv, " ") != strings.Join(wantArgv, " ") {
		t.Errorf("argv = %v, want %v", argv, wantArgv)
	}
}

func TestTaskShellPlanReturnsPrimaryWorktreesOwnError(t *testing.T) {
	tk := task.Task{Slug: "alpha", File: &task.File{Slug: "alpha", Primary: "backend"}}
	if _, _, err := taskShellPlan("bosun", tk); err == nil {
		t.Fatal("taskShellPlan returned no error for a task with no primary repo on record")
	}
}

func TestTaskShellPlanRefusesARowWithNoTaskFile(t *testing.T) {
	tk := task.Task{Slug: "alpha", Status: task.StatusOrphan}
	if _, _, err := taskShellPlan("bosun", tk); err == nil {
		t.Fatal("taskShellPlan returned no error for a task with no task file")
	}
}

// Enter refuses to nest a client, as the CLI does.
func TestAttachRefusesInsideBosunsOwnTmux(t *testing.T) {
	socket, runner := testutil.NewTmuxSocket(t)
	c := tmux.Client{Socket: socket, ConfPath: "/dev/null", Runner: runner}
	ctx := context.Background()
	if _, err := c.NewSession(ctx, tmux.NewSessionOptions{
		Name: task.SessionName("alpha"), Dir: t.TempDir(), Argv: []string{"cat"}, Width: 80, Height: 24,
	}); err != nil {
		t.Fatal(err)
	}
	out, err := runner(ctx, "", "tmux", "-L", socket, "display", "-p", "#{socket_path}")
	if err != nil {
		t.Fatal(err)
	}

	cfg := testConfig()
	cfg.DetachKey, cfg.TerminalKey = config.TmuxKeys{"C-]"}, config.TmuxKeys{`C-\`}
	deps := Deps{
		Task:     task.Deps{Cfg: cfg},
		Launcher: task.Launcher{Tmux: c},
		// $TMUX as tmux sets it inside its own panes: socket path, server pid, session id.
		TmuxVar: strings.TrimSpace(string(out)) + ",1,$0",
	}
	want := command.NestedRefusal(cfg).Error()
	tk := shellTask(t.TempDir())
	done, ok := attachCmd(deps, tk)().(attachDoneMsg)
	if !ok || done.err == nil || done.err.Error() != want {
		t.Errorf("attach produced %#v, want attachDoneMsg refusing with %q", done, want)
	}
}
