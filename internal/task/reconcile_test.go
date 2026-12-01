package task

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/petersng/bosun/internal/config"
	"github.com/petersng/bosun/internal/events"
	"github.com/petersng/bosun/internal/git"
	"github.com/petersng/bosun/internal/xexec"
)

// fakePanes implements Panes from literal maps. A target missing from screens
// is one tmux could not capture; calls records every Screens call's targets.
type fakePanes struct {
	snap    map[string]PaneInfo
	snapErr error
	screens map[string][]string
	calls   *[][]string
}

func (f fakePanes) Snapshot(context.Context) (map[string]PaneInfo, error) {
	if f.snapErr != nil {
		return nil, f.snapErr
	}
	return f.snap, nil
}

func (f fakePanes) Screens(_ context.Context, targets []string) (map[string][]string, error) {
	if f.calls != nil {
		*f.calls = append(*f.calls, slices.Clone(targets))
	}
	out := map[string][]string{}
	for _, t := range targets {
		if screen, ok := f.screens[t]; ok {
			out[t] = screen
		}
	}
	return out, nil
}

// deadPanes is slug's session holding a dead agent pane.
func deadPanes(slug string) fakePanes {
	session := SessionName(slug)
	return fakePanes{snap: map[string]PaneInfo{
		session: {Session: session, Target: "%0", Dead: true},
	}}
}

// barrierRunner parks every git status run in a task's worktree until release
// closes, reporting the slug, so fan-out width is pinned by arrivals.
type barrierRunner struct {
	inner   xexec.Runner
	root    string
	arrived chan string
	release chan struct{}
}

func (b *barrierRunner) run(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
	if slices.Contains(args, "status") {
		for _, a := range append([]string{dir}, args...) {
			if rel, ok := strings.CutPrefix(a, b.root+string(filepath.Separator)); ok {
				slug, _, _ := strings.Cut(rel, string(filepath.Separator))
				b.arrived <- slug
				<-b.release
				break
			}
		}
	}
	return b.inner(ctx, dir, name, args...)
}

// Rows are built concurrently, up to rowConcurrency at a time.
func TestReconcileBuildsRowsConcurrently(t *testing.T) {
	d, _ := fixture(t)
	for i := range rowConcurrency {
		createFixtureTask(t, d, fmt.Sprintf("task%d", i))
	}
	barrier := &barrierRunner{
		inner:   d.Runner,
		root:    d.Paths.Worktrees,
		arrived: make(chan string, 4*rowConcurrency),
		release: make(chan struct{}),
	}
	d.Runner = barrier.run

	done := make(chan struct{})
	go func() {
		defer close(done)
		if _, err := Reconcile(context.Background(), d, nil); err != nil {
			t.Error(err)
		}
	}()

	// Release on exit too, so a shortfall fails instead of hanging.
	var once sync.Once
	release := func() { once.Do(func() { close(barrier.release) }) }
	defer func() { release(); <-done }()

	rows := map[string]bool{}
	for len(rows) < rowConcurrency {
		select {
		case slug := <-barrier.arrived:
			rows[slug] = true
		case <-time.After(30 * time.Second):
			t.Fatalf("%d of %d rows were in flight at once, want the whole fan-out", len(rows), rowConcurrency)
		}
	}
	release()
}

// Each pass makes one Screens call naming only patterned agents' panes; a missed screen falls
// back to activity timing.
func TestReconcileCapturesEveryScreenInOneCall(t *testing.T) {
	d, _ := fixture(t)
	d.Cfg.IdleAfter = config.Duration(30 * time.Second)
	d.Cfg.Agents["plain"] = config.Agent{Cmd: "true"}
	for _, slug := range []string{"waiting", "gone", "plain", "dead"} {
		createFixtureTask(t, d, slug)
	}
	if _, err := Update(filepath.Join(d.Paths.Worktrees, "plain"), func(f *File) { f.Agent = "plain" }); err != nil {
		t.Fatal(err)
	}

	var calls [][]string
	panes := fakePanes{
		snap: map[string]PaneInfo{
			SessionName("waiting"): {Session: SessionName("waiting"), Target: "%1", Activity: d.Now()},
			SessionName("gone"):    {Session: SessionName("gone"), Target: "%2", Activity: d.Now()},
			SessionName("plain"):   {Session: SessionName("plain"), Target: "%3", Activity: d.Now()},
			SessionName("dead"):    {Session: SessionName("dead"), Target: "%4", Dead: true},
		},
		screens: map[string][]string{"%1": {"Do you want to proceed?"}, "%3": {"Do you want to proceed?"}},
		calls:   &calls,
	}

	tasks, err := ReconcileStatus(context.Background(), d, panes)
	if err != nil {
		t.Fatal(err)
	}
	if want := [][]string{{"%2", "%1"}}; !slices.EqualFunc(calls, want, slices.Equal) {
		t.Errorf("Screens calls = %q, want one naming only the live panes whose agent has patterns", calls)
	}
	for slug, want := range map[string]Status{
		"waiting": StatusWaiting, "gone": StatusRunning, "plain": StatusRunning, "dead": StatusExited,
	} {
		if got := findTask(t, tasks, slug).Status; got != want {
			t.Errorf("%s Status = %q, want %q", slug, got, want)
		}
	}
}

