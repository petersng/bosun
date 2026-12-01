package git

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/petersng/bosun/internal/testutil"
	"github.com/petersng/bosun/internal/xexec"
)

// newRepo creates a repository with one commit on main and returns its path.
func newRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	testutil.NewGitRepo(t, dir, nil)
	return dir
}

// realRunner returns a real-git Runner isolated from the developer's git config;
// production deliberately runs with the user's own identity and hooks.
func realRunner(t *testing.T) xexec.Runner {
	t.Helper()
	testutil.HermeticGitEnv(t)
	return testutil.GitRunner()
}

func ctx(t *testing.T) context.Context {
	return testutil.Context(t)
}

func writeFile(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// A git command run through realRunner never sees an ambient GIT_CONFIG_GLOBAL.
func TestRealRunnerIgnoresAmbientGlobalGitConfig(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	ambient := filepath.Join(t.TempDir(), "ambient.gitconfig")
	writeFile(t, filepath.Dir(ambient), filepath.Base(ambient), "[init]\n\tdefaultBranch = ambient-should-not-appear\n")
	t.Setenv("GIT_CONFIG_GLOBAL", ambient)

	r := realRunner(t)
	dir := t.TempDir()
	if _, err := r(ctx(t), dir, "git", "init"); err != nil {
		t.Fatal(err)
	}
	out, err := r(ctx(t), dir, "git", "symbolic-ref", "--short", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if branch := strings.TrimSpace(string(out)); branch == "ambient-should-not-appear" {
		t.Fatalf("ambient global git config leaked through realRunner: branch = %q", branch)
	}
}
