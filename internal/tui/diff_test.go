package tui

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/petersng/bosun/internal/config"
	"github.com/petersng/bosun/internal/task"
	"github.com/petersng/bosun/internal/xexec"
)

// serialized locks a test runner, since a summary gather calls git per repo
// concurrently.
func serialized(runner xexec.Runner) xexec.Runner {
	var mu sync.Mutex
	return func(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
		mu.Lock()
		defer mu.Unlock()
		return runner(ctx, dir, name, args...)
	}
}

// openDiffScreen presses d and runs the summary gather's command.
func openDiffScreen(t *testing.T, m Model) Model {
	t.Helper()
	m, cmd := update(m, runeMsg("d"))
	if m.screen != screenDiff {
		t.Fatalf("screen = %v after d, want screenDiff", m.screen)
	}
	return drainAll(m, cmd)
}

// A repo that was never read is never shown as "clean".
func TestDiffSummaryNamesAnUnreadableRepoInsteadOfNoChanges(t *testing.T) {
	runner := func(context.Context, string, string, ...string) ([]byte, error) {
		return nil, &xexec.ExitError{Cmd: "git diff", Code: 128, Stderr: "fatal: detected dubious ownership"}
	}
	tk, deps := diffTestTask(runner)
	m := New(deps)
	m, _ = update(m, tea.WindowSizeMsg{Width: 100, Height: 24})
	m, _ = update(m, tasksMsg{tasks: []task.Task{tk}})
	m = openDiffScreen(t, m)

	view := m.View()
	if strings.Contains(view, "no changes") {
		t.Errorf("a task whose repos could not be read renders as no changes:\n%s", view)
	}
	if strings.Contains(view, "clean") {
		t.Errorf("a repo that could not be read renders as clean:\n%s", view)
	}
	if !strings.Contains(view, "?") || !strings.Contains(view, "dubious ownership") {
		t.Errorf("view does not carry the ? marker and the reason:\n%s", view)
	}
	for _, repo := range []string{"one", "two"} {
		if !strings.Contains(view, repo) {
			t.Errorf("view does not name repo %q:\n%s", repo, view)
		}
	}
}

// The summary and the pager share git.DiffStat's merge-base comparison.
func TestDiffSummaryAndPagerUseOneComparison(t *testing.T) {
	var calls []string
	runner := serialized(func(_ context.Context, dir, name string, args ...string) ([]byte, error) {
		calls = append(calls, strings.Join(args, " "))
		return []byte(" one.txt | 2 +-\n 1 file changed, 1 insertion(+), 1 deletion(-)\n"), nil
	})
	tk, deps := diffTestTask(runner)
	m := New(deps)
	m, _ = update(m, tasksMsg{tasks: []task.Task{tk}})
	m = openDiffScreen(t, m)

	summary := append([]string(nil), calls...)
	calls = nil
	_, cmd := update(m, tea.KeyMsg{Type: tea.KeyEnter})
	runCmd(cmd)

	if len(summary) == 0 || len(calls) == 0 {
		t.Fatalf("summary calls = %v, enter calls = %v, want both to run git", summary, calls)
	}
	for _, argv := range append(summary, calls...) {
		if !strings.Contains(argv, "--merge-base main") {
			t.Errorf("git argv %q does not compare against the merge base", argv)
		}
		if strings.Contains(argv, "...") {
			t.Errorf("git argv %q still uses a three-dot range, which leaves uncommitted work out", argv)
		}
	}
}

