package task

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/petersng/bosun/internal/git"
)

// commitIn makes one commit in a worktree.
func commitIn(t *testing.T, worktree, name, msg string) {
	t.Helper()
	writeInto(t, worktree, name, "work\n")
	runGit(t, worktree, "add", name)
	runGit(t, worktree, "commit", "-m", msg)
}

// A gone base branch refuses removal rather than counting zero.
func TestRemoveRefusesWhenTheAheadCountIsUnknown(t *testing.T) {
	d, _ := fixture(t)
	f := createFixtureTask(t, d, "email")
	commitIn(t, f.Repos[0].Worktree, "one.txt", "commit one")
	commitIn(t, f.Repos[0].Worktree, "two.txt", "commit two")

	// As after a stacked task's parent is deleted or main is renamed.
	for _, r := range d.Cfg.Repos {
		runGit(t, r.Path, "branch", "-m", "main", "trunk")
	}

	states, _ := Gather(context.Background(), d, f)
	if !states[0].Status.Unknown {
		t.Fatalf("backend status = %+v, want Unknown: the base ref no longer resolves", states[0].Status)
	}

	_, err := Remove(context.Background(), d, "email", RemoveOptions{DeleteBranch: true, KillSession: noKill})
	var blocked *Blocked
	if !errors.As(err, &blocked) {
		t.Fatalf("err = %v, want *Blocked", err)
	}
	if !blocked.Unknown {
		t.Errorf("blocked = %+v, want Unknown set", blocked)
	}
	if !strings.Contains(blocked.Error(), "unknown") {
		t.Errorf("Blocked.Error() = %q, want it to say the count is unknown", blocked.Error())
	}

	if !branchExists(t, d, d.Cfg.Repos[0].Path, "you/email") {
		t.Fatal("the branch was deleted despite the removal being refused")
	}
	out, err := d.Runner(context.Background(), d.Cfg.Repos[0].Path, "git", "log", "--format=%s", "you/email", "--")
	if err != nil {
		t.Fatal(err)
	}
	for _, msg := range []string{"commit one", "commit two"} {
		if !strings.Contains(string(out), msg) {
			t.Errorf("%q is gone from the branch:\n%s", msg, out)
		}
	}
}

// The branch tip is gated even when a detached HEAD hides its commits.
func TestRemoveDeleteBranchRefusesCommitsHiddenByADetachedHead(t *testing.T) {
	d, _ := fixture(t)
	f := createFixtureTask(t, d, "email")
	worktree := f.Repos[0].Worktree
	commitIn(t, worktree, "only-copy.txt", "the only copy of this work")
	runGit(t, worktree, "checkout", "--detach", "main")

	states, err := Gather(context.Background(), d, f)
	if err != nil {
		t.Fatal(err)
	}
	if b := FirstBlocker(states); b != nil {
		t.Fatalf("FirstBlocker = %v, want nil: the fixture must hide the commit from HEAD", b)
	}

	_, err = Remove(context.Background(), d, "email", RemoveOptions{DeleteBranch: true, KillSession: noKill})
	var blocked *Blocked
	if !errors.As(err, &blocked) {
		t.Fatalf("err = %v, want *Blocked", err)
	}
	if blocked.Repo != "backend" || blocked.Unpushed != 1 {
		t.Errorf("blocked = %+v, want backend blocked on its 1 branch-tip commit", blocked)
	}
	if !branchExists(t, d, d.Cfg.Repos[0].Path, "you/email") {
		t.Fatal("the branch was deleted despite the removal being refused")
	}

	// Without --delete-branch the removal succeeds and the branch stays.
	if _, err := Remove(context.Background(), d, "email", RemoveOptions{KillSession: noKill}); err != nil {
		t.Fatalf("removal without --delete-branch must still succeed: %v", err)
	}
	if !branchExists(t, d, d.Cfg.Repos[0].Path, "you/email") {
		t.Error("the branch is gone after a removal that never asked for it")
	}
}

