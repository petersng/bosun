package prstatus

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/petersng/bosun/internal/gh"
	"github.com/petersng/bosun/internal/task"
	"github.com/petersng/bosun/internal/testutil"
	"github.com/petersng/bosun/internal/xexec"
)

var epoch = time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)

// fixture is one single-repo task with a controllable clock, git state and fetch.
type fixture struct {
	t        *testing.T
	worktree string
	now      time.Time
	head     string
	upstream string
	status   string
	statuses atomic.Int32 // status runs beside a fetch, which may be blocked
	fetches  int
	pr       gh.PR
	err      error
	deps     Deps
}

// newFixture builds a fixture with its own temp worktree and cache dirs.
func newFixture(t *testing.T) *fixture {
	f := &fixture{t: t, worktree: t.TempDir(), now: epoch, head: "aaa", pr: gh.PR{Number: 695, State: "OPEN", HeadOID: "aaa"}}
	f.deps = Deps{
		Cache:    t.TempDir(),
		Now:      func() time.Time { return f.now },
		Interval: 10 * time.Second,
		Fetch: func(context.Context, string, string) (gh.PR, error) {
			f.fetches++
			return f.pr, f.err
		},
	}
	return f
}

// task returns a fresh copy of the fixture's task each call.
func (f *fixture) task() task.Task {
	return task.Task{Slug: "acme-happy-panda-0915", File: &task.File{
		Slug: "acme-happy-panda-0915", Workspace: "acme", Branch: "you/email",
		Repos: []task.RepoRef{{Name: "backend", Worktree: f.worktree}},
	}}
}

const statusLine = "git --no-optional-locks status --porcelain=v1 --untracked-files=no"

// load runs Load on the fixture's task; see loadTask.
func (f *fixture) load(after time.Duration, force bool) Bar {
	f.t.Helper()
	return f.loadTask(after, force, f.task())
}

// loadTask advances the clock, rebuilds the git fake from the fixture and runs
// Load on t, counting status calls into f.statuses.
func (f *fixture) loadTask(after time.Duration, force bool, t task.Task) Bar {
	f.t.Helper()
	f.now = f.now.Add(after)
	upstream := testutil.Result{Stdout: f.upstream + "\n"}
	if f.upstream == "" {
		upstream = testutil.Result{Err: &xexec.ExitError{Code: 128}}
	}
	fake := testutil.FakeRunner(map[testutil.Key]testutil.Result{
		{Dir: f.worktree, Line: "git rev-parse HEAD"}:        {Stdout: f.head + "\n"},
		{Dir: f.worktree, Line: "git rev-parse @{upstream}"}: upstream,
		{Dir: f.worktree, Line: statusLine}:                  {Stdout: f.status},
	})
	f.deps.Git = func(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
		if strings.Join(append([]string{name}, args...), " ") == statusLine {
			f.statuses.Add(1)
		}
		return fake(ctx, dir, name, args...)
	}
	return Load(context.Background(), f.deps, t, force)
}

// wantFetches fails unless Fetch ran exactly n times.
func (f *fixture) wantFetches(n int) {
	f.t.Helper()
	if f.fetches != n {
		f.t.Errorf("fetches = %d, want %d", f.fetches, n)
	}
}

