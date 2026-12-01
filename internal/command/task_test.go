package command

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/petersng/bosun/internal/task"
	"github.com/petersng/bosun/internal/testutil"
	"github.com/petersng/bosun/internal/tmux"
)

// staleTask hand-deletes a worktree, leaving git's admin data, while the agent's
// session stays live: the case where every action would otherwise seem to succeed.
func staleTask(t *testing.T, env Env, c tmux.Client, slug string) {
	t.Helper()
	source := filepath.Join(t.TempDir(), "backend")
	testutil.NewGitRepo(t, source, map[string]string{"a.txt": "x"})
	wt := filepath.Join(t.TempDir(), "wt")
	testutil.RunGit(t, source, "worktree", "add", "-b", "you/"+slug, wt, "main")

	writeSessionTask(t, env, &task.File{
		Slug: slug, Branch: "you/" + slug, Base: "main", Workspace: "app",
		Primary: "backend", Agent: "fake",
		Repos: []task.RepoRef{{Name: "backend", Source: source, Worktree: wt}},
	})
	if _, err := c.NewSession(context.Background(), tmux.NewSessionOptions{
		Name: task.SessionName(slug), Dir: t.TempDir(), Argv: []string{"cat"}, Width: 80, Height: 24,
	}); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(wt); err != nil {
		t.Fatal(err)
	}
}

// Stop, restart and attach refuse a stale task with exit 5 and the remedy, as the
// dashboard does.
func TestSessionActionsRefuseAStaleTask(t *testing.T) {
	for name, run := range map[string]func(Env) int{
		"stop":    func(env Env) int { return Stop(context.Background(), env, []string{"email"}) },
		"restart": func(env Env) int { return Restart(context.Background(), env, []string{"email", "--yes"}) },
		"attach":  func(env Env) int { return Attach(context.Background(), env, []string{"email"}) },
	} {
		t.Run(name, func(t *testing.T) {
			env, stdout, stderr, c := sessionEnv(t)
			// A failed lookup, so a regressed gate cannot exec tmux over the test process.
			env.LookPath = func(string) (string, error) { return "", os.ErrNotExist }
			staleTask(t, env, c, "email")

			if code := run(env); code != ExitPrecondFail {
				t.Fatalf("exit = %d, want %d\nstdout: %s\nstderr: %s", code, ExitPrecondFail, stdout, stderr)
			}
			if !strings.Contains(stderr.String(), "stale") {
				t.Errorf("stderr = %q, want the staleness named as the reason", stderr.String())
			}
			if !strings.Contains(stderr.String(), "bosun rm email") {
				t.Errorf("stderr = %q, want the remedy left open", stderr.String())
			}
			if stdout.Len() != 0 {
				t.Errorf("stdout = %q, want nothing: the action was refused", stdout.String())
			}
		})
	}
}

// bosun stop refuses a task whose agent is not running rather than reporting it
// stopped.
func TestStopRefusesATaskWithNoSessionToStop(t *testing.T) {
	env, stdout, stderr, _ := sessionEnv(t)
	writeSessionTask(t, env, &task.File{Slug: "email", Agent: "fake", Primary: "repo",
		Repos: []task.RepoRef{{Name: "repo", Worktree: t.TempDir()}}})

	if code := Stop(context.Background(), env, []string{"email"}); code != ExitPrecondFail {
		t.Fatalf("exit = %d, want %d\nstdout: %s\nstderr: %s", code, ExitPrecondFail, stdout, stderr)
	}
	if !strings.Contains(stderr.String(), "already stopped") {
		t.Errorf("stderr = %q, want the reason named", stderr.String())
	}
	if strings.Contains(stdout.String(), "stopped email") {
		t.Errorf("stdout = %q, want no claim that anything was stopped", stdout.String())
	}
}

