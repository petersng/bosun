package task

import (
	"context"
	"encoding/base64"
	"os"
	"path/filepath"
	"testing"
)

func TestUploadTokenIs32RandomBytes(t *testing.T) {
	first, err := newUploadToken()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := base64.RawURLEncoding.DecodeString(first)
	if err != nil {
		t.Fatalf("token %q is not raw URL base64: %v", first, err)
	}
	if len(raw) != 32 {
		t.Errorf("token decodes to %d bytes, want 32", len(raw))
	}
	second, err := newUploadToken()
	if err != nil {
		t.Fatal(err)
	}
	if first == second {
		t.Error("two tokens are equal")
	}
}

func TestUploadDirIsInsideTheTaskDir(t *testing.T) {
	if got, want := UploadDir("/w/email"), "/w/email/.uploads"; got != want {
		t.Errorf("UploadDir = %q, want %q", got, want)
	}
}

func TestCreateSetsAnUploadToken(t *testing.T) {
	d, _ := fixture(t)
	f := createFixtureTask(t, d, "email")
	if f.UploadToken == "" {
		t.Fatal("Create left UploadToken empty")
	}
	onDisk, err := Read(filepath.Join(d.Paths.Worktrees, "email"))
	if err != nil {
		t.Fatal(err)
	}
	if onDisk.UploadToken != f.UploadToken {
		t.Errorf("task.json token = %q, want %q", onDisk.UploadToken, f.UploadToken)
	}
}

// Later calls return the first saved token.
func TestEnsureUploadTokenCreatesOnce(t *testing.T) {
	dir := renameFixture(t)
	first, err := EnsureUploadToken(dir)
	if err != nil {
		t.Fatal(err)
	}
	if first == "" {
		t.Fatal("EnsureUploadToken returned an empty token")
	}
	onDisk, err := Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	if onDisk.UploadToken != first {
		t.Errorf("task.json token = %q, want %q", onDisk.UploadToken, first)
	}
	again, err := EnsureUploadToken(dir)
	if err != nil {
		t.Fatal(err)
	}
	if again != first {
		t.Errorf("second call = %q, want the saved %q", again, first)
	}
}

func TestUnownedEntriesOwnsTheUploadDir(t *testing.T) {
	dir := t.TempDir()
	writeInto(t, UploadDir(dir), "shot.png", "png\n")

	got, err := unownedEntries(dir, &File{})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Errorf("unownedEntries = %v, want none", got)
	}
}

// A repo named like the upload dir is still judged, so stray files beside its worktree are
// reported.
func TestUnownedEntriesJudgesARepoNamedLikeTheUploadDir(t *testing.T) {
	dir := t.TempDir()
	worktree := WorktreePath(dir, uploadDirName)
	writeInto(t, worktree, "README.md", "readme\n")
	writeInto(t, filepath.Dir(worktree), "NOTES.md", "mine\n")
	f := &File{Repos: []RepoRef{{Name: uploadDirName, Worktree: worktree}}}

	got, err := unownedEntries(dir, f)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(uploadDirName, "NOTES.md"); len(got) != 1 || got[0] != want {
		t.Errorf("unownedEntries = %v, want [%s]", got, want)
	}
}

func TestRemoveDeletesUploads(t *testing.T) {
	d, _ := fixture(t)
	createFixtureTask(t, d, "email")
	dir := filepath.Join(d.Paths.Worktrees, "email")
	writeInto(t, UploadDir(dir), "shot.png", "png\n")

	if _, err := Remove(context.Background(), d, "email", RemoveOptions{KillSession: noKill}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(UploadDir(dir)); !os.IsNotExist(err) {
		t.Errorf("uploads survived the removal: %v", err)
	}
}