func TestDiffSummaryShowsCountsAndTotals(t *testing.T) {
	runner := func(_ context.Context, dir, _ string, _ ...string) ([]byte, error) {
		if dir == "/repo/one" {
			return []byte(" a.txt | 4 ++--\n 2 files changed, 3 insertions(+), 1 deletion(-)\n"), nil
		}
		return nil, nil
	}
	tk, deps := diffTestTask(runner)
	m := New(deps)
	m, _ = update(m, tea.WindowSizeMsg{Width: 100, Height: 24})
	m, _ = update(m, tasksMsg{tasks: []task.Task{tk}})
	m = openDiffScreen(t, m)

	view := m.View()
	for _, want := range []string{"alpha -- 2 files - +3 -1", "2 files   +3 -1", "clean"} {
		if !strings.Contains(view, want) {
			t.Errorf("view missing %q:\n%s", want, view)
		}
	}
}

// blockingRunner answers no call until released, so a synchronous caller is
// measurably slow rather than hanging the suite.
func blockingRunner(release <-chan struct{}) xexec.Runner {
	return func(context.Context, string, string, ...string) ([]byte, error) {
		select {
		case <-release:
		case <-time.After(2 * time.Second):
		}
		return nil, nil
	}
}

// keyLatency is what a keypress may cost inside Update: generous for a loaded
// machine, far below a real git call.
const keyLatency = 250 * time.Millisecond

func TestDiffEnterOnAnEmptyDiffSaysSoRatherThanOpeningAPager(t *testing.T) {
	m := newTestModel(nilReconcile)
	m, _ = update(m, tea.WindowSizeMsg{Width: 80, Height: 24})

	// fetchDiffTextCmd returns an empty diffTextMsg when git prints nothing.
	m.screen = screenDiff
	next, cmd := m.handleDiffText(diffTextMsg{})
	m = next.(Model)

	if cmd != nil {
		t.Errorf("an empty diff returned a command, want no pager launched: %T", cmd())
	}
	if diff := cmp.Diff([]string{"no changes"}, m.diffFallback); diff != "" {
		t.Errorf("empty diff did not say so (-want +got):\n%s", diff)
	}
	if !strings.Contains(m.View(), "no changes") {
		t.Errorf("the diff screen does not show the empty-diff notice:\n%s", m.View())
	}
}

// The diff key runs off the update loop, since a git diff per repo in Update would freeze the
// dashboard.
func TestDiffKeyDoesNotBlockTheUpdateLoop(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	tk, deps := diffTestTask(blockingRunner(release))
	m := New(deps)
	m, _ = update(m, tasksMsg{tasks: []task.Task{tk}})

	start := time.Now()
	m, cmd := update(m, runeMsg("d"))
	if elapsed := time.Since(start); elapsed > keyLatency {
		t.Fatalf("d spent %v inside Update, want the gather deferred to a command", elapsed)
	}
	if m.screen != screenDiff {
		t.Errorf("screen = %v, want screenDiff straight away, with the summary filling in later", m.screen)
	}
	if cmd == nil {
		t.Fatal("d started no gather at all")
	}
	if !m.diff.loading {
		t.Error("diff.loading = false, want the screen to say it is still reading")
	}
}

// The remove confirm key regathers every repo's status off the update loop.
func TestRemoveConfirmKeyDoesNotBlockTheUpdateLoop(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	tk := task.Task{
		Slug: "alpha", Status: task.StatusIdle,
		File:  &task.File{Slug: "alpha", Branch: "you/alpha", Repos: []task.RepoRef{{Name: "backend", Worktree: "/repo/backend"}}},
		Repos: []task.RepoState{{Name: "backend"}},
	}
	m := newTestModel(nilReconcile)
	m.deps.Task.Runner = blockingRunner(release)
	m.deps.Task.Paths = testPaths()
	m, _ = update(m, tasksMsg{tasks: []task.Task{tk}})
	m, _ = update(m, runeMsg("x"))
	if m.screen != screenConfirm {
		t.Fatalf("screen = %v, want screenConfirm", m.screen)
	}
	m.confirm.regather = func() []task.RepoState {
		select {
		case <-release:
		case <-time.After(2 * time.Second):
		}
		return tk.Repos
	}

	start := time.Now()
	_, cmd := update(m, runeMsg("y"))
	if elapsed := time.Since(start); elapsed > keyLatency {
		t.Fatalf("y spent %v inside Update, want the regather deferred to a command", elapsed)
	}
	if cmd == nil {
		t.Fatal("y started no regather at all")
	}
}

