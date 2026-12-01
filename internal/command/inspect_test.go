package command

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/petersng/bosun/internal/config"
	"github.com/petersng/bosun/internal/events"
	"github.com/petersng/bosun/internal/paths"
	"github.com/petersng/bosun/internal/render"
	"github.com/petersng/bosun/internal/task"
	"github.com/petersng/bosun/internal/testutil"
	"github.com/petersng/bosun/internal/tmux"
	"github.com/petersng/bosun/internal/xexec"
)

// taskEnv builds repos "backend" and "shared" in workspace "app", with a real
// Runner, a fake LookPath and a zero Tmux so no agent launches.
func taskEnv(t *testing.T) (Env, *bytes.Buffer, *bytes.Buffer) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	root := t.TempDir()
	var repos []config.Repo
	for _, name := range []string{"backend", "shared"} {
		dir := filepath.Join(root, name)
		testutil.NewGitRepo(t, dir, map[string]string{"README.md": "hi\n"})
		repos = append(repos, config.Repo{Name: name, Path: dir, Declared: true})
	}
	cfg := &config.Config{
		BranchPrefix: "you/", DefaultBase: "main", DefaultAgent: "test",
		Repos: repos,
		Workspaces: []config.Workspace{{
			Name: "app", Repos: []string{"backend", "shared"}, Primary: "backend",
		}},
		Agents: map[string]config.Agent{
			"test": {Cmd: "true", PromptMode: "argv", PromptArgs: []string{"{prompt}"}},
		},
	}
	var stdout, stderr bytes.Buffer
	env := Env{
		Paths:  paths.Paths{Worktrees: filepath.Join(root, "worktrees")},
		Cfg:    cfg,
		Stdout: &stdout,
		Stderr: &stderr,
		LookPath: func(name string) (string, error) {
			if name == "true" || name == "git" {
				return "/usr/bin/" + name, nil
			}
			return "", os.ErrNotExist
		},
		Now:    time.Now,
		Runner: testutil.GitRunner(),
		Events: events.New(filepath.Join(root, "events.jsonl"), 1<<20, time.Now),
		RunSetup: func(context.Context, string, []string, io.Writer, func(string)) (string, int, error) {
			return "", 0, nil
		},
	}
	return env, &stdout, &stderr
}

