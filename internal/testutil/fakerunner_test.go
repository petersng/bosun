package testutil

import (
	"context"
	"testing"

	"github.com/petersng/bosun/internal/xexec"
)

func TestFakeRunnerMatchesOnCommandLine(t *testing.T) {
	r := FakeRunner(map[Key]Result{
		{Dir: "/repo", Line: "git worktree list --porcelain"}: {Stdout: "worktree /a\n"},
		{Dir: "/repo", Line: "git status"}:                    {Err: &xexec.ExitError{Code: 128, Stderr: "dubious ownership"}},
	})
	out, err := r(context.Background(), "/repo", "git", "worktree", "list", "--porcelain")
	if err != nil || string(out) != "worktree /a\n" {
		t.Fatalf("out = %q err = %v", out, err)
	}
	if _, err := r(context.Background(), "/repo", "git", "status"); err == nil {
		t.Fatal("want the recorded error")
	}
	if _, err := r(context.Background(), "/repo", "git", "unrecorded"); err == nil {
		t.Fatal("want an error for a command the fake has no answer for")
	}
}

func TestFakeRunnerMatchesOnDirectory(t *testing.T) {
	const line = "git rev-list --count main..HEAD --"
	r := FakeRunner(map[Key]Result{
		{Dir: "/repo/backend", Line: line}: {Stdout: "2\n"},
		{Dir: "/repo/shared", Line: line}:  {Stdout: "0\n"},
	})

	for dir, want := range map[string]string{"/repo/backend": "2\n", "/repo/shared": "0\n"} {
		out, err := r(context.Background(), dir, "git", "rev-list", "--count", "main..HEAD", "--")
		if err != nil || string(out) != want {
			t.Errorf("in %q: out = %q err = %v, want %q", dir, out, err, want)
		}
	}
	if _, err := r(context.Background(), "/repo/app", "git", "rev-list", "--count", "main..HEAD", "--"); err == nil {
		t.Fatal("a recorded command line in an unrecorded directory answered anyway")
	}
}
