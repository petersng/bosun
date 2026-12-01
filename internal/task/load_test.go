package task

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// Load reads a task, calls a missing task.json not found, keeps an unparseable
// one a broken task's error, and refuses a slug that escapes the root.
func TestLoadReadsAndClassifiesATask(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "email")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := (&File{Slug: "email"}).Write(dir); err != nil {
		t.Fatal(err)
	}
	f, gotDir, err := Load(root, "email")
	if err != nil || f.Slug != "email" || gotDir != dir {
		t.Fatalf("Load(email) = %+v, %q, %v; want the task in %q", f, gotDir, err, dir)
	}

	if _, gotDir, err := Load(root, "ghost"); !errors.Is(err, ErrTaskNotFound) || gotDir != filepath.Join(root, "ghost") {
		t.Errorf("Load(ghost) = %q, %v; want ErrTaskNotFound with its dir", gotDir, err)
	}

	broken := filepath.Join(root, "broken")
	if err := os.MkdirAll(broken, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(broken, FileName), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Load(root, "broken"); err == nil || errors.Is(err, ErrTaskNotFound) {
		t.Errorf("Load(broken) err = %v, want a parse error, not not found", err)
	}

	if _, _, err := Load(root, "../victim"); !errors.Is(err, ErrInvalidSlug) {
		t.Errorf("Load(../victim) err = %v, want ErrInvalidSlug", err)
	}
}
