package git

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/petersng/bosun/internal/testutil"
	"github.com/petersng/bosun/internal/xexec"
)

func commitAll(t *testing.T, dir, msg string) {
	t.Helper()
	testutil.RunGit(t, dir, "add", "-A")
	testutil.RunGit(t, dir, "commit", "-m", msg)
}

// statOf stats wt against main, failing the test when git cannot be read.
func statOf(t *testing.T, r xexec.Runner, wt string) Status {
	t.Helper()
	st, err := Stat(ctx(t), r, wt, "main")
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// Stat counts each porcelain column state, starting with a tracked file edited since its
// commit.
func TestStatCountsChanges(t *testing.T) {
	repo, r := newRepo(t), realRunner(t)
	wt := filepath.Join(t.TempDir(), "wt")
	if err := Add(ctx(t), r, repo, wt, "you/email", "main", true); err != nil {
		t.Fatal(err)
	}

	if st := statOf(t, r, wt); !st.Clean() {
		t.Errorf("fresh worktree is not clean: %+v", st)
	}

	// Committed first: only a file git already tracks can reach " M", and an
	// agent's work in progress is exactly that.
	writeFile(t, wt, "edited.txt", "one\n")
	writeFile(t, wt, "restaged.txt", "one\n")
	commitAll(t, wt, "files to edit later")

	writeFile(t, wt, "edited.txt", "one\ntwo\n")
	st := statOf(t, r, wt)
	if st.Unstaged != 1 || st.Staged != 0 || st.Untracked != 0 {
		t.Errorf("mid-edit worktree: Staged = %d Unstaged = %d Untracked = %d, want 0, 1 and 0 (%+v)",
			st.Staged, st.Unstaged, st.Untracked, st)
	}
	if st.Clean() {
		t.Error("Clean() = true with a tracked file edited since its commit: the remove gate would see nothing to lose")
	}

	// restaged.txt becomes "MM": staged, then edited again, which is what a
	// worktree looks like while an agent is part way through a commit.
	writeFile(t, wt, "untracked.txt", "x")
	writeFile(t, wt, "added.txt", "y")
	writeFile(t, wt, "restaged.txt", "one\ntwo\n")
	testutil.RunGit(t, wt, "add", "added.txt", "restaged.txt")
	writeFile(t, wt, "restaged.txt", "one\ntwo\nthree\n")

	st = statOf(t, r, wt)
	if st.Staged != 2 || st.Unstaged != 2 || st.Untracked != 1 {
		t.Errorf("Staged = %d Unstaged = %d Untracked = %d, want 2, 2 and 1: added.txt is \"A \", edited.txt \" M\", restaged.txt \"MM\" (%+v)",
			st.Staged, st.Unstaged, st.Untracked, st)
	}
	if st.Conflicted != 0 {
		t.Errorf("Conflicted = %d with no merge in progress (%+v)", st.Conflicted, st)
	}
}

func TestStatAheadWithoutUpstream(t *testing.T) {
	repo, r := newRepo(t), realRunner(t)
	wt := filepath.Join(t.TempDir(), "wt")
	if err := Add(ctx(t), r, repo, wt, "you/email", "main", true); err != nil {
		t.Fatal(err)
	}
	writeFile(t, wt, "a.txt", "one")
	commitAll(t, wt, "first")
	writeFile(t, wt, "b.txt", "two")
	commitAll(t, wt, "second")

	st := statOf(t, r, wt)
	if st.HasUpstream {
		t.Error("HasUpstream = true on a branch that was never pushed")
	}
	if st.AheadBase != 2 {
		t.Errorf("AheadBase = %d, want 2", st.AheadBase)
	}
	// Both counts are pinned to the two commits themselves: with no upstream
	// ahead_remote mirrors ahead_base, so a shared zero must not read as agreement.
	if st.AheadRemote != 2 {
		t.Errorf("AheadRemote = %d, want 2, mirroring AheadBase with no upstream", st.AheadRemote)
	}
}

// One gone base ref must not blank the dashboard; its ahead count reads unknown, not zero.
func TestStatMissingBaseIsUnknownNotFatal(t *testing.T) {
	repo, r := newRepo(t), realRunner(t)
	wt := filepath.Join(t.TempDir(), "wt")
	if err := Add(ctx(t), r, repo, wt, "you/email", "main", true); err != nil {
		t.Fatal(err)
	}
	writeFile(t, wt, "work.txt", "real work")
	commitAll(t, wt, "a commit only this branch has")

	st, err := Stat(ctx(t), r, wt, "does-not-exist")
	if err != nil {
		t.Fatalf("a missing base must not fail the whole stat: %v", err)
	}
	if !st.Unknown {
		t.Errorf("Unknown = false with an unresolvable base: %+v", st)
	}
	if !st.Clean() {
		t.Errorf("Clean() = false: the working tree itself was read fine (%+v)", st)
	}
}

func TestStatConflictedFiles(t *testing.T) {
	repo, r := newRepo(t), realRunner(t)
	wt := filepath.Join(t.TempDir(), "wt")
	if err := Add(ctx(t), r, repo, wt, "you/email", "main", true); err != nil {
		t.Fatal(err)
	}

	writeFile(t, wt, "conflict.txt", "line1\nline2\nline3\n")
	commitAll(t, wt, "base commit")

	testutil.RunGit(t, wt, "checkout", "-b", "feature")

	writeFile(t, wt, "conflict.txt", "line1\nfeature\nline3\n")
	commitAll(t, wt, "feature change")

	testutil.RunGit(t, wt, "checkout", "you/email")

	writeFile(t, wt, "conflict.txt", "line1\nmain\nline3\n")
	commitAll(t, wt, "main change")

	merge := exec.Command("git", "merge", "feature") // exits 1 on the conflict this test wants
	merge.Dir = wt
	_ = merge.Run()

	st := statOf(t, r, wt)
	if st.Conflicted != 1 {
		t.Errorf("Conflicted = %d, want 1 (%+v)", st.Conflicted, st)
	}
	if st.Staged != 0 {
		t.Errorf("conflicted file should not be in Staged: %+v", st)
	}
	if st.Clean() {
		t.Error("Clean() = true with conflicts present")
	}
}

func TestStatRealUpstreamDivergence(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}

	repo := newRepo(t)
	r := realRunner(t)

	origin := filepath.Join(t.TempDir(), "origin.git")
	testutil.RunGit(t, "", "clone", "--bare", repo, origin)

	wt := filepath.Join(t.TempDir(), "wt")
	if err := Add(ctx(t), r, repo, wt, "you/email", "main", true); err != nil {
		t.Fatal(err)
	}

	testutil.RunGit(t, wt, "remote", "add", "origin", origin)

	writeFile(t, wt, "pushed.txt", "content")
	commitAll(t, wt, "for pushing")

	testutil.RunGit(t, wt, "push", "-u", "origin", "you/email")

	st := statOf(t, r, wt)
	if !st.HasUpstream {
		t.Error("HasUpstream = false after pushing with -u")
	}
	if st.AheadBase != 1 {
		t.Errorf("AheadBase = %d, want 1", st.AheadBase)
	}
	if st.AheadRemote != 0 {
		t.Errorf("AheadRemote = %d, want 0 after push", st.AheadRemote)
	}

	writeFile(t, wt, "local.txt", "local only")
	commitAll(t, wt, "local commit")

	st = statOf(t, r, wt)
	if st.AheadBase != 2 {
		t.Errorf("AheadBase = %d, want 2 after local commit", st.AheadBase)
	}
	if st.AheadRemote != 1 {
		t.Errorf("AheadRemote = %d, want 1 (ahead of pushed commit)", st.AheadRemote)
	}
}

