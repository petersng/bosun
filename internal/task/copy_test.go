package task

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/petersng/bosun/internal/config"
)

// symlink creates a symlink at name pointing at target.
func symlink(t *testing.T, target, name string) {
	t.Helper()
	if err := os.Symlink(target, name); err != nil {
		t.Fatal(err)
	}
}

// readCopied reads a file a copy was expected to produce.
func readCopied(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading the copy: %v", err)
	}
	return string(data)
}

// mode returns path's permission bits.
func mode(t *testing.T, path string) os.FileMode {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Mode()
}

// A copied link would point back into the source repo, so it is dereferenced.
func TestCopyPathDereferencesSymlinks(t *testing.T) {
	src := t.TempDir()
	writeInto(t, src, "real/.env", "SECRET=1\n")
	symlink(t, filepath.Join(src, "real", ".env"), filepath.Join(src, "link.env"))
	symlink(t, filepath.Join(src, "real"), filepath.Join(src, "linkdir"))

	for _, tc := range []struct{ entry, content string }{
		{entry: "link.env", content: "link.env"},
		{entry: "linkdir", content: "linkdir/.env"},
	} {
		dst := t.TempDir()
		if err := copyPath(filepath.Join(src, tc.entry), filepath.Join(dst, tc.entry)); err != nil {
			t.Fatalf("copying %s: %v", tc.entry, err)
		}
		if got := readCopied(t, filepath.Join(dst, tc.content)); got != "SECRET=1\n" {
			t.Errorf("%s = %q, want the link target's content", tc.content, got)
		}
		// The target's mode, so a private .env reached through a link stays private.
		if got, want := mode(t, filepath.Join(dst, tc.content)), mode(t, filepath.Join(src, "real", ".env")); got != want {
			t.Errorf("%s mode = %v, want the dereferenced file's %v", tc.content, got, want)
		}
		info, err := os.Lstat(filepath.Join(dst, tc.entry))
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			t.Errorf("%s is itself a symlink, want the target's content copied", tc.entry)
		}
	}
}

func TestCopyPathCopiesADirectoryRecursively(t *testing.T) {
	src := t.TempDir()
	writeInto(t, src, "cfg/top.env", "top\n")
	writeInto(t, src, "cfg/deep/nested/leaf.env", "leaf\n")

	dst := filepath.Join(t.TempDir(), "cfg")
	if err := copyPath(filepath.Join(src, "cfg"), dst); err != nil {
		t.Fatal(err)
	}
	for entry, want := range map[string]string{
		"top.env":              "top\n",
		"deep/nested/leaf.env": "leaf\n",
	} {
		if got := readCopied(t, filepath.Join(dst, entry)); got != want {
			t.Errorf("%s = %q, want %q", entry, got, want)
		}
	}
}

// A private .env must stay private and a hook executable, whatever the umask did.
func TestCopyPathPreservesMode(t *testing.T) {
	src := t.TempDir()
	for name, perm := range map[string]os.FileMode{".env": 0o600, "hook.sh": 0o750} {
		if err := os.WriteFile(filepath.Join(src, name), []byte("x\n"), perm); err != nil {
			t.Fatal(err)
		}
	}

	dst := filepath.Join(t.TempDir(), "tree")
	if err := copyPath(src, dst); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{".env", "hook.sh"} {
		want, got := mode(t, filepath.Join(src, name)), mode(t, filepath.Join(dst, name))
		if got != want {
			t.Errorf("%s mode = %v, want the source's %v", name, got, want)
		}
	}
}

// A missing source is common, so it is a Progress warning, not an error.
func TestCreateSkipsAMissingCopySource(t *testing.T) {
	d, _ := fixture(t)
	writeInto(t, d.Cfg.Repos[0].Path, ".env", "SECRET=1\n")
	d.Cfg.Repos[0].Copy = []string{".env", ".env.local"}
	d.Cfg.Repos[0].CopyDeclared = true

	var warnings []string
	req := CreateRequest{Workspace: "backend", Slug: "env", SkipSetup: true}
	req.Progress = func(ev ProgressEvent) {
		if ev.Phase == PhaseCopy && ev.Err != nil {
			warnings = append(warnings, ev.Err.Error())
		}
	}

	f, err := Create(context.Background(), d, req)
	if err != nil {
		t.Fatalf("a missing copy source failed the whole creation: %v", err)
	}
	if got := readCopied(t, filepath.Join(f.Repos[0].Worktree, ".env")); got != "SECRET=1\n" {
		t.Errorf(".env in the worktree = %q, want the repo's copy", got)
	}
	if _, err := os.Stat(filepath.Join(f.Repos[0].Worktree, ".env.local")); !os.IsNotExist(err) {
		t.Errorf(".env.local in the worktree: err = %v, want it absent", err)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], ".env.local") {
		t.Errorf("copy warnings = %v, want exactly one naming .env.local", warnings)
	}
}

// A directory linking to itself (as in pnpm's node_modules) is pruned, not followed to ELOOP.
func TestCopyPrunesASymlinkCycle(t *testing.T) {
	d, _ := fixture(t)
	src := d.Cfg.Repos[0].Path
	writeInto(t, filepath.Join(src, "cfg"), "keep.txt", "x\n")
	symlink(t, filepath.Join(src, "cfg"), filepath.Join(src, "cfg", "self"))
	d.Cfg.Repos[0].Copy = []string{"cfg"}
	d.Cfg.Repos[0].CopyDeclared = true

	f, err := Create(context.Background(), d, CreateRequest{Workspace: "backend", Slug: "cycle", SkipSetup: true})
	if err != nil {
		t.Fatalf("a self-referential copy entry rolled the whole creation back: %v", err)
	}
	if _, err := os.Stat(filepath.Join(f.Repos[0].Worktree, "cfg", "keep.txt")); err != nil {
		t.Errorf("the entry's real content never reached the worktree: %v", err)
	}
	if _, err := os.Stat(filepath.Join(f.Repos[0].Worktree, "cfg", "self", "self")); !os.IsNotExist(err) {
		t.Error("the cycle was followed into the worktree")
	}
}

