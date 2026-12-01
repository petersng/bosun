// Package prstatus keeps the PR bar's data: one cache entry per worktree and
// branch, refetched from GitHub on a schedule that speeds up while something
// is changing, and shared by every process that draws the bar.
package prstatus

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/petersng/bosun/internal/autoname"
	"github.com/petersng/bosun/internal/config"
	"github.com/petersng/bosun/internal/gh"
	"github.com/petersng/bosun/internal/git"
	"github.com/petersng/bosun/internal/paths"
	"github.com/petersng/bosun/internal/task"
	"github.com/petersng/bosun/internal/xexec"
)

const (
	// cacheVersion gates a cache file's format: readEntry treats a mismatch
	// as missing, so a schema change never misreads an older entry as data.
	cacheVersion = 1

	// slowInterval paces a repo with nothing left to change: no GitHub
	// remote, or a PR already merged or closed at the current HEAD.
	slowInterval = 10 * time.Minute

	// changeWindow keeps the fast rate after a commit or push, covering the
	// seconds GitHub takes to list the checks a push starts.
	changeWindow = 2 * time.Minute

	// lockStale is when a lock counts as abandoned: past gh's own 30s timeout.
	lockStale = 45 * time.Second

	// pruneAfter removes entries for worktrees and branches long gone.
	pruneAfter = 24 * time.Hour
)

// Bar is everything the PR bar shows for one task. Name is task.Label, "" when
// unset; the bar keeps Worktree beside it so both label and slug show.
type Bar struct {
	Name                        string
	Workspace, Worktree, Branch string

	// Dirty is whether any repo has staged, unstaged or conflicted changes.
	Dirty bool

	// Labeled prefixes each PR segment with its repo's name, for a task that
	// spans more than one repo.
	Labeled bool

	// Setup is whether setup is still running beside the agent.
	Setup bool

	// Suggested is a pending topic-check name, "" when none. RenameKey is the
	// key that answers it on this surface, "" for a hint without one.
	Suggested, RenameKey string

	// OtherBranches counts the task's recorded branches besides Branch.
	OtherBranches int

	Repos []Repo
}

// Repo is one repo's PR segment.
type Repo struct {
	Name string

	// Head is the repo's HEAD, which a merged or closed PR must still point at
	// to be shown as this branch's PR.
	Head string

	PR gh.PR

	// Recorded is set when the task's history already holds PR for this
	// branch, which makes it the branch's whatever Head is.
	Recorded bool

	// Age is the last successful fetch's age, set only once it is stale.
	Age time.Duration

	// Err is the last fetch's failure, "" when it succeeded.
	Err string

	// Ahead and Dirty describe local work past the base. Load leaves both
	// zero; only callers listing PR actions fill them, for a repo with no PR.
	Ahead int
	Dirty bool
}

// OwnsPR reports whether r's pull request is this branch's. A merged or closed
// PR whose head is not HEAD, and that history does not hold, is an old PR on
// a reused branch name.
func (r Repo) OwnsPR() bool {
	if r.PR.Number == 0 {
		return false
	}
	return r.Recorded || r.PR.OwnedBy(r.Head)
}

// FailedRepo is the first repo whose last fetch failed, if any.
func (b Bar) FailedRepo() (Repo, bool) {
	for _, r := range b.Repos {
		if r.Err != "" {
			return r, true
		}
	}
	return Repo{}, false
}

// Deps is what Load needs. A nil Fetch turns PR fetching off (pr_status off or
// no gh). SkipDirty drops the per-repo git status behind Bar.Dirty.
type Deps struct {
	Git       xexec.Runner
	Fetch     func(ctx context.Context, dir, branch string) (gh.PR, error)
	Cache     string
	Now       func() time.Time
	Interval  time.Duration
	SkipDirty bool
}

// Interval is pr_interval, or the config default for an unset one.
func Interval(configured time.Duration) time.Duration {
	if configured > 0 {
		return configured
	}
	return time.Duration(config.Defaults().PRInterval)
}

// FastInterval is the refetch rate while something changes, and how often
// tmux and the dashboard ask Load for a bar.
func FastInterval(configured time.Duration) time.Duration {
	return Interval(configured) / 2
}

// RowInterval is the dashboard PR column's interval: six times pr_interval,
// since the column loads every task where the bar loads only the selected one.
func RowInterval(configured time.Duration) time.Duration {
	return 6 * Interval(configured)
}

// ForTask is t's bar with no PR data, shown before a load returns. Worktree
// comes from t.Slug, as in render.RowFor, since not every caller sets File.Slug.
func ForTask(t task.Task) Bar {
	f := t.File
	if f == nil {
		return Bar{}
	}
	return Bar{
		Name:      task.Label(f),
		Workspace: f.Workspace,
		Worktree:  autoname.TrimWorkspace(t.Slug, f.Workspace),
		Branch:    f.Branch,
		Setup:     t.Provisioning,
		Suggested: f.SuggestedName,
		Dirty:     t.Git.Staged > 0 || t.Git.Unstaged > 0 || t.Git.Conflicted > 0,
		Labeled:   len(f.Repos) > 1,
	}
}