// Each refresh rule applies in entry.due's order, and the first match wins.
func TestDueRules(t *testing.T) {
	const interval = 10 * time.Second
	fetched := entry{AttemptedAt: epoch, Head: "aaa", Upstream: "bbb", PR: gh.PR{Number: 1, State: "OPEN"}}
	with := func(change func(*entry)) entry {
		e := fetched
		change(&e)
		return e
	}
	cases := []struct {
		name  string
		e     entry
		after time.Duration
		head  string
		want  bool
	}{
		{"never attempted", entry{}, 0, "aaa", true},
		{"not GitHub waits 10m even after a commit", with(func(e *entry) { e.NotGitHub = true }), 9 * time.Minute, "ccc", false},
		{"not GitHub after 10m", with(func(e *entry) { e.NotGitHub = true }), 10 * time.Minute, "aaa", true},
		{"merged at head is slow", with(func(e *entry) { e.PR.State, e.PR.HeadOID = "MERGED", "aaa" }), time.Minute, "aaa", false},
		{"merged but head moved", with(func(e *entry) { e.PR.State, e.PR.HeadOID = "MERGED", "aaa" }), time.Second, "ccc", true},
		{"head moved", fetched, time.Second, "ccc", true},
		{"pending checks use the fast rate", with(func(e *entry) { e.PR.Pending = 1 }), 5 * time.Second, "aaa", true},
		{"unknown merge state uses the fast rate", with(func(e *entry) { e.PR.MergeState = "UNKNOWN" }), 5 * time.Second, "aaa", true},
		{"change window uses the fast rate", with(func(e *entry) { e.ChangedAt = epoch }), 5 * time.Second, "aaa", true},
		{"fast rate not yet", with(func(e *entry) { e.PR.Pending = 1 }), 4 * time.Second, "aaa", false},
		{"quiet PR before the interval", fetched, 9 * time.Second, "aaa", false},
		{"quiet PR at the interval", fetched, 10 * time.Second, "aaa", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := c.e.due(epoch.Add(c.after), c.head, "bbb", interval); got != c.want {
				t.Errorf("due = %v, want %v", got, c.want)
			}
		})
	}
}

// Load fetches once, serves the cache, then refetches after the interval.
func TestLoadFetchesOnceThenServesTheCache(t *testing.T) {
	f := newFixture(t)

	bar := f.load(0, false)
	f.wantFetches(1)
	if bar.Workspace != "acme" || bar.Worktree != "happy-panda-0915" || bar.Branch != "you/email" {
		t.Errorf("bar = %+v, want the task's workspace, trimmed worktree, and branch", bar)
	}
	if len(bar.Repos) != 1 || bar.Repos[0].PR.Number != 695 || bar.Repos[0].Head != "aaa" {
		t.Fatalf("repos = %+v, want backend with PR 695 at head aaa", bar.Repos)
	}

	f.load(time.Second, false)
	f.wantFetches(1)
	f.load(10*time.Second, false)
	f.wantFetches(2)
}

// RowInterval paces the column slower than the bar and halves while checks run.
func TestRowIntervalPacesTheColumnSlowerThanTheBar(t *testing.T) {
	f := newFixture(t)
	f.deps.Interval = RowInterval(10 * time.Second)

	f.load(0, false)
	f.load(59*time.Second, false)
	f.wantFetches(1)
	f.load(time.Second, false)
	f.wantFetches(2)

	f.pr.Pending = 1
	f.load(time.Minute, false)
	f.load(29*time.Second, false)
	f.wantFetches(3)
	f.load(time.Second, false)
	f.wantFetches(4)
}

func TestLoadRefetchesAtOnceWhenHeadMovesThenStaysFast(t *testing.T) {
	f := newFixture(t)
	f.load(0, false)

	f.head = "ccc"
	f.load(time.Second, false)
	f.wantFetches(2)

	f.load(5*time.Second, false)
	f.wantFetches(3)

	f.load(changeWindow, false) // window over, quiet PR: back to the interval
	f.wantFetches(4)
	f.load(5*time.Second, false)
	f.wantFetches(4)
}

// A failed fetch keeps the last good PR, shows the error, and shows the age once stale.
func TestLoadKeepsTheLastGoodPRWhenAFetchFails(t *testing.T) {
	f := newFixture(t)
	f.load(0, false)

	f.err = errors.New("HTTP 401")
	bar := f.load(10*time.Second, false)
	if r := bar.Repos[0]; r.PR.Number != 695 || r.Err == "" || r.Age != 0 {
		t.Errorf("repo = %+v, want PR 695 kept, the error set, and no age yet", r)
	}

	bar = f.load(11*time.Second, false)
	if r := bar.Repos[0]; r.Age != 21*time.Second {
		t.Errorf("age = %v, want 21s since the last success", r.Age)
	}
}

// A repo without a GitHub remote loads with no warning and rechecks after 10 minutes.
func TestLoadIsQuietForARepoWithoutAGitHubRemote(t *testing.T) {
	f := newFixture(t)
	f.err = gh.ErrNotGitHub

	bar := f.load(0, false)
	if r := bar.Repos[0]; r.Err != "" || r.PR.Number != 0 {
		t.Errorf("repo = %+v, want no error and no PR", r)
	}
	f.load(time.Minute, false)
	f.wantFetches(1)
	f.load(slowInterval, false)
	f.wantFetches(2)
}

