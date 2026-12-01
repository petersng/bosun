package command

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/petersng/bosun/internal/config"
	"github.com/petersng/bosun/internal/git"
)

// discoveredRepoEnv is a doctorEnv whose only repo source is a scan root.
func discoveredRepoEnv(t *testing.T) (env Env, stdout, stderr *bytes.Buffer, repoDir string) {
	t.Helper()
	root := t.TempDir()
	scanRoot := filepath.Join(root, "work")
	repoDir = filepath.Join(scanRoot, "app")
	env, stdout, stderr = doctorEnv(t, root, repoDir, &config.Config{
		BranchPrefix: "you/", DefaultBase: "main", DefaultAgent: "claude", DetachKey: config.TmuxKeys{"C-]"},
		ScanRoots: []string{scanRoot}, ScanDepth: 2,
	})
	env.Paths.Config = filepath.Join(root, "config.toml")
	if err := os.WriteFile(env.Paths.Config, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	return env, stdout, stderr, repoDir
}

// handDeletedWorktree registers a worktree then deletes its dir: git keeps a
// prunable admin entry that holds the branch locked.
func handDeletedWorktree(t *testing.T, env Env, repoDir, branch string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), filepath.Base(branch))
	if err := git.Add(context.Background(), env.Runner, repoDir, dir, branch, "main", true); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	return dir
}

// bosun doctor finds prunable worktrees in a repo known only through scan_roots,
// where nothing else points it at the repo.
func TestDoctorFindsPrunableWorktreesInADiscoveredRepo(t *testing.T) {
	env, stdout, stderr, repoDir := discoveredRepoEnv(t)
	handDeletedWorktree(t, env, repoDir, "you/email")

	code := Doctor(context.Background(), env, nil)
	if code != ExitFailure {
		t.Fatalf("exit = %d, want %d\nstdout: %s\nstderr: %s", code, ExitFailure, stdout, stderr)
	}
	out := stdout.String()
	if !strings.Contains(out, "stale worktree admin data") {
		t.Errorf("stdout does not report the prunable worktree:\n%s", out)
	}
	if strings.Contains(out, "prunable worktrees\n  none") {
		t.Errorf("prunable section says none, though git reports one:\n%s", out)
	}
}

// bosun doctor says a discovered repo's local config is skipped, so silently skipped
// setup commands are explained.
func TestDoctorSaysADiscoveredReposLocalConfigIsSkipped(t *testing.T) {
	env, stdout, stderr, repoDir := discoveredRepoEnv(t)
	if err := os.WriteFile(filepath.Join(repoDir, ".bosun.toml"), []byte("setup = [\"make\"]\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	code := Doctor(context.Background(), env, nil)
	if code != ExitOK {
		t.Fatalf("exit = %d, want %d: an ignored file is not a problem to fix\nstdout: %s\nstderr: %s",
			code, ExitOK, stdout, stderr)
	}
	out := stdout.String()
	if !strings.Contains(out, ".bosun.toml ignored") {
		t.Errorf("stdout never says the repo-local config was skipped:\n%s", out)
	}
	if !strings.Contains(out, "app") {
		t.Errorf("stdout does not name the repo it was skipped for:\n%s", out)
	}
}

// bosun doctor reports a discovery collision, since the shadowed repo is
// unreachable.
func TestDoctorReportsADiscoveryCollision(t *testing.T) {
	env, stdout, stderr, _ := discoveredRepoEnv(t)
	env.Cfg.Repos = []config.Repo{{Name: "other", Path: t.TempDir(), Declared: true}}
	env.Cfg.Workspaces = []config.Workspace{{Name: "app", Repos: []string{"other"}, Primary: "other"}}

	code := Doctor(context.Background(), env, nil)
	if code != ExitFailure {
		t.Fatalf("exit = %d, want %d\nstdout: %s\nstderr: %s", code, ExitFailure, stdout, stderr)
	}
	if !strings.Contains(stdout.String(), "workspace name") {
		t.Errorf("stdout does not report the collision:\n%s", stdout)
	}
}

// --fix clears only the worktrees it listed, since a repo-wide prune would also
// discard another task's later worktree.
func TestDoctorFixClearsOnlyTheWorktreesItListed(t *testing.T) {
	env, _, stderr, repoDir := doctorRepoEnv(t)
	env.Quiet = true
	mine := handDeletedWorktree(t, env, repoDir, "you/mine")
	stale := findStaleRepos(context.Background(), env, nil, nil)
	if len(stale) != 1 {
		t.Fatalf("stale = %+v, want exactly the one entry this run listed", stale)
	}

	// Another task's worktree turns prunable after the list was taken.
	theirs := handDeletedWorktree(t, env, repoDir, "you/theirs")

	doctorFix(context.Background(), env, nil, stale)

	entries, err := git.List(context.Background(), env.Runner, repoDir)
	if err != nil {
		t.Fatal(err)
	}
	var remaining []string
	for _, e := range entries {
		remaining = append(remaining, e.Path)
	}
	if containsPath(remaining, mine) {
		t.Errorf("the listed worktree was not cleared: %v", remaining)
	}
	if !containsPath(remaining, theirs) {
		t.Errorf("another task's worktree was discarded: %v\nstderr: %s", remaining, stderr)
	}
}

// containsPath compares cleaned paths, since git prints them as it resolved them.
func containsPath(list []string, want string) bool {
	for _, got := range list {
		if filepath.Clean(got) == filepath.Clean(want) {
			return true
		}
	}
	return false
}

// bosun doctor names the key and line of a config error.
func TestDoctorNamesTheLineOfAConfigError(t *testing.T) {
	env, stdout, _ := testEnv(t, "# a comment\npreview_ratio = 4.0\n")

	if code := Doctor(context.Background(), env, nil); code != ExitFailure {
		t.Fatalf("exit = %d, want %d", code, ExitFailure)
	}
	if !strings.Contains(stdout.String(), "preview_ratio:2") {
		t.Errorf("stdout does not name the key and its line:\n%s", stdout)
	}
}