// A deleted parent branch or renamed main reports ahead as unknown, not zero.
func TestStatDeletedBaseBranchIsUnknown(t *testing.T) {
	repo, r := newRepo(t), realRunner(t)
	wt := filepath.Join(t.TempDir(), "wt")
	if err := Add(ctx(t), r, repo, wt, "you/email", "main", true); err != nil {
		t.Fatal(err)
	}
	writeFile(t, wt, "a.txt", "one")
	commitAll(t, wt, "first")
	run(t, repo, "git", "branch", "-m", "main", "trunk")

	st, err := Stat(ctx(t), r, wt, "main")
	if err != nil {
		t.Fatalf("unknown base ref must not error: %v", err)
	}
	if !st.Unknown {
		t.Errorf("Unknown = false after the base branch was renamed away: %+v", st)
	}
}

// Holding index.lock during a poll made an agent's own commits in that worktree fail.
func TestStatPassesNoOptionalLocks(t *testing.T) {
	var calls []string
	r := recorder(testutil.FakeRunner(map[testutil.Key]testutil.Result{
		{Dir: "/wt", Line: "git --no-optional-locks status --porcelain=v1 -z --untracked-files=all --branch"}: {Stdout: "## main\x00"},
		{Dir: "/wt", Line: "git rev-list --count main..HEAD --"}:                                              {Stdout: "0\n"},
	}), &calls)

	if _, err := Stat(ctx(t), r, "/wt", "main"); err != nil {
		t.Fatal(err)
	}
	for _, argv := range calls {
		if strings.Contains(argv, " status ") && !strings.Contains(argv, "--no-optional-locks") {
			t.Errorf("status argv takes the optional lock: %q", argv)
		}
	}
}