// A slug cannot delete a directory outside the worktree root.
func TestRemoveRejectsASlugThatEscapesTheWorktreeRoot(t *testing.T) {
	d, _ := fixture(t)
	createFixtureTask(t, d, "email") // so the worktree root exists

	victim := filepath.Join(filepath.Dir(d.Paths.Worktrees), "victimdir")
	writeInto(t, victim, "NOTES.md", "precious\n")
	// A task.json gets the escape past the read to the directory delete.
	(&File{Slug: "victim", Base: "main"}).Write(victim)

	for _, slug := range []string{"", ".", "..", "../victimdir", "../../victimdir", "/etc", "email/../../victimdir", "sub/dir"} {
		_, err := Remove(context.Background(), d, slug, RemoveOptions{Force: true, DeleteBranch: true, KillSession: noKill})
		if !errors.Is(err, ErrInvalidSlug) {
			t.Errorf("Remove(%q) = %v, want ErrInvalidSlug", slug, err)
		}
	}
	if _, err := os.Stat(filepath.Join(victim, "NOTES.md")); err != nil {
		t.Fatalf("a directory outside the worktree root was deleted: %v", err)
	}
}

// An unreadable repo blocks and names itself.
func TestFirstBlockerRefusesARepoNobodyCouldRead(t *testing.T) {
	states := []RepoState{
		{Name: "backend"},
		{Name: "shared", Err: errors.New("exit 128: dubious ownership")},
	}
	b := FirstBlocker(states)
	if b == nil {
		t.Fatal("FirstBlocker = nil for a repo whose status could not be read at all")
	}
	if b.Repo != "shared" {
		t.Errorf("blocked = %+v, want the unreadable repo named", b)
	}
	for _, want := range []string{"shared", "dubious ownership"} {
		if !strings.Contains(b.Error(), want) {
			t.Errorf("Blocked.Error() = %q, want it to name %q", b.Error(), want)
		}
	}
}