// createTask calls task.Create directly, so Path, Diff, List and Remove tests
// do not depend on New.
func createTask(t *testing.T, env Env, slug string) *task.File {
	t.Helper()
	f, err := task.Create(context.Background(), env.Deps(), task.CreateRequest{
		Workspace: "app", Slug: slug, SkipSetup: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func TestPathPrintsOnlyThePath(t *testing.T) {
	env, stdout, stderr := taskEnv(t)
	createTask(t, env, "email")

	if code := Path(context.Background(), env, []string{"email"}); code != ExitOK {
		t.Fatalf("exit = %d, want 0\nstderr: %s", code, stderr)
	}
	// `cd $(bosun path email)` breaks on any extra line, so compare all of stdout.
	want := filepath.Join(env.Paths.Worktrees, "email") + "\n"
	if stdout.String() != want {
		t.Errorf("stdout = %q, want %q", stdout.String(), want)
	}
	if stderr.Len() != 0 {
		t.Errorf("stderr = %q, want empty", stderr.String())
	}
}

func TestPathWithRepoFlag(t *testing.T) {
	env, stdout, stderr := taskEnv(t)
	f := createTask(t, env, "email")

	if code := Path(context.Background(), env, []string{"email", "--repo", "shared"}); code != ExitOK {
		t.Fatalf("exit = %d, want 0\nstderr: %s", code, stderr)
	}
	ref, ok := f.Repo("shared")
	if !ok {
		t.Fatal("fixture task has no shared repo")
	}
	want := ref.Worktree + "\n"
	if stdout.String() != want {
		t.Errorf("stdout = %q, want %q", stdout.String(), want)
	}
	if stderr.Len() != 0 {
		t.Errorf("stderr = %q, want empty", stderr.String())
	}
}

func TestPathUnknownTaskExitsNotFound(t *testing.T) {
	env, stdout, stderr := taskEnv(t)

	code := Path(context.Background(), env, []string{"nope"})
	if code != ExitNotFound {
		t.Fatalf("exit = %d, want %d", code, ExitNotFound)
	}
	if stdout.Len() != 0 {
		t.Errorf("stdout = %q, want empty", stdout.String())
	}
	if stderr.Len() == 0 {
		t.Error("stderr is empty, want the task-not-found message")
	}
}

// An unknown flag on bosun path exits usage rather than being read as the slug.
func TestPathUnknownFlagExitsUsage(t *testing.T) {
	env, stdout, stderr := taskEnv(t)

	code := Path(context.Background(), env, []string{"--bogus"})
	if code != ExitUsage {
		t.Fatalf("exit = %d, want %d\nstderr: %s", code, ExitUsage, stderr)
	}
	if stdout.Len() != 0 {
		t.Errorf("stdout = %q, want empty", stdout.String())
	}
}

func TestListJSONWithNoTasks(t *testing.T) {
	env, stdout, stderr := taskEnv(t)

	if code := List(context.Background(), env, []string{"--json"}); code != ExitOK {
		t.Fatalf("exit = %d, want 0\nstderr: %s", code, stderr)
	}
	if stdout.String() != "[]\n" {
		t.Errorf("stdout = %q, want %q", stdout.String(), "[]\n")
	}
}

// On a Reconcile error the table stays on stdout and the warning on stderr.
func TestListTableGoesToStdoutWarningsToStderr(t *testing.T) {
	env, stdout, stderr := taskEnv(t)
	if err := os.MkdirAll(filepath.Dir(env.Paths.Worktrees), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(env.Paths.Worktrees, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}

	code := List(context.Background(), env, nil)
	if code != ExitFailure {
		t.Fatalf("exit = %d, want %d", code, ExitFailure)
	}
	if !strings.Contains(stdout.String(), "WORKTREE") {
		t.Errorf("stdout does not contain the table header:\n%s", stdout.String())
	}
	if stderr.Len() == 0 {
		t.Error("stderr is empty, want the reconcile warning")
	}
	if strings.Contains(stdout.String(), "bosun ls:") {
		t.Errorf("stdout contains the warning, want it on stderr only:\n%s", stdout.String())
	}
	if strings.Contains(stderr.String(), "WORKTREE") {
		t.Errorf("stderr contains table content, want it on stdout only:\n%s", stderr.String())
	}
}

// Status sort puts waiting first, calling sortByStatus directly since Reconcile here
// has no tmux to reach waiting.
func TestListSortStatusOrdersWaitingFirst(t *testing.T) {
	tasks := []task.Task{
		{Slug: "z-exited", Status: task.StatusExited},
		{Slug: "a-running", Status: task.StatusRunning},
		{Slug: "m-waiting", Status: task.StatusWaiting},
		{Slug: "b-idle", Status: task.StatusIdle},
	}
	sortByStatus(tasks)
	if tasks[0].Slug != "m-waiting" {
		t.Fatalf("first task = %q, want the waiting task first; order = %v", tasks[0].Slug, sluglist(tasks))
	}
	for i := 1; i < len(tasks); i++ {
		if render.StatusRank(tasks[i-1].Status) > render.StatusRank(tasks[i].Status) {
			t.Errorf("tasks not sorted by status priority: %v", sluglist(tasks))
		}
	}
}

func sluglist(tasks []task.Task) []string {
	out := make([]string, len(tasks))
	for i, t := range tasks {
		out[i] = t.Slug
	}
	return out
}

// writeListTask writes a metadata-only task, with no repos or session.
func writeListTask(t *testing.T, env Env, slug string, mutate func(*task.File)) {
	t.Helper()
	dir := filepath.Join(env.Paths.Worktrees, slug)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	f := &task.File{Slug: slug, Base: "main", Agent: "test"}
	if mutate != nil {
		mutate(f)
	}
	if err := f.Write(dir); err != nil {
		t.Fatal(err)
	}
}

// breakTaskFile makes a task's metadata unreadable, which Reconcile reads as broken.
func breakTaskFile(t *testing.T, env Env, slug string) {
	t.Helper()
	path := filepath.Join(env.Paths.Worktrees, slug, task.FileName)
	if err := os.WriteFile(path, []byte("not json\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// listRows runs `bosun ls --json` and decodes the rows in output order.
func listRows(t *testing.T, env Env, stdout, stderr *bytes.Buffer, args ...string) []render.TaskDTO {
	t.Helper()
	if code := List(context.Background(), env, append([]string{"--json"}, args...)); code != ExitOK {
		t.Fatalf("ls --json %v exit = %d, want %d\nstderr: %s", args, code, ExitOK, stderr)
	}
	var rows []render.TaskDTO
	if err := json.Unmarshal(stdout.Bytes(), &rows); err != nil {
		t.Fatalf("stdout is not valid JSON: %v\n%s", err, stdout.String())
	}
	return rows
}

// --sort default and name order rows by slug, and status reorders them.
func TestListSortFlagOrdersRows(t *testing.T) {
	env, stdout, stderr := taskEnv(t)
	stoppedAt := time.Now()
	writeListTask(t, env, "a-exited", nil)
	writeListTask(t, env, "m-stopped", func(f *task.File) { f.StoppedAt = &stoppedAt })
	writeListTask(t, env, "z-broken", nil)
	breakTaskFile(t, env, "z-broken")

	// Without these, an order that merely looks sorted would pass.
	wantStatus := map[string]string{"a-exited": "exited", "m-stopped": "stopped", "z-broken": "broken"}
	gotStatus := map[string]string{}
	for _, r := range listRows(t, env, stdout, stderr) {
		gotStatus[r.Slug] = r.Status
	}
	if !maps.Equal(gotStatus, wantStatus) {
		t.Fatalf("statuses = %v, want %v", gotStatus, wantStatus)
	}

	bySlug := []string{"a-exited", "m-stopped", "z-broken"}
	byStatus := []string{"m-stopped", "a-exited", "z-broken"} // render.StatusOrder
	for _, tc := range []struct {
		name string
		args []string
		want []string
	}{
		{"default", nil, bySlug},
		{"sort name", []string{"--sort", "name"}, bySlug},
		{"sort status", []string{"--sort", "status"}, byStatus},
		{"sort=status", []string{"--sort=status"}, byStatus},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stdout.Reset()
			stderr.Reset()
			var got []string
			for _, r := range listRows(t, env, stdout, stderr, tc.args...) {
				got = append(got, r.Slug)
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("ls %v order = %v, want %v", tc.args, got, tc.want)
			}
		})
	}
}

// --sort rejects an unknown value and a missing one.
func TestListSortRejectsAnUnknownValue(t *testing.T) {
	env, stdout, stderr := taskEnv(t)
	writeListTask(t, env, "email", nil)

	for _, args := range [][]string{{"--sort", "garbage"}, {"--sort=garbage"}, {"--sort"}} {
		stdout.Reset()
		stderr.Reset()
		if code := List(context.Background(), env, args); code != ExitUsage {
			t.Errorf("ls %v exit = %d, want %d\nstderr: %s", args, code, ExitUsage, stderr)
		}
		if stdout.Len() != 0 {
			t.Errorf("ls %v stdout = %q, want nothing printed for a usage error", args, stdout.String())
		}
		if !strings.Contains(stderr.String(), "--sort") {
			t.Errorf("ls %v stderr = %q, want the flag named", args, stderr.String())
		}
	}
}

// NoColor removes escapes a terminal stdout would carry. run strips --no-color
// from ls's own args, so only the global form reaches List.
func TestListColorSwitchesOff(t *testing.T) {
	env, stdout, stderr := taskEnv(t)
	writeListTask(t, env, "email", nil)
	env.StdoutTTY = true

	for _, tc := range []struct {
		name      string
		global    bool
		wantColor bool
	}{
		{name: "terminal stdout", wantColor: true},
		{name: "global --no-color", global: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stdout.Reset()
			stderr.Reset()
			run := env
			run.NoColor = tc.global
			if code := List(context.Background(), run, nil); code != ExitOK {
				t.Fatalf("exit = %d, want %d\nstderr: %s", code, ExitOK, stderr)
			}
			if got := strings.ContainsRune(stdout.String(), '\x1b'); got != tc.wantColor {
				t.Errorf("escape bytes present = %v, want %v:\n%q", got, tc.wantColor, stdout.String())
			}
		})
	}
}

func TestDiffEmptyDiffSaysSo(t *testing.T) {
	env, stdout, stderr := taskEnv(t)
	createTask(t, env, "email")

	// A PAGER that fails loudly, proving the empty diff never selects a pager.
	t.Setenv("PAGER", "")

	code := Diff(context.Background(), env, []string{"email"})
	if code != ExitOK {
		t.Fatalf("exit = %d, want 0\nstderr: %s", code, stderr)
	}
	if !strings.Contains(stdout.String(), "no changes") {
		t.Errorf("stdout = %q, want a message saying the diff is empty", stdout.String())
	}
}

func TestRemoveBlockedExitsRefused(t *testing.T) {
	env, _, stderr := taskEnv(t)
	f := createTask(t, env, "email")

	ref, ok := f.Repo("backend")
	if !ok {
		t.Fatal("fixture task has no backend repo")
	}
	if err := os.WriteFile(filepath.Join(ref.Worktree, "dirty.txt"), []byte("uncommitted\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	code := Remove(context.Background(), env, []string{"email"})
	if code != ExitRefused {
		t.Fatalf("exit = %d, want %d\nstderr: %s", code, ExitRefused, stderr)
	}
	if !strings.Contains(stderr.String(), "backend") {
		t.Errorf("stderr does not name the blocking repo:\n%s", stderr.String())
	}
}

func TestNewInvalidSlugExitsUsage(t *testing.T) {
	env, _, stderr := taskEnv(t)

	code := New(context.Background(), env, []string{"app", "Not A Valid Slug"})
	if code != ExitUsage {
		t.Fatalf("exit = %d, want %d: a malformed slug is a typo, not a precondition a retry could satisfy\nstderr: %s",
			code, ExitUsage, stderr)
	}
}

// bosun new exits 5 when the derived branch is checked out elsewhere.
func TestNewBranchAlreadyCheckedOutExitsPrecondition(t *testing.T) {
	env, _, stderr := taskEnv(t)
	backendPath := env.Cfg.Repos[0].Path
	testutil.RunGit(t, backendPath, "branch", "you/email")
	other := filepath.Join(t.TempDir(), "elsewhere")
	testutil.RunGit(t, backendPath, "worktree", "add", other, "you/email")

	code := New(context.Background(), env, []string{"app", "email"})
	if code != ExitPrecondFail {
		t.Fatalf("exit = %d, want %d\nstderr: %s", code, ExitPrecondFail, stderr)
	}
	if !strings.Contains(stderr.String(), "checked out") {
		t.Errorf("stderr does not name the collision:\n%s", stderr.String())
	}
}

// bosun new refuses a slug whose session is already running a foreign process.
func TestNewRefusesALeftoverSession(t *testing.T) {
	env, stdout, stderr := taskEnv(t)
	c := newSessionTmuxClient(t)
	env.Tmux = c
	leftover, err := c.NewSession(context.Background(), tmux.NewSessionOptions{
		Name: task.SessionName("t2"), Dir: t.TempDir(), Argv: []string{"cat"}, Width: 80, Height: 24,
	})
	if err != nil {
		t.Fatal(err)
	}

	code := New(context.Background(), env, []string{"app", "t2"})
	if code != ExitPrecondFail {
		t.Fatalf("exit = %d, want %d\nstderr: %s", code, ExitPrecondFail, stderr)
	}
	if _, err := os.Stat(filepath.Join(env.Paths.Worktrees, "t2")); !os.IsNotExist(err) {
		t.Error("task directory exists, want nothing created")
	}
	if stdout.Len() != 0 {
		t.Errorf("stdout = %q, want no confirmation", stdout.String())
	}
	if _, dead, err := c.PaneStatus(context.Background(), leftover); err != nil || dead {
		t.Errorf("leftover session's pane dead = %v, %v, want it left alone", dead, err)
	}
}

// failingNewSession answers as a sessionless tmux server that refuses to create one.
func failingNewSession(_ context.Context, _, _ string, args ...string) ([]byte, error) {
	for _, a := range args {
		if a == "new-session" {
			return nil, &xexec.ExitError{Cmd: "tmux", Code: 1, Stderr: "boom"}
		}
	}
	return nil, &xexec.ExitError{Cmd: "tmux", Code: 1, Stderr: "no server running on /tmp/bosun-test"}
}

// bosun new exits non-zero when the agent fails to start, keeping the task.
func TestNewExitsNonZeroWhenTheAgentFailsToStart(t *testing.T) {
	env, stdout, stderr := taskEnv(t)
	env.Tmux = tmux.Client{Socket: "unused", ConfPath: "/dev/null", Runner: failingNewSession}
	env.Self = "/bin/true"

	code := New(context.Background(), env, []string{"app", "email", "--no-setup"})
	if code != ExitFailure {
		t.Fatalf("exit = %d, want %d\nstderr: %s", code, ExitFailure, stderr)
	}
	if _, err := task.Read(filepath.Join(env.Paths.Worktrees, "email")); err != nil {
		t.Errorf("task not kept after the launch failure: %v", err)
	}
	if stdout.Len() != 0 {
		t.Errorf("stdout = %q, want no \"created\" line for an agent that never started", stdout.String())
	}
	if !strings.Contains(stderr.String(), "bosun restart email") {
		t.Errorf("stderr = %q, want it to say the task is kept and how to recover", stderr.String())
	}
}

// bosun new without tmux exits tool-missing and creates nothing.
func TestNewWithoutTmuxIsToolMissing(t *testing.T) {
	env, _, stderr := taskEnv(t)
	env.Tmux = tmux.Client{Socket: "unused", ConfPath: "/dev/null", Runner: func(context.Context, string, string, ...string) ([]byte, error) {
		return nil, fmt.Errorf("tmux: %w", &exec.Error{Name: "tmux", Err: exec.ErrNotFound})
	}}

	if code := New(context.Background(), env, []string{"app", "email"}); code != ExitToolMissing {
		t.Fatalf("exit = %d, want %d\nstderr: %s", code, ExitToolMissing, stderr)
	}
	if _, err := os.Stat(filepath.Join(env.Paths.Worktrees, "email")); !os.IsNotExist(err) {
		t.Error("task directory exists, want nothing created")
	}
}

// bosun rm names branches that survived --delete-branch on stdout.
func TestRemoveReportsKeptBranchesInStdout(t *testing.T) {
	env, stdout, stderr := taskEnv(t)
	backendPath := env.Cfg.Repos[0].Path
	testutil.RunGit(t, backendPath, "checkout", "-b", "existing-feature")
	testutil.RunGit(t, backendPath, "checkout", "main")

	if _, err := task.Create(context.Background(), env.Deps(), task.CreateRequest{
		Workspace: "app", Slug: "email", Branch: "existing-feature", SkipSetup: true,
	}); err != nil {
		t.Fatal(err)
	}

	code := Remove(context.Background(), env, []string{"email", "--force", "--delete-branch"})
	if code != ExitOK {
		t.Fatalf("exit = %d, want %d\nstderr: %s", code, ExitOK, stderr)
	}
	if !strings.Contains(stdout.String(), "kept branch in backend") {
		t.Errorf("stdout does not report the kept branch:\n%s", stdout.String())
	}
}

// A slug like "../../victimdir" is a usage error before any path is built, so rm
// never escapes the root.
func TestTaskCommandsRejectAPathEscapingSlug(t *testing.T) {
	env, stdout, stderr := taskEnv(t)
	createTask(t, env, "email")

	victim := filepath.Join(filepath.Dir(env.Paths.Worktrees), "victimdir")
	if err := os.MkdirAll(victim, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(victim, "NOTES.md"), []byte("precious\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := (&task.File{Slug: "victim", Base: "main"}).Write(victim); err != nil {
		t.Fatal(err)
	}

	const escape = "../victimdir"
	commands := map[string]func() int{
		"rm":      func() int { return Remove(context.Background(), env, []string{escape, "--force"}) },
		"path":    func() int { return Path(context.Background(), env, []string{escape}) },
		"diff":    func() int { return Diff(context.Background(), env, []string{escape, "--stat"}) },
		"setup":   func() int { return Setup(context.Background(), env, []string{escape}) },
		"stop":    func() int { return Stop(context.Background(), env, []string{escape}) },
		"restart": func() int { return Restart(context.Background(), env, []string{escape, "--yes"}) },
	}
	for name, run := range commands {
		stdout.Reset()
		stderr.Reset()
		if code := run(); code != ExitUsage {
			t.Errorf("%s exit = %d, want %d\nstdout: %s\nstderr: %s", name, code, ExitUsage, stdout, stderr)
		}
		if strings.Contains(stdout.String(), "victimdir") {
			t.Errorf("%s acted on the escaping slug: %q", name, stdout.String())
		}
	}
	if _, err := os.Stat(filepath.Join(victim, "NOTES.md")); err != nil {
		t.Fatalf("a directory outside the worktree root was deleted: %v", err)
	}
}

// task.Remove's non-fatal failures reach the command's stderr.
func TestRemovePrintsWarningsToStderr(t *testing.T) {
	env, stdout, stderr := taskEnv(t)
	createTask(t, env, "email")

	real := env.Runner
	env.Runner = func(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
		if name == "git" && len(args) >= 2 && args[0] == "branch" && args[1] == "-D" {
			return nil, fmt.Errorf("simulated branch delete failure")
		}
		return real(ctx, dir, name, args...)
	}

	if code := Remove(context.Background(), env, []string{"email", "--delete-branch"}); code != ExitOK {
		t.Fatalf("exit = %d, want 0\nstderr: %s", code, stderr)
	}
	if !strings.Contains(stderr.String(), "simulated branch delete failure") {
		t.Errorf("stderr = %q, want the branch delete failure reported", stderr.String())
	}
	if !strings.Contains(stdout.String(), "removed email") {
		t.Errorf("stdout = %q, want the removal still reported as done", stdout.String())
	}
}

// A task with unparseable task.json can be removed.
func TestRemoveBrokenTaskExitsOK(t *testing.T) {
	env, stdout, stderr := taskEnv(t)
	createTask(t, env, "email")
	dir := filepath.Join(env.Paths.Worktrees, "email")
	if err := os.WriteFile(filepath.Join(dir, task.FileName), []byte("not json\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if code := Remove(context.Background(), env, []string{"email"}); code != ExitOK {
		t.Fatalf("exit = %d, want 0\nstderr: %s", code, stderr)
	}
	if !strings.Contains(stdout.String(), "2 worktree(s)") {
		t.Errorf("stdout = %q, want both discovered worktrees removed", stdout.String())
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Error("the broken task's directory survived")
	}
}

// Unowned files refuse removal like dirty work, with the same --force advice.
func TestRemoveUnownedFilesExitsRefused(t *testing.T) {
	env, _, stderr := taskEnv(t)
	createTask(t, env, "email")
	notes := filepath.Join(env.Paths.Worktrees, "email", "NOTES.md")
	if err := os.WriteFile(notes, []byte("my notes\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if code := Remove(context.Background(), env, []string{"email"}); code != ExitRefused {
		t.Fatalf("exit = %d, want %d\nstderr: %s", code, ExitRefused, stderr)
	}
	if !strings.Contains(stderr.String(), "NOTES.md") || !strings.Contains(stderr.String(), "--force") {
		t.Errorf("stderr = %q, want it to name the file and the flag", stderr.String())
	}
	if _, err := os.Stat(notes); err != nil {
		t.Errorf("NOTES.md was deleted by a refused removal: %v", err)
	}
}

// A repo source that moved, so its status cannot be read, still refuses removal with
// the --force hint.
func TestRemoveExitsRefusedWhenStatusCannotBeRead(t *testing.T) {
	env, _, stderr := taskEnv(t)
	f := createTask(t, env, "email")
	ref, ok := f.Repo("backend")
	if !ok {
		t.Fatal("fixture task has no backend repo")
	}
	source := env.Cfg.Repos[0].Path
	if err := os.Rename(source, source+"-moved"); err != nil {
		t.Fatal(err)
	}

	code := Remove(context.Background(), env, []string{"email"})
	if code != ExitRefused {
		t.Fatalf("exit = %d, want %d\nstderr: %s", code, ExitRefused, stderr)
	}
	if !strings.Contains(stderr.String(), "retry with --force") {
		t.Errorf("stderr = %q, want the --force hint", stderr.String())
	}
	if _, err := os.Stat(ref.Worktree); err != nil {
		t.Errorf("the worktree was removed without --force: %v", err)
	}
}

// A deleted base reads as unknown in both the GIT cell and JSON.
func TestListShowsUnknownForADeletedBase(t *testing.T) {
	env, stdout, stderr := taskEnv(t)
	createTask(t, env, "email")
	for _, r := range env.Cfg.Repos {
		testutil.RunGit(t, r.Path, "branch", "-m", "main", "trunk")
	}

	if code := List(context.Background(), env, nil); code != ExitOK {
		t.Fatalf("exit = %d, want 0\nstderr: %s", code, stderr)
	}
	row := strings.Split(stdout.String(), "\n")[1]
	if strings.Contains(row, "clean") {
		t.Errorf("ls row claims clean for a task whose base is gone:\n%s", row)
	}
	if !strings.Contains(row, "?") {
		t.Errorf("ls row does not show the unknown marker:\n%s", row)
	}

	stdout.Reset()
	if code := List(context.Background(), env, []string{"--json"}); code != ExitOK {
		t.Fatalf("exit = %d, want 0\nstderr: %s", code, stderr)
	}
	var dtos []render.TaskDTO
	if err := json.Unmarshal(stdout.Bytes(), &dtos); err != nil {
		t.Fatal(err)
	}
	if len(dtos) != 1 {
		t.Fatalf("tasks = %d, want 1", len(dtos))
	}
	if !dtos[0].Git.Unknown || dtos[0].Git.Clean {
		t.Errorf("top-level git = %+v, want unknown and not clean", dtos[0].Git)
	}
	for _, r := range dtos[0].Repos {
		if !r.Git.Unknown || r.Git.Clean {
			t.Errorf("repo %s git = %+v, want unknown and not clean", r.Name, r.Git)
		}
	}
}

// The pager runs through a shell, since $PAGER is a command line like "less -R", not
// a program name.
func TestChoosePagerRunsPagerThroughAShell(t *testing.T) {
	noLess := func(string) (string, error) { return "", os.ErrNotExist }

	p := ChoosePager(func(string) string { return "less -R" }, noLess)
	if len(p.Argv) != 3 || p.Argv[0] != "sh" || p.Argv[1] != "-c" || p.Argv[2] != "less -R" {
		t.Errorf("Argv = %q, want sh -c with the whole value", p.Argv)
	}
	if p.Display != "less -R" {
		t.Errorf("Display = %q, want the pager as the user wrote it", p.Display)
	}

	// An unset or blank value falls back to less -R, run directly.
	withLess := func(string) (string, error) { return "/usr/bin/less", nil }
	p = ChoosePager(func(string) string { return "   " }, withLess)
	if len(p.Argv) != 2 || p.Argv[0] != "less" {
		t.Errorf("Argv = %q, want the less -R fallback", p.Argv)
	}
	if p := ChoosePager(func(string) string { return "" }, noLess); len(p.Argv) != 0 {
		t.Errorf("Argv = %q, want none when there is no pager at all", p.Argv)
	}
}

// A $PAGER with arguments receives the diff.
func TestDiffRunsAPagerCarryingArguments(t *testing.T) {
	env, _, stderr := taskEnv(t)
	f := createTask(t, env, "email")
	ref, ok := f.Repo("backend")
	if !ok {
		t.Fatal("fixture task has no backend repo")
	}
	if err := os.WriteFile(filepath.Join(ref.Worktree, "README.md"), []byte("hi there\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	captured := filepath.Join(t.TempDir(), "paged.txt")
	t.Setenv("PAGER", "cat > "+captured)

	if code := Diff(context.Background(), env, []string{"email"}); code != ExitOK {
		t.Fatalf("exit = %d, want 0\nstderr: %s", code, stderr)
	}
	paged, err := os.ReadFile(captured)
	if err != nil {
		t.Fatalf("the pager never ran: %v\nstderr: %s", err, stderr)
	}
	if !strings.Contains(string(paged), "README.md") {
		t.Errorf("pager received %q, want the diff itself", paged)
	}
}

// bosun diff compares the working tree to the merge base, like the dashboard.
func TestDiffIncludesUncommittedWork(t *testing.T) {
	env, stdout, stderr := taskEnv(t)
	f := createTask(t, env, "email")
	ref, ok := f.Repo("backend")
	if !ok {
		t.Fatal("fixture task has no backend repo")
	}
	if err := os.WriteFile(filepath.Join(ref.Worktree, "README.md"), []byte("hi there\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PAGER", "")

	if code := Diff(context.Background(), env, []string{"email", "--stat"}); code != ExitOK {
		t.Fatalf("exit = %d, want 0\nstderr: %s", code, stderr)
	}
	out := stdout.String()
	if strings.Contains(out, "no changes") {
		t.Errorf("stdout = %q, want the uncommitted edit reported", out)
	}
	if !strings.Contains(out, "README.md") || !strings.Contains(out, "backend") {
		t.Errorf("stdout = %q, want it to name the repo and the changed file", out)
	}
}

// New base commits are not shown as the task deleting them.
func TestDiffAgainstAMovedBaseReportsNothing(t *testing.T) {
	env, stdout, stderr := taskEnv(t)
	createTask(t, env, "email")

	backend, ok := env.Cfg.Repo("backend")
	if !ok {
		t.Fatal("fixture config has no backend repo")
	}
	if err := os.WriteFile(filepath.Join(backend.Path, "shipped.txt"), []byte("elsewhere\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	testutil.RunGit(t, backend.Path, "add", "-A")
	testutil.RunGit(t, backend.Path, "commit", "-m", "someone else's work")
	t.Setenv("PAGER", "")

	if code := Diff(context.Background(), env, []string{"email", "--stat"}); code != ExitOK {
		t.Fatalf("exit = %d, want 0\nstderr: %s", code, stderr)
	}
	if !strings.Contains(stdout.String(), "no changes") {
		t.Errorf("stdout = %q, want no changes: the base moving on is not this task's deletion", stdout.String())
	}
}

// Diff stats fan out at diffStatConcurrency past a barrier a serial loop never
// fills, keeping repo order and isolating failures.
func TestDiffStatsRunsReposConcurrently(t *testing.T) {
	arrived := make(chan struct{}, diffStatConcurrency)
	release := make(chan struct{})
	var once sync.Once
	releaseAll := func() { once.Do(func() { close(release) }) }

	runner := func(_ context.Context, dir, _ string, _ ...string) ([]byte, error) {
		arrived <- struct{}{}
		<-release
		if dir == "/repo/1" {
			return nil, &xexec.ExitError{Cmd: "git diff", Code: 128, Stderr: "fatal: bad object"}
		}
		return []byte(" " + dir + " | 1 +\n 1 file changed, 1 insertion(+)\n"), nil
	}
	repos := make([]task.RepoRef, diffStatConcurrency)
	for i := range repos {
		repos[i] = task.RepoRef{Name: fmt.Sprint(i), Worktree: fmt.Sprintf("/repo/%d", i)}
	}

	var got []RepoDiffStat
	done := make(chan struct{})
	go func() {
		defer close(done)
		got = DiffStats(context.Background(), runner, repos, "main")
	}()
	defer func() { releaseAll(); <-done }()

	for n := range diffStatConcurrency {
		select {
		case <-arrived:
		case <-time.After(10 * time.Second):
			t.Fatalf("%d of %d repos were in flight at once, want the whole fan-out", n, diffStatConcurrency)
		}
	}
	releaseAll()
	<-done

	if len(got) != len(repos) {
		t.Fatalf("got %d results, want %d", len(got), len(repos))
	}
	for i, r := range got {
		if i == 1 {
			if r.Err == nil || !strings.Contains(r.Err.Error(), "bad object") {
				t.Errorf("repo 1 err = %v, want its own git failure", r.Err)
			}
			continue
		}
		if r.Err != nil {
			t.Errorf("repo %d err = %v, want none since only repo 1 failed", i, r.Err)
		}
		if want := fmt.Sprintf("/repo/%d", i); !strings.Contains(r.Stat, want) || r.Insertions != 1 {
			t.Errorf("repo %d = %+v, want the stat of %s", i, r, want)
		}
	}
}

// The pager command gets its argv, and the text on stdin.
func TestPagerCommandBuildsArgvAndStdin(t *testing.T) {
	pager := Pager{Argv: []string{"less", "-R"}, Display: "less -R"}
	run := PagerCommand(context.Background(), pager, "diff body\n", func(string) string { return "" })

	if want := []string{"less", "-R"}; !slices.Equal(run.Args, want) {
		t.Errorf("argv = %q, want %q", run.Args, want)
	}
	got, err := io.ReadAll(run.Stdin)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "diff body\n" {
		t.Errorf("stdin = %q, want %q", got, "diff body\n")
	}
}

// LESS=R and LV=-c are set only when unset, so less or lv shows color.
func TestPagerCommandSetsLessAndLvOnlyWhenUnset(t *testing.T) {
	pager := Pager{Argv: []string{"sh", "-c", "less"}, Display: "less"}
	for _, c := range []struct {
		name  string
		env   map[string]string
		added []string
	}{
		{"neither set", nil, []string{"LESS=R", "LV=-c"}},
		{"only LESS set", map[string]string{"LESS": "FRX"}, []string{"LV=-c"}},
		{"only LV set", map[string]string{"LV": "-x"}, []string{"LESS=R"}},
		{"both set", map[string]string{"LESS": "FRX", "LV": "-x"}, nil},
	} {
		run := PagerCommand(context.Background(), pager, "", func(name string) string { return c.env[name] })
		if c.added == nil {
			if run.Env != nil {
				t.Errorf("%s: env = %q, want it inherited unchanged", c.name, run.Env)
			}
			continue
		}
		if n := len(run.Env) - len(c.added); n < 0 || !slices.Equal(run.Env[n:], c.added) {
			t.Errorf("%s: env ends %q, want it to end with %q", c.name, run.Env[max(n, 0):], c.added)
		}
	}
}