// The single-slug pass answers Status and Prunable for less than the whole list costs.
func TestReconcileOneCostsOnlyWhatAGateReads(t *testing.T) {
	d, _ := fixture(t)
	createFixtureTask(t, d, "email")
	createFixtureTask(t, d, "other")

	cr := &countingRunner{inner: d.Runner, calls: map[string]int{}}
	d.Runner = cr.run

	tk, err := ReconcileOne(context.Background(), d, nil, "email")
	if err != nil {
		t.Fatal(err)
	}
	one := cr.total()

	if tk.Slug != "email" || tk.Status != StatusExited {
		t.Errorf("row = %q/%q, want email derived from disk alone", tk.Slug, tk.Status)
	}
	if tk.Prunable {
		t.Error("Prunable = true, want false: the fixture's worktrees are intact")
	}
	if len(tk.Repos) != 0 {
		t.Errorf("Repos = %d, want none: no gate reads a repo's status", len(tk.Repos))
	}

	if _, err := Reconcile(context.Background(), d, nil); err != nil {
		t.Fatal(err)
	}
	if list := cr.total() - one; list <= one {
		t.Errorf("one slug spawned %d and the whole list %d, want the list to cost strictly more", one, list)
	}
}

// The cheaper single-slug pass still detects a stale worktree.
func TestReconcileOneSeesAStaleWorktree(t *testing.T) {
	d, _ := fixture(t)
	f := createFixtureTask(t, d, "email")
	if err := os.RemoveAll(f.Repos[0].Worktree); err != nil {
		t.Fatal(err)
	}

	tk, err := ReconcileOne(context.Background(), d, nil, "email")
	if err != nil {
		t.Fatal(err)
	}
	if !tk.Prunable {
		t.Error("Prunable = false after a worktree was deleted by hand, want true")
	}
}

// findTask returns the task with the given slug, failing the test if absent.
func findTask(t *testing.T, tasks []Task, slug string) Task {
	t.Helper()
	for _, tk := range tasks {
		if tk.Slug == slug {
			return tk
		}
	}
	t.Fatalf("no task with slug %q in %+v", slug, tasks)
	return Task{}
}

func TestReconcileLiveTask(t *testing.T) {
	d, _ := fixture(t)
	d.Cfg.IdleAfter = config.Duration(30 * time.Second)
	f := createFixtureTask(t, d, "email")

	session := SessionName("email")
	panes := fakePanes{snap: map[string]PaneInfo{
		session: {Session: session, Target: "%0", Activity: d.Now()},
	}}

	tasks, err := Reconcile(context.Background(), d, panes)
	if err != nil {
		t.Fatal(err)
	}
	tk := findTask(t, tasks, "email")
	if tk.Status != StatusRunning {
		t.Errorf("Status = %q, want running", tk.Status)
	}
	if tk.Session != session {
		t.Errorf("Session = %q, want %q", tk.Session, session)
	}
	if tk.Dir != filepath.Join(d.Paths.Worktrees, "email") {
		t.Errorf("Dir = %q", tk.Dir)
	}
	if len(tk.Repos) != len(f.Repos) {
		t.Errorf("Repos = %d, want %d", len(tk.Repos), len(f.Repos))
	}
	if tk.Prunable {
		t.Error("Prunable = true, want false for an intact task")
	}
}