// Removing a shell name kills only the shell, and the task keeps its directory and
// agent.
func TestRemoveAShellNameKillsOnlyTheShell(t *testing.T) {
	env, stdout, stderr, c := sessionEnv(t)
	dir := writeSessionTask(t, env, &task.File{Slug: "x", Agent: "fake", Primary: "repo",
		Repos: []task.RepoRef{{Name: "repo", Worktree: t.TempDir()}}})
	startSession(t, c, task.SessionName("x"))
	startSession(t, c, task.ShellSessionName("x"))

	if code := Remove(context.Background(), env, []string{"bosun/x/shell"}); code != ExitOK {
		t.Fatalf("exit = %d, want 0\nstderr: %s", code, stderr)
	}
	if got, want := stdout.String(), "killed bosun/x/shell\n"; got != want {
		t.Errorf("stdout = %q, want %q", got, want)
	}
	if has, err := c.HasSession(context.Background(), task.ShellSessionName("x")); err != nil || has {
		t.Errorf("shell HasSession = %v, %v, want it killed", has, err)
	}
	if has, err := c.HasSession(context.Background(), task.SessionName("x")); err != nil || !has {
		t.Errorf("agent HasSession = %v, %v, want the task's agent still running", has, err)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Errorf("task directory: %v, want it left in place", err)
	}
}

// Removing an absent shell exits 4 without touching the task.
func TestRemoveAnAbsentShellExitsNotFound(t *testing.T) {
	env, _, stderr, c := sessionEnv(t)
	dir := writeSessionTask(t, env, &task.File{Slug: "x", Agent: "fake", Primary: "repo",
		Repos: []task.RepoRef{{Name: "repo", Worktree: t.TempDir()}}})
	startSession(t, c, task.SessionName("x"))

	if code := Remove(context.Background(), env, []string{"bosun/x/shell"}); code != ExitNotFound {
		t.Fatalf("exit = %d, want %d\nstderr: %s", code, ExitNotFound, stderr)
	}
	if !strings.Contains(stderr.String(), "bosun/x/shell") {
		t.Errorf("stderr = %q, want it to name the shell session it looked for", stderr.String())
	}
	if _, err := os.Stat(dir); err != nil {
		t.Errorf("task directory: %v, want it left in place", err)
	}
}

// An unreachable source refuses removal with exit 6 naming --force, not the generic
// exit 1.
func TestRemoveUnreachableSourceExitsRefused(t *testing.T) {
	env, _, stderr := taskEnv(t)
	f := createTask(t, env, "email")
	// A missing worktree reads as clean, so removal reaches the unreachable
	// source, as with an unmounted NFS path or a renamed repo.
	for _, r := range f.Repos {
		for _, dir := range []string{r.Worktree, r.Source} {
			if err := os.RemoveAll(dir); err != nil {
				t.Fatal(err)
			}
		}
	}

	if code := Remove(context.Background(), env, []string{"email"}); code != ExitRefused {
		t.Fatalf("exit = %d, want %d\nstderr: %s", code, ExitRefused, stderr)
	}
	for _, want := range []string{"unreachable", "--force"} {
		if !strings.Contains(stderr.String(), want) {
			t.Errorf("stderr = %q, want substring %q", stderr.String(), want)
		}
	}
}

// The refusal is the sentinel the exit mapping reads, not just text mentioning
// --force.
func TestRemoveUnreachableSourceIsRefusable(t *testing.T) {
	err := error(&task.SourceUnreachable{Repo: "backend", Source: "/gone", Err: "no such file or directory"})
	r, ok := task.AsRefusal(err)
	if !ok {
		t.Fatal("task.AsRefusal(*task.SourceUnreachable) = false, want true")
	}
	if !strings.Contains(r.ForceHint(), "--force") {
		t.Errorf("ForceHint = %q, want it to name --force", r.ForceHint())
	}
	if got := exitFor(err); got != ExitRefused {
		t.Errorf("exitFor = %d, want %d", got, ExitRefused)
	}
	var unreachable *task.SourceUnreachable
	if !errors.As(err, &unreachable) || unreachable.Repo != "backend" {
		t.Errorf("errors.As lost the repo name: %+v", unreachable)
	}
}

