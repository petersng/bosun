package task

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/sync/errgroup"

	"github.com/petersng/bosun/internal/events"
	"github.com/petersng/bosun/internal/git"
	"github.com/petersng/bosun/internal/notify"
	"github.com/petersng/bosun/internal/paths"
	"github.com/petersng/bosun/internal/xexec"
)

// RemoveOptions controls how Remove tears down a task.
type RemoveOptions struct {
	Force        bool
	DeleteBranch bool

	// KillSession ends one session (agent or shell); injected so tests need no tmux.
	KillSession func(ctx context.Context, session string) error
}

// Removal reports what Remove did.
type Removal struct {
	WorktreesRemoved int

	// BranchKept is true whenever any repo's branch survives the removal.
	BranchKept bool

	// KeptBranchRepos names the repos DeleteBranch skipped because bosun
	// attached to a pre-existing branch there.
	KeptBranchRepos []string

	// Warnings are failures the removal survived, such as a session that
	// would not die or a branch that would not delete.
	Warnings []string
}

// RepoState is one repo's git status. When Err is set, the zero Status
// must never be read as clean.
type RepoState struct {
	Name   string
	Status git.Status
	Err    error
}

// Blocked reports that a repo has work a removal would destroy.
type Blocked struct {
	Repo                        string
	Dirty, Conflicted, Unpushed int

	// HasUpstream picks the wording for Unpushed.
	HasUpstream bool

	// Unknown says a count could not be established (often a gone base ref),
	// and blocks as real work does.
	Unknown bool

	// Unreadable carries git's error when the status could not be read at all.
	Unreadable string
}

// TreeClauses names the working tree's dirty and conflicted files, one
// clause each; shared by the confirm modal and Error() so they agree.
func (b *Blocked) TreeClauses() []string {
	var parts []string
	if b.Dirty > 0 {
		parts = append(parts, fmt.Sprintf("%d uncommitted file%s", b.Dirty, plural(b.Dirty)))
	}
	if b.Conflicted > 0 {
		parts = append(parts, fmt.Sprintf("%d conflicted file%s", b.Conflicted, plural(b.Conflicted)))
	}
	return parts
}

// CommitClauses names the commits a removal would destroy, or says the
// count could not be established.
func (b *Blocked) CommitClauses() []string {
	var parts []string
	if b.Unpushed > 0 {
		where := "not pushed anywhere"
		if b.HasUpstream {
			where = "not on origin"
		}
		parts = append(parts, fmt.Sprintf("%d commit%s %s", b.Unpushed, plural(b.Unpushed), where))
	}
	if b.Unknown {
		parts = append(parts, "commit count unknown, the base ref could not be resolved")
	}
	return parts
}

// Error reads "blocked by <repo>: " followed by every clause that applies.
func (b *Blocked) Error() string {
	parts := append(b.TreeClauses(), b.CommitClauses()...)
	if b.Unreadable != "" {
		parts = append(parts, "status unknown: "+b.Unreadable)
	}
	return fmt.Sprintf("blocked by %s: %s", b.Repo, strings.Join(parts, ", "))
}

func (b *Blocked) ForceHint() string { return discardWorkHint }

// discardWorkHint answers a refusal over work a forced removal would discard.
const discardWorkHint = "retry with --force to discard this work"

// plural is the "s" a count of n needs.
func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

// Unowned names entries in a task directory bosun did not create, which a
// removal without Force refuses to delete.
type Unowned struct {
	Slug    string
	Entries []string
}

func (u *Unowned) Error() string {
	return fmt.Sprintf("blocked by %s: %s not created by bosun", u.Slug, strings.Join(u.Entries, ", "))
}

func (u *Unowned) ForceHint() string { return "retry with --force to delete these files too" }

// SourceUnreachable reports that a repo's source is gone, so git cannot
// deregister its worktree; Force deletes the directory without git.
type SourceUnreachable struct {
	Repo, Source string
	Err          string
}

func (s *SourceUnreachable) Error() string {
	return fmt.Sprintf("blocked by %s: source repo %s is unreachable: %s", s.Repo, s.Source, s.Err)
}

