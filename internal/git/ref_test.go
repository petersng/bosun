package git

import (
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/petersng/bosun/internal/testutil"
	"github.com/petersng/bosun/internal/xexec"
)

// A ref starting with a dash reaches git as a flag, and "--upload-pack=..." runs a command.
func TestValidateRefRejectsOptionLookalikes(t *testing.T) {
	for _, ref := range []string{"", "-x", "--upload-pack=touch /tmp/pwn;false", "--force", "main\x00", "ma\nin"} {
		if err := ValidateRef(ref); err == nil {
			t.Errorf("ValidateRef(%q) = nil, want a refusal", ref)
		} else if !errors.Is(err, ErrInvalidRef) {
			t.Errorf("ValidateRef(%q) = %v, want ErrInvalidRef", ref, err)
		}
	}
	for _, ref := range []string{"main", "origin/main", "you/email", "HEAD", "main...HEAD", "v1.2.3"} {
		if err := ValidateRef(ref); err != nil {
			t.Errorf("ValidateRef(%q) = %v, want nil", ref, err)
		}
	}
}

// A bad branch name is refused with a message naming the offending sequence.
func TestValidateBranchNamesTheBrokenRule(t *testing.T) {
	cases := []struct {
		name, branch, wantSubstr string
	}{
		{"empty", "", "empty"},
		{"dash", "-x", "dash"},
		{"space", "feature branch", "space"},
		{"dotdot", "feature..branch", ".."},
		{"leading slash", "/feature", "/"},
		{"trailing slash", "feature/", "/"},
		{"tilde", "feature~1", "~"},
		{"caret", "feature^x", "^"},
		{"colon", "feature:x", ":"},
		{"question", "feature?", "?"},
		{"asterisk", "feature*", "*"},
		{"bracket", "feature[x", "["},
		{"lock suffix", "feature.lock", ".lock"},
		{"control char", "feature\x01x", "control character"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateBranch(tc.branch)
			if !errors.Is(err, ErrInvalidRef) {
				t.Fatalf("ValidateBranch(%q) = %v, want ErrInvalidRef", tc.branch, err)
			}
			if !strings.Contains(err.Error(), tc.wantSubstr) {
				t.Errorf("message = %q, want it to contain %q", err, tc.wantSubstr)
			}
		})
	}
	for _, branch := range []string{"main", "you/email-notifs", "v1.2.3", "a.b"} {
		if err := ValidateBranch(branch); err != nil {
			t.Errorf("ValidateBranch(%q) = %v, want nil", branch, err)
		}
	}
}

// recorder logs every argv it runs before calling inner. It is safe for concurrent use.
func recorder(inner xexec.Runner, calls *[]string) xexec.Runner {
	var mu sync.Mutex
	return func(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
		mu.Lock()
		*calls = append(*calls, strings.Join(append([]string{name}, args...), " "))
		mu.Unlock()
		return inner(ctx, dir, name, args...)
	}
}

// Every entry point taking a ref refuses an option lookalike before any subprocess runs.
func TestDashRefNeverReachesGit(t *testing.T) {
	const evil = "--upload-pack=touch /tmp/bosun-pwn;false"
	var calls []string
	r := recorder(testutil.FakeRunner(nil), &calls)

	checks := []struct {
		name string
		run  func() error
	}{
		{"Stat", func() error { _, err := Stat(ctx(t), r, "/wt", evil); return err }},
		{"AheadOf", func() error { _, err := AheadOf(ctx(t), r, "/wt", "HEAD", evil); return err }},
		{"Add", func() error { return Add(ctx(t), r, "/repo", "/wt", "you/email", evil, true) }},
		{"Diff", func() error { _, err := Diff(ctx(t), r, "/wt", evil); return err }},
		{"DeleteBranch", func() error { return DeleteBranch(ctx(t), r, "/repo", evil) }},
		{"BranchExists", func() error { _, err := BranchExists(ctx(t), r, "/repo", evil); return err }},
		{"Fetch", func() error { _, err := Fetch(ctx(t), r, "/repo", "origin", evil); return err }},
		{"Push", func() error { return Push(ctx(t), r, "/wt", "origin", evil) }},
	}
	for _, c := range checks {
		if err := c.run(); !errors.Is(err, ErrInvalidRef) {
			t.Errorf("%s with a dash ref: err = %v, want ErrInvalidRef", c.name, err)
		}
	}
	for _, argv := range calls {
		if strings.Contains(argv, "upload-pack") {
			t.Errorf("a dash ref reached git: %q", argv)
		}
	}
}