// The new task key scans for repos and lists branches off the update loop.
func TestNewTaskKeyDoesNotBlockTheUpdateLoop(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	cfg := testConfig()
	cfg.Repos = []config.Repo{{Name: "backend", Path: "/repo/backend"}}
	deps := Deps{
		Task:      task.Deps{Cfg: cfg, Paths: testPaths(), Runner: blockingRunner(release)},
		Reconcile: nilReconcile, ReconcileStatus: nilReconcile,
	}
	m := New(deps)

	start := time.Now()
	m, cmd := update(m, runeMsg("n"))
	if elapsed := time.Since(start); elapsed > keyLatency {
		t.Fatalf("n spent %v inside Update, want the form built in a command", elapsed)
	}
	if cmd == nil {
		t.Fatal("n started no form build at all")
	}
	if m.screen != screenDashboard {
		t.Errorf("screen = %v, want the dashboard until the form is actually built", m.screen)
	}
}

// envOf is a getenv seam reading vars instead of the process environment.
func envOf(vars map[string]string) func(string) string {
	return func(name string) string { return vars[name] }
}

// With no pager the diff shows inline under a "no $PAGER" header and a blank line.
func TestPagerCmdWithNoPagerFallsBackToInlineLines(t *testing.T) {
	cmd, lines := pagerCmd("line one\nline two\n", envOf(nil), lookPathMissing, func(err error) tea.Msg { return diffPagerDoneMsg{err: err} })

	if cmd != nil {
		t.Errorf("cmd = %T, want nil when no pager is available", cmd)
	}
	want := []string{"no $PAGER and no less on PATH; showing the diff below", "", "line one", "line two"}
	if diff := cmp.Diff(want, lines); diff != "" {
		t.Errorf("fallback lines (-want +got):\n%s", diff)
	}
}

// The inline fallback drops content CRs and cursor moves but keeps colors.
func TestPagerCmdFallbackKeepsOnlyColorFromFileContent(t *testing.T) {
	text := "\x1b[32m+crlf\x1b[m\x1b[41m\r\x1b[m\n\x1b[32m+up\x1b[2Ahere\x1b[m\n"
	_, lines := pagerCmd(text, envOf(nil), lookPathMissing, func(err error) tea.Msg { return diffPagerDoneMsg{err: err} })

	want := []string{
		"no $PAGER and no less on PATH; showing the diff below", "",
		"\x1b[32m+crlf\x1b[m\x1b[41m\x1b[m",
		"\x1b[32m+uphere\x1b[m",
	}
	if diff := cmp.Diff(want, lines); diff != "" {
		t.Errorf("fallback lines (-want +got):\n%s", diff)
	}
}

func TestPagerCmdWithPagerReturnsACommandAndNoFallback(t *testing.T) {
	cmd, lines := pagerCmd("diff body", envOf(nil), lookPathFound, func(err error) tea.Msg { return diffPagerDoneMsg{err: err} })

	if cmd == nil {
		t.Fatal("cmd = nil, want a tea.ExecProcess command when a pager is available")
	}
	if lines != nil {
		t.Errorf("fallback lines = %v, want nil when a pager will show the diff", lines)
	}
}

// With no less on PATH, only getenv's $PAGER yields a command.
func TestPagerCmdReadsPagerThroughGetenv(t *testing.T) {
	cmd, lines := pagerCmd("diff body", envOf(map[string]string{"PAGER": "cat"}), lookPathMissing, func(err error) tea.Msg { return diffPagerDoneMsg{err: err} })

	if cmd == nil || lines != nil {
		t.Errorf("pagerCmd = %v command, %q fallback, want the getenv $PAGER's command and no fallback", cmd != nil, lines)
	}
}