func (s *SourceUnreachable) ForceHint() string {
	return "retry with --force to delete the worktree directory without git"
}

// statusUnknown reports that a repo's git status could not be read. The
// removal gate refuses through Blocked.Unreadable instead.
type statusUnknown struct {
	Repo string
	Err  string
}

func (s *statusUnknown) Error() string {
	return fmt.Sprintf("blocked by %s: status unknown: %s", s.Repo, s.Err)
}

func (s *statusUnknown) ForceHint() string { return discardWorkHint }

// Gather collects each repo's git status against the task's base
// concurrently. A missing worktree reports clean; a failure sets that repo's Err.
func Gather(ctx context.Context, d Deps, f *File) ([]RepoState, error) {
	states := make([]RepoState, len(f.Repos))
	g, gctx := errgroup.WithContext(ctx)
	for i, r := range f.Repos {
		g.Go(func() error {
			if _, err := os.Stat(r.Worktree); os.IsNotExist(err) {
				states[i] = RepoState{Name: r.Name}
				return nil
			}
			st, err := git.Stat(gctx, d.Runner, r.Worktree, f.Base)
			if err != nil {
				states[i] = RepoState{Name: r.Name, Err: err}
				return nil
			}
			states[i] = RepoState{Name: r.Name, Status: st}
			return nil
		})
	}
	_ = g.Wait() // every branch above returns nil; failures are carried in states
	return states, firstRepoErr(states)
}

// firstRepoErr names the first repo in states whose Err is set.
func firstRepoErr(states []RepoState) error {
	for _, s := range states {
		if s.Err != nil {
			return &statusUnknown{Repo: s.Name, Err: s.Err.Error()}
		}
	}
	return nil
}

// RepoBlocker returns the unrecoverable work removing one repo would lose,
// or nil when nothing would be lost.
func RepoBlocker(s RepoState) *Blocked {
	if s.Err != nil {
		return &Blocked{Repo: s.Name, Unreadable: s.Err.Error()}
	}
	dirty := s.Status.Staged + s.Status.Unstaged + s.Status.Untracked
	unpushed := s.Status.Unpushed()
	if s.Status.Clean() && unpushed == 0 && !s.Status.Unknown {
		return nil
	}
	return &Blocked{
		Repo: s.Name, Dirty: dirty, Conflicted: s.Status.Conflicted,
		Unpushed: unpushed, HasUpstream: s.Status.HasUpstream,
		Unknown: s.Status.Unknown,
	}
}

// FirstBlocker returns the first repo's blocker, or nil. Both the CLI and
// the confirm modal gate on it.
func FirstBlocker(states []RepoState) *Blocked {
	for _, s := range states {
		if b := RepoBlocker(s); b != nil {
			return b
		}
	}
	return nil
}

// branchBlocker returns a *Blocked for the first repo whose branch tip has
// commits --delete-branch would destroy; a detached HEAD hides them from Gather.
func branchBlocker(ctx context.Context, d Deps, f *File) (*Blocked, error) {
	if f.Branch == "" {
		return nil, nil
	}
	for _, r := range f.Repos {
		if !r.BranchCreated {
			continue // kept regardless, so its commits are never at risk here
		}
		exists, err := git.BranchExists(ctx, d.Runner, r.Source, f.Branch)
		if err != nil {
			return nil, fmt.Errorf("repo %q: %w", r.Name, err)
		}
		if !exists {
			continue
		}
		a, err := git.AheadOf(ctx, d.Runner, r.Source, f.Branch, f.Base)
		if err != nil {
			return nil, fmt.Errorf("repo %q: %w", r.Name, err)
		}
		unpushed := a.Unpushed()
		if unpushed > 0 || a.Unknown {
			return &Blocked{
				Repo: r.Name, Unpushed: unpushed,
				HasUpstream: a.HasUpstream, Unknown: a.Unknown,
			}, nil
		}
	}
	return nil, nil
}