// The prompt labels a task until its agent sets a title; placeholders never replace a real one, a
// user name wins, and auto_name off clears the label.
func TestReconcileFollowsTheAgentsTitle(t *testing.T) {
	d, _ := fixture(t)
	d.Cfg.AutoName = config.AutoNameFollow
	createFixtureTask(t, d, "email")
	dir := filepath.Join(d.Paths.Worktrees, "email")
	poll := titlePoll(t, d, "email")

	if _, err := Update(dir, func(f *File) { f.Prompt = "send the digest\nthen test it" }); err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct{ title, want string }{
		{"", "send the digest"},
		{"✳ Email digest", "Email digest"},
		{"⠂ Email digest retries", "Email digest retries"},
		{"✳ Claude Code", "Email digest retries"},
		{"email", "Email digest retries"},
	} {
		if got := DisplayName(poll(step.title).File, "email"); got != step.want {
			t.Errorf("after title %q, DisplayName = %q, want %q", step.title, got, step.want)
		}
		onDisk, err := Read(dir)
		if err != nil {
			t.Fatal(err)
		}
		if onDisk.Title != step.want {
			t.Errorf("after title %q, task.json title = %q, want %q", step.title, onDisk.Title, step.want)
		}
	}

	if _, err := Rename(dir, "Mine"); err != nil {
		t.Fatal(err)
	}
	if got := DisplayName(poll("✳ Something else").File, "email"); got != "Mine" {
		t.Errorf("DisplayName = %q, want the given name to outrank the title", got)
	}
	if _, err := Rename(dir, ""); err != nil {
		t.Fatal(err)
	}

	d.Cfg.AutoName = config.AutoNameOff
	if got := DisplayName(poll("✳ Something else").File, "email"); got != "email" {
		t.Errorf("DisplayName = %q, want the slug with auto_name off", got)
	}
	if onDisk, err := Read(dir); err != nil || onDisk.Title != "" {
		t.Errorf("task.json title = %q (%v), want it cleared with auto_name off", onDisk.Title, err)
	}
}

// titlePoll reconciles d with slug's agent pane showing title, returning slug's row.
func titlePoll(t *testing.T, d Deps, slug string) func(title string) Task {
	session := SessionName(slug)
	return func(title string) Task {
		t.Helper()
		panes := fakePanes{snap: map[string]PaneInfo{
			session: {Session: session, Target: "%0", Activity: d.Now(), Title: title},
		}}
		tasks, err := Reconcile(context.Background(), d, panes)
		if err != nil {
			t.Fatal(err)
		}
		return findTask(t, tasks, slug)
	}
}

// A topic rename survives polls while the agent's title is unchanged, and a later title change
// still wins.
func TestReconcileKeepsATopicRename(t *testing.T) {
	d, _ := fixture(t)
	d.Cfg.AutoName = config.AutoNameFollow
	createFixtureTask(t, d, "email")
	dir := filepath.Join(d.Paths.Worktrees, "email")
	poll := titlePoll(t, d, "email")

	poll("✳ Email digest")
	for i := range 2 {
		if _, err := RecordTopic(dir, config.AutoNameFollow, fmt.Sprint(i), d.Now(), &Verdict{Kind: VerdictNew, Label: "Billing export"}); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if got := DisplayName(poll("✳ Email digest").File, "email"); got != "Billing export" {
			t.Errorf("DisplayName = %q, want the topic rename kept under an unchanged title", got)
		}
	}
	if got := readTask(t, dir).Title; got != "Billing export" {
		t.Errorf("task.json title = %q, want the topic rename kept", got)
	}
	if got := DisplayName(poll("✳ Invoice run").File, "email"); got != "Invoice run" {
		t.Errorf("DisplayName = %q, want a new agent title to win", got)
	}
}

func TestReconcileTaskWithNoSession(t *testing.T) {
	d, _ := fixture(t)
	f := createFixtureTask(t, d, "email")

	tasks, err := Reconcile(context.Background(), d, fakePanes{})
	if err != nil {
		t.Fatal(err)
	}
	tk := findTask(t, tasks, "email")
	if tk.Status != StatusExited {
		t.Errorf("Status = %q, want exited", tk.Status)
	}
	if len(tk.Repos) != len(f.Repos) {
		t.Errorf("Repos = %d, want %d: worktrees must still be reported", len(tk.Repos), len(f.Repos))
	}
}

// A user's pane keeping a session alive after the agent's pane is gone reads as exited.
func TestReconcileSessionWithoutItsAgentPaneReadsExited(t *testing.T) {
	d, _ := fixture(t)
	d.Cfg.IdleAfter = config.Duration(30 * time.Second)
	createFixtureTask(t, d, "email")
	session := SessionName("email")
	panes := fakePanes{snap: map[string]PaneInfo{session: {Session: session, Activity: d.Now()}}}

	tasks, err := Reconcile(context.Background(), d, panes)
	if err != nil {
		t.Fatal(err)
	}
	if tk := findTask(t, tasks, "email"); tk.Status != StatusExited {
		t.Errorf("Status = %q, want exited for a session that lost its agent pane", tk.Status)
	}
}

func TestReconcileBrokenTaskFile(t *testing.T) {
	d, _ := fixture(t)
	dir := filepath.Join(d.Paths.Worktrees, "ghost")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, FileName), []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}

	tasks, err := Reconcile(context.Background(), d, nil)
	if err != nil {
		t.Fatal(err)
	}
	tk := findTask(t, tasks, "ghost")
	if tk.Status != StatusBroken {
		t.Errorf("Status = %q, want broken", tk.Status)
	}
}