// Any directory reconcile lists is removable.
func TestRemoveAcceptsADirectoryNameValidateSlugRefuses(t *testing.T) {
	d, _ := fixture(t)
	const name = "Not A Slug"
	if err := ValidateSlug(name); err == nil {
		t.Fatal("setup assumption: ValidateSlug must refuse this name")
	}

	dir := filepath.Join(d.Paths.Worktrees, name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := (&File{Slug: name, Base: "main"}).Write(dir); err != nil {
		t.Fatal(err)
	}

	if _, err := Remove(context.Background(), d, name, RemoveOptions{KillSession: noKill}); err != nil {
		t.Fatalf("a listed task directory must be removable: %v", err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Error("the task directory survived its own removal")
	}
}

// A worktree outside the task directory is still refused.
func TestRemoveGuardsACraftedTaskJSONUnderAnyDirectoryName(t *testing.T) {
	d, _ := fixture(t)
	source := d.Cfg.Repos[0].Path
	victim := filepath.Join(t.TempDir(), "user-checkout")
	if err := git.Add(context.Background(), d.Runner, source, victim, "user/side-work", "main", true); err != nil {
		t.Fatal(err)
	}

	const name = "Not A Slug"
	dir := filepath.Join(d.Paths.Worktrees, name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	crafted := &File{
		Slug: name, Base: "main", Branch: "user/side-work",
		Repos: []RepoRef{{
			Name: "backend", Source: source, Worktree: victim,
			Created: true, BranchCreated: true,
		}},
	}
	if err := crafted.Write(dir); err != nil {
		t.Fatal(err)
	}

	_, err := Remove(context.Background(), d, name, RemoveOptions{
		Force: true, DeleteBranch: true, KillSession: noKill,
	})
	if err == nil {
		t.Fatal("err = nil, want a refusal naming the worktree outside the task")
	}
	if !strings.Contains(err.Error(), "outside the task directory") {
		t.Errorf("err = %v, want the containment refusal", err)
	}
	if _, err := os.Stat(filepath.Join(victim, ".git")); err != nil {
		t.Errorf("the user's own worktree was removed: %v", err)
	}
	if !branchExists(t, d, source, "user/side-work") {
		t.Error("the user's own branch was deleted")
	}
}

// Ownership is decided per repo, not by name shape.
func TestRemoveRefusesAUsersOwnLogFile(t *testing.T) {
	d, _ := fixture(t)
	createFixtureTask(t, d, "email")
	dir := filepath.Join(d.Paths.Worktrees, "email")
	writeInto(t, dir, "setup-notes.log", "my own notes on this task\n")

	_, err := Remove(context.Background(), d, "email", RemoveOptions{KillSession: noKill})
	var unowned *Unowned
	if !errors.As(err, &unowned) {
		t.Fatalf("err = %v, want *Unowned naming the user's own log", err)
	}
	if !strings.Contains(unowned.Error(), "setup-notes.log") {
		t.Errorf("Unowned.Error() = %q, want it to name setup-notes.log", unowned.Error())
	}
	if _, err := os.Stat(filepath.Join(dir, "setup-notes.log")); err != nil {
		t.Errorf("the user's own log was deleted: %v", err)
	}
}

// A crafted task.json cannot aim a forced worktree remove elsewhere.
func TestRemoveRefusesAWorktreeOutsideTheTaskDirectory(t *testing.T) {
	d, _ := fixture(t)
	f := createFixtureTask(t, d, "email")
	source := d.Cfg.Repos[0].Path

	// A user worktree of the same repo, elsewhere on disk.
	victim := filepath.Join(t.TempDir(), "user-checkout")
	if err := git.Add(context.Background(), d.Runner, source, victim, "user/side-work", "main", true); err != nil {
		t.Fatal(err)
	}

	dir := filepath.Join(d.Paths.Worktrees, "email")
	onDisk, err := Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	onDisk.Repos[0].Worktree = victim
	if err := onDisk.Write(dir); err != nil {
		t.Fatal(err)
	}

	if _, err := Remove(context.Background(), d, "email", RemoveOptions{Force: true, DeleteBranch: true, KillSession: noKill}); err == nil {
		t.Fatal("err = nil, want a refusal naming the worktree outside the task")
	}
	if _, err := os.Stat(filepath.Join(victim, ".git")); err != nil {
		t.Errorf("the user's own worktree was removed: %v", err)
	}
	if !branchExists(t, d, source, "user/side-work") {
		t.Error("the user's own branch was deleted")
	}
	if _, err := os.Stat(f.Repos[0].Worktree); err != nil {
		t.Errorf("the task's real worktree was removed anyway: %v", err)
	}
}

// User files in the task directory block removal by name.
func TestRemoveRefusesFilesBosunDidNotCreate(t *testing.T) {
	d, _ := fixture(t)
	createFixtureTask(t, d, "email")
	dir := filepath.Join(d.Paths.Worktrees, "email")

	writeInto(t, dir, "NOTES.md", "my notes\n")
	sideClone := filepath.Join(dir, "sideclone")
	mkRepo(t, sideClone)
	commitIn(t, sideClone, "unpushed.txt", "unpushed side work")

	_, err := Remove(context.Background(), d, "email", RemoveOptions{KillSession: noKill})
	var unowned *Unowned
	if !errors.As(err, &unowned) {
		t.Fatalf("err = %v, want *Unowned", err)
	}
	for _, name := range []string{"NOTES.md", "sideclone"} {
		if !strings.Contains(unowned.Error(), name) {
			t.Errorf("Unowned.Error() = %q, want it to name %s", unowned.Error(), name)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "NOTES.md")); err != nil {
		t.Errorf("NOTES.md was deleted by a refused removal: %v", err)
	}
	if _, err := os.Stat(filepath.Join(sideClone, "unpushed.txt")); err != nil {
		t.Errorf("the side clone was deleted by a refused removal: %v", err)
	}

	if _, err := Remove(context.Background(), d, "email", RemoveOptions{Force: true, KillSession: noKill}); err != nil {
		t.Fatalf("--force must still delete everything: %v", err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Error("the task directory survived a forced removal")
	}
}

// A file next to a worktree blocks by its path inside the task directory.
func TestRemoveRefusesFilesBesideAWorktree(t *testing.T) {
	d, _ := fixture(t)
	createFixtureTask(t, d, "email")
	dir := filepath.Join(d.Paths.Worktrees, "email")
	writeInto(t, filepath.Join(dir, "backend"), "NOTES.md", "my notes\n")

	_, err := Remove(context.Background(), d, "email", RemoveOptions{KillSession: noKill})
	var unowned *Unowned
	if !errors.As(err, &unowned) {
		t.Fatalf("err = %v, want *Unowned", err)
	}
	if want := filepath.Join("backend", "NOTES.md"); len(unowned.Entries) != 1 || unowned.Entries[0] != want {
		t.Errorf("Unowned.Entries = %v, want [%s]", unowned.Entries, want)
	}
	if _, err := os.Stat(filepath.Join(dir, "backend", "NOTES.md")); err != nil {
		t.Errorf("NOTES.md was deleted by a refused removal: %v", err)
	}
}

// A plain file in a worktree parent's place is reported.
func TestUnownedEntriesFlagsAFileNamedLikeARepoDirectory(t *testing.T) {
	dir := t.TempDir()
	writeInto(t, dir, "backend", "not a directory\n")
	f := &File{Repos: []RepoRef{{Name: "backend", Worktree: WorktreePath(dir, "backend")}}}

	got, err := unownedEntries(dir, f)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != "backend" {
		t.Errorf("unownedEntries = %v, want [backend]", got)
	}
}

// legacyTask builds a task with each worktree directly at <task>/<repo>.
func legacyTask(t *testing.T, d Deps, slug string) string {
	t.Helper()
	dir := filepath.Join(d.Paths.Worktrees, slug)
	f := &File{Slug: slug, Workspace: "app", Branch: "you/" + slug, Base: "main"}
	for _, r := range d.Cfg.Repos {
		worktree := filepath.Join(dir, r.Name)
		if err := git.Add(context.Background(), d.Runner, r.Path, worktree, f.Branch, "main", true); err != nil {
			t.Fatal(err)
		}
		f.Repos = append(f.Repos, RepoRef{Name: r.Name, Source: r.Path, Worktree: worktree, Created: true, BranchCreated: true})
	}
	if err := f.Write(dir); err != nil {
		t.Fatal(err)
	}
	return dir
}

// A <task>/<repo> task is removable without --force, with or without a readable task.json, even
// when a slug-named folder sits inside each worktree.
func TestRemoveHandlesTheLegacyLayout(t *testing.T) {
	d, _ := fixture(t)
	for _, r := range d.Cfg.Repos {
		writeInto(t, r.Path, filepath.Join("broken", "keep.txt"), "tracked\n")
		runGit(t, r.Path, "add", "broken")
		runGit(t, r.Path, "commit", "-m", "folder named like the broken slug")
	}
	legacyTask(t, d, "readable")
	broken := legacyTask(t, d, "broken")
	writeInto(t, broken, FileName, "this is not json\n")

	for _, slug := range []string{"readable", "broken"} {
		got, err := Remove(context.Background(), d, slug, RemoveOptions{KillSession: noKill})
		if err != nil {
			t.Fatalf("Remove(%s) = %v, want a clean legacy task removable", slug, err)
		}
		if got.WorktreesRemoved != 2 {
			t.Errorf("Remove(%s) WorktreesRemoved = %d, want 2", slug, got.WorktreesRemoved)
		}
	}
	for _, r := range d.Cfg.Repos {
		if list := gitList(t, d, r.Path); len(list) != 1 {
			t.Errorf("%s has %d worktrees, want only the main one", r.Name, len(list))
		}
	}
}

// Bosun's own files never block, and the secret-bearing launch-env handoff is deleted.
func TestRemoveIgnoresItsOwnFilesInTheTaskDirectory(t *testing.T) {
	d, _ := fixture(t)
	createFixtureTask(t, d, "email")
	dir := filepath.Join(d.Paths.Worktrees, "email")

	handoff, err := writeLaunchEnv(dir, []string{"SECRET=shh"})
	if err != nil {
		t.Fatal(err)
	}
	writeInto(t, dir, ".task.json.stale", "{}")
	writeInto(t, dir, "setup-backend.log", "$ true\n")

	if _, err := Remove(context.Background(), d, "email", RemoveOptions{KillSession: noKill}); err != nil {
		t.Fatalf("bosun's own files must not block a removal: %v", err)
	}
	if _, err := os.Stat(handoff); !os.IsNotExist(err) {
		t.Error("the launch-env handoff survived the removal")
	}
}

// Exported GIT_DIR and GIT_WORK_TREE cannot make a dirty task read as clean.
func TestRemoveGateIgnoresAmbientGitEnvironment(t *testing.T) {
	d, _ := fixture(t)
	f := createFixtureTask(t, d, "email")
	writeInto(t, f.Repos[1].Worktree, "dirty.txt", "uncommitted work\n")

	elsewhere := filepath.Join(t.TempDir(), "unrelated")
	mkRepo(t, elsewhere)
	t.Setenv("GIT_DIR", filepath.Join(elsewhere, ".git"))
	t.Setenv("GIT_WORK_TREE", elsewhere)
	t.Setenv("GIT_INDEX_FILE", filepath.Join(elsewhere, ".git", "index"))
	t.Setenv("GIT_COMMON_DIR", filepath.Join(elsewhere, ".git"))

	_, err := Remove(context.Background(), d, "email", RemoveOptions{KillSession: noKill})
	var blocked *Blocked
	if !errors.As(err, &blocked) {
		t.Fatalf("err = %v, want *Blocked: the gate read another repo", err)
	}
	if _, err := os.Stat(filepath.Join(f.Repos[1].Worktree, "dirty.txt")); err != nil {
		t.Errorf("the uncommitted work was deleted: %v", err)
	}
}

// An unparsable task.json's worktrees are found on disk and gated as usual.
func TestRemoveBrokenTaskDiscoversItsWorktrees(t *testing.T) {
	d, _ := fixture(t)
	f := createFixtureTask(t, d, "email")
	dir := filepath.Join(d.Paths.Worktrees, "email")
	writeInto(t, dir, FileName, "this is not json\n")
	writeInto(t, f.Repos[1].Worktree, "dirty.txt", "uncommitted work\n")

	_, err := Remove(context.Background(), d, "email", RemoveOptions{KillSession: noKill})
	var blocked *Blocked
	if !errors.As(err, &blocked) {
		t.Fatalf("err = %v, want *Blocked: a broken task's git state is still checked", err)
	}
	if blocked.Repo != "shared" {
		t.Errorf("blocked = %+v, want the discovered shared worktree named", blocked)
	}

	if err := os.Remove(filepath.Join(f.Repos[1].Worktree, "dirty.txt")); err != nil {
		t.Fatal(err)
	}
	got, err := Remove(context.Background(), d, "email", RemoveOptions{KillSession: noKill})
	if err != nil {
		t.Fatalf("a clean broken task must be removable with no --force: %v", err)
	}
	if got.WorktreesRemoved != 2 {
		t.Errorf("WorktreesRemoved = %d, want 2 discovered from disk", got.WorktreesRemoved)
	}
	for _, r := range d.Cfg.Repos {
		if list := gitList(t, d, r.Path); len(list) != 1 {
			t.Errorf("%s has %d worktrees, want only the main one", r.Name, len(list))
		}
	}
	if _, err := Create(context.Background(), d, CreateRequest{Workspace: "app", Slug: "email"}); err != nil {
		t.Errorf("the slug is not reusable after removing a broken task: %v", err)
	}
}

// An orphan session needs no --force, and a slug with neither is not found.
func TestRemoveOrphanSessionNeedsNoForce(t *testing.T) {
	d, _ := fixture(t)
	d.HasSession = func(_ context.Context, name string) (bool, error) {
		return name == SessionName("ghost"), nil
	}

	var killed string
	got, err := Remove(context.Background(), d, "ghost", RemoveOptions{
		KillSession: func(_ context.Context, session string) error { killed = session; return nil },
	})
	if err != nil {
		t.Fatalf("an orphan must be removable with no --force: %v", err)
	}
	if killed != SessionName("ghost") {
		t.Errorf("killed = %q, want %q", killed, SessionName("ghost"))
	}
	if got.WorktreesRemoved != 0 || !got.BranchKept {
		t.Errorf("removal = %+v, want no worktrees touched and the branch kept", got)
	}

	if _, err := Remove(context.Background(), d, "nobody", RemoveOptions{KillSession: noKill}); !errors.Is(err, ErrTaskNotFound) {
		t.Errorf("err = %v, want ErrTaskNotFound for a slug with no directory and no session", err)
	}
}

// With --force the worktree is still deleted when git cannot run in the source repo.
func TestRemoveForceFallsBackWhenTheSourceRepoIsGone(t *testing.T) {
	d, _ := fixture(t)
	f := createFixtureTask(t, d, "email")
	source := d.Cfg.Repos[0].Path
	if err := os.Rename(source, source+"-moved"); err != nil {
		t.Fatal(err)
	}

	if _, err := Remove(context.Background(), d, "email", RemoveOptions{KillSession: noKill}); err == nil {
		t.Fatal("err = nil, want a refusal while the source is unreachable and --force is absent")
	}
	if _, err := os.Stat(f.Repos[0].Worktree); err != nil {
		t.Errorf("the worktree was deleted without --force: %v", err)
	}

	got, err := Remove(context.Background(), d, "email", RemoveOptions{Force: true, KillSession: noKill})
	if err != nil {
		t.Fatalf("--force must delete the worktree directory when the source is gone: %v", err)
	}
	if got.WorktreesRemoved != 2 {
		t.Errorf("WorktreesRemoved = %d, want 2", got.WorktreesRemoved)
	}
	if _, err := os.Stat(filepath.Join(d.Paths.Worktrees, "email")); !os.IsNotExist(err) {
		t.Error("the task directory survived a forced removal")
	}
}

// Non-fatal failures come back as warnings, not stderr output.
func TestRemoveReturnsWarningsRatherThanPrinting(t *testing.T) {
	d, _ := fixture(t)
	createFixtureTask(t, d, "email")

	real := d.Runner
	d.Runner = func(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
		if name == "git" && len(args) >= 2 && args[0] == "branch" && args[1] == "-D" {
			return nil, errors.New("simulated branch delete failure")
		}
		return real(ctx, dir, name, args...)
	}

	got, err := Remove(context.Background(), d, "email", RemoveOptions{
		DeleteBranch: true,
		KillSession:  func(context.Context, string) error { return errors.New("simulated kill failure") },
	})
	if err != nil {
		t.Fatalf("neither failure is fatal: %v", err)
	}
	joined := strings.Join(got.Warnings, "; ")
	for _, want := range []string{"simulated kill failure", "simulated branch delete failure"} {
		if !strings.Contains(joined, want) {
			t.Errorf("warnings = %q, want it to carry %q", joined, want)
		}
	}
}

// The prune never drops another worktree whose directory is only temporarily missing.
func TestRemoveLeavesUnrelatedWorktreesRegistered(t *testing.T) {
	d, _ := fixture(t)
	createFixtureTask(t, d, "email")
	source := d.Cfg.Repos[0].Path

	theirs := filepath.Join(t.TempDir(), "user-checkout")
	if err := git.Add(context.Background(), d.Runner, source, theirs, "user/side-work", "main", true); err != nil {
		t.Fatal(err)
	}
	stashed := theirs + ".unmounted"
	if err := os.Rename(theirs, stashed); err != nil {
		t.Fatal(err)
	}

	if _, err := Remove(context.Background(), d, "email", RemoveOptions{KillSession: noKill}); err != nil {
		t.Fatal(err)
	}

	var found bool
	for _, e := range gitList(t, d, source) {
		if filepath.Clean(e.Path) == filepath.Clean(theirs) {
			found = true
		}
	}
	if !found {
		t.Error("the user's temporarily-missing worktree was pruned by an unrelated removal")
	}
	if err := os.Rename(stashed, theirs); err != nil {
		t.Fatal(err)
	}
	if _, err := git.Stat(context.Background(), d.Runner, theirs, "main"); err != nil {
		t.Errorf("the restored worktree is unusable: %v", err)
	}
}