// isAlreadyDeregistered reports git's refusal to remove an unregistered
// worktree, treated as success so a partial Remove can be retried.
func isAlreadyDeregistered(err error) bool {
	return xexec.ExitedWith(err, 128) && xexec.StderrContains(err, "is not a working tree")
}

// removeRepo removes one repo's worktree under the repoMutex addWorktrees
// uses, since concurrent worktree admin writes can corrupt each other.
func removeRepo(ctx context.Context, d Deps, r RepoRef, force bool) error {
	mu := repoMutex(r.Source)
	mu.Lock()
	defer mu.Unlock()

	if _, err := os.Stat(r.Source); err != nil {
		if !force {
			return &SourceUnreachable{Repo: r.Name, Source: r.Source, Err: err.Error()}
		}
		return os.RemoveAll(r.Worktree)
	}
	if err := git.Remove(ctx, d.Runner, r.Source, r.Worktree, force); err != nil && !isAlreadyDeregistered(err) {
		return fmt.Errorf("removing %s: %w", r.Name, err)
	}
	if err := git.PruneWorktree(ctx, d.Runner, r.Source, r.Worktree); err != nil {
		return fmt.Errorf("pruning %s: %w", r.Name, err)
	}
	return nil
}

// removeRepos runs removeRepo concurrently and returns how many succeeded
// and the first failure in repos order; one failure never stops another.
func removeRepos(ctx context.Context, d Deps, repos []RepoRef, force bool) (removed int, err error) {
	errs := make([]error, len(repos))
	var g errgroup.Group
	g.SetLimit(maxWorktreeConcurrency)
	for i, r := range repos {
		g.Go(func() error {
			errs[i] = removeRepo(ctx, d, r, force)
			return nil
		})
	}
	_ = g.Wait() // failures are carried in errs
	for _, e := range errs {
		if e == nil {
			removed++
		}
	}
	return removed, firstErr(errs)
}

// Remove tears down a task: refuse if work would be lost, remove worktrees
// and the directory, kill its sessions, then honor --delete-branch.
func Remove(ctx context.Context, d Deps, slug string, opts RemoveOptions) (Removal, error) {
	dir, err := TaskDir(d.Paths.Worktrees, slug)
	if err != nil {
		return Removal{}, err
	}
	// A leftover bell marker would flag a slug nothing can clear.
	_ = notify.Seen(d.Paths.Bells, slug)
	if _, err := os.Stat(dir); err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			return Removal{}, err
		}
		return removeOrphan(ctx, d, slug, opts)
	}

	f, readErr := Read(dir)
	var syncWarnings []string
	if readErr != nil {
		f = discoverBroken(ctx, d, slug, dir)
	} else {
		f, syncWarnings = SyncBranch(ctx, d, dir, f)
	}
	if err := checkWorktreePaths(dir, f.Repos); err != nil {
		return Removal{Warnings: syncWarnings}, err
	}
	if !opts.Force {
		if err := checkSafe(ctx, d, dir, f, opts); err != nil {
			return Removal{Warnings: syncWarnings}, err
		}
	}

	out := Removal{Warnings: syncWarnings}
	removed, err := removeRepos(ctx, d, f.Repos, opts.Force)
	out.WorktreesRemoved = removed
	if err != nil {
		return out, err
	}

	if err := os.RemoveAll(dir); err != nil {
		return out, err
	}
	if opts.KillSession != nil {
		// The task is already gone, so a surviving session only warns.
		for _, err := range killSessions(ctx, opts.KillSession, sessionsOf(slug)...) {
			out.Warnings = append(out.Warnings, err.Error())
		}
	}

	kept, warnings := deleteBranches(ctx, d, f, opts)
	out.KeptBranchRepos = kept
	out.Warnings = append(out.Warnings, warnings...)
	out.BranchKept = !opts.DeleteBranch || f.Branch == "" || len(kept) > 0 || len(warnings) > 0

	d.Events.Log(events.Event{
		Event: events.TaskRemoved, Slug: slug,
		WorktreesRemoved: out.WorktreesRemoved, BranchKept: out.BranchKept,
	})
	return out, nil
}

