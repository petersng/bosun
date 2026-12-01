package task

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/petersng/bosun/internal/git"
)

// ErrSwitchRefused marks a branch switch refused before any worktree moved.
var ErrSwitchRefused = errors.New("switch refused")

// ErrSwitchPartial marks a switch that moved some worktrees and failed on
// another, leaving the task's repos on different branches.
var ErrSwitchPartial = errors.New("switch partly done")

// SwitchBranch moves every worktree of the task at dir to the existing local
// branch, skipping those already on it, then records it in task.json and
// history. Every repo is checked first, so a refusal leaves all of them where
// they were. A failure part way is not rolled back: it matches
// ErrSwitchPartial, names the repos already switched, and still syncs
// task.json. Whenever a worktree moved it returns the synced file, with a
// non-nil error when the switch was partial or syncing task.json warned.
func SwitchBranch(ctx context.Context, d Deps, dir string, f *File, branch string) (*File, error) {
	var moving []RepoRef
	for _, r := range f.Repos {
		already, err := checkSwitch(ctx, d, r, branch)
		if err != nil {
			return nil, err
		}
		if !already {
			moving = append(moving, r)
		}
	}
	if len(moving) == 0 {
		return nil, refusal("already on %s", branch)
	}
	var switched []string
	var failed error
	for _, r := range moving {
		if err := git.Switch(ctx, d.Runner, r.Worktree, branch); err != nil {
			if len(switched) == 0 {
				return nil, fmt.Errorf("%s: %w", r.Name, err)
			}
			failed = partialError{fmt.Errorf("switched %s, failed %s: %w", strings.Join(switched, ", "), r.Name, err)}
			break
		}
		switched = append(switched, r.Name)
	}
	synced, warnings := SyncBranch(ctx, d, dir, f)
	if failed != nil {
		return synced, failed
	}
	if len(warnings) > 0 {
		return synced, fmt.Errorf("switched to %s but %s", branch, strings.Join(warnings, "; "))
	}
	return synced, nil
}

// partialError is a part way switch failure, matching ErrSwitchPartial.
type partialError struct{ error }

func (e partialError) Unwrap() error { return e.error }

// Is makes errors.Is match ErrSwitchPartial.
func (e partialError) Is(target error) bool { return target == ErrSwitchPartial }

// checkSwitch refuses when r cannot move to branch: no such local branch,
// held by another worktree, or tracked changes that a switch could clobber.
// already reports that r's worktree has branch checked out.
func checkSwitch(ctx context.Context, d Deps, r RepoRef, branch string) (already bool, err error) {
	exists, err := git.BranchExists(ctx, d.Runner, r.Source, branch)
	if err != nil {
		return false, fmt.Errorf("%s: %w", r.Name, err)
	}
	if !exists {
		return false, refusal("%s has no local branch %s", r.Name, branch)
	}
	entries, err := git.List(ctx, d.Runner, r.Source)
	if err != nil {
		return false, fmt.Errorf("%s: %w", r.Name, err)
	}
	for _, e := range entries {
		if e.Branch != branch {
			continue
		}
		if filepath.Clean(e.Path) == filepath.Clean(r.Worktree) {
			return true, nil
		}
		return false, refusal("%s is checked out in %s", branch, e.Path)
	}
	dirty, err := git.TrackedChanges(ctx, d.Runner, r.Worktree)
	if err != nil {
		return false, refusedError{msg: fmt.Sprintf("%s: checking for uncommitted changes: %v", r.Name, err), cause: err}
	}
	if dirty {
		return false, refusal("%s has uncommitted changes", r.Name)
	}
	return false, nil
}

// refusedError is a refusal whose text is exactly msg, optionally caused by err.
type refusedError struct {
	msg   string
	cause error
}

func (e refusedError) Error() string { return e.msg }

func (e refusedError) Unwrap() error { return e.cause }

// Is makes errors.Is match ErrSwitchRefused.
func (e refusedError) Is(target error) bool { return target == ErrSwitchRefused }

// refusal builds an error matching ErrSwitchRefused with the given text.
func refusal(format string, args ...any) error {
	return refusedError{msg: fmt.Sprintf(format, args...)}
}
