package git

import (
	"context"
	"sync"

	"github.com/petersng/bosun/internal/xexec"
)

// Bucket is which of a worktree's three change sets a file belongs to.
type Bucket int

const (
	Committed Bucket = iota
	Staged
	Unstaged
)

// Buckets lists every Bucket in display order.
var Buckets = []Bucket{Committed, Staged, Unstaged}

// String names b for display.
func (b Bucket) String() string {
	return [...]string{"Committed", "Staged", "Unstaged"}[b]
}

// FileChange is one changed path: Code is git's status letter (M A D R C T), U for a
// conflict, or ? for untracked. OldPath is set for a rename or copy.
type FileChange struct {
	Path, OldPath string
	Code          byte
}

// WorktreeFiles is every change in one worktree, by bucket. CommittedUnknown says why
// the committed bucket could not be read, so it never renders as empty.
type WorktreeFiles struct {
	Committed, Staged, Unstaged []FileChange
	CommittedUnknown            string
}

// In returns b's files.
func (w WorktreeFiles) In(b Bucket) []FileChange {
	switch b {
	case Committed:
		return w.Committed
	case Staged:
		return w.Staged
	}
	return w.Unstaged
}

// Files lists a worktree's changes: commits since the merge base of base and HEAD, then
// the index and working tree from one porcelain read. An unresolvable base marks only
// the committed bucket unknown.
func Files(ctx context.Context, r xexec.Runner, worktree, base string) (WorktreeFiles, error) {
	if err := ValidateRef(base); err != nil {
		return WorktreeFiles{}, err
	}
	var (
		out                []byte
		entries            []porcelainEntry
		diffErr, statusErr error
	)
	var wg sync.WaitGroup
	wg.Go(func() { entries, statusErr = statusEntries(ctx, r, worktree) })
	out, diffErr = r(ctx, worktree, "git", append(mergeBaseArgs(pollArgs("diff", "--name-status", "-z"), base), "HEAD", "--")...)
	wg.Wait()
	var w WorktreeFiles
	switch {
	case isUnknownRevision(diffErr):
		w.CommittedUnknown = "base " + base + " not found"
	case diffErr != nil:
		return WorktreeFiles{}, diffErr
	default:
		w.Committed = parseNameStatusZ(out)
	}
	if statusErr != nil {
		return WorktreeFiles{}, statusErr
	}
	for _, e := range entries {
		staged, unstaged := e.codes()
		if staged != 0 {
			w.Staged = append(w.Staged, FileChange{Path: e.path, OldPath: e.oldPath, Code: staged})
		}
		if unstaged != 0 {
			w.Unstaged = append(w.Unstaged, FileChange{Path: e.path, Code: unstaged})
		}
	}
	return w, nil
}

// FileDiff returns the colored diff for one file change in bucket b. Committed runs from
// the merge base to HEAD so later edits never leak in; staged is index vs HEAD; unstaged
// is worktree vs index. Untracked diffs against /dev/null (--no-index exit 1 is success),
// and a conflict gets git's combined diff whatever the bucket.
func FileDiff(ctx context.Context, r xexec.Runner, worktree, base string, b Bucket, f FileChange) ([]byte, error) {
	switch f.Code {
	case '?':
		out, err := r(ctx, worktree, "git", append(pollArgs("diff", "--color=always", "--no-index", "--", "/dev/null"), f.Path)...)
		if xexec.ExitedWith(err, 1) {
			return out, nil
		}
		return out, err
	case 'U':
		return r(ctx, worktree, "git", append(pollArgs("diff", "--color=always", "--"), f.Path)...)
	}

	paths := filePaths(f)
	switch b {
	case Committed:
		if err := ValidateRef(base); err != nil {
			return nil, err
		}
		args := mergeBaseArgs(pollArgs("diff", "--color=always"), base)
		args = append(args, "HEAD", "--")
		args = append(args, paths...)
		return r(ctx, worktree, "git", args...)
	case Staged:
		args := append(pollArgs("diff", "--color=always", "--cached", "--"), paths...)
		return r(ctx, worktree, "git", args...)
	default: // Unstaged
		args := append(pollArgs("diff", "--color=always", "--"), paths...)
		return r(ctx, worktree, "git", args...)
	}
}

// filePaths passes both paths for a rename or copy so git shows the rename header.
func filePaths(f FileChange) []string {
	if f.OldPath != "" {
		return []string{f.OldPath, f.Path}
	}
	return []string{f.Path}
}