// checkSafe refuses a removal that would destroy work, lose an at-risk
// --delete-branch commit, or delete files bosun did not create.
func checkSafe(ctx context.Context, d Deps, dir string, f *File, opts RemoveOptions) error {
	// FirstBlocker already refuses on each repo's Err.
	states, _ := Gather(ctx, d, f)
	if b := FirstBlocker(states); b != nil {
		return b
	}
	if opts.DeleteBranch {
		b, err := branchBlocker(ctx, d, f)
		if err != nil {
			return err
		}
		if b != nil {
			return b
		}
	}
	extra, err := unownedEntries(dir, f)
	if err != nil {
		return err
	}
	if len(extra) > 0 {
		return &Unowned{Slug: f.Slug, Entries: extra}
	}
	return nil
}

// removeOrphan ends the sessions of a slug with no task directory, needing
// no Force since nothing on disk is at risk. A surviving agent is fatal and
// logs no removal; a surviving shell only warns.
func removeOrphan(ctx context.Context, d Deps, slug string, opts RemoveOptions) (Removal, error) {
	agent, shell := SessionName(slug), ShellSessionName(slug)
	live, err := liveSessions(ctx, d, opts, agent, shell)
	if err != nil {
		return Removal{}, err
	}
	if len(live) == 0 {
		return Removal{}, NotFound(slug)
	}

	agentLive := slices.Contains(live, agent)
	if agentLive {
		if errs := killSessions(ctx, opts.KillSession, agent); len(errs) > 0 {
			return Removal{}, errs[0]
		}
	}
	var warnings []string
	if slices.Contains(live, shell) {
		for _, err := range killSessions(ctx, opts.KillSession, shell) {
			warnings = append(warnings, err.Error())
		}
	}

	if agentLive {
		d.Events.Log(events.Event{Event: events.TaskRemoved, Slug: slug, BranchKept: true})
	}
	return Removal{BranchKept: true, Warnings: warnings}, nil
}

// RemoveShell ends slug's shell session alone, leaving the task intact.
func RemoveShell(ctx context.Context, d Deps, slug string, opts RemoveOptions) error {
	session := ShellSessionName(slug)
	live, err := liveSessions(ctx, d, opts, session)
	if err != nil {
		return err
	}
	if len(live) == 0 {
		return NotFound(session)
	}
	return errors.Join(killSessions(ctx, opts.KillSession, session)...)
}

// sessionsOf names every session a task owns, the agent's first. Removal
// kills the shell last, since its popup is anchored on the agent's session.
func sessionsOf(slug string) []string {
	return []string{SessionName(slug), ShellSessionName(slug)}
}

// liveSessions reports which of sessions exist, in order. Unwired
// dependencies read as none found.
func liveSessions(ctx context.Context, d Deps, opts RemoveOptions, sessions ...string) ([]string, error) {
	if d.HasSession == nil || opts.KillSession == nil {
		return nil, nil
	}
	var live []string
	for _, session := range sessions {
		exists, err := sessionExists(ctx, d, session)
		if err != nil {
			return nil, err
		}
		if exists {
			live = append(live, session)
		}
	}
	return live, nil
}

// sessionExists asks d.HasSession about session, naming it in any error.
func sessionExists(ctx context.Context, d Deps, session string) (bool, error) {
	exists, err := d.HasSession(ctx, session)
	if err != nil {
		return false, fmt.Errorf("checking for session %s: %w", session, err)
	}
	return exists, nil
}

// killSessions ends each session, returning one error per session left running.
func killSessions(ctx context.Context, kill func(context.Context, string) error, sessions ...string) []error {
	var errs []error
	for _, session := range sessions {
		if err := kill(ctx, session); err != nil {
			errs = append(errs, fmt.Errorf("ending session %s: %w", session, err))
		}
	}
	return errs
}

