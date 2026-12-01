package git

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/petersng/bosun/internal/testutil"
	"github.com/petersng/bosun/internal/xexec"
)

func TestAddCreatesWorktreeOutsideRepo(t *testing.T) {
	repo, r := newRepo(t), realRunner(t)
	dir := filepath.Join(t.TempDir(), "email", "backend")

	if err := Add(ctx(t), r, repo, dir, "you/email", "main", true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".git")); err != nil {
		t.Fatalf("worktree not created: %v", err)
	}
	list, err := List(ctx(t), r, repo)
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, w := range list {
		if w.Path == dir && w.Branch == "you/email" {
			found = true
		}
	}
	if !found {
		t.Errorf("worktree missing from list: %+v", list)
	}
}

func TestAddWithCreateFailsWhenBranchExists(t *testing.T) {
	repo, r := newRepo(t), realRunner(t)
	if err := Add(ctx(t), r, repo, filepath.Join(t.TempDir(), "a"), "you/email", "main", true); err != nil {
		t.Fatal(err)
	}
	if err := Add(ctx(t), r, repo, filepath.Join(t.TempDir(), "b"), "you/email", "main", true); err == nil {
		t.Fatal("want an error: -b on an existing branch must fail")
	}
}

func TestAddWithoutCreateFailsWhenBranchCheckedOut(t *testing.T) {
	repo, r := newRepo(t), realRunner(t)
	if err := Add(ctx(t), r, repo, filepath.Join(t.TempDir(), "a"), "you/email", "main", true); err != nil {
		t.Fatal(err)
	}
	if err := Add(ctx(t), r, repo, filepath.Join(t.TempDir(), "b"), "you/email", "", false); err == nil {
		t.Fatal("want an error: a branch cannot be checked out in two worktrees")
	}
}

func TestRemoveRefusesDirtyThenForces(t *testing.T) {
	repo, r := newRepo(t), realRunner(t)
	dir := filepath.Join(t.TempDir(), "wt")
	if err := Add(ctx(t), r, repo, dir, "you/email", "main", true); err != nil {
		t.Fatal(err)
	}
	writeFile(t, dir, "dirty.txt", "uncommitted")

	if err := Remove(ctx(t), r, repo, dir, false); err == nil {
		t.Fatal("want a refusal for a dirty worktree")
	}
	if err := Remove(ctx(t), r, repo, dir, true); err != nil {
		t.Fatalf("force removal failed: %v", err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Error("worktree directory still present after force removal")
	}
}

func TestPruneUnlocksBranchAfterHandDeletion(t *testing.T) {
	repo, r := newRepo(t), realRunner(t)
	dir := filepath.Join(t.TempDir(), "wt")
	if err := Add(ctx(t), r, repo, dir, "you/email", "main", true); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}

	list, err := List(ctx(t), r, repo)
	if err != nil {
		t.Fatal(err)
	}
	var prunable bool
	for _, w := range list {
		if w.Path == dir && w.Prunable {
			prunable = true
		}
	}
	if !prunable {
		t.Errorf("hand-deleted worktree is not reported prunable: %+v", list)
	}

	// The branch stays locked until the admin data is pruned. This is why
	// removal must go through Bosun rather than rm -rf.
	again := filepath.Join(t.TempDir(), "again")
	if err := Add(ctx(t), r, repo, again, "you/email", "", false); err == nil {
		t.Fatal("want the branch to still be locked before pruning")
	}
	if err := PruneWorktree(ctx(t), r, repo, dir); err != nil {
		t.Fatal(err)
	}
	if err := Add(ctx(t), r, repo, again, "you/email", "", false); err != nil {
		t.Fatalf("branch still locked after prune: %v", err)
	}
}