// Load builds t's bar from local git state and cached PRs, fetching a due repo
// (any, with force) no other process is fetching. Dirty runs git status only
// when t has no readable git state and d.SkipDirty is unset. Repos load
// concurrently and keep t's order. Each repo's PR is recorded in the task's
// history, best effort.
func Load(ctx context.Context, d Deps, t task.Task, force bool) Bar {
	b := ForTask(t)
	if t.File == nil {
		return b
	}
	var history task.History
	if t.Dir != "" {
		history = task.ReadHistory(t.Dir, t.File)
		b.OtherBranches = history.Others(t.File.Branch)
	}
	checkDirty := !d.SkipDirty && (len(t.Repos) == 0 || t.HasRepoError())
	loaded := make([]loadedRepo, len(t.File.Repos))
	var wg sync.WaitGroup
	for i, r := range t.File.Repos {
		wg.Go(func() {
			if _, err := os.Stat(r.Worktree); err != nil {
				return
			}
			loaded[i].found = true
			var dirty sync.WaitGroup
			if checkDirty {
				dirty.Go(func() { loaded[i].dirty = git.HasTrackedChanges(ctx, d.Git, r.Worktree) })
			}
			loaded[i].seg = d.repo(ctx, r, t.File.Branch, force)
			dirty.Wait()
		})
	}
	wg.Wait() // a repo's failure lands in its own segment
	if checkDirty {
		b.Dirty = slices.ContainsFunc(loaded, func(l loadedRepo) bool { return l.dirty })
	}
	for _, l := range loaded {
		if l.found {
			l.seg.Recorded = history.Holds(t.File.Branch, l.seg.PR)
			b.Repos = append(b.Repos, l.seg)
		}
	}
	if t.Dir != "" {
		d.recordPRs(t, history, b.Repos)
	}
	return b
}

// recordPRs writes each repo's PR into the task's history when it differs
// from what history already holds, so a steady poll takes no lock.
func (d Deps) recordPRs(t task.Task, history task.History, repos []Repo) {
	now := d.Now()
	var changed []task.RecordedPR
	for _, r := range repos {
		rec, ok := task.RecordedPRFrom(r.Name, r.PR)
		if !r.OwnsPR() || !ok {
			continue
		}
		if held, ok := history.PR(t.File.Branch, rec.NameWithOwner, rec.Number); !ok || held != rec {
			changed = append(changed, rec)
		}
	}
	if len(changed) == 0 {
		return
	}
	_, _ = task.UpdateHistory(t.Dir, t.File, func(h *task.History) bool {
		wrote := h.Touch(t.File.Branch, now)
		for _, rec := range changed {
			wrote = h.RecordPR(t.File.Branch, rec, now) || wrote
		}
		return wrote
	})
}

// loadedRepo is one repo's share of Load; found is false for a missing worktree.
type loadedRepo struct {
	seg          Repo
	found, dirty bool
}

// Invalidate makes a worktree's next Load fetch at once and keep the fast
// rate for changeWindow, for a caller that just pushed or opened a PR.
func Invalidate(cache, worktree, branch string, now time.Time) {
	if cache == "" {
		return
	}
	path := entryPath(cache, worktree, branch)
	if os.MkdirAll(filepath.Dir(path), 0o700) != nil {
		return
	}
	e := readEntry(path, worktree, branch)
	e.AttemptedAt, e.ChangedAt = time.Time{}, now
	writeEntry(path, e, now)
}

// repo builds one repo's PR segment, fetching when the entry is due or force
// is set. With no Fetch, nothing reads Head, so it skips both git calls.
func (d Deps) repo(ctx context.Context, r task.RepoRef, branch string, force bool) Repo {
	if d.Fetch == nil || d.Cache == "" {
		return Repo{Name: r.Name}
	}
	head, upstream := git.HeadAndUpstream(ctx, d.Git, r.Worktree)
	seg := Repo{Name: r.Name, Head: head}
	interval := Interval(d.Interval)
	path := entryPath(d.Cache, r.Worktree, branch)
	e := readEntry(path, r.Worktree, branch)
	if force || e.due(d.Now(), head, upstream, interval) {
		e = d.refresh(ctx, path, r.Worktree, branch, head, upstream, interval, force)
	}
	seg.PR, seg.Err = e.PR, e.Err
	if age := d.Now().Sub(e.FetchedAt); !e.FetchedAt.IsZero() && age > 2*interval && (seg.PR.Number != 0 || seg.Err != "") {
		seg.Age = age
	}
	return seg
}