// Refs and paths follow "--"; rev-list and rev-parse rely on ValidateRef instead.
func TestRefOperandsFollowSeparator(t *testing.T) {
	var calls []string
	r := recorder(testutil.FakeRunner(map[testutil.Key]testutil.Result{
		{Dir: "/repo", Line: "git worktree add -b you/email -- /wt main"}:              {},
		{Dir: "/repo", Line: "git worktree remove -- /wt"}:                             {},
		{Dir: "/repo", Line: "git branch -D -- you/email"}:                             {},
		{Dir: "/repo", Line: "git show-ref --verify --quiet -- refs/heads/you/email"}:  {},
		{Dir: "/wt", Line: "git --no-optional-locks diff --stat --merge-base main --"}: {},
		{Dir: "/repo", Line: "git fetch --quiet -- origin main"}:                       {Err: errors.New("stop here")},
		{Dir: "/wt", Line: "git push -u -- origin you/email"}:                          {},
	}), &calls)

	_ = Add(ctx(t), r, "/repo", "/wt", "you/email", "main", true)
	_ = Remove(ctx(t), r, "/repo", "/wt", false)
	_ = DeleteBranch(ctx(t), r, "/repo", "you/email")
	_, _ = BranchExists(ctx(t), r, "/repo", "you/email")
	_, _ = Diff(ctx(t), r, "/wt", "main", "--stat")
	_, _ = Fetch(ctx(t), r, "/repo", "origin", "main")
	_ = Push(ctx(t), r, "/wt", "origin", "you/email")

	for _, argv := range calls {
		if !strings.Contains(argv, " -- ") && !strings.HasSuffix(argv, " --") {
			t.Errorf("argv has no operand separator: %q", argv)
		}
	}
	if len(calls) != 7 {
		t.Errorf("calls = %d, want 7: %v", len(calls), calls)
	}
}

func TestSplitRemoteRef(t *testing.T) {
	remotes := []string{"origin", "upstream"}
	for _, tt := range []struct {
		base, remote, ref string
	}{
		{"main", "origin", "main"},
		{"origin/main", "origin", "main"},
		{"upstream/release/2.0", "upstream", "release/2.0"},
		{"feature/origin", "origin", "feature/origin"},
		{"origin/", "origin", "origin/"},
	} {
		remote, ref := SplitRemoteRef(remotes, tt.base)
		if remote != tt.remote || ref != tt.ref {
			t.Errorf("SplitRemoteRef(%q) = %q, %q, want %q, %q", tt.base, remote, ref, tt.remote, tt.ref)
		}
	}
}

// Fetch returns the fetched revision, not the stale local ref, for a remote-qualified base too.
func TestFetchReturnsTheFetchedRef(t *testing.T) {
	repo, r := newRepo(t), realRunner(t)
	origin := filepath.Join(t.TempDir(), "origin.git")
	run(t, "", "git", "clone", "--bare", repo, origin)
	run(t, repo, "git", "remote", "add", "origin", origin)

	// A second clone pushes a commit the first repo has never seen.
	pusher := filepath.Join(t.TempDir(), "pusher")
	run(t, "", "git", "clone", origin, pusher)
	run(t, pusher, "git", "config", "user.email", "test@example.com")
	run(t, pusher, "git", "config", "user.name", "Test")
	writeFile(t, pusher, "upstream.txt", "from upstream")
	run(t, pusher, "git", "add", "-A")
	run(t, pusher, "git", "commit", "-m", "upstream commit")
	run(t, pusher, "git", "push", "origin", "main")

	remotes, err := Remotes(ctx(t), r, repo)
	if err != nil {
		t.Fatal(err)
	}
	for _, base := range []string{"main", "origin/main"} {
		remote, ref := SplitRemoteRef(remotes, base)
		startPoint, err := Fetch(ctx(t), r, repo, remote, ref)
		if err != nil {
			t.Fatalf("Fetch for base %q: %v", base, err)
		}
		out, err := r(ctx(t), repo, "git", "log", "--format=%s", startPoint, "--")
		if err != nil {
			t.Fatalf("reading the start point %q: %v", startPoint, err)
		}
		if !strings.Contains(string(out), "upstream commit") {
			t.Errorf("base %q started from %q, which does not have the fetched commit:\n%s", base, startPoint, out)
		}
	}
}

// run executes a git command directly, for fixtures the package wrappers do not cover.
func run(t *testing.T, dir string, argv ...string) {
	t.Helper()
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = dir
	cmd.Env = append(cmd.Environ(), testutil.HermeticGitEnviron()...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %v\n%s", argv, err, out)
	}
}
