package task

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/petersng/bosun/internal/git"
)

// SyncBranch updates dir's task.json to the branch its worktrees have
// checked out. It never fails: drift or a failed sync comes back as warnings.
func SyncBranch(ctx context.Context, d Deps, dir string, f *File) (*File, []string) {
	synced, drift, err := syncBranch(ctx, d, dir, f, listRepoWorktrees(ctx, d, f, newWorktreeCache()))
	return synced, warningsFor(drift, err)
}

// warningFor turns a sync's drift or failure into the shared warning text,
// or "" when neither applies.
func warningFor(drift string, err error) string {
	if err != nil {
		return fmt.Sprintf("syncing the branch: %v", err)
	}
	return drift
}

// warningsFor is warningFor as a list, nil when there is nothing to say.
func warningsFor(drift string, err error) []string {
	if w := warningFor(drift, err); w != "" {
		return []string{w}
	}
	return nil
}

// PreviewBranch reports the branch f's worktrees would sync to, and any
// drift, without writing task.json or reading any reflog.
func PreviewBranch(ctx context.Context, d Deps, f *File) (*File, []string) {
	branch, drift := planBranch(f, listRepoWorktrees(ctx, d, f, newWorktreeCache()))
	out := *f
	if branch != "" {
		out.Branch = branch
	}
	return &out, warningsFor(drift, nil)
}

// planBranch decides what syncBranch would do: the branch every worktree
// moved to when they agree, else drift text. branch is "" for no change.
func planBranch(f *File, wts []repoWorktree) (branch, drift string) {
	if f.Branch == "" {
		return "", ""
	}
	names := make([]string, len(wts))
	moved := false
	for i, w := range wts {
		names[i] = w.branch()
		moved = moved || (names[i] != "" && names[i] != f.Branch)
	}
	if !moved {
		return "", ""
	}
	if !allSame(names) {
		return "", describeDrift(f, wts)
	}
	return names[0], ""
}

// syncBranch records the branch every worktree moved to, or the drift, over
// an existing listing. It returns f itself when nothing was written.
func syncBranch(ctx context.Context, d Deps, dir string, f *File, wts []repoWorktree) (*File, string, error) {
	branch, drift := planBranch(f, wts)
	if branch == "" {
		return f, drift, nil
	}
	synced, err := recordBranch(ctx, d, dir, f, branch)
	if err != nil {
		return f, "", err
	}
	return synced, "", nil
}

// branch is the branch this repo's worktree has checked out, or "" when
// unknown (unlisted, missing, prunable, or detached).
func (w repoWorktree) branch() string {
	if !w.found || w.entry.Prunable || w.entry.Detached {
		return ""
	}
	return w.entry.Branch
}

// allSame reports whether every name equals the first. names is never empty.
func allSame(names []string) bool {
	for _, n := range names[1:] {
		if n != names[0] {
			return false
		}
	}
	return true
}

// describeDrift names the branch each repo is on, "detached" for a detached
// HEAD and "missing" for any other unknown branch.
func describeDrift(f *File, wts []repoWorktree) string {
	parts := make([]string, len(f.Repos))
	for i, r := range f.Repos {
		switch b := wts[i].branch(); {
		case b != "":
			parts[i] = r.Name + " on " + b
		case wts[i].found && wts[i].entry.Detached:
			parts[i] = r.Name + " detached"
		default:
			parts[i] = r.Name + " missing"
		}
	}
	return fmt.Sprintf("%s; %s records %s", strings.Join(parts, ", "), FileName, f.Branch)
}

// recordBranch writes branch into dir's task.json in place of f.Branch. A
// repo keeps BranchCreated only when its reflog shows a rename from the old
// branch. Nothing changes if another writer already moved the branch.
func recordBranch(ctx context.Context, d Deps, dir string, f *File, branch string) (*File, error) {
	current, err := Read(dir)
	if err != nil {
		return nil, err
	}
	if current.Branch != f.Branch {
		return current, nil
	}
	renamed := make(map[string]bool, len(f.Repos))
	for _, r := range f.Repos {
		ok, err := git.RenamedFrom(ctx, d.Runner, r.Source, f.Branch, branch)
		if err != nil {
			return nil, fmt.Errorf("repo %q: %w", r.Name, err)
		}
		renamed[r.Name] = ok
	}
	synced, err := Update(dir, func(fresh *File) {
		if fresh.Branch != f.Branch {
			return
		}
		fresh.Branch = branch
		for i := range fresh.Repos {
			if !renamed[fresh.Repos[i].Name] {
				fresh.Repos[i].BranchCreated = false
			}
		}
	})
	if err != nil {
		return nil, err
	}
	if synced.Branch == branch {
		recordMove(d, dir, f, f.Branch, branch, allRenamed(renamed))
	}
	return synced, nil
}

// allRenamed reports whether every repo's reflog shows a rename.
func allRenamed(renamed map[string]bool) bool {
	for _, ok := range renamed {
		if !ok {
			return false
		}
	}
	return true
}

// recordMove notes in dir's history that the task moved from one branch to
// another, as a rename or a switch. History is best effort, so errors are
// dropped: task.json is the source of truth. Some callers have no clock.
func recordMove(d Deps, dir string, f *File, from, to string, rename bool) {
	now := time.Now().UTC()
	if d.Now != nil {
		now = d.Now().UTC()
	}
	_, _ = UpdateHistory(dir, f, func(h *History) bool {
		if rename {
			return h.Rename(from, to)
		}
		movedFrom := h.Touch(from, now)
		return h.Touch(to, now) || movedFrom
	})
}