// discoverBroken builds a stand-in File for an unreadable task.json by asking
// each subdirectory which repository owns it. Base comes from config; an
// absent base leaves every ahead count unknown, blocking removal without --force.
func discoverBroken(ctx context.Context, d Deps, slug, dir string) *File {
	f := &File{Slug: slug}
	if d.Cfg != nil {
		f.Base = d.Cfg.DefaultBase
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return f
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		// Probe .git so a slug-named folder inside a legacy <dir>/<repo>
		// worktree is not mistaken for the root.
		worktree := WorktreePath(dir, e.Name())
		if _, err := os.Lstat(filepath.Join(worktree, ".git")); err != nil {
			worktree = filepath.Join(dir, e.Name())
		}
		source, err := git.SourceOf(ctx, d.Runner, worktree)
		if err != nil {
			continue // not a git worktree, so not a repo of this task
		}
		f.Repos = append(f.Repos, RepoRef{
			Name: e.Name(), Source: source, Worktree: worktree, Created: true,
		})
	}
	return f
}

// checkWorktreePaths refuses worktrees outside the task directory, so an
// edited task.json cannot aim a forced worktree remove elsewhere.
func checkWorktreePaths(dir string, repos []RepoRef) error {
	for _, r := range repos {
		if !paths.Within(dir, r.Worktree, false) {
			return fmt.Errorf("task %s: repo %q records a worktree outside the task directory: %s",
				filepath.Base(dir), r.Name, r.Worktree)
		}
	}
	return nil
}

// unownedEntries lists what a task directory holds that bosun did not put
// there. Bosun owns task.json, history.json, each repo worktree and its parent directory,
// one setup log per repo, the setup lock, the launch-env handoff, and the
// upload dir (unless a repo shares its name); anything else is the user's. A
// worktree's parent is opened and its children judged, rather than the whole
// tree passing on its name.
func unownedEntries(dir string, f *File) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	owned := map[string]bool{FileName: true, HistoryFileName: true, setupLockName: true, uploadDirName: true}
	parents := make(map[string]bool, len(f.Repos))
	for _, r := range f.Repos {
		if r.Name == uploadDirName {
			delete(owned, uploadDirName)
		}
		owned[filepath.Base(SetupLogPath(dir, r.Name))] = true
		rel, err := filepath.Rel(dir, r.Worktree)
		if err != nil {
			continue
		}
		owned[rel] = true
		if parent := filepath.Dir(rel); parent != "." {
			parents[parent] = true
		}
	}
	var out []string
	for _, e := range entries {
		switch {
		case owned[e.Name()] || bosunTemp(e.Name()):
		case e.IsDir() && parents[e.Name()]:
			children, err := os.ReadDir(filepath.Join(dir, e.Name()))
			if err != nil {
				return nil, err
			}
			for _, c := range children {
				if name := filepath.Join(e.Name(), c.Name()); !owned[name] {
					out = append(out, name)
				}
			}
		default:
			out = append(out, e.Name())
		}
	}
	return out, nil
}

// bosunTemp reports whether name is a WriteAtomic temp of task.json or
// history.json, or a launch-env handoff.
func bosunTemp(name string) bool {
	return strings.HasPrefix(name, "."+FileName+".") || strings.HasPrefix(name, "."+HistoryFileName+".") ||
		strings.HasPrefix(name, launchEnvPrefix)
}

// deleteBranches honors --delete-branch per repo, always keeping a branch
// bosun attached to rather than created. Each warning is a surviving branch.
func deleteBranches(ctx context.Context, d Deps, f *File, opts RemoveOptions) (kept []string, warnings []string) {
	if !opts.DeleteBranch {
		return nil, nil
	}
	if f.Branch == "" {
		return nil, []string{fmt.Sprintf("kept the branch: %s could not be read, so the branch it names is unknown", FileName)}
	}
	for _, r := range f.Repos {
		if !r.BranchCreated {
			kept = append(kept, r.Name)
			continue
		}
		if err := git.DeleteBranch(ctx, d.Runner, r.Source, f.Branch); err != nil {
			warnings = append(warnings, fmt.Sprintf("deleting branch in %s: %v", r.Name, err))
		}
	}
	return kept, warnings
}
