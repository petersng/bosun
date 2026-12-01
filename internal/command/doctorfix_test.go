package command

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/petersng/bosun/internal/config"
	"github.com/petersng/bosun/internal/events"
	"github.com/petersng/bosun/internal/git"
	"github.com/petersng/bosun/internal/paths"
	"github.com/petersng/bosun/internal/task"
	"github.com/petersng/bosun/internal/testutil"
	"github.com/petersng/bosun/internal/tmux"
)

// doctorEnv builds an Env over cfg with a real one-commit repo at repoDir and no
// tmux server, so tasks get real worktrees but no agent.
func doctorEnv(t *testing.T, root, repoDir string, cfg *config.Config) (env Env, stdout, stderr *bytes.Buffer) {
	t.Helper()
	testutil.NewGitRepo(t, repoDir, nil)

	stdout, stderr = &bytes.Buffer{}, &bytes.Buffer{}
	env = Env{
		Cfg: cfg, Stdout: stdout, Stderr: stderr,
		Paths:    paths.Paths{Worktrees: filepath.Join(root, "worktrees")},
		Runner:   testutil.GitRunner(),
		Now:      time.Now,
		LookPath: func(string) (string, error) { return "/bin/true", nil },
		Events:   events.New(filepath.Join(root, "events.jsonl"), 1<<20, time.Now),
		RunSetup: func(context.Context, string, []string, io.Writer, func(string)) (string, int, error) {
			return "", 0, nil
		},
	}
	return env, stdout, stderr
}

// doctorRepoEnv is doctorEnv with repo "app" declared in workspace "app".
func doctorRepoEnv(t *testing.T) (env Env, stdout, stderr *bytes.Buffer, repoDir string) {
	t.Helper()
	root := t.TempDir()
	repoDir = filepath.Join(root, "app")
	env, stdout, stderr = doctorEnv(t, root, repoDir, &config.Config{
		BranchPrefix: "you/", DefaultBase: "main", DefaultAgent: "claude",
		Repos:      []config.Repo{{Name: "app", Path: repoDir, Declared: true}},
		Workspaces: []config.Workspace{{Name: "app", Repos: []string{"app"}, Primary: "app"}},
		Agents:     map[string]config.Agent{"claude": {Cmd: "true"}},
		DetachKey:  config.TmuxKeys{"C-]"},
	})
	return env, stdout, stderr, repoDir
}

