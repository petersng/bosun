package git

import (
	"context"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"github.com/petersng/bosun/internal/xexec"
)

// RenamedFrom reports whether branch to's reflog holds the entry `git branch -m` leaves:
// "Branch: renamed refs/heads/<from> to refs/heads/<to>". Every entry is scanned, so later
// commits still count; an empty reflog reports false, not an error.
func RenamedFrom(ctx context.Context, r xexec.Runner, repoPath, from, to string) (bool, error) {
	if err := ValidateRef(from); err != nil {
		return false, err
	}
	if err := ValidateRef(to); err != nil {
		return false, err
	}
	out, err := r(ctx, repoPath, "git", "reflog", "show", "--format=%gs", "refs/heads/"+to)
	if err != nil {
		return false, err
	}
	want := "Branch: renamed refs/heads/" + from + " to refs/heads/" + to
	for _, line := range nonEmptyLines(out) {
		if line == want {
			return true, nil
		}
	}
	return false, nil
}

// pollArgs opens a git argv with --no-optional-locks: diffs and statuses are polled
// against an agent's live worktree, where taking index.lock would break the agent's commit.
func pollArgs(args ...string) []string {
	return append([]string{"--no-optional-locks"}, args...)
}

// Diff returns git diff output for a task's work in worktree against the
// merge base of base and HEAD, so a base that has since moved on never
// reports its own new commits as this task deleting them.
func Diff(ctx context.Context, r xexec.Runner, worktree, base string, flags ...string) ([]byte, error) {
	if err := ValidateRef(base); err != nil {
		return nil, err
	}
	args := mergeBaseArgs(append(pollArgs("diff"), flags...), base)
	args = append(args, "--")
	return r(ctx, worktree, "git", args...)
}

// mergeBaseArgs appends the "--merge-base <base>" comparison Diff, Files and
// FileDiff's committed bucket share, so their argv shapes cannot drift apart.
func mergeBaseArgs(args []string, base string) []string {
	return append(args, "--merge-base", base)
}

// Changes is one worktree's diff summary against a base: git's own --stat
// text plus the totals parsed out of its trailing summary line.
type Changes struct {
	Files, Insertions, Deletions int
	Stat                         string
}

// statSummary parses the line --stat and --shortstat end with, e.g. "2 files changed,
// 31 insertions(+), 4 deletions(-)"; either count clause can be absent.
var statSummary = regexp.MustCompile(`(\d+) files? changed(?:, (\d+) insertions?\(\+\))?(?:, (\d+) deletions?\(-\))?`)

// DiffStat summarizes a worktree's changes against a base, the one summary every surface
// shows. A git failure is returned, never reported as an empty diff.
func DiffStat(ctx context.Context, r xexec.Runner, worktree, base string) (Changes, error) {
	out, err := Diff(ctx, r, worktree, base, "--stat")
	if err != nil {
		return Changes{}, err
	}
	c := Changes{Stat: strings.TrimRight(string(out), "\n")}
	m := statSummary.FindStringSubmatch(c.Stat)
	if m == nil {
		return c, nil
	}
	c.Files, _ = strconv.Atoi(m[1])
	c.Insertions, _ = strconv.Atoi(m[2])
	c.Deletions, _ = strconv.Atoi(m[3])
	return c, nil
}

// LocalBranches lists repoPath's local branch names.
func LocalBranches(ctx context.Context, r xexec.Runner, repoPath string) ([]string, error) {
	out, err := r(ctx, repoPath, "git", "branch", "--format=%(refname:short)")
	if err != nil {
		return nil, err
	}
	return nonEmptyLines(out), nil
}

// Remotes lists repoPath's configured remote names.
func Remotes(ctx context.Context, r xexec.Runner, repoPath string) ([]string, error) {
	out, err := r(ctx, repoPath, "git", "remote")
	if err != nil {
		return nil, err
	}
	return nonEmptyLines(out), nil
}

// SourceOf returns the repository a worktree directory belongs to, so a task with an
// unreadable task.json can still find its repos.
func SourceOf(ctx context.Context, r xexec.Runner, dir string) (string, error) {
	common, err := commonDir(ctx, r, dir)
	if err != nil {
		return "", err
	}
	return filepath.Dir(filepath.Clean(common)), nil
}

// commonDir returns the git directory dir's repository and all its worktrees
// share, made absolute against dir when git answers with a relative path.
func commonDir(ctx context.Context, r xexec.Runner, dir string) (string, error) {
	out, err := r(ctx, dir, "git", "rev-parse", "--git-common-dir")
	if err != nil {
		return "", err
	}
	common := strings.TrimSpace(string(out))
	if !filepath.IsAbs(common) {
		common = filepath.Join(dir, common)
	}
	return common, nil
}

// HeadAndUpstream returns dir's HEAD commit and its upstream's, each "" when
// git cannot resolve it: an unborn branch, or no upstream configured.
func HeadAndUpstream(ctx context.Context, r xexec.Runner, dir string) (head, upstream string) {
	var wg sync.WaitGroup
	wg.Go(func() { upstream = revParse(ctx, r, dir, "@{upstream}") })
	head = revParse(ctx, r, dir, "HEAD")
	wg.Wait()
	return head, upstream
}

// BranchTip returns the commit local branch points at in dir, "" when it has none.
func BranchTip(ctx context.Context, r xexec.Runner, dir, branch string) string {
	return revParse(ctx, r, dir, "refs/heads/"+branch)
}

// revParse resolves rev to its commit, or "" when git cannot resolve it.
func revParse(ctx context.Context, r xexec.Runner, dir, rev string) string {
	out, err := r(ctx, dir, "git", "rev-parse", rev)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// TrackedChanges reports whether dir has staged or unstaged changes to tracked files,
// without holding index.lock (--no-optional-locks). A failed status is an error.
func TrackedChanges(ctx context.Context, r xexec.Runner, dir string) (bool, error) {
	out, err := r(ctx, dir, "git", pollArgs("status", "--porcelain=v1", "--untracked-files=no")...)
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(string(out)) != "", nil
}

// HasTrackedChanges is TrackedChanges where a failed status counts as clean.
func HasTrackedChanges(ctx context.Context, r xexec.Runner, dir string) bool {
	changed, err := TrackedChanges(ctx, r, dir)
	return err == nil && changed
}

// nonEmptyLines splits git output into its non-blank, trimmed lines.
func nonEmptyLines(out []byte) []string {
	var lines []string
	for _, line := range strings.Split(string(out), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			lines = append(lines, line)
		}
	}
	return lines
}