// A setup failure says what failed: a command that ran has a log to point at, a
// failure before the first command (bad .bosun.toml) has none.
func TestSetupFailureSaysWhatFailed(t *testing.T) {
	t.Run("a command that failed", func(t *testing.T) {
		env, _, stderr := taskEnv(t)
		for i := range env.Cfg.Repos {
			env.Cfg.Repos[i].Setup = []string{"pnpm install --frozen-lockfile"}
			env.Cfg.Repos[i].SetupDeclared = true
		}
		createTask(t, env, "email")
		env.RunSetup = func(_ context.Context, _ string, cmds []string, _ io.Writer, started func(string)) (string, int, error) {
			started(cmds[0])
			return cmds[0], 1, errors.New("exit status 1")
		}

		if code := Setup(context.Background(), env, []string{"email", "--repo", "backend"}); code != ExitFailure {
			t.Fatalf("exit = %d, want %d\nstderr: %s", code, ExitFailure, stderr)
		}
		for _, want := range []string{"backend", "pnpm install --frozen-lockfile", "exited 1", "setup-backend.log"} {
			if !strings.Contains(stderr.String(), want) {
				t.Errorf("stderr = %q, want substring %q", stderr.String(), want)
			}
		}
	})

	t.Run("setup that never started", func(t *testing.T) {
		env, _, stderr := taskEnv(t)
		f := createTask(t, env, "email")
		backend, ok := f.Repo("backend")
		if !ok {
			t.Fatal("fixture missing backend")
		}
		// A malformed .bosun.toml in the worktree fails the repo before any command.
		if err := os.WriteFile(filepath.Join(backend.Worktree, ".bosun.toml"), []byte("setup = [\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		if code := Setup(context.Background(), env, []string{"email", "--repo", "backend"}); code != ExitFailure {
			t.Fatalf("exit = %d, want %d\nstderr: %s", code, ExitFailure, stderr)
		}
		if !strings.Contains(stderr.String(), "setup could not start") {
			t.Errorf("stderr = %q, want it to say setup never ran", stderr.String())
		}
		if strings.Contains(stderr.String(), "setup-backend.log") {
			t.Errorf("stderr = %q, want no pointer at a log that was never written", stderr.String())
		}
		if _, err := os.Stat(task.SetupLogPath(filepath.Join(env.Paths.Worktrees, "email"), "backend")); err == nil {
			t.Fatal("the fixture wrote a setup log, so it proves nothing about the no-log case")
		}
	})
}

// An unresolved workspace name reports the discovery collision, which is why
// taskSources may drop discovery errors.
func TestNewReportsADiscoveryCollisionInsteadOfTheAvailableList(t *testing.T) {
	env, _, stderr := taskEnv(t)
	// Discovery names the repo for its directory, colliding with the workspace.
	shadowed := filepath.Join(t.TempDir(), "app")
	if err := os.MkdirAll(filepath.Join(shadowed, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	env.Cfg.ScanRoots = []string{filepath.Dir(shadowed)}
	env.Cfg.ScanDepth = 2

	if code := New(context.Background(), env, []string{"my-feature"}); code != ExitFailure {
		t.Fatalf("exit = %d, want %d\nstderr: %s", code, ExitFailure, stderr)
	}
	for _, want := range []string{shadowed, "already a workspace name"} {
		if !strings.Contains(stderr.String(), want) {
			t.Errorf("stderr = %q, want it to name %q", stderr.String(), want)
		}
	}
	if strings.Contains(stderr.String(), "available:") {
		t.Errorf("stderr = %q, lists names while a collision goes unreported", stderr.String())
	}
}

// Refusals before any claim, an existing generated branch included, exit as
// preconditions.
func TestReportCreateErrorMapsPreconditionsToExitCodes(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want int
	}{
		{"branch exists", fmt.Errorf("%w: %q in repo %q", task.ErrBranchExists, "email", "backend"), ExitPrecondFail},
		{"session exists", fmt.Errorf("%w: bosun/email is already running", task.ErrSessionExists), ExitPrecondFail},
		{"agent unavailable", fmt.Errorf("%w: agent %q needs %q on PATH", task.ErrAgentUnavailable, "claude", "claude"), ExitToolMissing},
		{"tool not found", fmt.Errorf("starting tmux: %w", exec.ErrNotFound), ExitToolMissing},
		{"unclassified", errors.New("disk full"), ExitFailure},
	}
	for _, c := range cases {
		var stderr bytes.Buffer
		if got := reportCreateError(Env{Stderr: &stderr}, c.err); got != c.want {
			t.Errorf("%s: exit = %d, want %d", c.name, got, c.want)
		}
		if stderr.Len() == 0 {
			t.Errorf("%s: nothing written to stderr", c.name)
		}
	}
}
