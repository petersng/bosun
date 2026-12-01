package testutil

import (
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/petersng/bosun/internal/xexec"
)

// GitRunner is the real, timeout-bounded runner git and tmux tests use, like
// the one main builds.
func GitRunner() xexec.Runner {
	return xexec.NewTimed(4, 10*time.Second)
}

// hermeticGitVars isolates git's global and system config and turns off auto
// maintenance, which a commit detaches into the background to write the repo
// after returning, racing a fixture copy or cleanup.
var hermeticGitVars = [][2]string{
	{"GIT_CONFIG_GLOBAL", "/dev/null"},
	{"GIT_CONFIG_SYSTEM", "/dev/null"},
	{"GIT_CONFIG_COUNT", "1"},
	{"GIT_CONFIG_KEY_0", "maintenance.auto"},
	{"GIT_CONFIG_VALUE_0", "false"},
}

// HermeticGitEnv isolates git from the user's identity, credential helpers,
// hooks and signing policy, and leaves no background process behind.
func HermeticGitEnv(t *testing.T) {
	t.Helper()
	for _, kv := range hermeticGitVars {
		t.Setenv(kv[0], kv[1])
	}
}

// HermeticGitEnviron is HermeticGitEnv's variables, for a raw exec.Cmd whose
// Env must append them directly.
func HermeticGitEnviron() []string {
	env := make([]string, len(hermeticGitVars))
	for i, kv := range hermeticGitVars {
		env[i] = kv[0] + "=" + kv[1]
	}
	return env
}

// RunGit runs git in dir with the inherited environment, failing the test
// with its combined output on a non-zero exit.
func RunGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// NewGitRepo initializes a hermetic git repo at dir with one commit on main
// holding files, empty when there are none.
func NewGitRepo(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	HermeticGitEnv(t)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.CopyFS(dir, gitFixture(t, files)); err != nil {
		t.Fatalf("copying the git fixture into %s: %v", dir, err)
	}
}

// gitFixtures caches one captured repository per set of files, so git runs
// once per test binary and every later repo is a copy.
var (
	gitFixturesMu sync.Mutex
	gitFixtures   = map[string]fstest.MapFS{}
)

// gitFixture returns the captured tree for files, building it on first use.
func gitFixture(t *testing.T, files map[string]string) fs.FS {
	t.Helper()
	gitFixturesMu.Lock()
	defer gitFixturesMu.Unlock()
	key := fixtureKey(files)
	if captured, ok := gitFixtures[key]; ok {
		return captured
	}
	captured := captureGitRepo(t, files)
	gitFixtures[key] = captured
	return captured
}

// fixtureKey identifies a set of files independently of map ordering.
func fixtureKey(files map[string]string) string {
	var b strings.Builder
	for _, name := range slices.Sorted(maps.Keys(files)) {
		b.WriteString(name)
		b.WriteByte(0)
		b.WriteString(files[name])
		b.WriteByte(0)
	}
	return b.String()
}

// captureGitRepo builds the repository in a temp dir and reads the whole tree,
// .git included, into memory.
func captureGitRepo(t *testing.T, files map[string]string) fstest.MapFS {
	t.Helper()
	dir := t.TempDir()
	writeFiles(t, dir, files)
	RunGit(t, dir, "init", "-b", "main")
	RunGit(t, dir, "config", "user.email", "test@example.com")
	RunGit(t, dir, "config", "user.name", "Test")
	if len(files) == 0 {
		RunGit(t, dir, "commit", "--allow-empty", "-m", "init")
	} else {
		RunGit(t, dir, "add", ".")
		RunGit(t, dir, "commit", "-m", "init")
	}

	captured := fstest.MapFS{}
	root := os.DirFS(dir)
	err := fs.WalkDir(root, ".", func(path string, d fs.DirEntry, err error) error {
		switch {
		case err != nil || path == ".":
			return err
		case d.IsDir():
			// Kept even when empty, such as .git/refs/tags.
			captured[path] = &fstest.MapFile{Mode: fs.ModeDir | 0o755}
			return nil
		}
		data, err := fs.ReadFile(root, path)
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		captured[path] = &fstest.MapFile{Data: data, Mode: info.Mode()}
		return nil
	})
	if err != nil {
		t.Fatalf("capturing the git fixture: %v", err)
	}
	return captured
}

// writeFiles writes each path-to-content entry under dir, creating parents.
func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}
