package command

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/petersng/bosun/internal/config"
	"github.com/petersng/bosun/internal/gh"
	"github.com/petersng/bosun/internal/git"
	"github.com/petersng/bosun/internal/paths"
	"github.com/petersng/bosun/internal/prstatus"
	"github.com/petersng/bosun/internal/task"
	"github.com/petersng/bosun/internal/testutil"
	"github.com/petersng/bosun/internal/tmux"
)

// branchesTask is a one-repo task on you/email in a real git repo, with
// branch b beside it and both in its history.
type branchesTask struct {
	env            Env
	stdout, stderr *bytes.Buffer
	f              *task.File
	dir            string
	ghCalls        *[]string // each gh call's argv, space-joined
}

func newBranchesTask(t *testing.T, ghOut string) branchesTask {
	t.Helper()
	source := filepath.Join(t.TempDir(), "backend")
	testutil.NewGitRepo(t, source, map[string]string{"a.txt": "x"})
	wt := filepath.Join(t.TempDir(), "wt")
	testutil.RunGit(t, source, "worktree", "add", "-b", "you/email", wt, "main")
	testutil.RunGit(t, source, "branch", "b", "main")

	root := t.TempDir()
	f := &task.File{
		Slug: "acme-happy-panda-0915", Workspace: "acme", Branch: "you/email", Base: "main", Primary: "backend",
		Repos: []task.RepoRef{{Name: "backend", Source: source, Worktree: wt}},
	}
	dir := filepath.Join(root, f.Slug)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := f.Write(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := task.UpdateHistory(dir, f, func(h *task.History) bool {
		return h.Touch("b", time.Now().Add(-time.Hour))
	}); err != nil {
		t.Fatal(err)
	}

	calls := &[]string{}
	var mu sync.Mutex
	var stdout, stderr bytes.Buffer
	env := Env{
		Paths:    paths.Paths{Worktrees: root, Cache: t.TempDir()},
		Cfg:      &config.Config{PRStatus: true},
		Stdout:   &stdout,
		Stderr:   &stderr,
		Stdin:    strings.NewReader("\n"),
		Now:      time.Now,
		LookPath: func(string) (string, error) { return "/usr/bin/gh", nil },
		Runner:   testutil.GitRunner(),
		GHRunner: func(_ context.Context, _, name string, args ...string) ([]byte, error) {
			mu.Lock() // repos ask gh in parallel
			defer mu.Unlock()
			*calls = append(*calls, strings.Join(append([]string{name}, args...), " "))
			return []byte(ghOut), nil
		},
	}
	return branchesTask{env: env, stdout: &stdout, stderr: &stderr, f: f, dir: dir, ghCalls: calls}
}

// noPRs is BranchPRs' answer when no branch has a PR.
const noPRs = `{"data":{"repository":{}}}`

// switchResult is what a picker's switch reported.
type switchResult struct {
	current string
	err     error
}

// pickBranch is a picker that refreshes, records the refreshed menu and picks
// branch, "" for none, keeping the switch's outcome in got when non-nil.
func pickBranch(branch string, menu *BranchesMenu, got *switchResult) BranchesPicker {
	return func(p BranchesPopup) error {
		*menu = p.Menu
		if p.Refresh != nil {
			*menu = p.Refresh()
		}
		if branch == "" {
			return nil
		}
		current, err := p.Switch(branch)
		if got != nil {
			*got = switchResult{current, err}
		}
		return nil
	}
}

func TestPRLinkSwitchesOnPick(t *testing.T) {
	bt := newBranchesTask(t, noPRs)
	var menu BranchesMenu

	if code := PRLink(context.Background(), bt.env, []string{task.SessionName(bt.f.Slug)}, pickBranch("b", &menu, nil)); code != ExitOK {
		t.Fatalf("exit = %d, want %d\nstderr: %s", code, ExitOK, bt.stderr)
	}
	if menu.Name != "acme-happy-panda-0915" || len(menu.Rows) != 2 || !menu.Rows[0].Current || menu.Rows[0].Branch != "you/email" || menu.Rows[1].Branch != "b" {
		t.Errorf("menu = %+v, want the current branch first, then b", menu)
	}
	if bt.stdout.Len() > 0 {
		t.Errorf("stdout = %q, want nothing printed outside the picker", bt.stdout)
	}
	entries, err := git.List(context.Background(), bt.env.Runner, bt.f.Repos[0].Source)
	if err != nil {
		t.Fatal(err)
	}
	if w, ok := git.FindWorktree(entries, bt.f.Repos[0].Worktree); !ok || w.Branch != "b" {
		t.Errorf("worktree on %q, want b", w.Branch)
	}
	if !invalidated(t, bt.env.Paths.Cache, "b") {
		t.Error("the PR cache for b was not invalidated, so the bar would lag")
	}
}

// invalidated reports whether cache holds an entry for branch marked changed.
func invalidated(t *testing.T, cache, branch string) bool {
	t.Helper()
	files, _ := filepath.Glob(filepath.Join(cache, "pr", "*.json"))
	for _, path := range files {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var e struct {
			Branch    string    `json:"branch"`
			ChangedAt time.Time `json:"changed_at"`
		}
		if json.Unmarshal(data, &e) == nil && e.Branch == branch && !e.ChangedAt.IsZero() {
			return true
		}
	}
	return false
}

// A refused switch goes back to the picker to show, changing nothing and
// leaving no plain text waiting under the popup.
func TestPRLinkRefusalGoesToThePicker(t *testing.T) {
	bt := newBranchesTask(t, noPRs)
	if err := os.WriteFile(filepath.Join(bt.f.Repos[0].Worktree, "a.txt"), []byte("changed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	waited := &waitReader{}
	bt.env.Stdin = waited
	var menu BranchesMenu
	var got switchResult

	code := PRLink(context.Background(), bt.env, []string{task.SessionName(bt.f.Slug)}, pickBranch("b", &menu, &got))

	if code != ExitOK {
		t.Errorf("exit = %d, want %d", code, ExitOK)
	}
	if got.current != "you/email" || got.err == nil || !strings.Contains(got.err.Error(), "backend has uncommitted changes") {
		t.Errorf("switch = %+v, want the refusal's reason", got)
	}
	if waited.read || bt.stderr.Len() > 0 {
		t.Errorf("waited = %v, stderr = %q, want the refusal left to the picker", waited.read, bt.stderr)
	}
	if got := readTaskFile(t, bt.dir).Branch; got != "you/email" {
		t.Errorf("task branch = %q after a refusal, want you/email", got)
	}
}

// A second pick in the same popup switches from the branch the first one left.
func TestPRLinkSwitchesTwiceInOnePopup(t *testing.T) {
	bt := newBranchesTask(t, noPRs)
	var errs []error
	pick := func(p BranchesPopup) error {
		for _, b := range []string{"b", "you/email"} {
			_, err := p.Switch(b)
			errs = append(errs, err)
		}
		return nil
	}
	if code := PRLink(context.Background(), bt.env, []string{task.SessionName(bt.f.Slug)}, pick); code != ExitOK {
		t.Errorf("exit = %d, want %d", code, ExitOK)
	}
	if errs[0] != nil || errs[1] != nil {
		t.Errorf("switch errors = %v, want both switches to work", errs)
	}
	if got := readTaskFile(t, bt.dir).Branch; got != "you/email" {
		t.Errorf("task branch = %q, want you/email back", got)
	}
}

// Closing the picker switches nothing and does not wait.
func TestPRLinkCloseChangesNothing(t *testing.T) {
	bt := newBranchesTask(t, noPRs)
	waited := &waitReader{}
	bt.env.Stdin = waited
	var menu BranchesMenu

	if code := PRLink(context.Background(), bt.env, []string{task.SessionName(bt.f.Slug)}, pickBranch("", &menu, nil)); code != ExitOK {
		t.Fatalf("exit = %d, want %d", code, ExitOK)
	}
	if waited.read {
		t.Error("the popup waited after closing with no pick")
	}
	if got := readTaskFile(t, bt.dir).Branch; got != "you/email" {
		t.Errorf("task branch = %q, want you/email", got)
	}
}

// Every open asks GitHub about every branch, merged PRs too, and force-loads
// the current branch's bar into the shared PR cache the bar and dashboard read.
func TestPRLinkRefreshesEveryBranchAndTheSharedCache(t *testing.T) {
	bt := newBranchesTask(t, "")
	old := task.RecordedPR{Repo: "backend", NameWithOwner: "o/r", Number: 3, URL: "https://github.com/o/r/pull/3", Title: "Three", State: gh.StateMerged}
	if _, err := task.UpdateHistory(bt.dir, bt.f, func(h *task.History) bool { return h.RecordPR("b", old, time.Now()) }); err != nil {
		t.Fatal(err)
	}
	tip := func(branch string) string {
		return git.BranchTip(context.Background(), bt.env.Runner, bt.f.Repos[0].Worktree, branch)
	}
	node := func(n int, title, state, branch string) string {
		return fmt.Sprintf(`{"number":%d,"url":"https://github.com/o/r/pull/%d","state":%q,"title":%q,"headRefOid":%q}`, n, n, state, title, tip(branch))
	}
	var mu sync.Mutex
	var branchQueries, statusQueries []string
	bt.env.GHRunner = func(_ context.Context, _, _ string, args ...string) ([]byte, error) {
		mu.Lock()
		defer mu.Unlock()
		call := strings.Join(args, " ")
		if strings.Contains(call, "-f branch=") {
			statusQueries = append(statusQueries, call)
			return []byte(`{"data":{"repository":{"pullRequests":{"nodes":[` + node(7, "Seven", "OPEN", "you/email") + `]}}}}`), nil
		}
		branchQueries = append(branchQueries, call)
		var fields []string
		for i := range 2 {
			switch {
			case strings.Contains(call, fmt.Sprintf("-f b%d=you/email ", i)):
				fields = append(fields, fmt.Sprintf(`"b%d":{"nodes":[%s]}`, i, node(7, "Seven", "OPEN", "you/email")))
			case strings.Contains(call, fmt.Sprintf("-f b%d=b ", i)):
				fields = append(fields, fmt.Sprintf(`"b%d":{"nodes":[%s]}`, i, node(3, "Three, reopened", "OPEN", "b")))
			}
		}
		return []byte(`{"data":{"repository":{` + strings.Join(fields, ",") + `}}}`), nil
	}
	var menu BranchesMenu

	if code := PRLink(context.Background(), bt.env, []string{task.SessionName(bt.f.Slug)}, pickBranch("", &menu, nil)); code != ExitOK {
		t.Fatalf("exit = %d\nstderr: %s", code, bt.stderr)
	}
	if len(branchQueries) != 1 || !strings.Contains(branchQueries[0], "=you/email ") || !strings.Contains(branchQueries[0], "=b ") {
		t.Fatalf("branch queries = %q, want one asking about both branches", branchQueries)
	}
	if len(statusQueries) != 1 {
		t.Fatalf("status queries = %q, want one forced bar load", statusQueries)
	}
	seven := task.RecordedPR{Repo: "backend", NameWithOwner: "o/r", Number: 7, URL: "https://github.com/o/r/pull/7", Title: "Seven", State: gh.StateOpen}
	reopened := old
	reopened.Title, reopened.State = "Three, reopened", gh.StateOpen
	if prs := menu.Rows[0].PRs; len(prs) != 1 || prs[0] != seven {
		t.Errorf("current row PRs = %+v, want %+v", prs, seven)
	}
	if prs := menu.Rows[1].PRs; len(prs) != 1 || prs[0] != reopened {
		t.Errorf("b's PRs = %+v, want the merged PR refetched as %+v", prs, reopened)
	}

	bar := prstatus.Load(context.Background(), bt.env.PRStatusDeps(), taskOf(bt.f, bt.dir), false)
	if len(statusQueries) != 1 {
		t.Errorf("the bar fetched again (%d status queries), want it read from the cache the popup filled", len(statusQueries))
	}
	if len(bar.Repos) != 1 || bar.Repos[0].PR.Number != 7 {
		t.Errorf("bar repos = %+v, want #7 from the cache", bar.Repos)
	}
}

// A merged PR whose head is not the local branch tip is an old PR on a reused
// branch name, so it is not recorded, unless history already holds it, as when
// the PR got commits the local branch never pulled; one at the tip is.
func TestPRLinkRecordsSettledPRsOnlyAtTheBranchTip(t *testing.T) {
	for _, tt := range []struct {
		name     string
		atTip    bool
		recorded bool
		wantPR   int
	}{{"old PR on a reused name", false, false, 0}, {"PR at the tip", true, false, 1}, {"recorded PR past the tip", false, true, 1}} {
		t.Run(tt.name, func(t *testing.T) {
			bt := newBranchesTask(t, "")
			if tt.recorded {
				open := task.RecordedPR{Repo: "backend", NameWithOwner: "o/r", Number: 7, URL: "https://github.com/o/r/pull/7", Title: "Seven", State: gh.StateOpen}
				if _, err := task.UpdateHistory(bt.dir, bt.f, func(h *task.History) bool { return h.RecordPR("you/email", open, time.Now()) }); err != nil {
					t.Fatal(err)
				}
			}
			oid := "0000000000000000000000000000000000000000"
			if tt.atTip {
				oid = git.BranchTip(context.Background(), bt.env.Runner, bt.f.Repos[0].Worktree, "you/email")
			}
			out := `{"data":{"repository":{"b0":{"nodes":[{"number":7,"url":"https://github.com/o/r/pull/7","state":"MERGED","title":"Seven","headRefOid":"` + oid + `"}]}}}}`
			bt.env.GHRunner = func(context.Context, string, string, ...string) ([]byte, error) { return []byte(out), nil }

			h, warning := refreshBranchPRs(context.Background(), bt.env, bt.f, bt.dir)

			if warning != "" {
				t.Fatalf("warning = %q", warning)
			}
			got := h.Ordered("you/email")[0].PRs
			if len(got) != tt.wantPR {
				t.Fatalf("PRs = %+v, want %d recorded", got, tt.wantPR)
			}
			if tt.wantPR == 1 && got[0].State != gh.StateMerged {
				t.Errorf("PR state = %q, want MERGED", got[0].State)
			}
		})
	}
}

// A failed refresh is one line in the popup, never fatal.
func TestPRLinkRefreshFailureIsAWarning(t *testing.T) {
	bt := newBranchesTask(t, "")
	bt.env.GHRunner = func(context.Context, string, string, ...string) ([]byte, error) {
		return nil, errors.New("boom")
	}
	var menu BranchesMenu

	if code := PRLink(context.Background(), bt.env, []string{task.SessionName(bt.f.Slug)}, pickBranch("", &menu, nil)); code != ExitOK {
		t.Fatalf("exit = %d, want %d", code, ExitOK)
	}
	if len(menu.Rows) != 2 || !strings.Contains(menu.Warning, "boom") || strings.Contains(menu.Warning, "\n") {
		t.Errorf("menu = %+v, want both rows and the failure on one line", menu)
	}
}

// With pr_status off the popup asks GitHub nothing.
func TestPRLinkSkipsGitHubWhenPRStatusIsOff(t *testing.T) {
	bt := newBranchesTask(t, noPRs)
	bt.env.Cfg.PRStatus = false
	var menu BranchesMenu

	if code := PRLink(context.Background(), bt.env, []string{task.SessionName(bt.f.Slug)}, pickBranch("", &menu, nil)); code != ExitOK {
		t.Fatalf("exit = %d, want %d", code, ExitOK)
	}
	if len(*bt.ghCalls) != 0 {
		t.Errorf("gh calls = %q, want none", *bt.ghCalls)
	}
}

// readTaskFile reads dir's task.json, failing the test on error.
func readTaskFile(t *testing.T, dir string) *task.File {
	t.Helper()
	f, err := task.Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// A failed picker reports its error and holds the popup open.
func TestPRLinkPickerErrorHoldsOpen(t *testing.T) {
	bt := newBranchesTask(t, noPRs)
	waited := &waitReader{}
	bt.env.Stdin = waited

	code := PRLink(context.Background(), bt.env, []string{task.SessionName(bt.f.Slug)}, func(BranchesPopup) error {
		return fmt.Errorf("no terminal")
	})
	if code == ExitOK || !waited.read || !strings.Contains(bt.stderr.String(), "no terminal") {
		t.Errorf("exit = %d, waited = %v, stderr = %q, want the error held open", code, waited.read, bt.stderr)
	}
}

// The popup waits on an unknown task too, so a failure does not flash past.
func TestPRLinkWaitsOnAnUnknownTaskToo(t *testing.T) {
	env, _, _ := statusLineEnv(t)
	var stderr strings.Builder
	env.Stderr = &stderr
	waited := &waitReader{}
	env.Stdin = waited

	code := PRLink(context.Background(), env, []string{task.SessionName("no-such-task")}, pickBranch("", new(BranchesMenu), nil))

	if code == ExitOK {
		t.Errorf("exit = %d, want a failure for a task that does not exist", code)
	}
	if !waited.read {
		t.Error("the popup exited without waiting, so the error flashed past")
	}
	if out := stderr.String(); !strings.Contains(out, "no-such-task") {
		t.Errorf("popup does not name the task it could not find:\n%s", out)
	}
}

// Outside tmux the popup says why and prints its usage.
func TestPRLinkRefusesOutsideTmux(t *testing.T) {
	env, _, _ := statusLineEnv(t)
	var stderr strings.Builder
	env.Stderr = &stderr
	env.Stdin = strings.NewReader("\n")
	env.TmuxVar = ""

	if code := PRLink(context.Background(), env, nil, pickBranch("", new(BranchesMenu), nil)); code != ExitUsage {
		t.Fatalf("exit = %d, want %d with no task to resolve", code, ExitUsage)
	}
	if want := "bosun pr-link: " + noTaskOutside + "\n" + prLinkUsage + "\n"; stderr.String() != want {
		t.Errorf("stderr = %q, want %q", stderr.String(), want)
	}
}

// waitReader records a read and reports EOF, standing in for a key press.
type waitReader struct{ read bool }

func (w *waitReader) Read(p []byte) (int, error) {
	w.read = true
	return 0, context.Canceled
}

// The popup works from a task shell, since SlugFromSession keeps the /shell suffix.
func TestPRLinkWorksFromATaskShell(t *testing.T) {
	env, _, f := statusLineEnv(t)
	var menu BranchesMenu

	if code := PRLink(context.Background(), env, []string{task.ShellSessionName(f.Slug)}, pickBranch("", &menu, nil)); code != ExitOK {
		t.Fatalf("exit = %d, want %d: the shell session did not resolve to its task", code, ExitOK)
	}
	if menu.Name != "acme-happy-panda-0915" {
		t.Errorf("menu name = %q, want the task's", menu.Name)
	}
}

// The popup resolves its own session from $TMUX, the binding's only path since
// display-popup expands no formats.
func TestPRLinkResolvesItsOwnSessionFromTmuxVar(t *testing.T) {
	env, _, f := statusLineEnv(t)
	env.TmuxVar = "/tmp/sock,123,7"
	env.Tmux = tmux.Client{Socket: "s", Runner: testutil.FakeRunner(map[testutil.Key]testutil.Result{
		tmuxSocketPathKey("s"):       {Stdout: "/tmp/sock\n"},
		tmuxSessionNameKey("s", "7"): {Stdout: "%1|" + task.SessionName(f.Slug) + "\n"},
	})}
	var menu BranchesMenu

	if code := PRLink(context.Background(), env, nil, pickBranch("", &menu, nil)); code != ExitOK {
		t.Fatalf("exit = %d, want %d", code, ExitOK)
	}
	if menu.Name != "acme-happy-panda-0915" {
		t.Errorf("the popup did not resolve its own session: menu name = %q", menu.Name)
	}
}

// The open step sizes the popup from the recorded branches and becomes tmux
// opening pr-link fitted on the client, without asking GitHub.
func TestOpenBranchesExecsASizedPopup(t *testing.T) {
	bt := newBranchesTask(t, noPRs)
	bt.env.Self = "/bin/bosun"
	bt.env.Tmux = tmux.Client{Socket: "sock", ConfPath: "/c/tmux.conf"}
	var gotArgv []string
	execProcess = func(_ string, argv, _ []string) error {
		gotArgv = argv
		return errors.New("exec stub")
	}
	t.Cleanup(func() { execProcess = syscall.Exec })
	var sized BranchesMenu
	size := func(m BranchesMenu) (int, int) { sized = m; return 50, 7 }

	OpenBranches(context.Background(), bt.env, []string{task.SessionName(bt.f.Slug), "/dev/pts/3"}, size)

	want := []string{"tmux", "-L", "sock", "-f", "/c/tmux.conf", "display-popup", "-c", "/dev/pts/3", "-B", "-E",
		"-w", "50", "-h", "7", "/bin/bosun", PRLinkCommand, tmux.PopupFittedFlag, bt.f.Slug}
	if !slices.Equal(gotArgv, want) {
		t.Errorf("exec argv:\n got %q\nwant %q", gotArgv, want)
	}
	if len(sized.Rows) != 2 {
		t.Errorf("sized %d rows, want the task's 2 branches", len(sized.Rows))
	}
	if len(*bt.ghCalls) != 0 {
		t.Errorf("the open step called gh: %q", *bt.ghCalls)
	}
}

// The client's size, when the conf passes it, caps the popup, since tmux
// refuses one bigger than the client and run-shell then dumps the error.
func TestOpenBranchesClampsToTheClient(t *testing.T) {
	bt := newBranchesTask(t, noPRs)
	var gotArgv []string
	execProcess = func(_ string, argv, _ []string) error {
		gotArgv = argv
		return errors.New("exec stub")
	}
	t.Cleanup(func() { execProcess = syscall.Exec })
	size := func(BranchesMenu) (int, int) { return 100, 40 }

	OpenBranches(context.Background(), bt.env, []string{task.SessionName(bt.f.Slug), "/dev/pts/3", "80", "24"}, size)

	if i := slices.Index(gotArgv, "-w"); i < 0 || gotArgv[i+1] != "80" || gotArgv[i+3] != "24" {
		t.Errorf("exec argv %q, want -w 80 -h 24", gotArgv)
	}
}

func TestOpenBranchesNeedsSessionAndClient(t *testing.T) {
	bt := newBranchesTask(t, noPRs)
	if code := OpenBranches(context.Background(), bt.env, []string{task.SessionName(bt.f.Slug)}, nil); code != ExitUsage {
		t.Errorf("exit = %d, want %d", code, ExitUsage)
	}
}

// In a fitted popup a task it cannot find shows in the picker's box, not as
// plain text, which the borderless popup would pass off as the agent's pane.
func TestPRLinkFittedShowsALookupFailureInThePicker(t *testing.T) {
	env, _, _ := statusLineEnv(t)
	var stderr strings.Builder
	env.Stderr = &stderr
	waited := &waitReader{}
	env.Stdin = waited
	var shown BranchesPopup
	pick := func(p BranchesPopup) error { shown = p; return nil }

	code := PRLink(context.Background(), env, []string{tmux.PopupFittedFlag, task.SessionName("no-such-task")}, pick)

	if code == ExitOK {
		t.Errorf("exit = %d, want a failure", code)
	}
	if !shown.Fitted || shown.Switch != nil || !strings.Contains(shown.Menu.Warning, "no-such-task") {
		t.Errorf("picker got %+v, want the lookup failure and nothing to switch", shown)
	}
	if waited.read || stderr.Len() > 0 {
		t.Errorf("waited = %v, stderr = %q, want the failure left to the picker", waited.read, stderr.String())
	}
}

// A switch that worked but could not record task.json reports the branch the
// worktree is on with the warning, and still invalidates the PR cache.
func TestPRLinkSwitchWarningReportsTheNewBranch(t *testing.T) {
	bt := newBranchesTask(t, noPRs)
	var got switchResult
	pick := func(p BranchesPopup) error {
		if err := os.Chmod(bt.dir, 0o500); err != nil {
			t.Fatal(err)
		}
		defer os.Chmod(bt.dir, 0o700)
		got.current, got.err = p.Switch("b")
		return nil
	}

	PRLink(context.Background(), bt.env, []string{task.SessionName(bt.f.Slug)}, pick)

	if got.current != "b" || got.err == nil {
		t.Errorf("switch = %+v, want b with a warning", got)
	}
	if !invalidated(t, bt.env.Paths.Cache, "b") {
		t.Error("the PR cache for b was not invalidated after a switch that warned")
	}
}

// A partial switch reports no current branch, so the picker marks none and
// every branch, the one to go back to included, can be picked.
func TestPRLinkPartialSwitchMarksNoBranch(t *testing.T) {
	bt := newBranchesTask(t, noPRs)
	source := filepath.Join(t.TempDir(), "web")
	testutil.NewGitRepo(t, source, map[string]string{"a.txt": "x"})
	wt := filepath.Join(t.TempDir(), "wt2")
	testutil.RunGit(t, source, "worktree", "add", "-b", "you/email", wt, "main")
	testutil.RunGit(t, source, "branch", "b", "main")
	bt.f.Repos = append(bt.f.Repos, task.RepoRef{Name: "web", Source: source, Worktree: wt})
	if err := bt.f.Write(bt.dir); err != nil {
		t.Fatal(err)
	}
	run := bt.env.Runner
	bt.env.Runner = func(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
		if dir == wt && slices.Contains(args, "switch") {
			return nil, errors.New("boom")
		}
		return run(ctx, dir, name, args...)
	}
	var got switchResult

	PRLink(context.Background(), bt.env, []string{task.SessionName(bt.f.Slug)}, pickBranch("b", new(BranchesMenu), &got))

	if got.current != "" || !errors.Is(got.err, task.ErrSwitchPartial) {
		t.Errorf("switch = %+v, want no current branch and a partial error", got)
	}
}