func createDoctorTask(t *testing.T, env Env, slug string) *task.File {
	t.Helper()
	f, err := task.Create(context.Background(), env.Deps(), task.CreateRequest{Workspace: "app", Slug: slug})
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func anyPrunable(entries []git.Worktree) bool {
	for _, e := range entries {
		if e.Prunable {
			return true
		}
	}
	return false
}

// startOrphan starts a session with no task directory, creating the worktree
// root first since a missing one reads as no tasks.
func startOrphan(t *testing.T, env Env, c tmux.Client, session string) {
	t.Helper()
	if err := os.MkdirAll(env.Paths.Worktrees, 0o755); err != nil {
		t.Fatal(err)
	}
	startSession(t, c, session)
}

// bosun doctor lists orphans and prunable worktrees, and listing alone mutates
// nothing.
func TestDoctorReportsOrphansAndPrunables(t *testing.T) {
	env, stdout, _, repoDir := doctorRepoEnv(t)
	f := createDoctorTask(t, env, "email")
	if err := os.RemoveAll(f.Repos[0].Worktree); err != nil {
		t.Fatal(err)
	}

	c := newSessionTmuxClient(t)
	env.Tmux = c
	orphanSession := "bosun/ghost-session"
	startOrphan(t, env, c, orphanSession)

	code := Doctor(context.Background(), env, nil)
	if code != ExitFailure {
		t.Fatalf("exit = %d, want %d (findings present)", code, ExitFailure)
	}
	out := stdout.String()
	if !strings.Contains(out, orphanSession) {
		t.Errorf("stdout does not list the orphan session:\n%s", out)
	}
	if !strings.Contains(out, "app") {
		t.Errorf("stdout does not name the repo with the stale worktree:\n%s", out)
	}

	has, err := c.HasSession(context.Background(), orphanSession)
	if err != nil {
		t.Fatal(err)
	}
	if !has {
		t.Error("orphan session was killed without --fix")
	}
	entries, err := git.List(context.Background(), env.Runner, repoDir)
	if err != nil {
		t.Fatal(err)
	}
	if !anyPrunable(entries) {
		t.Error("worktree admin data was pruned without --fix")
	}
}

// --fix unlocks a hand-deleted worktree's branch.
func TestDoctorFixPrunesStaleWorktrees(t *testing.T) {
	env, _, stderr, repoDir := doctorRepoEnv(t)
	env.Quiet = true
	f := createDoctorTask(t, env, "email")
	branch := f.Branch
	if err := os.RemoveAll(f.Repos[0].Worktree); err != nil {
		t.Fatal(err)
	}

	code := Doctor(context.Background(), env, []string{"--fix"})
	if code != ExitOK {
		t.Fatalf("exit = %d, want %d\nstderr: %s", code, ExitOK, stderr)
	}

	entries, err := git.List(context.Background(), env.Runner, repoDir)
	if err != nil {
		t.Fatal(err)
	}
	if anyPrunable(entries) {
		t.Errorf("worktree admin data still prunable after --fix: %+v", entries)
	}

	// The branch is free once checking it out into a new worktree succeeds.
	if err := git.Add(context.Background(), env.Runner, repoDir, filepath.Join(t.TempDir(), "reuse"), branch, "", false); err != nil {
		t.Errorf("branch not reusable after prune: %v", err)
	}
}

func TestDoctorFixKillsOrphanSessions(t *testing.T) {
	env, _, stderr, c := sessionEnv(t)
	env.Quiet = true
	session := "bosun/ghost-session"
	startOrphan(t, env, c, session)

	code := Doctor(context.Background(), env, []string{"--fix"})
	if code != ExitOK {
		t.Fatalf("exit = %d, want %d\nstderr: %s", code, ExitOK, stderr)
	}
	has, err := c.HasSession(context.Background(), session)
	if err != nil {
		t.Fatal(err)
	}
	if has {
		t.Error("orphan session still alive after --fix")
	}
}

// --fix confirms interactively, declines, and skips the question under --quiet, all
// against the same action.
func TestDoctorFixAsksBeforeEachActionUnlessQuiet(t *testing.T) {
	t.Run("interactive confirm", func(t *testing.T) {
		env, _, stderr, c := sessionEnv(t)
		session := "bosun/ghost-yes"
		startOrphan(t, env, c, session)
		env.Stdin = strings.NewReader("y\n")
		env.StdinTTY = true

		code := Doctor(context.Background(), env, []string{"--fix"})
		if code != ExitOK {
			t.Fatalf("exit = %d, want %d\nstderr: %s", code, ExitOK, stderr)
		}
		if !strings.Contains(stderr.String(), session) {
			t.Errorf("stderr does not name the session in the prompt:\n%s", stderr)
		}
		if has, _ := c.HasSession(context.Background(), session); has {
			t.Error("orphan session still alive after confirming y")
		}
	})

	t.Run("interactive decline", func(t *testing.T) {
		env, _, _, c := sessionEnv(t)
		session := "bosun/ghost-no"
		startOrphan(t, env, c, session)
		env.Stdin = strings.NewReader("n\n")
		env.StdinTTY = true

		code := Doctor(context.Background(), env, []string{"--fix"})
		if code != ExitFailure {
			t.Errorf("exit = %d, want %d: the decline must leave the finding unresolved", code, ExitFailure)
		}
		if has, _ := c.HasSession(context.Background(), session); !has {
			t.Error("orphan session was killed despite declining")
		}
	})

	t.Run("quiet acts and prints", func(t *testing.T) {
		env, _, stderr, c := sessionEnv(t)
		env.Quiet = true
		session := "bosun/ghost-quiet"
		startOrphan(t, env, c, session)

		code := Doctor(context.Background(), env, []string{"--fix"})
		if code != ExitOK {
			t.Fatalf("exit = %d, want %d\nstderr: %s", code, ExitOK, stderr)
		}
		if !strings.Contains(stderr.String(), session) || !strings.Contains(stderr.String(), "running") {
			t.Errorf("stderr does not print the action as it was taken:\n%s", stderr)
		}
		if has, _ := c.HasSession(context.Background(), session); has {
			t.Error("orphan session still alive under --quiet")
		}
	})

	t.Run("non-terminal stdin refuses", func(t *testing.T) {
		env, _, stderr, c := sessionEnv(t)
		session := "bosun/ghost-noterm"
		startOrphan(t, env, c, session)
		// A non-terminal stdin refuses outright, never consuming the "y".
		env.Stdin = strings.NewReader("y\n")

		code := Doctor(context.Background(), env, []string{"--fix"})
		if code != ExitFailure {
			t.Errorf("exit = %d, want %d: refusing must leave the finding unresolved", code, ExitFailure)
		}
		if !strings.Contains(stderr.String(), "refus") {
			t.Errorf("stderr does not explain the refusal:\n%s", stderr)
		}
		if has, _ := c.HasSession(context.Background(), session); !has {
			t.Error("orphan session was killed without a terminal to confirm on")
		}
	})
}

// bosun doctor prints a manual attach line per live task, spelled out so a changed
// AttachPlan cannot pass by agreeing with itself.
func TestDoctorPrintsManualAttachPerLiveTask(t *testing.T) {
	env, stdout, _, c := sessionEnv(t)
	f := &task.File{Slug: "email", Agent: "fake", Primary: "repo",
		Repos: []task.RepoRef{{Name: "repo", Worktree: t.TempDir()}}}
	writeSessionTask(t, env, f)

	target := task.SessionName(f.Slug)
	if _, err := c.NewSession(context.Background(), tmux.NewSessionOptions{
		Name: target, Dir: t.TempDir(), Argv: []string{"cat"}, Width: 80, Height: 24,
	}); err != nil {
		t.Fatal(err)
	}

	Doctor(context.Background(), env, nil)

	// Quoted since the target starts with "=", which a shell would expand.
	want := fmt.Sprintf("tmux -L %s attach -t '=bosun/email'", env.Tmux.Socket)
	if !strings.Contains(stdout.String(), want) {
		t.Errorf("stdout does not print the manual attach command %q:\n%s", want, stdout.String())
	}
}

// bosun doctor prints the shell recovery command only when the shell is running.
func TestDoctorPrintsTheShellRecoveryCommandOnlyWhenTheShellExists(t *testing.T) {
	env, stdout, _, c := sessionEnv(t)
	writeSessionTask(t, env, &task.File{Slug: "email", Agent: "fake", Primary: "repo",
		Repos: []task.RepoRef{{Name: "repo", Worktree: t.TempDir()}}})
	startSession(t, c, task.SessionName("email"))

	Doctor(context.Background(), env, nil)
	if strings.Contains(stdout.String(), "email shell") {
		t.Errorf("stdout names a shell for a task that never opened one:\n%s", stdout)
	}

	startSession(t, c, task.ShellSessionName("email"))
	stdout.Reset()
	Doctor(context.Background(), env, nil)
	want := fmt.Sprintf("  %-20s tmux -L %s attach -t '=bosun/email/shell'", "email shell", env.Tmux.Socket)
	if !strings.Contains(stdout.String(), want) {
		t.Errorf("stdout does not print the shell recovery command %q:\n%s", want, stdout)
	}
}

// bosun doctor marks a dead pane kept by remain-on-exit, which only Pane.Dead tells
// from a running pane.
func TestDoctorMarksADeadPaneKeptByRemainOnExit(t *testing.T) {
	env, stdout, _, c := sessionEnv(t)
	f := &task.File{Slug: "email", Agent: "fake", Primary: "repo",
		Repos: []task.RepoRef{{Name: "repo", Worktree: t.TempDir()}}}
	writeSessionTask(t, env, f)

	target := task.SessionName(f.Slug)
	pane, err := c.NewSession(context.Background(), tmux.NewSessionOptions{
		// "true" exits at once; remain-on-exit keeps the dead pane.
		Name: target, Dir: t.TempDir(), Argv: []string{"true"}, Width: 80, Height: 24,
	})
	if err != nil {
		t.Fatal(err)
	}

	testutil.WaitUntil(t, 5*time.Second, "pane never went dead", func() bool {
		_, dead, err := c.PaneStatus(context.Background(), pane)
		return err == nil && dead
	})

	Doctor(context.Background(), env, nil)

	if !strings.Contains(stdout.String(), "remain-on-exit") {
		t.Errorf("stdout does not mark the dead pane as kept by remain-on-exit:\n%s", stdout.String())
	}
}