// A detached HEAD must not hide branch commits that --delete-branch would destroy.
func TestAheadOfReadsTheBranchTipNotDetachedHead(t *testing.T) {
	repo, r := newRepo(t), realRunner(t)
	wt := filepath.Join(t.TempDir(), "wt")
	if err := Add(ctx(t), r, repo, wt, "you/email", "main", true); err != nil {
		t.Fatal(err)
	}
	writeFile(t, wt, "work.txt", "the only copy of this work")
	commitAll(t, wt, "work on the branch")
	run(t, wt, "git", "checkout", "--detach", "main")

	head, err := AheadOf(ctx(t), r, wt, "HEAD", "main")
	if err != nil {
		t.Fatal(err)
	}
	if head.Base != 0 {
		t.Fatalf("HEAD is ahead by %d, want 0: the fixture is not detached at base", head.Base)
	}
	tip, err := AheadOf(ctx(t), r, repo, "you/email", "main")
	if err != nil {
		t.Fatal(err)
	}
	if tip.Base != 1 {
		t.Errorf("branch tip is ahead by %d, want 1: the commit is invisible from HEAD", tip.Base)
	}
}

func TestStatOtherRevListFailuresPropagate(t *testing.T) {
	repo, r := newRepo(t), realRunner(t)
	wt := filepath.Join(t.TempDir(), "wt")
	if err := Add(ctx(t), r, repo, wt, "you/email", "main", true); err != nil {
		t.Fatal(err)
	}

	fake := testutil.FakeRunner(map[testutil.Key]testutil.Result{
		{Dir: wt, Line: "git --no-optional-locks status --porcelain=v1 -z --untracked-files=all --branch"}: {Stdout: "## you/email\x00"},
		{Dir: wt, Line: "git rev-list --count main..HEAD --"}: {
			Err: &xexec.ExitError{
				Cmd:    "git rev-list --count main..HEAD --",
				Code:   128,
				Stderr: "fatal: loose object abc123 is corrupt\n",
			},
		},
	})

	st, err := Stat(ctx(t), fake, wt, "main")
	if err == nil {
		t.Error("other rev-list failures must propagate, got nil error")
	}
	if st.AheadBase != 0 {
		t.Errorf("after error, AheadBase should not be set, got %d", st.AheadBase)
	}
}

// AA (both added) and DD (both deleted) are conflicts without either column being 'U'.
func TestIsUnmergedRecognizesBothAddedAndBothDeleted(t *testing.T) {
	cases := []struct {
		x, y byte
		want bool
	}{
		{'A', 'A', true},  // both added
		{'D', 'D', true},  // both deleted
		{'A', 'D', false}, // one added, one deleted: not a same-side pair
		{'M', 'M', false}, // an ordinary two-sided modify is not unmerged
	}
	for _, c := range cases {
		if got := isUnmerged(c.x, c.y); got != c.want {
			t.Errorf("isUnmerged(%q, %q) = %v, want %v", c.x, c.y, got, c.want)
		}
	}
}

// Unpushed is the upstream count when there is one, else the base count.
func TestUnpushedPrefersTheUpstream(t *testing.T) {
	cases := []struct {
		name string
		a    Ahead
		want int
	}{
		{"no upstream", Ahead{Base: 3, Remote: 1}, 3},
		{"upstream", Ahead{Base: 3, Remote: 1, HasUpstream: true}, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.a.Unpushed(); got != tc.want {
				t.Errorf("Ahead.Unpushed() = %d, want %d", got, tc.want)
			}
			s := Status{AheadBase: tc.a.Base, AheadRemote: tc.a.Remote, HasUpstream: tc.a.HasUpstream}
			if got := s.Unpushed(); got != tc.want {
				t.Errorf("Status.Unpushed() = %d, want %d", got, tc.want)
			}
		})
	}
}

