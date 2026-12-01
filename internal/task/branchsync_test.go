package task

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/petersng/bosun/internal/xexec"
)

// emailTask builds the fixture and an "email" task on you/email, with its dir.
func emailTask(t *testing.T) (Deps, *File, string) {
	t.Helper()
	d, _ := fixture(t)
	f := createFixtureTask(t, d, "email")
	dir := filepath.Join(d.Paths.Worktrees, "email")
	return d, f, dir
}

// readTask reads dir's task.json, failing the test on error.
func readTask(t *testing.T, dir string) *File {
	t.Helper()
	f, err := Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// renameTaskBranch renames the branch checked out in each repo's worktree.
func renameTaskBranch(t *testing.T, repos []RepoRef, to string) {
	t.Helper()
	for _, r := range repos {
		runGit(t, r.Worktree, "branch", "-m", to)
	}
}

// recordedBranch reads the branch dir's task.json records.
func recordedBranch(t *testing.T, dir string) string {
	t.Helper()
	return readTask(t, dir).Branch
}

// syncTask runs syncBranch on dir with a fresh worktree listing.
func syncTask(d Deps, dir string, f *File) (*File, string, error) {
	ctx := context.Background()
	return syncBranch(ctx, d, dir, f, listRepoWorktrees(ctx, d, f, newWorktreeCache()))
}

func TestSyncBranchRecordsARename(t *testing.T) {
	d, f, dir := emailTask(t)
	renameTaskBranch(t, f.Repos, "you/email-renamed")

	synced, drift, err := syncTask(d, dir, f)
	if err != nil {
		t.Fatal(err)
	}
	if drift != "" {
		t.Errorf("drift = %q, want none when every repo moved together", drift)
	}
	if synced.Branch != "you/email-renamed" {
		t.Errorf("returned branch = %q, want you/email-renamed", synced.Branch)
	}
	onDisk := readTask(t, dir)
	if onDisk.Branch != "you/email-renamed" {
		t.Errorf("task.json branch = %q, want you/email-renamed", onDisk.Branch)
	}
	for _, r := range onDisk.Repos {
		if !r.BranchCreated {
			t.Errorf("%s: BranchCreated = false, want a renamed bosun branch to stay bosun's", r.Name)
		}
	}
}

func TestSyncBranchRecordsASwitchAndStopsOwningTheBranch(t *testing.T) {
	d, f, dir := emailTask(t)
	for _, r := range f.Repos {
		runGit(t, r.Source, "branch", "existing-feature", "main")
		runGit(t, r.Worktree, "switch", "existing-feature")
	}

	if _, _, err := syncTask(d, dir, f); err != nil {
		t.Fatal(err)
	}
	onDisk := readTask(t, dir)
	if onDisk.Branch != "existing-feature" {
		t.Errorf("task.json branch = %q, want existing-feature", onDisk.Branch)
	}
	for _, r := range onDisk.Repos {
		if r.BranchCreated {
			t.Errorf("%s: BranchCreated = true, want false so rm --delete-branch never deletes a branch bosun did not create", r.Name)
		}
	}
}

// A switch followed by deleting the old branch is not taken as a rename.
func TestSyncBranchStopsOwningABranchEvenAfterTheOldOneIsDeleted(t *testing.T) {
	d, f, dir := emailTask(t)
	for _, r := range f.Repos {
		runGit(t, r.Source, "branch", "existing-feature", "main")
		runGit(t, r.Worktree, "switch", "existing-feature")
		runGit(t, r.Source, "branch", "-D", "you/email")
	}

	if _, _, err := syncTask(d, dir, f); err != nil {
		t.Fatal(err)
	}
	onDisk := readTask(t, dir)
	if onDisk.Branch != "existing-feature" {
		t.Errorf("task.json branch = %q, want existing-feature", onDisk.Branch)
	}
	for _, r := range onDisk.Repos {
		if r.BranchCreated {
			t.Errorf("%s: BranchCreated = true, want false: deleting the old branch must not read as a rename", r.Name)
		}
	}
}

// Only the repo that renamed (backend), not the one that switched (shared), keeps ownership.
func TestSyncBranchDecidesOwnershipPerRepo(t *testing.T) {
	d, f, dir := emailTask(t)
	backend, shared := f.Repos[0], f.Repos[1]

	runGit(t, backend.Worktree, "branch", "-m", "feature-x")
	runGit(t, shared.Source, "branch", "feature-x", "main")
	runGit(t, shared.Worktree, "switch", "feature-x")

	if _, _, err := syncTask(d, dir, f); err != nil {
		t.Fatal(err)
	}
	onDisk := readTask(t, dir)
	if onDisk.Branch != "feature-x" {
		t.Errorf("task.json branch = %q, want feature-x", onDisk.Branch)
	}
	if !onDisk.Repos[0].BranchCreated {
		t.Error("backend: BranchCreated = false, want true: backend renamed its own branch")
	}
	if onDisk.Repos[1].BranchCreated {
		t.Error("shared: BranchCreated = true, want false: shared switched onto a branch it never renamed into")
	}
}

func TestSyncBranchReportsDriftWhenReposDisagree(t *testing.T) {
	d, f, dir := emailTask(t)
	renameTaskBranch(t, f.Repos[:1], "you/email-renamed")

	synced, drift, err := syncTask(d, dir, f)
	if err != nil {
		t.Fatal(err)
	}
	if want := "backend on you/email-renamed, shared on you/email; task.json records you/email"; drift != want {
		t.Errorf("drift = %q, want %q", drift, want)
	}
	if synced.Branch != "you/email" {
		t.Errorf("returned branch = %q, want the recorded you/email", synced.Branch)
	}
	if got := recordedBranch(t, dir); got != "you/email" {
		t.Errorf("task.json branch = %q, want you/email left alone", got)
	}
}

func TestSyncBranchReportsDriftWhenARepoIsDetachedWhileOthersMoved(t *testing.T) {
	d, f, dir := emailTask(t)
	renameTaskBranch(t, f.Repos[:1], "you/email-renamed")
	runGit(t, f.Repos[1].Worktree, "switch", "--detach")

	_, drift, err := syncTask(d, dir, f)
	if err != nil {
		t.Fatal(err)
	}
	if want := "backend on you/email-renamed, shared detached; task.json records you/email"; drift != want {
		t.Errorf("drift = %q, want %q", drift, want)
	}
	if got := recordedBranch(t, dir); got != "you/email" {
		t.Errorf("task.json branch = %q, want you/email left alone", got)
	}
}

// A hand-deleted worktree reads "missing", not "detached".
func TestSyncBranchReportsDriftWhenARepoIsMissingWhileOthersMoved(t *testing.T) {
	d, f, dir := emailTask(t)
	renameTaskBranch(t, f.Repos[:1], "you/email-renamed")
	if err := os.RemoveAll(f.Repos[1].Worktree); err != nil {
		t.Fatal(err)
	}

	_, drift, err := syncTask(d, dir, f)
	if err != nil {
		t.Fatal(err)
	}
	if want := "backend on you/email-renamed, shared missing; task.json records you/email"; drift != want {
		t.Errorf("drift = %q, want %q", drift, want)
	}
	if got := recordedBranch(t, dir); got != "you/email" {
		t.Errorf("task.json branch = %q, want you/email left alone", got)
	}
}

func TestSyncBranchIgnoresADetachedHeadAlone(t *testing.T) {
	d, f, dir := emailTask(t)
	runGit(t, f.Repos[0].Worktree, "switch", "--detach")

	_, drift, err := syncTask(d, dir, f)
	if err != nil {
		t.Fatal(err)
	}
	if drift != "" {
		t.Errorf("drift = %q, want none for a detached HEAD with no other change", drift)
	}
	if got := recordedBranch(t, dir); got != "you/email" {
		t.Errorf("task.json branch = %q, want you/email", got)
	}
}

func TestSyncBranchNeverOverwritesAConcurrentChange(t *testing.T) {
	d, f, dir := emailTask(t)
	renameTaskBranch(t, f.Repos, "you/email-renamed")
	ctx := context.Background()
	wts := listRepoWorktrees(ctx, d, f, newWorktreeCache())

	if _, err := Update(dir, func(fresh *File) { fresh.Branch = "you/set-elsewhere" }); err != nil {
		t.Fatal(err)
	}
	if _, _, err := syncBranch(ctx, d, dir, f, wts); err != nil {
		t.Fatal(err)
	}
	if got := recordedBranch(t, dir); got != "you/set-elsewhere" {
		t.Errorf("task.json branch = %q, want the concurrent writer's you/set-elsewhere kept", got)
	}
}

// Once another writer moved the branch, recordBranch runs no git and writes nothing.
func TestSyncBranchSkipsGitAndWriteWhenBranchAlreadyChanged(t *testing.T) {
	d, f, dir := emailTask(t)
	renameTaskBranch(t, f.Repos, "you/email-renamed")
	ctx := context.Background()
	wts := listRepoWorktrees(ctx, d, f, newWorktreeCache())

	if _, err := Update(dir, func(fresh *File) { fresh.Branch = "you/set-elsewhere" }); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(filepath.Join(dir, FileName))
	if err != nil {
		t.Fatal(err)
	}
	d.Runner = func(context.Context, string, string, ...string) ([]byte, error) {
		t.Fatal("git ran after another writer already changed the recorded branch")
		return nil, nil
	}

	if _, _, err := syncBranch(ctx, d, dir, f, wts); err != nil {
		t.Fatal(err)
	}
	if got := recordedBranch(t, dir); got != "you/set-elsewhere" {
		t.Errorf("task.json branch = %q, want the concurrent writer's you/set-elsewhere kept", got)
	}
	after, err := os.Stat(filepath.Join(dir, FileName))
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(before, after) {
		t.Error("task.json was rewritten, want its file identity unchanged: the atomic write replaces the file")
	}
}

func TestSyncBranchTurnsDriftIntoAWarning(t *testing.T) {
	d, f, dir := emailTask(t)
	renameTaskBranch(t, f.Repos[:1], "you/email-renamed")

	synced, warnings := SyncBranch(context.Background(), d, dir, f)
	want := "backend on you/email-renamed, shared on you/email; task.json records you/email"
	if len(warnings) != 1 || warnings[0] != want {
		t.Errorf("warnings = %q, want exactly %q", warnings, want)
	}
	if synced.Branch != "you/email" {
		t.Errorf("returned branch = %q, want you/email", synced.Branch)
	}
}

// A failed rename check warns and writes nothing, even when every repo agrees.
func TestSyncBranchWarnsWhenTheReflogReadFails(t *testing.T) {
	d, f, dir := emailTask(t)
	renameTaskBranch(t, f.Repos, "you/email-renamed")
	real := d.Runner
	d.Runner = func(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
		if name == "git" && len(args) > 0 && args[0] == "reflog" {
			return nil, &xexec.ExitError{Cmd: "git reflog", Code: 128, Stderr: "fatal: broken reflog"}
		}
		return real(ctx, dir, name, args...)
	}

	synced, warnings := SyncBranch(context.Background(), d, dir, f)
	if len(warnings) != 1 || !strings.HasPrefix(warnings[0], "syncing the branch:") {
		t.Errorf("warnings = %q, want exactly one starting with %q", warnings, "syncing the branch:")
	}
	if synced.Branch != "you/email" {
		t.Errorf("returned branch = %q, want the original you/email kept", synced.Branch)
	}
	if got := recordedBranch(t, dir); got != "you/email" {
		t.Errorf("task.json branch = %q, want you/email left alone", got)
	}
}

func TestSyncBranchRecordsOldAndNewBranch(t *testing.T) {
	d, f, dir := emailTask(t)
	for _, r := range f.Repos {
		runGit(t, r.Source, "branch", "existing-feature", "main")
		runGit(t, r.Worktree, "switch", "existing-feature")
	}

	if _, _, err := syncTask(d, dir, f); err != nil {
		t.Fatal(err)
	}
	h := ReadHistory(dir, readTask(t, dir))
	if len(h.Branches) != 2 {
		t.Fatalf("history = %+v, want you/email and existing-feature", h.Branches)
	}
	old, cur := h.Branches[0], h.Branches[1]
	if old.Name != "you/email" || cur.Name != "existing-feature" {
		t.Errorf("history names = %q, %q", old.Name, cur.Name)
	}
	if cur.LastSeen.Before(old.LastSeen) {
		t.Errorf("new LastSeen %v before old %v", cur.LastSeen, old.LastSeen)
	}
}

func TestSyncBranchRenameReplacesEntry(t *testing.T) {
	d, f, dir := emailTask(t)
	renameTaskBranch(t, f.Repos, "you/email-renamed")

	if _, _, err := syncTask(d, dir, f); err != nil {
		t.Fatal(err)
	}
	h := ReadHistory(dir, readTask(t, dir))
	if len(h.Branches) != 1 || h.Branches[0].Name != "you/email-renamed" {
		t.Errorf("history = %+v, want only you/email-renamed", h.Branches)
	}
}
