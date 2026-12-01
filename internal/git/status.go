package git

import (
	"context"
	"strconv"
	"strings"
	"sync"

	"github.com/petersng/bosun/internal/xexec"
)

// Status is the git state of one worktree. Unknown means a count could not
// be established (an unresolvable base ref, for one), which must never
// read as zero: every renderer shows it as "?", and every gate refuses on it.
type Status struct {
	Staged      int
	Unstaged    int
	Untracked   int
	Conflicted  int
	AheadBase   int
	AheadRemote int
	HasUpstream bool
	Unknown     bool
}

// Clean reports whether the worktree has no changes of any kind. Unknown never applies,
// since `git status` either reads the working tree in full or fails.
func (s Status) Clean() bool {
	return s.Staged == 0 && s.Unstaged == 0 && s.Untracked == 0 && s.Conflicted == 0
}

// Ahead is how far one revision is ahead of its base and of its upstream.
type Ahead struct {
	Base, Remote int
	HasUpstream  bool

	// Unknown means a count nobody could compute, never a zero.
	Unknown bool
}

// Unpushed is how many commits exist nowhere else: those past the upstream
// when there is one, otherwise those past the base.
func (a Ahead) Unpushed() int {
	if a.HasUpstream {
		return a.Remote
	}
	return a.Base
}

// Unpushed applies Ahead's rule to the worktree's own counts.
func (s Status) Unpushed() int {
	return Ahead{Base: s.AheadBase, Remote: s.AheadRemote, HasUpstream: s.HasUpstream}.Unpushed()
}

// Stat collects dirty and ahead counts for a worktree. The upstream count comes from the
// status branch header; a missing base sets Unknown rather than failing, and a missing or
// gone upstream leaves AheadRemote at AheadBase.
func Stat(ctx context.Context, r xexec.Runner, worktree, base string) (Status, error) {
	if err := ValidateRef(base); err != nil {
		return Status{}, err
	}
	var (
		upstream          upstreamState
		entries           []porcelainEntry
		statusErr, revErr error
		n                 int
		unknown           bool
	)
	var wg sync.WaitGroup
	wg.Go(func() { n, unknown, revErr = countCommits(ctx, r, worktree, base+"..HEAD") })
	upstream, entries, statusErr = branchStatus(ctx, r, worktree)
	wg.Wait()
	if statusErr != nil {
		return Status{}, statusErr
	}
	if revErr != nil {
		return Status{}, revErr
	}
	var s Status
	for _, e := range entries {
		staged, unstaged := e.codes()
		if staged != 0 {
			s.Staged++
		}
		switch unstaged {
		case 0:
		case '?':
			s.Untracked++
		case 'U':
			s.Conflicted++
		default:
			s.Unstaged++
		}
	}

	s.AheadBase, s.AheadRemote = n, n
	s.Unknown = unknown || upstream.Unknown
	if upstream.HasUpstream {
		s.HasUpstream, s.AheadRemote = true, upstream.Ahead
	}
	return s, nil
}

// AheadOf counts how far rev is ahead of base and of its own upstream. rev
// matters: a worktree left on a detached HEAD hides the branch's own
// commits from HEAD-relative counts, so deletion safety must ask the tip.
func AheadOf(ctx context.Context, r xexec.Runner, dir, rev, base string) (Ahead, error) {
	if err := ValidateRef(rev); err != nil {
		return Ahead{}, err
	}
	if err := ValidateRef(base); err != nil {
		return Ahead{}, err
	}

	var a Ahead
	n, unknown, err := countCommits(ctx, r, dir, base+".."+rev)
	if err != nil {
		return Ahead{}, err
	}
	a.Base, a.Unknown = n, unknown

	upstream := rev + "@{upstream}"
	if _, err := r(ctx, dir, "git", "rev-parse", "--abbrev-ref", upstream); err != nil {
		a.Remote = a.Base
		return a, nil
	}
	a.HasUpstream = true
	n, unknown, err = countCommits(ctx, r, dir, upstream+".."+rev)
	if err != nil {
		return Ahead{}, err
	}
	a.Remote = n
	a.Unknown = a.Unknown || unknown
	return a, nil
}

// isUnmerged reports whether the porcelain codes mark a conflicted file:
// DD, AU, UD, UA, DU, AA or UU.
func isUnmerged(x, y byte) bool {
	return x == 'U' || y == 'U' || (x == 'A' && y == 'A') || (x == 'D' && y == 'D')
}

// countCommits counts a range. An unresolvable revision reports unknown rather than zero,
// since the commits it could not reach are unaccounted for, not absent.
func countCommits(ctx context.Context, r xexec.Runner, worktree, spec string) (n int, unknown bool, err error) {
	out, err := r(ctx, worktree, "git", "rev-list", "--count", spec, "--")
	if err != nil {
		if isUnknownRevision(err) {
			return 0, true, nil
		}
		return 0, false, err
	}
	n, err = strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil {
		return 0, false, err
	}
	return n, false, nil
}

// isUnknownRevision reports whether err is git's exit 128 for an unresolvable revision or
// merge base.
func isUnknownRevision(err error) bool {
	return xexec.ExitedWith(err, 128) && xexec.StderrContains(err, unknownRevisionErrors...)
}

// unknownRevisionErrors are git's stderr messages for an unresolvable revision.
var unknownRevisionErrors = []string{
	"unknown revision or path not in the working tree",
	"bad revision",
	"no upstream configured for branch",
	"no merge base",
}
