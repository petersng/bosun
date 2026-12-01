package task

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/petersng/bosun/internal/agent"
	"github.com/petersng/bosun/internal/events"
	"github.com/petersng/bosun/internal/git"
	"github.com/petersng/bosun/internal/tmux"
	"github.com/petersng/bosun/internal/xexec"
)

// PaneInfo is a session's agent pane; empty Target means the session has
// lost its agent pane.
type PaneInfo = tmux.Pane

// Panes is the tmux dependency, an interface so tests can fake it. Snapshot
// covers every pane in one call, reading no server as no panes; Screens
// captures every screen a pass reads, leaving out any target it could not
// capture.
type Panes interface {
	Snapshot(ctx context.Context) (map[string]PaneInfo, error)
	Screens(ctx context.Context, targets []string) (map[string][]string, error)
}

// Task is one row of the reconciled task list: task.json plus live git and
// tmux state.
type Task struct {
	File     *File
	Dir      string
	Slug     string
	Status   Status
	Since    time.Duration
	Git      git.Status
	Repos    []RepoState
	Pane     PaneInfo
	Session  string
	Prunable bool
	// Provisioning is true while a live process still provisions the task,
	// which an agent launched ahead of its setup leaves out of Status.
	Provisioning bool
	// BranchWarning describes worktrees that disagree on the branch, or a
	// failed sync, either of which leaves the recorded branch unchanged.
	BranchWarning string
}

// Key orders the list by slug, never by status: a status-ordered list slides
// a row under the cursor between seeing it and pressing a key.
func (t Task) Key() string { return t.Slug }

// HasRepoError reports whether any of t's repos could not be read.
func (t Task) HasRepoError() bool {
	return slices.ContainsFunc(t.Repos, func(s RepoState) bool { return s.Err != nil })
}

// gitScope says how much live git state a row needs. A gate reads only
// Status and Prunable; the status poller needs neither.
type gitScope int

const (
	gitNone gitScope = iota
	gitStale
	gitFull
)

// rowConcurrency bounds rows in flight; subprocesses are capped separately
// by the shared xexec limit.
const rowConcurrency = 8

// Reconcile builds the task list from the task directory, git, and a pane
// snapshot. An absent tmux server is not an error; any other pane error is
// returned alongside the disk-built list.
func Reconcile(ctx context.Context, d Deps, panes Panes) ([]Task, error) {
	return reconcile(ctx, d, panes, gitFull)
}

// ReconcileStatus is Reconcile without git, leaving Git, Repos, Prunable and
// BranchWarning zero, cheap enough to poll far more often than git_interval.
func ReconcileStatus(ctx context.Context, d Deps, panes Panes) ([]Task, error) {
	return reconcile(ctx, d, panes, gitNone)
}

// ReconcileOne builds slug's row alone with the staleness check but no
// per-repo status, all a gate reads. A pane error comes back alongside the
// row, as with Reconcile.
func ReconcileOne(ctx context.Context, d Deps, panes Panes, slug string) (Task, error) {
	byName, paneErr := snapshotPanes(ctx, panes)
	return buildTasks(ctx, d, panes, []string{slug}, byName, newWorktreeCache(), gitStale)[0], paneErr
}

// snapshotPanes reads every session's agent pane, or an empty map when there
// are no panes to read.
func snapshotPanes(ctx context.Context, panes Panes) (map[string]PaneInfo, error) {
	if panes == nil {
		return map[string]PaneInfo{}, nil
	}
	snap, err := panes.Snapshot(ctx)
	if err != nil {
		return map[string]PaneInfo{}, err
	}
	return snap, nil
}

func reconcile(ctx context.Context, d Deps, panes Panes, scope gitScope) ([]Task, error) {
	entries, err := os.ReadDir(d.Paths.Worktrees)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil // no tasks yet is not an error
	}
	if err != nil {
		return nil, err
	}

	byName, paneErr := snapshotPanes(ctx, panes)

	var dirs []string
	seen := map[string]bool{}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		dirs = append(dirs, e.Name())
		// Only a shell whose task directory is gone becomes an orphan row.
		seen[SessionName(e.Name())] = true
		seen[ShellSessionName(e.Name())] = true
	}

	out := buildTasks(ctx, d, panes, dirs, byName, newWorktreeCache(), scope)
	for session := range byName {
		if !seen[session] {
			// An orphan's git state was never read; zero must not read as clean.
			out = append(out, Task{
				Status: StatusOrphan, Session: session, Slug: session,
				Git: git.Status{Unknown: true},
			})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key() < out[j].Key() })
	return out, paneErr
}