func TestBranchExists(t *testing.T) {
	repo, r := newRepo(t), realRunner(t)
	if ok, err := BranchExists(ctx(t), r, repo, "you/nope"); err != nil || ok {
		t.Fatalf("ok = %v err = %v, want false", ok, err)
	}
	if err := Add(ctx(t), r, repo, filepath.Join(t.TempDir(), "wt"), "you/yes", "main", true); err != nil {
		t.Fatal(err)
	}
	if ok, err := BranchExists(ctx(t), r, repo, "you/yes"); err != nil || !ok {
		t.Fatalf("ok = %v err = %v, want true", ok, err)
	}
}

// A modified file still refreshes cleanly; a directory that is not a repo still errors.
func TestRefreshIndexToleratesFilesNeedingUpdate(t *testing.T) {
	repo, r := newRepo(t), realRunner(t)
	dir := filepath.Join(t.TempDir(), "wt")
	if err := Add(ctx(t), r, repo, dir, "you/email", "main", true); err != nil {
		t.Fatal(err)
	}
	writeFile(t, dir, "README.md", "changed after the add\n")
	if err := RefreshIndex(ctx(t), r, dir); err != nil {
		t.Errorf("RefreshIndex on a worktree with a modified file: %v, want nil", err)
	}
	if err := RefreshIndex(ctx(t), r, t.TempDir()); err == nil {
		t.Error("RefreshIndex outside any repo = nil, want git's error")
	}
}

func TestRefreshIndexIgnoresExitOne(t *testing.T) {
	var got []string
	r := func(_ context.Context, dir, name string, args ...string) ([]byte, error) {
		got = append([]string{dir, name}, args...)
		return nil, &xexec.ExitError{Code: 1, Stderr: "a: needs update"}
	}
	if err := RefreshIndex(context.Background(), r, "/wt"); err != nil {
		t.Errorf("RefreshIndex = %v, want exit 1 ignored", err)
	}
	if want := []string{"/wt", "git", "update-index", "-q", "--refresh"}; !slices.Equal(got, want) {
		t.Errorf("argv = %q, want %q", got, want)
	}
}

func TestSwitchChecksOutAnExistingBranchOnly(t *testing.T) {
	repo, r := newRepo(t), realRunner(t)
	dir := filepath.Join(t.TempDir(), "wt")
	if err := Add(ctx(t), r, repo, dir, "you/email", "main", true); err != nil {
		t.Fatal(err)
	}
	if err := Switch(ctx(t), r, dir, "main"); err == nil {
		t.Fatal("switching to a branch held by the main checkout should fail")
	}
	testutil.RunGit(t, repo, "branch", "other", "main")
	if err := Switch(ctx(t), r, dir, "other"); err != nil {
		t.Fatal(err)
	}
	if err := Switch(ctx(t), r, dir, "no-such"); err == nil {
		t.Error("switching to a missing branch should fail")
	}
	if err := Switch(ctx(t), r, dir, "--detach"); err == nil {
		t.Error("an option lookalike should be refused")
	}
	list, err := List(ctx(t), r, repo)
	if err != nil {
		t.Fatal(err)
	}
	if w, _ := FindWorktree(list, dir); w.Branch != "other" {
		t.Errorf("worktree branch = %q, want other", w.Branch)
	}
}

func TestSwitchDoesNotCreateABranchFromARemoteOne(t *testing.T) {
	repo, r := newRepo(t), realRunner(t)
	remote := filepath.Join(t.TempDir(), "remote.git")
	testutil.RunGit(t, repo, "init", "--bare", remote)
	testutil.RunGit(t, repo, "remote", "add", "origin", remote)
	testutil.RunGit(t, repo, "branch", "remote-only", "main")
	testutil.RunGit(t, repo, "push", "origin", "remote-only")
	testutil.RunGit(t, repo, "branch", "-D", "remote-only")
	testutil.RunGit(t, repo, "fetch", "origin")
	dir := filepath.Join(t.TempDir(), "wt")
	if err := Add(ctx(t), r, repo, dir, "you/email", "main", true); err != nil {
		t.Fatal(err)
	}

	if err := Switch(ctx(t), r, dir, "remote-only"); err == nil {
		t.Error("switch created a local branch from the remote one")
	}
}