func TestReconcileOrphanSession(t *testing.T) {
	d, _ := fixture(t)
	if err := os.MkdirAll(d.Paths.Worktrees, 0o755); err != nil {
		t.Fatal(err)
	}
	session := "bosun/ghost-session"
	panes := fakePanes{snap: map[string]PaneInfo{session: {Session: session}}}

	tasks, err := Reconcile(context.Background(), d, panes)
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 1 {
		t.Fatalf("tasks = %+v, want exactly the orphan", tasks)
	}
	if tasks[0].Status != StatusOrphan || tasks[0].Slug != session || tasks[0].Session != session {
		t.Errorf("task = %+v", tasks[0])
	}
}

// An open shell adds no second row.
func TestReconcileKeepsATasksShellOutOfTheList(t *testing.T) {
	d, _ := fixture(t)
	createFixtureTask(t, d, "email")
	agent, shell := SessionName("email"), ShellSessionName("email")
	panes := fakePanes{snap: map[string]PaneInfo{
		agent: {Session: agent, Target: "%0", Activity: d.Now()},
		shell: {Session: shell, Target: "%1", Activity: d.Now()},
	}}

	tasks, err := Reconcile(context.Background(), d, panes)
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 1 || tasks[0].Slug != "email" {
		t.Errorf("tasks = %+v, want only email's own row", tasks)
	}
}

// A hand-deleted task directory leaves its shell as an orphan row under its session name.
func TestReconcileListsAShellWithNoTaskAsAnOrphan(t *testing.T) {
	d, _ := fixture(t)
	if err := os.MkdirAll(d.Paths.Worktrees, 0o755); err != nil {
		t.Fatal(err)
	}
	session := ShellSessionName("ghost")
	panes := fakePanes{snap: map[string]PaneInfo{session: {Session: session}}}

	tasks, err := Reconcile(context.Background(), d, panes)
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 1 {
		t.Fatalf("tasks = %+v, want exactly the orphan shell", tasks)
	}
	if tasks[0].Status != StatusOrphan || tasks[0].Slug != session || tasks[0].Session != session {
		t.Errorf("task = %+v, want an orphan row named %s", tasks[0], session)
	}
}

