// Package git wraps the git commands Bosun needs.
package git

import (
	"context"
	"path/filepath"
	"strings"

	"github.com/petersng/bosun/internal/xexec"
)

// Worktree is one entry from git worktree list --porcelain.
type Worktree struct {
	Path           string
	Branch         string // short name, empty when detached
	Head           string
	Bare           bool
	Detached       bool
	Prunable       bool
	PrunableReason string
}

// FindWorktree returns the entry of entries registered at dir, comparing
// cleaned paths.
func FindWorktree(entries []Worktree, dir string) (Worktree, bool) {
	for _, e := range entries {
		if filepath.Clean(e.Path) == filepath.Clean(dir) {
			return e, true
		}
	}
	return Worktree{}, false
}

// List returns every worktree registered in repoPath, including the main one.
func List(ctx context.Context, r xexec.Runner, repoPath string) ([]Worktree, error) {
	out, err := r(ctx, repoPath, "git", "worktree", "list", "--porcelain")
	if err != nil {
		return nil, err
	}

	var (
		result []Worktree
		cur    Worktree
		open   bool
	)
	flush := func() {
		if open {
			result = append(result, cur)
			cur, open = Worktree{}, false
		}
	}
	for _, line := range strings.Split(string(out), "\n") {
		key, value, _ := strings.Cut(strings.TrimRight(line, "\r"), " ")
		switch key {
		case "worktree":
			flush()
			cur, open = Worktree{Path: value}, true
		case "HEAD":
			cur.Head = value
		case "branch":
			cur.Branch = strings.TrimPrefix(value, "refs/heads/")
		case "bare":
			cur.Bare = true
		case "detached":
			cur.Detached = true
		case "prunable":
			cur.Prunable, cur.PrunableReason = true, value
		}
	}
	flush()
	return result, nil
}