// buildTasks builds each slug's row, in slugs' order. Every screen is
// captured up front in one Screens call, then rows are built concurrently.
func buildTasks(ctx context.Context, d Deps, panes Panes, slugs []string, byName map[string]PaneInfo, cache *worktreeCache, scope gitScope) []Task {
	files := make([]*File, len(slugs))
	var targets []string
	for i, slug := range slugs {
		files[i], _ = Read(filepath.Join(d.Paths.Worktrees, slug))
		pane := byName[SessionName(slug)]
		if f := files[i]; f != nil {
			// A failed Resolve leaves no patterns, so the row falls through to activity timing.
			if def, _ := agent.Resolve(f.Agent, d.Cfg.Agents[f.Agent]); readsScreen(pane, def) {
				targets = append(targets, pane.Target)
			}
		}
	}
	screens := captureScreens(ctx, panes, targets)

	out := make([]Task, len(slugs))
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(rowConcurrency)
	for i, slug := range slugs {
		pane := byName[SessionName(slug)]
		g.Go(func() error {
			out[i] = buildTask(gctx, d, slug, files[i], pane, screens[pane.Target], cache, scope)
			return nil
		})
	}
	_ = g.Wait() // every row returns nil; a row's own failures land in its Task
	return out
}

// readsScreen reports whether DeriveStatus will read pane's screen: a live
// agent pane whose agent has a status pattern.
func readsScreen(pane PaneInfo, def agent.Definition) bool {
	return pane.Target != "" && !pane.Dead && (len(def.Waiting) > 0 || len(def.Busy) > 0)
}

// captureScreens reads targets' screens in one call. A screen that could not
// be read is left out, so its row falls through to activity timing.
func captureScreens(ctx context.Context, panes Panes, targets []string) map[string][]string {
	if panes == nil || len(targets) == 0 {
		return nil
	}
	screens, _ := panes.Screens(ctx, targets)
	return screens
}

// buildTask assembles one task's row. A nil f (unreadable task.json) yields
// StatusBroken; cache memoizes worktree listings.
func buildTask(ctx context.Context, d Deps, slug string, f *File, pane PaneInfo, screen []string, cache *worktreeCache, scope gitScope) Task {
	dir := filepath.Join(d.Paths.Worktrees, slug)
	if f == nil {
		// No metadata means no repos, so git state is unknown.
		return Task{Slug: slug, Dir: dir, Status: StatusBroken, Git: git.Status{Unknown: true}}
	}

	var states []RepoState
	var gathering sync.WaitGroup
	if scope == gitFull {
		// Gather reads only Repos and Base, which the branch sync never changes.
		gathered := f
		gathering.Go(func() { states, _ = Gather(ctx, d, gathered) })
	}
	var prunable bool
	var warning string
	if scope >= gitStale {
		wts := listRepoWorktrees(ctx, d, f, cache)
		prunable = anyPrunable(wts)
		if scope == gitFull {
			// A failed sync retries next poll; its warning keeps it visible.
			synced, drift, syncErr := syncBranch(ctx, d, dir, f, wts)
			f, warning = synced, warningFor(drift, syncErr)
		}
	}
	gathering.Wait()

	// A session whose agent pane is gone reads like no session at all.
	hasPane := pane.Target != ""

	// Nothing watches a self-exiting agent, so the first reconcile to see the
	// dead pane records the stop.
	if pane.Dead && f.StoppedAt == nil && !f.ExitLogged {
		f = logSelfExit(d, dir, f)
	}

	f = recordAutoLabel(dir, f, d.Cfg.AutoName, pane.Title, slug)

	def, _ := agent.Resolve(f.Agent, d.Cfg.Agents[f.Agent])

	// An agent launched ahead of its setup reads as the agent, not as setup.
	provisioning := f.Provisioning()
	status, since := DeriveStatus(Snapshot{
		SetupState:   f.Setup.State,
		Provisioning: provisioning,
		Stopped:      f.StoppedAt != nil,
		HasSession:   hasPane,
		PaneDead:     pane.Dead,
		Screen:       screen,
		Waiting:      def.Waiting,
		Busy:         def.Busy,
		LastActivity: pane.Activity,
		Now:          d.Now(),
		IdleAfter:    time.Duration(d.Cfg.IdleAfter),
	})

	return Task{
		File: f, Dir: dir, Slug: slug, Status: status, Since: since,
		Git: sumGit(states), Repos: states, Pane: pane, Session: SessionName(slug),
		Prunable: prunable, Provisioning: provisioning, BranchWarning: warning,
	}
}

