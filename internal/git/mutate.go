package git

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"github.com/petersng/bosun/internal/xexec"
)

// Add creates a worktree at dir. With createBranch, git creates branch
// from base and fails if it exists; without it, git checks out an existing
// branch and fails if another worktree already holds it.
func Add(ctx context.Context, r xexec.Runner, repoPath, dir, branch, base string, createBranch bool) error {
	if err := ValidateRef(branch); err != nil {
		return err
	}
	args := []string{"worktree", "add"}
	if createBranch {
		if err := ValidateRef(base); err != nil {
			return err
		}
		args = append(args, "-b", branch, "--", dir, base)
	} else {
		args = append(args, "--", dir, branch)
	}
	_, err := r(ctx, repoPath, "git", args...)
	return err
}

// RefreshIndex writes fresh stat data into a new worktree's index: right after `git
// worktree add` every entry is racily clean, so a --no-optional-locks status rehashes
// every file on each call. Exit 1 only means some files need updating.
func RefreshIndex(ctx context.Context, r xexec.Runner, worktree string) error {
	_, err := r(ctx, worktree, "git", "update-index", "-q", "--refresh")
	if xexec.ExitedWith(err, 1) {
		return nil
	}
	return err
}

// Remove unregisters and deletes a worktree. Without force, git refuses when
// the worktree is dirty.
func Remove(ctx context.Context, r xexec.Runner, repoPath, dir string, force bool) error {
	args := []string{"worktree", "remove"}
	if force {
		args = append(args, "--force")
	}
	args = append(args, "--", dir)
	_, err := r(ctx, repoPath, "git", args...)
	return err
}

// PruneWorktree clears the admin data for exactly one registered worktree of repoPath,
// so a removal never reaches beyond the worktree it was asked to remove.
func PruneWorktree(ctx context.Context, r xexec.Runner, repoPath, dir string) error {
	entries, err := List(ctx, r, repoPath)
	if err != nil {
		return err
	}
	if _, registered := FindWorktree(entries, dir); !registered {
		return nil
	}
	admin, err := adminDir(ctx, r, repoPath, dir)
	if err != nil || admin == "" {
		return err
	}
	return os.RemoveAll(admin)
}

// adminDir finds the .git/worktrees entry git keeps for the worktree at
// dir, or "" when there is none. Its name is not derivable from dir, so
// each entry's own gitdir pointer has to be matched instead.
func adminDir(ctx context.Context, r xexec.Runner, repoPath, dir string) (string, error) {
	common, err := commonDir(ctx, r, repoPath)
	if err != nil {
		return "", err
	}
	entries, err := os.ReadDir(filepath.Join(common, "worktrees"))
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", err
	}
	for _, e := range entries {
		candidate := filepath.Join(common, "worktrees", e.Name())
		pointer, err := os.ReadFile(filepath.Join(candidate, "gitdir"))
		if err != nil {
			continue
		}
		if filepath.Dir(filepath.Clean(strings.TrimSpace(string(pointer)))) == filepath.Clean(dir) {
			return candidate, nil
		}
	}
	return "", nil
}

// BranchExists reports whether a local branch of that name exists.
func BranchExists(ctx context.Context, r xexec.Runner, repoPath, branch string) (bool, error) {
	if err := ValidateRef(branch); err != nil {
		return false, err
	}
	_, err := r(ctx, repoPath, "git", "show-ref", "--verify", "--quiet", "--", "refs/heads/"+branch)
	if err == nil {
		return true, nil
	}
	if xexec.ExitedWith(err, 1) {
		return false, nil
	}
	return false, err
}

// Switch checks out an existing local branch in the worktree at dir. --no-guess
// stops git creating a branch from a remote one of the same name.
func Switch(ctx context.Context, r xexec.Runner, dir, branch string) error {
	if err := ValidateRef(branch); err != nil {
		return err
	}
	_, err := r(ctx, dir, "git", "switch", "--no-guess", branch)
	return err
}

// DeleteBranch deletes a local branch, including one not merged anywhere.
// Irreversible, so callers gate it on the branch tip's own reachability.
func DeleteBranch(ctx context.Context, r xexec.Runner, repoPath, branch string) error {
	if err := ValidateRef(branch); err != nil {
		return err
	}
	_, err := r(ctx, repoPath, "git", "branch", "-D", "--", branch)
	return err
}

// Fetch updates one ref from remote and returns the revision a new branch
// should start from: branching from the stale local ref would hand back
// old code. The remote-tracking ref is preferred, FETCH_HEAD as fallback.
func Fetch(ctx context.Context, r xexec.Runner, repoPath, remote, ref string) (startPoint string, err error) {
	if err := ValidateRef(remote); err != nil {
		return "", err
	}
	if err := ValidateRef(ref); err != nil {
		return "", err
	}
	if _, err := r(ctx, repoPath, "git", "fetch", "--quiet", "--", remote, ref); err != nil {
		return "", err
	}
	tracking := remote + "/" + ref
	if _, err := r(ctx, repoPath, "git", "rev-parse", "--verify", "--quiet", "refs/remotes/"+tracking); err == nil {
		return tracking, nil
	}
	return "FETCH_HEAD", nil
}

// Push pushes branch to remote and sets its upstream. It is never forced: a
// rejected non-fast-forward push comes back as an error and is left alone.
func Push(ctx context.Context, r xexec.Runner, dir, remote, branch string) error {
	if err := ValidateRef(remote); err != nil {
		return err
	}
	if err := ValidateRef(branch); err != nil {
		return err
	}
	_, err := r(ctx, dir, "git", "push", "-u", "--", remote, branch)
	return err
}
