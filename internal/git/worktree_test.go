package git

import (
	"context"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/petersng/bosun/internal/testutil"
	"github.com/petersng/bosun/internal/xexec"
)

const porcelain = `worktree /home/user/work/backend
HEAD abc123
branch refs/heads/main

worktree /home/user/.bosun/worktrees/email/backend
HEAD def456
branch refs/heads/you/email

worktree /home/user/.bosun/worktrees/gone/backend
HEAD 000000
branch refs/heads/you/gone
prunable gitdir file points to non-existent location

worktree /home/user/detached
HEAD aaa111
detached
`

func TestList(t *testing.T) {
	r := testutil.FakeRunner(map[testutil.Key]testutil.Result{
		{Dir: "/home/user/work/backend", Line: "git worktree list --porcelain"}: {Stdout: porcelain},
	})
	got, err := List(context.Background(), r, "/home/user/work/backend")
	if err != nil {
		t.Fatal(err)
	}
	want := []Worktree{
		{Path: "/home/user/work/backend", Head: "abc123", Branch: "main"},
		{Path: "/home/user/.bosun/worktrees/email/backend", Head: "def456", Branch: "you/email"},
		{
			Path: "/home/user/.bosun/worktrees/gone/backend", Head: "000000", Branch: "you/gone",
			Prunable: true, PrunableReason: "gitdir file points to non-existent location",
		},
		{Path: "/home/user/detached", Head: "aaa111", Detached: true},
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("mismatch (-want +got):\n%s", diff)
	}
}

func TestListEmpty(t *testing.T) {
	r := testutil.FakeRunner(map[testutil.Key]testutil.Result{
		{Dir: "/repo", Line: "git worktree list --porcelain"}: {Stdout: ""},
	})
	got, err := List(context.Background(), r, "/repo")
	if err != nil || len(got) != 0 {
		t.Fatalf("got %v err %v, want no worktrees and no error", got, err)
	}
}

func TestListPropagatesError(t *testing.T) {
	r := testutil.FakeRunner(map[testutil.Key]testutil.Result{
		{Dir: "/repo", Line: "git worktree list --porcelain"}: {Err: &xexec.ExitError{Code: 128, Stderr: "not a repository"}},
	})
	if _, err := List(context.Background(), r, "/repo"); err == nil {
		t.Fatal("want the error propagated")
	}
}

func TestFindWorktreeComparesCleanedPaths(t *testing.T) {
	entries := []Worktree{{Path: "/w/main"}, {Path: "/w/email/backend/", Branch: "you/email"}}
	got, ok := FindWorktree(entries, "/w/email/./backend")
	if !ok || got.Branch != "you/email" {
		t.Errorf("FindWorktree = %+v, %v, want the you/email entry", got, ok)
	}
	if got, ok := FindWorktree(entries, "/w/email"); ok {
		t.Errorf("FindWorktree(/w/email) = %+v, want no match for a parent directory", got)
	}
	if _, ok := FindWorktree(nil, "/w/main"); ok {
		t.Error("FindWorktree(nil) matched")
	}
}