// upstreamWorktree returns a worktree on you/email with one commit pushed
// to a bare origin as its upstream, and the origin's path.
func upstreamWorktree(t *testing.T) (wt, origin string) {
	t.Helper()
	repo, r := newRepo(t), realRunner(t)
	origin = filepath.Join(t.TempDir(), "origin.git")
	run(t, repo, "git", "clone", "--bare", repo, origin)
	wt = filepath.Join(t.TempDir(), "wt")
	if err := Add(ctx(t), r, repo, wt, "you/email", "main", true); err != nil {
		t.Fatal(err)
	}
	run(t, wt, "git", "remote", "add", "origin", origin)
	writeFile(t, wt, "pushed.txt", "content")
	commitAll(t, wt, "pushed")
	run(t, wt, "git", "push", "-q", "-u", "origin", "you/email")
	return wt, origin
}

// Stat sets the ahead fields for every upstream state the branch header reports.
func TestStatAheadCountsPerUpstreamState(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T, wt, origin string)
		want  Status
	}{
		{"in sync", func(*testing.T, string, string) {}, Status{AheadBase: 1, HasUpstream: true}},
		{"upstream ahead 2", func(t *testing.T, wt, _ string) {
			writeFile(t, wt, "a.txt", "a")
			commitAll(t, wt, "a")
			writeFile(t, wt, "b.txt", "b")
			commitAll(t, wt, "b")
		}, Status{AheadBase: 3, AheadRemote: 2, HasUpstream: true}},
		{"behind only", func(t *testing.T, wt, _ string) {
			writeFile(t, wt, "a.txt", "a")
			commitAll(t, wt, "a")
			run(t, wt, "git", "push", "-q")
			run(t, wt, "git", "reset", "-q", "--hard", "HEAD~1")
		}, Status{AheadBase: 1, HasUpstream: true}},
		{"ahead and behind", func(t *testing.T, wt, _ string) {
			writeFile(t, wt, "a.txt", "a")
			commitAll(t, wt, "a")
			run(t, wt, "git", "push", "-q")
			run(t, wt, "git", "reset", "-q", "--hard", "HEAD~1")
			writeFile(t, wt, "b.txt", "b")
			commitAll(t, wt, "b")
		}, Status{AheadBase: 2, AheadRemote: 1, HasUpstream: true}},
		{"gone upstream", func(t *testing.T, wt, _ string) {
			writeFile(t, wt, "a.txt", "a")
			commitAll(t, wt, "a")
			run(t, wt, "git", "push", "-q", "origin", ":you/email")
			run(t, wt, "git", "fetch", "-q", "-p")
		}, Status{AheadBase: 2, AheadRemote: 2}},
		{"no upstream", func(t *testing.T, wt, _ string) {
			run(t, wt, "git", "branch", "-q", "--unset-upstream")
		}, Status{AheadBase: 1, AheadRemote: 1}},
		{"branch name with dots and slashes", func(t *testing.T, wt, _ string) {
			run(t, wt, "git", "checkout", "-q", "-b", "you/v1.2/x.y")
			run(t, wt, "git", "push", "-q", "-u", "origin", "you/v1.2/x.y")
			writeFile(t, wt, "a.txt", "a")
			commitAll(t, wt, "a")
		}, Status{AheadBase: 2, AheadRemote: 1, HasUpstream: true}},
		{"detached", func(t *testing.T, wt, _ string) {
			writeFile(t, wt, "a.txt", "a")
			commitAll(t, wt, "a")
			run(t, wt, "git", "checkout", "-q", "--detach")
		}, Status{AheadBase: 2, AheadRemote: 2}},
		{"unborn", func(t *testing.T, wt, _ string) {
			run(t, wt, "git", "checkout", "-q", "--orphan", "fresh")
			run(t, wt, "git", "rm", "-q", "-r", "--cached", ".")
			run(t, wt, "git", "clean", "-q", "-f", "-d")
		}, Status{Unknown: true}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			wt, origin := upstreamWorktree(t)
			tc.setup(t, wt, origin)
			if got := statOf(t, realRunner(t), wt); got != tc.want {
				t.Errorf("Stat = %+v, want %+v", got, tc.want)
			}
		})
	}
}