// refresh fetches one repo's PR under its lock and records the attempt. A lock
// held elsewhere means another process is fetching, so the cache is returned.
func (d Deps) refresh(ctx context.Context, path, worktree, branch, head, upstream string, interval time.Duration, force bool) entry {
	if os.MkdirAll(filepath.Dir(path), 0o700) != nil {
		return readEntry(path, worktree, branch)
	}
	unlock, ok := acquire(path+".lock", d.Now())
	if !ok {
		return readEntry(path, worktree, branch)
	}
	defer unlock()

	// Another process may have fetched between this one's check and its lock.
	e := readEntry(path, worktree, branch)
	now := d.Now()
	if !force && !e.due(now, head, upstream, interval) {
		return e
	}
	if !e.AttemptedAt.IsZero() && (head != e.Head || upstream != e.Upstream) {
		e.ChangedAt = now
	}
	e.Head, e.Upstream, e.AttemptedAt = head, upstream, now

	pr, err := d.Fetch(ctx, worktree, branch)
	switch {
	case err == nil:
		e.PR, e.FetchedAt, e.Err, e.NotGitHub = pr, now, "", false
	case errors.Is(err, gh.ErrNotGitHub):
		e.PR, e.FetchedAt, e.Err, e.NotGitHub = gh.PR{}, now, "", true
	default:
		e.Err = err.Error()
	}

	// An Invalidate may have landed on disk while Fetch ran; its reset
	// AttemptedAt would otherwise be lost under this write. The strict After
	// keeps this from repeating once nothing newer has invalidated the entry.
	if cur := readEntry(path, worktree, branch); cur.AttemptedAt.IsZero() && cur.ChangedAt.After(e.ChangedAt) {
		e.AttemptedAt, e.ChangedAt = time.Time{}, cur.ChangedAt
	}
	writeEntry(path, e, now)
	return e
}

// entry is one worktree and branch's cache file.
type entry struct {
	Version     int       `json:"version"`
	Worktree    string    `json:"worktree"`
	Branch      string    `json:"branch"`
	PR          gh.PR     `json:"pr"`
	FetchedAt   time.Time `json:"fetched_at"`
	AttemptedAt time.Time `json:"attempted_at"`
	Err         string    `json:"err,omitempty"`
	Head        string    `json:"head"`
	Upstream    string    `json:"upstream"`
	ChangedAt   time.Time `json:"changed_at"`
	NotGitHub   bool      `json:"not_github,omitempty"`
}

// due reports whether e needs a fetch now; the refresh rules, first match wins.
func (e entry) due(now time.Time, head, upstream string, interval time.Duration) bool {
	since := now.Sub(e.AttemptedAt)
	switch {
	case e.AttemptedAt.IsZero():
		return true
	case e.NotGitHub || e.settled(head):
		return since >= slowInterval
	case head != e.Head || upstream != e.Upstream:
		return true
	case e.PR.Pending > 0,
		e.PR.State == gh.StateOpen && e.PR.MergeState == gh.MergeUnknown,
		now.Sub(e.ChangedAt) < changeWindow:
		return since >= FastInterval(interval)
	default:
		return since >= interval
	}
}

// settled reports whether e's PR is merged or closed at head, with nothing
// about it left to change.
func (e entry) settled(head string) bool {
	return e.PR.Settled() && e.PR.HeadOID == head
}

// entryPath is a worktree and branch's cache file, named by their hash.
func entryPath(cache, worktree, branch string) string {
	sum := sha256.Sum256([]byte(worktree + "\x00" + branch))
	return filepath.Join(cache, "pr", hex.EncodeToString(sum[:8])+".json")
}

// readEntry returns the cached entry, or a fresh one when the file is missing,
// unreadable, from another version, or a hash collision.
func readEntry(path, worktree, branch string) entry {
	fresh := entry{Version: cacheVersion, Worktree: worktree, Branch: branch}
	data, err := os.ReadFile(path)
	if err != nil {
		return fresh
	}
	var e entry
	if json.Unmarshal(data, &e) != nil || e.Version != cacheVersion || e.Worktree != worktree || e.Branch != branch {
		return fresh
	}
	return e
}

// writeEntry stores e and prunes old entries. A failed write only costs a
// refetch, so it is not reported.
func writeEntry(path string, e entry, now time.Time) {
	data, err := json.Marshal(e)
	if err != nil || paths.WriteAtomic(path, data, 0o600) != nil {
		return
	}
	prune(filepath.Dir(path), now)
}

// prune deletes every file in dir untouched for pruneAfter.
func prune(dir string, now time.Time) {
	files, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, f := range files {
		if info, err := f.Info(); err == nil && now.Sub(info.ModTime()) > pruneAfter {
			_ = os.Remove(filepath.Join(dir, f.Name()))
		}
	}
}

// acquire takes lockPath, replacing a lock older than lockStale, which only a
// process that died mid-fetch leaves behind.
func acquire(lockPath string, now time.Time) (unlock func(), ok bool) {
	for range 2 {
		f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			_ = f.Close()
			return func() { _ = os.Remove(lockPath) }, true
		}
		info, err := os.Stat(lockPath)
		if err == nil && now.Sub(info.ModTime()) < lockStale {
			return nil, false
		}
		_ = os.Remove(lockPath)
	}
	return nil, false
}