// Against a live tmux server, a task's shell stays hidden and an orphaned shell is listed.
func TestReconcileOnARealServerHidesATasksShellAndListsAnOrphanedOne(t *testing.T) {
	d, _ := fixture(t)
	createFixtureTask(t, d, "email")
	c := newTestTmuxClient(t)
	for _, name := range []string{SessionName("email"), ShellSessionName("email"), ShellSessionName("ghost")} {
		startCatSession(t, c, name)
	}
	snap, err := c.Panes(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	tasks, err := Reconcile(context.Background(), d, fakePanes{snap: snap})
	if err != nil {
		t.Fatal(err)
	}
	var rows []string
	for _, tk := range tasks {
		rows = append(rows, tk.Slug)
	}
	if want := []string{ShellSessionName("ghost"), "email"}; !slices.Equal(rows, want) {
		t.Fatalf("rows = %q, want %q: email's shell hidden, ghost's listed", rows, want)
	}
	if orphan := findTask(t, tasks, ShellSessionName("ghost")); orphan.Status != StatusOrphan {
		t.Errorf("Status = %q, want orphan for a shell with no task directory", orphan.Status)
	}
}

func TestReconcilePrunableWorktree(t *testing.T) {
	d, _ := fixture(t)
	f := createFixtureTask(t, d, "email")

	// Deleted behind git's back, which is what "prunable" means.
	if err := os.RemoveAll(f.Repos[1].Worktree); err != nil {
		t.Fatal(err)
	}

	tasks, err := Reconcile(context.Background(), d, nil)
	if err != nil {
		t.Fatal(err)
	}
	tk := findTask(t, tasks, "email")
	if !tk.Prunable {
		t.Error("Prunable = false, want true for a hand-deleted worktree")
	}
}

// A failing repo keeps its own reason without blanking its sibling's counts.
func TestReconcileKeepsHealthySiblingWhenOneRepoFails(t *testing.T) {
	d, _ := fixture(t)
	f := createFixtureTask(t, d, "email")

	// backend (Repos[0]) gets a change; shared (Repos[1]) fails git status below.
	if err := os.WriteFile(filepath.Join(f.Repos[0].Worktree, "dirty.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	failing := f.Repos[1].Worktree
	real := d.Runner
	d.Runner = func(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
		if dir == failing && name == "git" && slices.Contains(args, "status") {
			return nil, &xexec.ExitError{Cmd: "git status", Code: 128, Stderr: "fatal: detected dubious ownership"}
		}
		return real(ctx, dir, name, args...)
	}

	tasks, err := Reconcile(context.Background(), d, nil)
	if err != nil {
		t.Fatal(err)
	}
	tk := findTask(t, tasks, "email")
	if len(tk.Repos) != 2 {
		t.Fatalf("Repos = %d, want 2 even though one failed", len(tk.Repos))
	}

	backend := tk.Repos[0]
	if backend.Err != nil {
		t.Errorf("backend.Err = %v, want nil: it gathered fine", backend.Err)
	}
	if backend.Status.Untracked != 1 {
		t.Errorf("backend.Status.Untracked = %d, want 1: the healthy sibling's real count must survive", backend.Status.Untracked)
	}

	shared := tk.Repos[1]
	if shared.Err == nil {
		t.Fatal("shared.Err is nil, want the git status failure reason")
	}
	if !strings.Contains(shared.Err.Error(), "dubious ownership") {
		t.Errorf("shared.Err = %q, want it to name the real failure", shared.Err)
	}
	if shared.Status != (git.Status{}) {
		t.Errorf("shared.Status = %+v, want the zero value: an unread repo is never claimed clean", shared.Status)
	}

	if _, err := Gather(context.Background(), d, f); err == nil {
		t.Error("Gather's own error return is nil, want non-nil so Remove's safety check still refuses on unverifiable state")
	}
}

// An unreadable repo carries Unknown into the task total and names itself.
func TestReconcileMakesAnUnreadableRepoUnknownInTheTotal(t *testing.T) {
	d, _ := fixture(t)
	f := createFixtureTask(t, d, "email")

	failing := f.Repos[1].Worktree
	real := d.Runner
	d.Runner = func(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
		if dir == failing && name == "git" && slices.Contains(args, "status") {
			return nil, &xexec.ExitError{Cmd: "git status", Code: 128, Stderr: "fatal: detected dubious ownership"}
		}
		return real(ctx, dir, name, args...)
	}

	tasks, err := Reconcile(context.Background(), d, nil)
	if err != nil {
		t.Fatal(err)
	}
	tk := findTask(t, tasks, "email")
	if !tk.Git.Unknown {
		t.Errorf("Git = %+v, want Unknown: one repo's status could not be read at all", tk.Git)
	}
	if firstRepoErr(tk.Repos) == nil {
		t.Error("no repo named as unreadable, want the failing repo's own state to say which it was")
	}
}

// An unreadable task.json reports git as Unknown rather than a zero total.
func TestReconcileMarksABrokenTaskUnknown(t *testing.T) {
	d, _ := fixture(t)
	dir := filepath.Join(d.Paths.Worktrees, "ghost")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, FileName), []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}

	tasks, err := Reconcile(context.Background(), d, nil)
	if err != nil {
		t.Fatal(err)
	}
	if tk := findTask(t, tasks, "ghost"); !tk.Git.Unknown {
		t.Errorf("Git = %+v for a broken task, want Unknown", tk.Git)
	}
}

// The first reader of a dead pane logs agent_stopped (exited) and claims exit_logged once.
func TestReconcileLogsASelfExitOnce(t *testing.T) {
	d, _ := fixture(t)
	createFixtureTask(t, d, "email")
	panes := deadPanes("email")

	for range 3 {
		tasks, err := Reconcile(context.Background(), d, panes)
		if err != nil {
			t.Fatal(err)
		}
		if tk := findTask(t, tasks, "email"); tk.Status != StatusExited {
			t.Fatalf("Status = %q, want exited", tk.Status)
		}
	}

	if got := countStops(t, d, "exited"); got != 1 {
		t.Errorf("agent_stopped reason=exited events = %d, want exactly 1 across three polls", got)
	}
	onDisk, err := Read(filepath.Join(d.Paths.Worktrees, "email"))
	if err != nil {
		t.Fatal(err)
	}
	if !onDisk.ExitLogged {
		t.Error("task.json exit_logged = false, want the claim recorded")
	}
}

// A deliberate stop's stopped_at suppresses the self-exit log.
func TestReconcileNeverLogsASelfExitForADeliberateStop(t *testing.T) {
	d, _ := fixture(t)
	createFixtureTask(t, d, "email")
	dir := filepath.Join(d.Paths.Worktrees, "email")
	stopped := time.Now().UTC()
	if _, err := Update(dir, func(f *File) { f.StoppedAt = &stopped }); err != nil {
		t.Fatal(err)
	}

	panes := deadPanes("email")
	tasks, err := Reconcile(context.Background(), d, panes)
	if err != nil {
		t.Fatal(err)
	}
	if tk := findTask(t, tasks, "email"); tk.Status != StatusStopped {
		t.Fatalf("Status = %q, want stopped", tk.Status)
	}
	if got := countStops(t, d, "exited"); got != 0 {
		t.Errorf("agent_stopped reason=exited events = %d, want 0 for a deliberate stop", got)
	}
}

// Two writers racing over one dead pane record the stop only once.
func TestSelfExitIsClaimedByExactlyOneObserver(t *testing.T) {
	d, _ := fixture(t)
	createFixtureTask(t, d, "email")
	other := d
	other.Events = events.New(eventsPath(d), 1<<20, time.Now)
	panes := deadPanes("email")

	var wg sync.WaitGroup
	for _, deps := range []Deps{d, other} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := Reconcile(context.Background(), deps, panes); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()

	if got := countStops(t, d, "exited"); got != 1 {
		t.Errorf("agent_stopped reason=exited events = %d, want exactly 1 from two observers", got)
	}
}

// eventsPath is where fixture's event log lives, beside the worktree root.
func eventsPath(d Deps) string {
	return filepath.Join(filepath.Dir(d.Paths.Worktrees), "events.jsonl")
}

// countStops counts agent_stopped events carrying reason in fixture's log.
func countStops(t *testing.T, d Deps, reason string) int {
	t.Helper()
	var n int
	for _, e := range readEvents(t, eventsPath(d)) {
		if e.Event == events.AgentStopped && e.Reason == reason {
			n++
		}
	}
	return n
}

// A cancelled listing is not the answer later callers get.
func TestWorktreeCacheDoesNotCacheACancelledListing(t *testing.T) {
	d, _ := fixture(t)
	createFixtureTask(t, d, "email")
	source := d.Cfg.Repos[0].Path

	cache := newWorktreeCache()
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := cache.list(cancelled, d.Runner, source); err == nil {
		t.Fatal("a listing on a cancelled context returned no error")
	}

	entries, err := cache.list(context.Background(), d.Runner, source)
	if err != nil || len(entries) == 0 {
		t.Errorf("second caller got %d entries, err %v: it inherited the first caller's cancellation", len(entries), err)
	}
}

func TestReconcileNoServerIsNotAnError(t *testing.T) {
	d, _ := fixture(t)
	createFixtureTask(t, d, "email")

	// tmux.Client.Panes reads no server as an empty snapshot.
	tasks, err := Reconcile(context.Background(), d, fakePanes{snap: map[string]PaneInfo{}})
	if err != nil {
		t.Fatalf("Reconcile returned an error for a missing tmux server: %v", err)
	}
	tk := findTask(t, tasks, "email")
	if tk.Status != StatusExited {
		t.Errorf("Status = %q, want exited when the server is down", tk.Status)
	}
}

// Only an absent server is swallowed; any other pane error surfaces rather than rendering false
// exits.
func TestReconcilePaneErrorIsReturned(t *testing.T) {
	d, _ := fixture(t)
	createFixtureTask(t, d, "email")

	tasks, err := Reconcile(context.Background(), d, fakePanes{snapErr: errors.New("permission denied")})
	if err == nil {
		t.Fatal("Reconcile err = nil, want the pane error surfaced rather than swallowed")
	}
	// The disk-built list still comes back.
	findTask(t, tasks, "email")
}

// countingRunner wraps a Runner and counts invocations by directory and
// command line.
type countingRunner struct {
	inner xexec.Runner
	mu    sync.Mutex
	calls map[string]int
}

func (c *countingRunner) run(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
	key := dir + "|" + name + " " + strings.Join(args, " ")
	c.mu.Lock()
	c.calls[key]++
	c.mu.Unlock()
	return c.inner(ctx, dir, name, args...)
}

func (c *countingRunner) count(dir, name string, args ...string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls[dir+"|"+name+" "+strings.Join(args, " ")]
}

// total is every subprocess counted so far.
func (c *countingRunner) total() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, v := range c.calls {
		n += v
	}
	return n
}