// A link several levels up is pruned too, so every ancestor is remembered.
func TestCopyPathPrunesALinkToAnOuterAncestor(t *testing.T) {
	src := t.TempDir()
	writeInto(t, src, "cfg/keep.txt", "x\n")
	writeInto(t, src, "cfg/sub/also.txt", "y\n")
	symlink(t, filepath.Join(src, "cfg"), filepath.Join(src, "cfg", "sub", "up"))

	dst := filepath.Join(t.TempDir(), "cfg")
	if err := copyPath(filepath.Join(src, "cfg"), dst); err != nil {
		t.Fatalf("a link to an outer ancestor was followed instead of pruned: %v", err)
	}
	if got := readCopied(t, filepath.Join(dst, "sub", "also.txt")); got != "y\n" {
		t.Errorf("sub/also.txt = %q, want the real content beside the pruned link", got)
	}
	if _, err := os.Stat(filepath.Join(dst, "sub", "up")); !os.IsNotExist(err) {
		t.Errorf("sub/up: err = %v, want the cycle pruned rather than copied", err)
	}
}

// A large file copies byte for byte, and a longer existing dst is truncated, keeping its mode.
func TestCopyPathStreamsALargeFile(t *testing.T) {
	src := filepath.Join(t.TempDir(), "big.bin")
	data := bytes.Repeat([]byte("0123456789abcdef"), 1<<19) // 8 MiB
	if err := os.WriteFile(src, data, 0o640); err != nil {
		t.Fatal(err)
	}

	fresh := filepath.Join(t.TempDir(), "nested", "big.bin")
	if err := copyPath(src, fresh); err != nil {
		t.Fatal(err)
	}
	if got := readCopied(t, fresh); got != string(data) {
		t.Errorf("fresh copy is %d bytes, want the source's %d", len(got), len(data))
	}
	if got := mode(t, fresh); got != 0o640 {
		t.Errorf("fresh copy mode = %v, want the source's 0640", got)
	}

	existing := filepath.Join(t.TempDir(), "big.bin")
	if err := os.WriteFile(existing, append(data, "stale tail"...), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := copyPath(src, existing); err != nil {
		t.Fatal(err)
	}
	if got := readCopied(t, existing); got != string(data) {
		t.Errorf("overwritten copy is %d bytes, want the source's %d with the old tail truncated", len(got), len(data))
	}
	if got := mode(t, existing); got != 0o600 {
		t.Errorf("overwritten copy mode = %v, want the existing file's 0600 kept", got)
	}
}

// The second repo fails first in time, but the error still names the first.
func TestCopyFilesReportsTheFirstFailureInRepoOrder(t *testing.T) {
	root := t.TempDir()
	var (
		repos []config.Repo
		f     File
	)
	for i, name := range []string{"first", "second"} {
		src, wt := filepath.Join(root, name), filepath.Join(root, "wt-"+name)
		copyList := []string{"../escape"}
		if i == 0 {
			for j := range 2000 {
				writeInto(t, src, fmt.Sprintf("deps/%d.js", j), "x\n")
			}
			copyList = []string{"deps", "../escape"}
		}
		if err := os.MkdirAll(wt, 0o755); err != nil {
			t.Fatal(err)
		}
		repos = append(repos, config.Repo{Name: name, Path: src, Declared: true, CopyDeclared: true, Copy: copyList})
		f.Repos = append(f.Repos, RepoRef{Name: name, Source: src, Worktree: wt})
	}

	err := copyFiles(&f, repos, func(ProgressEvent) {})
	if err == nil || !strings.Contains(err.Error(), `repo "first"`) {
		t.Fatalf("err = %v, want the first repo's failure", err)
	}
	if _, err := os.Stat(filepath.Join(root, "wt-first", "deps", "1999.js")); err != nil {
		t.Errorf("first repo's copy did not run to its failing entry: %v", err)
	}
}

// A destination resolving back onto its source through a symlink is left intact.
func TestCopyPathLeavesAFileItResolvesOntoIntact(t *testing.T) {
	dir := t.TempDir()
	secret := filepath.Join(dir, "secret.env")
	if err := os.WriteFile(secret, []byte("TOKEN=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "worktree.env")
	if err := os.Symlink(secret, link); err != nil {
		t.Fatal(err)
	}

	if err := copyPath(secret, link); err != nil {
		t.Fatalf("copyPath = %v", err)
	}
	if got, err := os.ReadFile(secret); err != nil || string(got) != "TOKEN=1\n" {
		t.Errorf("source after copy = %q, %v, want it untouched", got, err)
	}
}

// A fifo is skipped, since opening it would block the creation forever.
func TestCopyPathSkipsAFifo(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src")
	if err := os.MkdirAll(src, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(src, "pipe"), 0o600); err != nil {
		t.Skipf("mkfifo: %v", err)
	}
	if err := os.WriteFile(filepath.Join(src, "keep.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(dir, "dst")

	done := make(chan error, 1)
	go func() { done <- copyPath(src, dst) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("copyPath = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("copyPath blocked on a fifo")
	}
	if _, err := os.Stat(filepath.Join(dst, "keep.txt")); err != nil {
		t.Errorf("regular file beside the fifo not copied: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(dst, "pipe")); !os.IsNotExist(err) {
		t.Errorf("fifo copied: %v", err)
	}
}
