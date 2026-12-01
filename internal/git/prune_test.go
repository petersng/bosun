package git

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A repo-wide prune would also discard an unrelated worktree that is only missing for now.
func TestPruneWorktreeLeavesOtherWorktreesRegistered(t *testing.T) {
	repo, r := newRepo(t), realRunner(t)
	mine := filepath.Join(t.TempDir(), "mine")
	theirs := filepath.Join(t.TempDir(), "theirs")
	for _, wt := range []struct{ dir, branch string }{{mine, "you/email"}, {theirs, "user/side-work"}} {
		if err := Add(ctx(t), r, repo, wt.dir, wt.branch, "main", true); err != nil {
			t.Fatal(err)
		}
	}

	// The unrelated worktree's directory goes missing, the state an
	// unmounted volume leaves behind.
	stashed := theirs + ".unmounted"
	if err := os.Rename(theirs, stashed); err != nil {
		t.Fatal(err)
	}

	if err := Remove(ctx(t), r, repo, mine, true); err != nil {
		t.Fatal(err)
	}
	if err := PruneWorktree(ctx(t), r, repo, mine); err != nil {
		t.Fatal(err)
	}

	list, err := List(ctx(t), r, repo)
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, e := range list {
		paths = append(paths, e.Path)
	}
	joined := strings.Join(paths, " ")
	if strings.Contains(joined, mine) {
		t.Errorf("the removed worktree is still registered: %v", paths)
	}
	if !strings.Contains(joined, theirs) {
		t.Errorf("the unrelated missing worktree was discarded: %v", paths)
	}

	// Registration is what holds its branch: restore the directory and the
	// worktree must still be usable.
	if err := os.Rename(stashed, theirs); err != nil {
		t.Fatal(err)
	}
	if _, err := Stat(ctx(t), r, theirs, "main"); err != nil {
		t.Errorf("the unrelated worktree is unusable after the removal: %v", err)
	}
}

// A hand-deleted worktree's admin data locks its branch until the scoped prune clears it.
func TestPruneWorktreeClearsStaleAdminData(t *testing.T) {
	repo, r := newRepo(t), realRunner(t)
	wt := filepath.Join(t.TempDir(), "wt")
	if err := Add(ctx(t), r, repo, wt, "you/email", "main", true); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(wt); err != nil {
		t.Fatal(err)
	}

	if err := PruneWorktree(ctx(t), r, repo, wt); err != nil {
		t.Fatal(err)
	}
	list, err := List(ctx(t), r, repo)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 {
		t.Fatalf("worktrees = %d, want only the main one: %+v", len(list), list)
	}
	if err := Add(ctx(t), r, repo, wt, "you/email", "main", false); err != nil {
		t.Errorf("the branch is still locked by stale admin data: %v", err)
	}
}