// A PR repo losing its GitHub remote resets FetchedAt, so its age stops growing.
func TestLoadStopsAgingWhenAPRRepoLosesItsGitHubRemote(t *testing.T) {
	f := newFixture(t)
	f.load(0, false) // a PR, fetched and cached
	f.wantFetches(1)

	f.err = gh.ErrNotGitHub
	f.load(f.deps.Interval, false) // due: refetches, now not-GitHub
	f.wantFetches(2)

	bar := f.load(15*time.Minute, false) // past slowInterval: refetches again
	f.wantFetches(3)
	if r := bar.Repos[0]; r.Age != 0 || r.Err != "" || r.PR.Number != 0 {
		t.Errorf("repo = %+v, want no age, no error, and no PR 15m after losing its GitHub remote", r)
	}
}

func TestConcurrentLoadsFetchOnce(t *testing.T) {
	f := newFixture(t)
	f.load(0, false) // builds f.deps.Git; this Load fetches once on its own
	started, release := make(chan struct{}), make(chan struct{})
	var mu sync.Mutex
	calls := 0
	f.deps.Fetch = func(context.Context, string, string) (gh.PR, error) {
		mu.Lock()
		calls++
		mu.Unlock()
		started <- struct{}{}
		<-release
		return f.pr, nil
	}

	done := make(chan struct{})
	go func() {
		Load(context.Background(), f.deps, f.task(), true)
		close(done)
	}()
	<-started

	// A goroutine so a broken lock, which would block sending on started,
	// fails fast instead of hanging until the test binary's timeout.
	secondDone := make(chan struct{})
	go func() {
		Load(context.Background(), f.deps, f.task(), true)
		close(secondDone)
	}()
	select {
	case <-secondDone:
	case <-started:
		t.Fatal("the second Load fetched instead of using the cache")
	case <-time.After(5 * time.Second):
		t.Fatal("the second Load never returned")
	}
	close(release)
	<-done

	if calls != 1 {
		t.Errorf("fetches = %d, want 1: the second Load must not fetch while the lock is held", calls)
	}
}