// logSelfExit records agent_stopped (exited), claiming exit_logged inside
// Update so no second observer logs the same death. Returns the file on disk.
func logSelfExit(d Deps, dir string, f *File) *File {
	var claimed bool
	updated, err := Update(dir, func(cur *File) {
		if cur.StoppedAt != nil || cur.ExitLogged {
			return
		}
		cur.ExitLogged, claimed = true, true
	})
	if err != nil {
		return f
	}
	if claimed && d.Events != nil { // nil for a caller that only reads the list
		d.Events.Log(events.Event{Event: events.AgentStopped, Slug: f.Slug, Reason: "exited"})
	}
	return updated
}

// sumGit folds every repo's counts into one total. Unknown is set when any
// repo's is or any repo could not be read, so a zero total never reads clean.
func sumGit(states []RepoState) git.Status {
	var out git.Status
	for _, s := range states {
		out.Staged += s.Status.Staged
		out.Unstaged += s.Status.Unstaged
		out.Untracked += s.Status.Untracked
		out.Conflicted += s.Status.Conflicted
		out.AheadBase += s.Status.AheadBase
		out.AheadRemote += s.Status.AheadRemote
		out.HasUpstream = out.HasUpstream || s.Status.HasUpstream
		out.Unknown = out.Unknown || s.Status.Unknown || s.Err != nil
	}
	return out
}

// repoWorktree is one repo's entry in its source's git worktree list.
// listed is false when the source could not be listed; found is false when
// no worktree sits at the recorded path.
type repoWorktree struct {
	entry  git.Worktree
	listed bool
	found  bool
}

// listRepoWorktrees looks up every repo's recorded worktree, one cached
// git.List per source.
func listRepoWorktrees(ctx context.Context, d Deps, f *File, cache *worktreeCache) []repoWorktree {
	out := make([]repoWorktree, len(f.Repos))
	g, gctx := errgroup.WithContext(ctx)
	for i, r := range f.Repos {
		g.Go(func() error {
			entries, err := cache.list(gctx, d.Runner, r.Source)
			if err != nil {
				return nil // a source git can't list stays unlisted, never an error
			}
			out[i].listed = true
			out[i].entry, out[i].found = git.FindWorktree(entries, r.Worktree)
			return nil
		})
	}
	_ = g.Wait() // every goroutine above returns nil
	return out
}

// anyPrunable reports whether any listed repo's worktree is missing from
// git's registry or flagged prunable. An unlistable source does not count.
func anyPrunable(wts []repoWorktree) bool {
	for _, w := range wts {
		if w.listed && (!w.found || w.entry.Prunable) {
			return true
		}
	}
	return false
}

// worktreeCache holds one pass's git.List result per repo source, shared by
// the staleness check and the branch sync. It must never outlive the reconcile
// call, or Prunable and the branch sync read stale listings.
type worktreeCache struct {
	mu      sync.Mutex
	results map[string]*worktreeListResult
}

// worktreeListResult holds one source's git.List outcome, computed once.
type worktreeListResult struct {
	mu      sync.Mutex
	done    bool
	entries []git.Worktree
	err     error
}

func newWorktreeCache() *worktreeCache {
	return &worktreeCache{results: map[string]*worktreeListResult{}}
}

// list returns source's worktrees, running git.List at most once per source.
// A cancelled call is not cached, so one interrupted poll cannot answer for
// the next.
func (c *worktreeCache) list(ctx context.Context, r xexec.Runner, source string) ([]git.Worktree, error) {
	c.mu.Lock()
	res, ok := c.results[source]
	if !ok {
		res = &worktreeListResult{}
		c.results[source] = res
	}
	c.mu.Unlock()

	res.mu.Lock()
	defer res.mu.Unlock()
	if !res.done {
		res.entries, res.err = git.List(ctx, r, source)
		res.done = res.err == nil || ctx.Err() == nil
	}
	return res.entries, res.err
}