// Two tasks sharing a repo cost one `git worktree list` per Reconcile.
func TestReconcileDedupesSharedRepoListing(t *testing.T) {
	d, _ := fixture(t)
	f := createFixtureTask(t, d, "one")
	createFixtureTask(t, d, "two")

	cr := &countingRunner{inner: d.Runner, calls: map[string]int{}}
	d.Runner = cr.run

	if _, err := Reconcile(context.Background(), d, nil); err != nil {
		t.Fatal(err)
	}

	sharedSource := f.Repos[1].Source // "shared", referenced by both tasks
	if got := cr.count(sharedSource, "git", "worktree", "list", "--porcelain"); got != 1 {
		t.Errorf("git worktree list calls against %s = %d, want exactly 1", sharedSource, got)
	}
}

// A worktree turning prunable between calls is detected on the second.
func TestReconcilePrunableCacheDoesNotLeakAcrossCalls(t *testing.T) {
	d, _ := fixture(t)
	f := createFixtureTask(t, d, "email")

	tasks, err := Reconcile(context.Background(), d, nil)
	if err != nil {
		t.Fatal(err)
	}
	if findTask(t, tasks, "email").Prunable {
		t.Fatal("Prunable = true before the worktree was touched")
	}

	if err := os.RemoveAll(f.Repos[1].Worktree); err != nil {
		t.Fatal(err)
	}

	tasks, err = Reconcile(context.Background(), d, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !findTask(t, tasks, "email").Prunable {
		t.Error("Prunable = false on the second call, want true: a cache surviving across calls would miss this")
	}
}

func TestReconcileEmptyWorktreeRootIsNotAnError(t *testing.T) {
	d, _ := fixture(t) // no task ever created, so Worktrees does not exist yet
	tasks, err := Reconcile(context.Background(), d, nil)
	if err != nil || len(tasks) != 0 {
		t.Fatalf("Reconcile = %v, %v, want no tasks and no error", tasks, err)
	}

	if err := os.MkdirAll(d.Paths.Worktrees, 0o755); err != nil {
		t.Fatal(err)
	}
	tasks, err = Reconcile(context.Background(), d, nil)
	if err != nil || len(tasks) != 0 {
		t.Fatalf("Reconcile over an existing empty root = %v, %v, want no tasks and no error", tasks, err)
	}
}

func TestReconcileOrderIsStableAndNotStatusDependent(t *testing.T) {
	d, _ := fixture(t)
	d.Cfg.IdleAfter = config.Duration(30 * time.Second)

	// Out of alphabetical order and in different statuses, so a status order
	// would differ from the one asserted.
	createFixtureTask(t, d, "mike")
	createFixtureTask(t, d, "alpha")
	dir := filepath.Join(d.Paths.Worktrees, "zeta")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, FileName), []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}

	orphanSession := "bosun/orphan"
	panes := fakePanes{snap: map[string]PaneInfo{
		SessionName("alpha"): {Session: SessionName("alpha"), Target: "%1", Activity: d.Now()},
		orphanSession:        {Session: orphanSession},
	}}

	tasks, err := Reconcile(context.Background(), d, panes)
	if err != nil {
		t.Fatal(err)
	}

	want := []string{"alpha", orphanSession, "mike", "zeta"}
	if len(tasks) != len(want) {
		t.Fatalf("tasks = %+v, want %d entries", tasks, len(want))
	}
	for i, slug := range want {
		if tasks[i].Key() != slug {
			t.Errorf("tasks[%d].Key() = %q, want %q", i, tasks[i].Key(), slug)
		}
	}
	// Confirm the mix of statuses this ordering must survive.
	if findTask(t, tasks, "alpha").Status != StatusRunning ||
		findTask(t, tasks, "mike").Status != StatusExited ||
		findTask(t, tasks, "zeta").Status != StatusBroken ||
		findTask(t, tasks, orphanSession).Status != StatusOrphan {
		t.Errorf("tasks = %+v, want a running/exited/broken/orphan mix", tasks)
	}
}