func TestAnAbandonedLockIsReplaced(t *testing.T) {
	f := newFixture(t)
	lock := entryPath(f.deps.Cache, f.worktree, "you/email") + ".lock"
	if err := os.MkdirAll(filepath.Dir(lock), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(lock, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(lock, epoch.Add(-time.Minute), epoch.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}

	f.load(0, false)
	f.wantFetches(1)
	if _, err := os.Stat(lock); !os.IsNotExist(err) {
		t.Errorf("lock still present after the fetch: %v", err)
	}
}

func TestInvalidateFetchesAtOnceAndStaysFast(t *testing.T) {
	f := newFixture(t)
	f.load(0, false)

	Invalidate(f.deps.Cache, f.worktree, "you/email", f.now)
	f.load(time.Second, false)
	f.wantFetches(2)
	f.load(5*time.Second, false)
	f.wantFetches(3)
}

// An invalidation landing during a refresh's own fetch survives it without looping.
func TestRefreshKeepsAnInvalidationThatLandsDuringItsOwnFetch(t *testing.T) {
	f := newFixture(t)
	f.deps.Fetch = func(context.Context, string, string) (gh.PR, error) {
		f.fetches++
		Invalidate(f.deps.Cache, f.worktree, "you/email", f.now)
		return f.pr, f.err
	}
	f.load(0, false) // the first, always-due fetch invalidates itself mid-flight
	f.wantFetches(1)

	f.deps.Fetch = func(context.Context, string, string) (gh.PR, error) {
		f.fetches++
		return f.pr, f.err
	}
	f.load(time.Second, false) // the lost invalidation still forces a fetch
	f.wantFetches(2)
	f.load(time.Second, false) // and does not keep forcing one
	f.wantFetches(2)
}

// A nil fetch writes no file and makes no call, but still returns a named bar.
func TestNilFetchNeverTouchesTheCache(t *testing.T) {
	f := newFixture(t)
	f.deps.Fetch = nil

	bar := f.load(0, false)
	if bar.Branch != "you/email" || len(bar.Repos) != 1 || bar.Repos[0].PR.Number != 0 {
		t.Errorf("bar = %+v, want the task's names and a repo with no PR", bar)
	}
	if entries, _ := os.ReadDir(f.deps.Cache); len(entries) != 0 {
		t.Errorf("cache holds %d entries, want none", len(entries))
	}
}

func TestAnEntryFromAnotherVersionIsRefetched(t *testing.T) {
	f := newFixture(t)
	f.load(0, false)
	path := entryPath(f.deps.Cache, f.worktree, "you/email")
	if err := os.WriteFile(path, []byte(`{"version":0}`), 0o600); err != nil {
		t.Fatal(err)
	}
	f.load(time.Second, false)
	f.wantFetches(2)
}

func TestPruneRemovesOnlyEntriesUntouchedForADay(t *testing.T) {
	dir := t.TempDir()
	old, fresh := filepath.Join(dir, "old.json"), filepath.Join(dir, "fresh.json")
	for _, p := range []string{old, fresh} {
		if err := os.WriteFile(p, []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chtimes(old, epoch.Add(-25*time.Hour), epoch.Add(-25*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(fresh, epoch, epoch); err != nil {
		t.Fatal(err)
	}

	prune(dir, epoch)
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Errorf("old entry still present: %v", err)
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Errorf("fresh entry removed: %v", err)
	}
}

// ForTask names the worktree from the task slug, even for a File with no slug as in
// rendertest.GoldenTasks.
func TestForTaskNamesTheWorktreeFromTaskSlug(t *testing.T) {
	tk := task.Task{
		Slug: "acme-happy-panda-0915",
		File: &task.File{Workspace: "acme", Branch: "you/email"},
	}
	if got, want := ForTask(tk).Worktree, "happy-panda-0915"; got != want {
		t.Errorf("Worktree = %q, want %q", got, want)
	}
}

// ForTask carries the suggested name and leaves the rename key for the caller to fill.
func TestForTaskCarriesTheSuggestedName(t *testing.T) {
	tk := task.Task{Slug: "acme-happy-panda-0915", File: &task.File{Workspace: "acme", SuggestedName: "socket reconnect"}}
	if got := ForTask(tk); got.Suggested != "socket reconnect" || got.RenameKey != "" {
		t.Errorf("Suggested, RenameKey = %q, %q, want the suggestion and no key", got.Suggested, got.RenameKey)
	}
}

// Load checks dirty state itself for a task with no git state, as `bosun statusline` does.
func TestLoadChecksDirtyForATaskWithNoGitState(t *testing.T) {
	f := newFixture(t)
	f.status = " M main.go\n"

	bar := f.load(0, false)
	if !bar.Dirty || f.statuses.Load() != 1 {
		t.Errorf("dirty = %v after %d status calls, want true after 1", bar.Dirty, f.statuses.Load())
	}
}

// Load keeps Dirty from the git poll and runs no git status when t.Git is already set.
func TestLoadKeepsDirtyFromTheGitPoll(t *testing.T) {
	for _, polled := range []bool{true, false} {
		f := newFixture(t)
		if !polled {
			f.status = " M main.go\n"
		}
		tk := f.task()
		tk.Repos = []task.RepoState{{Name: "backend"}}
		if polled {
			tk.Git.Unstaged = 1
		}

		bar := f.loadTask(0, false, tk)
		if bar.Dirty != polled || f.statuses.Load() != 0 {
			t.Errorf("dirty = %v after %d status calls, want %v after 0", bar.Dirty, f.statuses.Load(), polled)
		}
		f.wantFetches(1)
	}
}

func TestSkipDirtyRunsNoStatusAndStillFetches(t *testing.T) {
	f := newFixture(t)
	f.deps.SkipDirty = true
	f.status = " M main.go\n"

	f.load(0, false)
	f.load(time.Second, false)
	f.wantFetches(1)
	f.load(10*time.Second, false)
	f.wantFetches(2)
	if f.statuses.Load() != 0 {
		t.Errorf("status calls = %d, want 0", f.statuses.Load())
	}
}

func TestLoadCountsConflictsAsDirty(t *testing.T) {
	f := newFixture(t)
	tk := f.task()
	tk.Repos = []task.RepoState{{Name: "backend"}}
	tk.Git.Conflicted = 1

	if bar := f.loadTask(0, false, tk); !bar.Dirty {
		t.Error("dirty = false for a worktree with a conflict")
	}
}

func TestLoadChecksDirtyWhenThePollCouldNotReadARepo(t *testing.T) {
	f := newFixture(t)
	f.status = " M main.go\n"
	tk := f.task()
	tk.Repos = []task.RepoState{{Name: "backend", Err: errors.New("index.lock held")}}

	bar := f.loadTask(0, false, tk)
	if !bar.Dirty || f.statuses.Load() != 1 {
		t.Errorf("dirty = %v after %d status calls, want true after 1", bar.Dirty, f.statuses.Load())
	}
}

// taskWithDir is f's task with a history directory.
func (f *fixture) taskWithDir() task.Task {
	t := f.task()
	t.Dir = f.t.TempDir()
	return t
}

func TestLoadRecordsCurrentBranchPR(t *testing.T) {
	f := newFixture(t)
	f.pr = gh.PR{Number: 695, URL: "https://github.com/o/r/pull/695", Title: "Add email", State: "OPEN", HeadOID: "aaa"}
	tk := f.taskWithDir()
	f.loadTask(0, false, tk)

	want := task.RecordedPR{Repo: "backend", NameWithOwner: "o/r", Number: 695, URL: f.pr.URL, Title: "Add email", State: "OPEN"}
	h := task.ReadHistory(tk.Dir, tk.File)
	if len(h.Branches) != 1 || len(h.Branches[0].PRs) != 1 || h.Branches[0].PRs[0] != want {
		t.Fatalf("history = %+v, want %+v recorded on %s", h, want, tk.File.Branch)
	}
	if h.Branches[0].FirstSeen != epoch {
		t.Errorf("FirstSeen = %v, want the load's clock %v", h.Branches[0].FirstSeen, epoch)
	}

	path := filepath.Join(tk.Dir, task.HistoryFileName)
	before, _ := os.Stat(path)
	f.loadTask(time.Hour, true, tk) // same PR again
	after, _ := os.Stat(path)
	if !after.ModTime().Equal(before.ModTime()) {
		t.Error("an unchanged PR rewrote history.json")
	}
}

func TestLoadSetsOtherBranches(t *testing.T) {
	f := newFixture(t)
	tk := f.taskWithDir()
	if _, err := task.UpdateHistory(tk.Dir, tk.File, func(h *task.History) bool {
		return h.Touch("you/old", epoch) && h.Touch("you/older", epoch)
	}); err != nil {
		t.Fatal(err)
	}
	if got := f.loadTask(0, false, tk).OtherBranches; got != 2 {
		t.Errorf("OtherBranches = %d, want 2", got)
	}
}

func TestLoadSkipsAnOldSettledPROnAReusedBranch(t *testing.T) {
	f := newFixture(t)
	f.pr = gh.PR{Number: 12, URL: "https://github.com/o/r/pull/12", State: "MERGED", HeadOID: "old"}
	tk := f.taskWithDir()
	f.loadTask(0, false, tk) // HEAD is aaa, not the merged head

	for _, b := range task.ReadHistory(tk.Dir, tk.File).Branches {
		if len(b.PRs) != 0 {
			t.Errorf("recorded %+v for a PR that is not this branch's", b.PRs)
		}
	}
}

// A PR history already holds stays the branch's once merged with a head past
// HEAD, as after a push from elsewhere: the bar and history show it merged.
func TestLoadKeepsARecordedPRMergedPastHEAD(t *testing.T) {
	f := newFixture(t)
	f.pr = gh.PR{Number: 12, URL: "https://github.com/o/r/pull/12", Title: "Twelve", State: "OPEN", HeadOID: "aaa"}
	tk := f.taskWithDir()
	f.loadTask(0, false, tk)

	f.pr.State, f.pr.HeadOID = "MERGED", "pushed-elsewhere"
	bar := f.loadTask(time.Hour, true, tk)

	if len(bar.Repos) != 1 || !bar.Repos[0].OwnsPR() {
		t.Fatalf("bar repos = %+v, want the merged PR still the branch's", bar.Repos)
	}
	if prs := task.ReadHistory(tk.Dir, tk.File).Branches[0].PRs; len(prs) != 1 || prs[0].State != "MERGED" {
		t.Errorf("history PRs = %+v, want #12 recorded as merged", prs)
	}
}