// One repo's unknown ahead count makes the task total Unknown.
func TestReconcileCarriesUnknownIntoTheTaskTotal(t *testing.T) {
	d, _ := fixture(t)
	f := createFixtureTask(t, d, "email")
	commitIn(t, f.Repos[0].Worktree, "work.txt", "a commit only this branch has")
	for _, r := range d.Cfg.Repos {
		runGit(t, r.Path, "branch", "-m", "main", "trunk")
	}

	tasks, err := Reconcile(context.Background(), d, nil)
	if err != nil {
		t.Fatal(err)
	}
	tk := findTask(t, tasks, "email")
	if !tk.Repos[0].Status.Unknown {
		t.Fatalf("backend repo status = %+v, want Unknown", tk.Repos[0].Status)
	}
	if !tk.Git.Unknown {
		t.Errorf("task total = %+v, want Unknown carried up from the repo", tk.Git)
	}
}

// ReconcileStatus matches Reconcile's Status and Pane while running no git.
func TestReconcileStatusNeverGathersGit(t *testing.T) {
	d, _ := fixture(t)
	d.Cfg.IdleAfter = config.Duration(30 * time.Second)
	createFixtureTask(t, d, "email")

	var mu sync.Mutex
	var calls int
	real := d.Runner
	d.Runner = func(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
		mu.Lock()
		calls++
		mu.Unlock()
		return real(ctx, dir, name, args...)
	}

	session := SessionName("email")
	panes := fakePanes{snap: map[string]PaneInfo{
		session: {Session: session, Target: "%0", Activity: d.Now()},
	}}

	tasks, err := ReconcileStatus(context.Background(), d, panes)
	if err != nil {
		t.Fatal(err)
	}
	tk := findTask(t, tasks, "email")
	if tk.Status != StatusRunning {
		t.Errorf("Status = %q, want running: pane-derived status must still work", tk.Status)
	}
	if tk.Session != session {
		t.Errorf("Session = %q, want %q", tk.Session, session)
	}
	if got := calls; got != 0 {
		t.Errorf("git subprocess calls = %d, want 0", got)
	}
	if tk.Repos != nil {
		t.Errorf("Repos = %+v, want nil: no git was gathered", tk.Repos)
	}
	if tk.Git != (git.Status{}) {
		t.Errorf("Git = %+v, want the zero value", tk.Git)
	}
	if tk.Prunable {
		t.Error("Prunable = true, want false: no git worktree list was run")
	}

	// Reconcile does run git through the same runner, proving the wrapper bites.
	mu.Lock()
	calls = 0
	mu.Unlock()
	if _, err := Reconcile(context.Background(), d, panes); err != nil {
		t.Fatal(err)
	}
	if got := calls; got == 0 {
		t.Error("git subprocess calls = 0 for Reconcile, want at least one: the counting wrapper itself must be live")
	}
}

func TestReconcileSyncsARenamedBranchOnlyWhenGatheringGit(t *testing.T) {
	d, _ := fixture(t)
	f := createFixtureTask(t, d, "email")
	dir := filepath.Join(d.Paths.Worktrees, "email")
	renameTaskBranch(t, f.Repos, "you/email-renamed")

	if _, err := ReconcileStatus(context.Background(), d, nil); err != nil {
		t.Fatal(err)
	}
	if got := recordedBranch(t, dir); got != "you/email" {
		t.Fatalf("task.json branch after a status-only poll = %q, want you/email untouched", got)
	}

	tasks, err := Reconcile(context.Background(), d, nil)
	if err != nil {
		t.Fatal(err)
	}
	tk := findTask(t, tasks, "email")
	if tk.File.Branch != "you/email-renamed" || tk.BranchWarning != "" {
		t.Errorf("task branch = %q, warning = %q, want you/email-renamed and no warning", tk.File.Branch, tk.BranchWarning)
	}
	if got := recordedBranch(t, dir); got != "you/email-renamed" {
		t.Errorf("task.json branch after a git poll = %q, want you/email-renamed", got)
	}
}

func TestReconcileReportsBranchWarning(t *testing.T) {
	d, _ := fixture(t)
	f := createFixtureTask(t, d, "email")
	renameTaskBranch(t, f.Repos[:1], "you/email-renamed")

	tasks, err := Reconcile(context.Background(), d, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := "backend on you/email-renamed, shared on you/email; task.json records you/email"
	if tk := findTask(t, tasks, "email"); tk.BranchWarning != want {
		t.Errorf("BranchWarning = %q, want %q", tk.BranchWarning, want)
	}
}

// A failed reflog read reaches the task as a BranchWarning.
func TestReconcileReportsAFailedSyncAsBranchWarning(t *testing.T) {
	d, f, _ := emailTask(t)
	renameTaskBranch(t, f.Repos, "you/email-renamed")
	real := d.Runner
	d.Runner = func(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
		if name == "git" && len(args) > 0 && args[0] == "reflog" {
			return nil, &xexec.ExitError{Cmd: "git reflog", Code: 128, Stderr: "fatal: broken reflog"}
		}
		return real(ctx, dir, name, args...)
	}

	tasks, err := Reconcile(context.Background(), d, nil)
	if err != nil {
		t.Fatal(err)
	}
	tk := findTask(t, tasks, "email")
	if !strings.HasPrefix(tk.BranchWarning, "syncing the branch:") {
		t.Errorf("BranchWarning = %q, want it to start with %q", tk.BranchWarning, "syncing the branch:")
	}
}

func TestHasRepoErrorReportsAnyUnreadableRepo(t *testing.T) {
	ok := RepoState{Name: "backend"}
	bad := RepoState{Name: "shared", Err: errors.New("not a git repository")}
	for _, tc := range []struct {
		repos []RepoState
		want  bool
	}{
		{nil, false},
		{[]RepoState{ok}, false},
		{[]RepoState{ok, bad}, true},
		{[]RepoState{bad}, true},
	} {
		if got := (Task{Repos: tc.repos}).HasRepoError(); got != tc.want {
			t.Errorf("HasRepoError(%+v) = %v, want %v", tc.repos, got, tc.want)
		}
	}
}
