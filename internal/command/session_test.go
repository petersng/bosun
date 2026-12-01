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
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/petersng/bosun/internal/config"
	"github.com/petersng/bosun/internal/events"
	"github.com/petersng/bosun/internal/notify"
	"github.com/petersng/bosun/internal/paths"
	"github.com/petersng/bosun/internal/task"
	"github.com/petersng/bosun/internal/testutil"
	"github.com/petersng/bosun/internal/tmux"
	"github.com/petersng/bosun/internal/xexec"
)

// newSessionTmuxClient returns a client on a private socket whose conf keeps
// remain-on-exit on, as in production, so exited panes stay observable.
func newSessionTmuxClient(t *testing.T) tmux.Client {
	t.Helper()
	socket, runner := testutil.NewTmuxSocket(t)
	c := tmux.Client{Socket: socket, ConfPath: filepath.Join(t.TempDir(), "tmux.conf"), Runner: runner}
	userConfPath := filepath.Join(t.TempDir(), "user.conf") // deliberately absent
	if err := tmux.EnsureConf(context.Background(), c, c.ConfPath, tmux.ConfOptions{DetachKey: []string{"C-]"}, TerminalKey: []string{"C-\\"}, UserConfPath: userConfPath}); err != nil {
		t.Fatalf("EnsureConf: %v", err)
	}
	return c
}

// sessionEnv builds an Env with a real tmux client on a private socket and a
// "fake" agent whose waiting pattern a test triggers by writing to a pane.
func sessionEnv(t *testing.T) (env Env, stdout, stderr *bytes.Buffer, c tmux.Client) {
	t.Helper()
	c = newSessionTmuxClient(t)
	root := t.TempDir()
	cfg := &config.Config{
		DetachKey: config.TmuxKeys{"C-]"},
		Agents: map[string]config.Agent{
			"fake": {Cmd: "true", PromptMode: "send_keys", WaitingPatterns: []string{"WAITING_MARKER"}},
		},
	}
	stdout, stderr = &bytes.Buffer{}, &bytes.Buffer{}
	env = Env{
		Paths:  paths.Paths{Worktrees: filepath.Join(root, "worktrees")},
		Cfg:    cfg,
		Stdout: stdout,
		Stderr: stderr,
		LookPath: func(name string) (string, error) {
			return "/usr/bin/" + name, nil
		},
		Now:    time.Now,
		Runner: testutil.GitRunner(),
		Events: events.New(filepath.Join(root, "events.jsonl"), 1<<20, time.Now),
		Tmux:   c,
		// This test binary as Self would run the whole suite inside the pane.
		Self: writeScript(t, t.TempDir(), "fake-bosun", "#!/bin/sh\nexec cat\n"),
	}
	return env, stdout, stderr, c
}

// writeSessionTask writes f as a task directory under env.Paths.Worktrees. A
// repo with no recorded source gets a plain directory, so the staleness check
// never reads the repository this test binary runs in.
func writeSessionTask(t *testing.T, env Env, f *task.File) string {
	t.Helper()
	for i := range f.Repos {
		if f.Repos[i].Source == "" {
			f.Repos[i].Source = t.TempDir()
		}
	}
	dir := filepath.Join(env.Paths.Worktrees, f.Slug)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := f.Write(dir); err != nil {
		t.Fatal(err)
	}
	return dir
}

// waitForPaneText polls target's screen until it contains substr, since a new
// pane draws its first output on its own schedule.
func waitForPaneText(t *testing.T, c tmux.Client, target, substr string, timeout time.Duration) {
	t.Helper()
	testutil.WaitUntil(t, timeout, fmt.Sprintf("capture on %s never contained %q", target, substr), func() bool {
		lines, err := c.Capture(context.Background(), target, false)
		return err == nil && strings.Contains(strings.Join(lines, "\n"), substr)
	})
}

// startSession starts a detached session running cat, standing in for a task.
func startSession(t *testing.T, c tmux.Client, name string) {
	t.Helper()
	if _, err := c.NewSession(context.Background(), tmux.NewSessionOptions{
		Name: name, Dir: t.TempDir(), Argv: []string{"cat"}, Width: 80, Height: 24,
	}); err != nil {
		t.Fatal(err)
	}
}

// errExecCaptured makes a captured exec return to the test.
var errExecCaptured = errors.New("exec captured by the test")

// captureExec swaps execve for a recorder and returns a reader for the last
// attempted argv, nil when none.
func captureExec(t *testing.T) func() []string {
	t.Helper()
	var got []string
	orig := execve
	execve = func(_ string, a []string, _ []string) error {
		got = a
		return errExecCaptured
	}
	t.Cleanup(func() { execve = orig })
	return func() []string { return got }
}

func TestAttachPlanBuildsTmuxArgv(t *testing.T) {
	argv := AttachPlan("bosun", "bosun/my-task")
	if got, want := strings.Join(argv, " "), "tmux -L bosun attach -t =bosun/my-task"; got != want {
		t.Errorf("argv = %q, want %q", got, want)
	}
}

// bosun shell's tmux argv opens the shell session in the given worktree.
func TestShellPlanOpensTheShellSessionInItsWorktree(t *testing.T) {
	got := ShellPlan("bosun", "bosun/my-task/shell", "/work/my task")
	want := append([]string{"tmux", "-L", "bosun"}, tmux.ShellSessionArgs("bosun/my-task/shell", "/work/my task")...)
	if !slices.Equal(got, want) {
		t.Errorf("argv = %q, want %q", got, want)
	}
}

// The exit hints and nested refusal name the configured keys, with and without a
// terminal key, which config clears when it collides with detach_key.
func TestHintsAndTheNestedRefusalNameTheConfiguredKeys(t *testing.T) {
	for _, tc := range []struct {
		name                   string
		detachKey, terminalKey config.TmuxKeys
		attach, shell, nested  string
	}{
		{
			name: "default keys", detachKey: config.TmuxKeys{"C-]"}, terminalKey: config.TmuxKeys{`C-\`},
			attach: `C-] returns to bosun, C-\ opens a shell`,
			shell:  `C-\ or C-] returns to bosun`,
			nested: `already inside bosun's tmux; leave with C-\ or C-] first`,
		},
		{
			name: "no terminal key", detachKey: config.TmuxKeys{"C-]"},
			attach: "C-] returns to bosun",
			shell:  "C-] returns to bosun",
			nested: "already inside bosun's tmux; leave with C-] first",
		},
		{
			name: "configured keys", detachKey: config.TmuxKeys{"F12"}, terminalKey: config.TmuxKeys{"M-t"},
			attach: "F12 returns to bosun, M-t opens a shell",
			shell:  "M-t or F12 returns to bosun",
			nested: "already inside bosun's tmux; leave with M-t or F12 first",
		},
		{
			name: "two detach keys", detachKey: config.TmuxKeys{"C-]", "M-q"}, terminalKey: config.TmuxKeys{`C-\`},
			attach: `C-] or M-q returns to bosun, C-\ opens a shell`,
			shell:  `C-\ or C-] or M-q returns to bosun`,
			nested: `already inside bosun's tmux; leave with C-\ or C-] or M-q first`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &config.Config{DetachKey: tc.detachKey, TerminalKey: tc.terminalKey}
			if got := AttachHint(cfg); got != tc.attach {
				t.Errorf("AttachHint = %q, want %q", got, tc.attach)
			}
			if got := ShellHint(cfg); got != tc.shell {
				t.Errorf("ShellHint = %q, want %q", got, tc.shell)
			}
			if got := NestedRefusal(cfg).Error(); got != tc.nested {
				t.Errorf("NestedRefusal = %q, want %q", got, tc.nested)
			}
		})
	}
}

// The hint rides in the attach argv, so it shows on the attaching client.
func TestAttachExecsTheAttachPlanWithItsHint(t *testing.T) {
	env, _, stderr, c := sessionEnv(t)
	env.Cfg.TerminalKey = config.TmuxKeys{`C-\`}
	writeSessionTask(t, env, &task.File{Slug: "email", Agent: "fake", Primary: "repo",
		Repos: []task.RepoRef{{Name: "repo", Worktree: t.TempDir()}}})
	startSession(t, c, task.SessionName("email"))
	execed := captureExec(t)

	if code := Attach(context.Background(), env, []string{"email"}); code != ExitFailure {
		t.Fatalf("exit = %d, want %d from the captured exec\nstderr: %s", code, ExitFailure, stderr)
	}
	want := tmux.WithHint(AttachPlan(c.Socket, "bosun/email"), `C-] returns to bosun, C-\ opens a shell`)
	if got := execed(); !slices.Equal(got, want) {
		t.Errorf("exec argv = %q, want %q", got, want)
	}
}

// bosun attach refuses a prefix sibling that tmux's prefix fallback would resolve,
// like api to api-v2. LookPath fails so a regression returns, not execs.
func TestAttachRefusesAPrefixSibling(t *testing.T) {
	env, _, stderr, c := sessionEnv(t)
	env.LookPath = func(string) (string, error) { return "", os.ErrNotExist }
	for _, slug := range []string{"api", "api-v2"} {
		writeSessionTask(t, env, &task.File{Slug: slug, Agent: "fake", Primary: "repo",
			Repos: []task.RepoRef{{Name: "repo", Worktree: t.TempDir()}}})
	}
	if _, err := c.NewSession(context.Background(), tmux.NewSessionOptions{
		Name: task.SessionName("api-v2"), Dir: t.TempDir(), Argv: []string{"cat"}, Width: 80, Height: 24,
	}); err != nil {
		t.Fatal(err)
	}

	if code := Attach(context.Background(), env, []string{"api"}); code != ExitPrecondFail {
		t.Fatalf("exit = %d, want %d: api has no session of its own\nstderr: %s", code, ExitPrecondFail, stderr)
	}
}

// A failed pane snapshot does not stop an attach, but is reported.
func TestAttachReportsAFailedPaneSnapshot(t *testing.T) {
	env, _, stderr, _ := sessionEnv(t)
	writeSessionTask(t, env, &task.File{Slug: "email", Agent: "fake", Primary: "repo",
		Repos: []task.RepoRef{{Name: "repo", Worktree: t.TempDir()}}})
	env.Tmux = tmux.Client{Socket: "s", Runner: func(_ context.Context, _, _ string, args ...string) ([]byte, error) {
		if slices.Contains(args, "list-panes") {
			return nil, &xexec.ExitError{Cmd: "tmux", Code: 1, Stderr: "lost server"}
		}
		return nil, nil
	}}
	execed := captureExec(t)

	if code := Attach(context.Background(), env, []string{"email"}); code != ExitFailure {
		t.Fatalf("exit = %d, want %d from the captured exec\nstderr: %s", code, ExitFailure, stderr)
	}
	if !strings.Contains(stderr.String(), "bosun attach: ") || !strings.Contains(stderr.String(), "lost server") {
		t.Errorf("stderr = %q, want the pane error reported", stderr.String())
	}
	if execed() == nil {
		t.Error("attach did not exec after a failed pane snapshot")
	}
}

// insideTmuxVar returns the $TMUX a pane of c's running server sees.
func insideTmuxVar(t *testing.T, c tmux.Client) string {
	t.Helper()
	out, err := exec.Command("tmux", "-L", c.Socket, "display", "-p", "#{socket_path}").Output()
	if err != nil {
		t.Fatalf("reading the socket path: %v", err)
	}
	return fmt.Sprintf("%s,%d,0", strings.TrimSpace(string(out)), os.Getpid())
}

// bosun attach refuses to nest inside bosun's server, but attaches under any other
// $TMUX.
func TestAttachRefusesInsideBosunsOwnTmux(t *testing.T) {
	env, stdout, stderr, c := sessionEnv(t)
	env.Cfg.TerminalKey = config.TmuxKeys{`C-\`}
	writeSessionTask(t, env, &task.File{Slug: "email", Agent: "fake", Primary: "repo",
		Repos: []task.RepoRef{{Name: "repo", Worktree: t.TempDir()}}})
	startSession(t, c, task.SessionName("email"))
	execed := captureExec(t)

	env.TmuxVar = insideTmuxVar(t, c)
	if code := Attach(context.Background(), env, []string{"email"}); code != ExitPrecondFail {
		t.Fatalf("exit = %d, want %d\nstderr: %s", code, ExitPrecondFail, stderr)
	}
	if want := "bosun attach: email: " + NestedRefusal(env.Cfg).Error(); !strings.Contains(stderr.String(), want) {
		t.Errorf("stderr = %q, want %q", stderr.String(), want)
	}
	if got := execed(); got != nil || stdout.Len() != 0 {
		t.Fatalf("exec argv = %q, stdout = %q, want nothing run or printed", got, stdout)
	}

	env.TmuxVar = filepath.Join(t.TempDir(), "other-server") + ",1,0"
	if code := Attach(context.Background(), env, []string{"email"}); code != ExitFailure {
		t.Fatalf("exit = %d, want %d from the captured exec\nstderr: %s", code, ExitFailure, stderr)
	}
	if execed() == nil {
		t.Error("attach never reached exec with $TMUX naming another server")
	}
}

// bosun shell needs exactly one task: no task, two, or a flag are usage errors.
func TestShellNeedsExactlyOneTask(t *testing.T) {
	env, _, stderr, _ := sessionEnv(t)
	for _, args := range [][]string{nil, {"a", "b"}, {"--force"}} {
		stderr.Reset()
		if code := Shell(context.Background(), env, args); code != ExitUsage {
			t.Errorf("Shell(%q) exit = %d, want %d\nstderr: %s", args, code, ExitUsage, stderr)
		}
	}
}

// An unknown task exits 4.
func TestShellUnknownTaskExitsNotFound(t *testing.T) {
	env, _, stderr, _ := sessionEnv(t)
	if code := Shell(context.Background(), env, []string{"nope"}); code != ExitNotFound {
		t.Fatalf("exit = %d, want %d\nstderr: %s", code, ExitNotFound, stderr)
	}
}

// bosun shell refuses a broken task, which names no worktree, and an orphan session,
// which is no task.
func TestShellRefusesABrokenTaskAndAnOrphanName(t *testing.T) {
	env, _, stderr, c := sessionEnv(t)
	broken := filepath.Join(env.Paths.Worktrees, "broken")
	if err := os.MkdirAll(broken, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(broken, task.FileName), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	startSession(t, c, task.SessionName("ghost"))
	execed := captureExec(t)

	for _, tc := range []struct {
		arg  string
		want int
	}{
		{"broken", ExitFailure},
		{task.SessionName("ghost"), ExitUsage},
	} {
		stderr.Reset()
		if code := Shell(context.Background(), env, []string{tc.arg}); code != tc.want {
			t.Errorf("shell %s: exit = %d, want %d\nstderr: %s", tc.arg, code, tc.want, stderr)
		}
		if !strings.HasPrefix(stderr.String(), "bosun shell: ") {
			t.Errorf("shell %s: stderr = %q, want a refusal", tc.arg, stderr.String())
		}
	}
	if got := execed(); got != nil {
		t.Errorf("exec argv = %q, want no shell opened for either", got)
	}
}

// A missing worktree exits 5 rather than opening a session in a directory that does
// not exist.
func TestShellRefusesAMissingWorktree(t *testing.T) {
	env, stdout, stderr, _ := sessionEnv(t)
	gone := filepath.Join(t.TempDir(), "gone")
	writeSessionTask(t, env, &task.File{Slug: "email", Agent: "fake", Primary: "repo",
		Repos: []task.RepoRef{{Name: "repo", Worktree: gone}}})
	execed := captureExec(t)

	if code := Shell(context.Background(), env, []string{"email"}); code != ExitPrecondFail {
		t.Fatalf("exit = %d, want %d\nstderr: %s", code, ExitPrecondFail, stderr)
	}
	for _, want := range []string{"bosun shell: email: ", gone + " does not exist"} {
		if !strings.Contains(stderr.String(), want) {
			t.Errorf("stderr = %q, want substring %q", stderr.String(), want)
		}
	}
	if got := execed(); got != nil || stdout.Len() != 0 {
		t.Errorf("exec argv = %q, stdout = %q, want nothing run or printed", got, stdout)
	}
}

// A stale task is refused even when the pane snapshot fails, since no shell refusal
// reads a pane.
func TestShellGatesAStaleTaskEvenWhenThePaneSnapshotFails(t *testing.T) {
	env, stdout, stderr, c := sessionEnv(t)
	staleTask(t, env, c, "email")
	runner := env.Tmux.Runner
	env.Tmux.Runner = func(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
		if slices.Contains(args, "list-panes") {
			return nil, errors.New("list-panes failed")
		}
		return runner(ctx, dir, name, args...)
	}
	execed := captureExec(t)

	if code := Shell(context.Background(), env, []string{"email"}); code != ExitPrecondFail {
		t.Fatalf("exit = %d, want %d\nstderr: %s", code, ExitPrecondFail, stderr)
	}
	// staleTask deletes the worktree too, so only the gate's reason proves it refused.
	for _, want := range []string{"bosun shell: email: worktrees are stale", "bosun rm email"} {
		if !strings.Contains(stderr.String(), want) {
			t.Errorf("stderr = %q, want substring %q", stderr.String(), want)
		}
	}
	if got := execed(); got != nil || stdout.Len() != 0 {
		t.Errorf("exec argv = %q, stdout = %q, want nothing run or printed", got, stdout)
	}
}

func TestShellRefusesInsideBosunsOwnTmux(t *testing.T) {
	env, stdout, stderr, c := sessionEnv(t)
	env.Cfg.TerminalKey = config.TmuxKeys{`C-\`}
	writeSessionTask(t, env, &task.File{Slug: "email", Agent: "fake", Primary: "repo",
		Repos: []task.RepoRef{{Name: "repo", Worktree: t.TempDir()}}})
	startSession(t, c, task.SessionName("email"))
	env.TmuxVar = insideTmuxVar(t, c)
	execed := captureExec(t)

	if code := Shell(context.Background(), env, []string{"email"}); code != ExitPrecondFail {
		t.Fatalf("exit = %d, want %d\nstderr: %s", code, ExitPrecondFail, stderr)
	}
	if want := "bosun shell: email: " + NestedRefusal(env.Cfg).Error(); !strings.Contains(stderr.String(), want) {
		t.Errorf("stderr = %q, want %q", stderr.String(), want)
	}
	if got := execed(); got != nil || stdout.Len() != 0 {
		t.Errorf("exec argv = %q, stdout = %q, want nothing run or printed", got, stdout)
	}
}

// The shell opens in the primary worktree with the hint, even with no agent running.
func TestShellExecsTheShellPlanWithItsHint(t *testing.T) {
	env, stdout, stderr, c := sessionEnv(t)
	env.Cfg.TerminalKey = config.TmuxKeys{`C-\`}
	worktree := t.TempDir()
	writeSessionTask(t, env, &task.File{Slug: "email", Agent: "fake", Primary: "repo",
		Repos: []task.RepoRef{{Name: "repo", Worktree: worktree}}})
	execed := captureExec(t)

	if code := Shell(context.Background(), env, []string{"email"}); code != ExitFailure {
		t.Fatalf("exit = %d, want %d from the captured exec\nstderr: %s", code, ExitFailure, stderr)
	}
	want := tmux.WithHint(ShellPlan(c.Socket, "bosun/email/shell", worktree), `C-\ or C-] returns to bosun`)
	if got := execed(); !slices.Equal(got, want) {
		t.Errorf("exec argv = %q, want %q", got, want)
	}
	if stdout.Len() != 0 {
		t.Errorf("stdout = %q, want nothing printed", stdout)
	}
}

// Status reads the agent pane, not a user split of its window that never shows the
// waiting marker.
func TestStatusReadsTheAgentPaneNotAUserSplit(t *testing.T) {
	env, _, _, c := sessionEnv(t)
	f := &task.File{Slug: "split", Agent: "fake", Primary: "repo",
		Repos: []task.RepoRef{{Name: "repo", Worktree: t.TempDir()}}}
	writeSessionTask(t, env, f)
	agent, err := c.NewSession(context.Background(), tmux.NewSessionOptions{
		Name: task.SessionName(f.Slug), Dir: t.TempDir(),
		Argv: []string{"bash", "-c", "echo WAITING_MARKER; exec cat"}, Width: 80, Height: 24,
	})
	if err != nil {
		t.Fatal(err)
	}
	waitForPaneText(t, c, agent, "WAITING_MARKER", 5*time.Second)
	if out, err := exec.Command("tmux", "-L", c.Socket, "split-window", "-t", agent, "cat").CombinedOutput(); err != nil {
		t.Fatalf("split-window: %v\n%s", err, out)
	}

	tk, err := task.ReconcileOne(context.Background(), env.Deps(), env.Panes(), f.Slug)
	if err != nil {
		t.Fatalf("ReconcileOne: %v", err)
	}
	if tk.Status != task.StatusWaiting || tk.Pane.Target != agent {
		t.Errorf("status %s from pane %q, want waiting from the agent pane %q", tk.Status, tk.Pane.Target, agent)
	}
}

func TestAttachRefusesWhenSessionGone(t *testing.T) {
	env, stdout, stderr, _ := sessionEnv(t)
	f := &task.File{Slug: "gone", Agent: "fake", Primary: "repo",
		Repos: []task.RepoRef{{Name: "repo", Worktree: t.TempDir()}}}
	writeSessionTask(t, env, f)

	code := Attach(context.Background(), env, []string{"gone"})
	if code != ExitPrecondFail {
		t.Fatalf("exit = %d, want %d\nstderr: %s", code, ExitPrecondFail, stderr)
	}
	if stderr.Len() == 0 {
		t.Error("stderr is empty, want a reason")
	}
	if stdout.Len() != 0 {
		t.Errorf("stdout = %q, want empty", stdout.String())
	}
}

// Liveness reads the session, not the pane, since attaching is why stop preserves
// the final screen.
func TestAttachStillOpensAPreservedScreen(t *testing.T) {
	env, _, stderr, c := sessionEnv(t)
	f := &task.File{Slug: "kept", Agent: "fake", Primary: "repo",
		Repos: []task.RepoRef{{Name: "repo", Worktree: t.TempDir()}}}
	writeSessionTask(t, env, f)

	target := task.SessionName(f.Slug)
	if _, err := c.NewSession(context.Background(), tmux.NewSessionOptions{
		Name: target, Dir: t.TempDir(),
		Argv: []string{"bash", "-c", "echo THE CONVERSATION; exec cat"}, Width: 80, Height: 24,
	}); err != nil {
		t.Fatal(err)
	}
	waitForPaneText(t, c, target, "THE CONVERSATION", 5*time.Second)
	if code := Stop(context.Background(), env, []string{f.Slug}); code != ExitOK {
		t.Fatalf("Stop exit = %d, want 0\nstderr: %s", code, stderr)
	}
	stderr.Reset()

	// A failed lookup rather than a real exec that would replace the test process.
	env.LookPath = func(string) (string, error) { return "", exec.ErrNotFound }
	if code := Attach(context.Background(), env, []string{f.Slug}); code != ExitToolMissing {
		t.Fatalf("exit = %d, want %d: the attach reached the tmux lookup\nstderr: %s", code, ExitToolMissing, stderr)
	}
	if strings.Contains(stderr.String(), "no live session") {
		t.Errorf("stderr = %q, want no refusal: the session is still there with its final screen", stderr.String())
	}
}

func TestAttachUnknownTaskExitsNotFound(t *testing.T) {
	env, _, stderr, _ := sessionEnv(t)
	code := Attach(context.Background(), env, []string{"nope"})
	if code != ExitNotFound {
		t.Fatalf("exit = %d, want %d\nstderr: %s", code, ExitNotFound, stderr)
	}
}

func TestStopUnknownTask(t *testing.T) {
	env, _, stderr, _ := sessionEnv(t)
	code := Stop(context.Background(), env, []string{"nope"})
	if code != ExitNotFound {
		t.Fatalf("exit = %d, want %d\nstderr: %s", code, ExitNotFound, stderr)
	}
}

// Restarting a task whose real pane is waiting is refused without --yes.
func TestRestartRequiresYesOnWaitingTask(t *testing.T) {
	env, _, stderr, c := sessionEnv(t)
	f := &task.File{Slug: "waity", Agent: "fake", Primary: "repo",
		Repos: []task.RepoRef{{Name: "repo", Worktree: t.TempDir()}}}
	writeSessionTask(t, env, f)

	target := task.SessionName(f.Slug)
	if _, err := c.NewSession(context.Background(), tmux.NewSessionOptions{
		Name: target, Dir: t.TempDir(),
		Argv:  []string{"bash", "-c", "echo WAITING_MARKER; exec cat"},
		Width: 80, Height: 24,
	}); err != nil {
		t.Fatal(err)
	}
	waitForPaneText(t, c, target, "WAITING_MARKER", 5*time.Second)

	code := Restart(context.Background(), env, []string{"waity"})
	if code != ExitPrecondFail {
		t.Fatalf("exit = %d, want %d\nstderr: %s", code, ExitPrecondFail, stderr)
	}
	if !strings.Contains(stderr.String(), "preserved final screen") {
		t.Errorf("stderr = %q, want it to name what --yes would discard", stderr.String())
	}
}

// A really stopped task still needs --yes to restart.
func TestRestartRequiresYesOnStoppedTask(t *testing.T) {
	env, _, stderr, c := sessionEnv(t)
	f := &task.File{Slug: "stopped-task", Agent: "fake", Primary: "repo",
		Repos: []task.RepoRef{{Name: "repo", Worktree: t.TempDir()}}}
	writeSessionTask(t, env, f)

	target := task.SessionName(f.Slug)
	if _, err := c.NewSession(context.Background(), tmux.NewSessionOptions{
		Name: target, Dir: t.TempDir(),
		Argv:  []string{"bash", "-c", "echo THE CONVERSATION; exec cat"},
		Width: 80, Height: 24,
	}); err != nil {
		t.Fatal(err)
	}
	waitForPaneText(t, c, target, "THE CONVERSATION", 5*time.Second)

	if code := Stop(context.Background(), env, []string{"stopped-task"}); code != ExitOK {
		t.Fatalf("Stop exit = %d, want 0\nstderr: %s", code, stderr)
	}
	stderr.Reset()

	code := Restart(context.Background(), env, []string{"stopped-task"})
	if code != ExitPrecondFail {
		t.Fatalf("exit = %d, want %d\nstderr: %s", code, ExitPrecondFail, stderr)
	}
	if !strings.Contains(stderr.String(), "stopped") {
		t.Errorf("stderr = %q, want it to name the stopped status", stderr.String())
	}
	if !strings.Contains(stderr.String(), "preserved final screen") {
		t.Errorf("stderr = %q, want it to name what --yes would discard", stderr.String())
	}

	// --yes is a confirmation, not a permanent refusal.
	if code := Restart(context.Background(), env, []string{"stopped-task", "--yes"}); code != ExitOK {
		t.Fatalf("Restart --yes exit = %d, want 0\nstderr: %s", code, stderr)
	}
}

// Restart starts a session on a tmux server that has never started, as after a
// reboot.
func TestRestartAfterRebootStartsASession(t *testing.T) {
	env, _, stderr, c := sessionEnv(t)
	f := &task.File{Slug: "rebooted", Agent: "fake", Primary: "repo",
		Repos: []task.RepoRef{{Name: "repo", Worktree: t.TempDir()}}}
	writeSessionTask(t, env, f)

	if code := Restart(context.Background(), env, []string{f.Slug, "--yes"}); code != ExitOK {
		t.Fatalf("exit = %d, want 0\nstderr: %s", code, stderr)
	}
	if has, err := c.HasSession(context.Background(), task.SessionName(f.Slug)); err != nil || !has {
		t.Errorf("HasSession = %v, %v after restart, want the task's session running again", has, err)
	}
}

func TestRestartUnknownTaskExitsNotFound(t *testing.T) {
	env, _, stderr, _ := sessionEnv(t)
	code := Restart(context.Background(), env, []string{"nope"})
	if code != ExitNotFound {
		t.Fatalf("exit = %d, want %d\nstderr: %s", code, ExitNotFound, stderr)
	}
}

// --agent needs a value, checked with no task on disk since flags parse before
// loadTask.
func TestRestartAgentFlagRequiresAValue(t *testing.T) {
	env, _, stderr, _ := sessionEnv(t)
	code := Restart(context.Background(), env, []string{"whatever", "--agent"})
	if code != ExitUsage {
		t.Fatalf("exit = %d, want %d\nstderr: %s", code, ExitUsage, stderr)
	}
	if !strings.Contains(stderr.String(), "--agent requires a value") {
		t.Errorf("stderr = %q, want it to name --agent", stderr.String())
	}
}

func TestRestartPromptFlagRequiresAValue(t *testing.T) {
	env, _, stderr, _ := sessionEnv(t)
	code := Restart(context.Background(), env, []string{"whatever", "--prompt"})
	if code != ExitUsage {
		t.Fatalf("exit = %d, want %d\nstderr: %s", code, ExitUsage, stderr)
	}
	if !strings.Contains(stderr.String(), "--prompt requires a value") {
		t.Errorf("stderr = %q, want it to name --prompt", stderr.String())
	}
}

// The --agent and --prompt flags land in task.json.
func TestRestartAppliesAgentAndPromptFlags(t *testing.T) {
	env, _, stderr, c := sessionEnv(t)
	env.Cfg.Agents["fake2"] = config.Agent{Cmd: "true", PromptMode: "argv", PromptArgs: []string{"{prompt}"}}
	f := &task.File{Slug: "flags", Agent: "fake", Prompt: "old prompt", Primary: "repo",
		Repos: []task.RepoRef{{Name: "repo", Worktree: t.TempDir()}}}
	dir := writeSessionTask(t, env, f)

	target := task.SessionName(f.Slug)
	if _, err := c.NewSession(context.Background(), tmux.NewSessionOptions{
		Name: target, Dir: t.TempDir(),
		Argv:  []string{"bash", "-c", "exec cat"},
		Width: 80, Height: 24,
	}); err != nil {
		t.Fatal(err)
	}

	code := Restart(context.Background(), env, []string{"flags", "--agent", "fake2", "--prompt", "new prompt", "--yes"})
	if code != ExitOK {
		t.Fatalf("exit = %d, want 0\nstderr: %s", code, stderr)
	}

	got, err := task.Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got.Agent != "fake2" || got.Prompt != "new prompt" {
		t.Errorf("file = %+v, want agent %q prompt %q", got, "fake2", "new prompt")
	}
}

// --repo narrows task.RerunSetup to one repo.
func TestSetupRerunsOnlyTheNamedRepo(t *testing.T) {
	env, stdout, stderr := taskEnv(t)
	// taskEnv's repos have no setup commands or lockfiles, so declare one here.
	for i := range env.Cfg.Repos {
		env.Cfg.Repos[i].Setup = []string{"echo " + env.Cfg.Repos[i].Name}
		env.Cfg.Repos[i].SetupDeclared = true
	}
	f := createTask(t, env, "email")
	backend, _ := f.Repo("backend")
	shared, _ := f.Repo("shared")

	var mu sync.Mutex
	ranIn := map[string]bool{}
	env.RunSetup = func(_ context.Context, wt string, _ []string, _ io.Writer, _ func(string)) (string, int, error) {
		mu.Lock()
		ranIn[wt] = true
		mu.Unlock()
		return "", 0, nil
	}

	code := Setup(context.Background(), env, []string{"email", "--repo", "shared"})
	if code != ExitOK {
		t.Fatalf("exit = %d, want 0\nstderr: %s", code, stderr)
	}
	if !ranIn[shared.Worktree] {
		t.Errorf("shared never ran setup: %v", ranIn)
	}
	if ranIn[backend.Worktree] {
		t.Errorf("backend ran too, want only the named repo: %v", ranIn)
	}
	if !strings.Contains(stdout.String(), "email") {
		t.Errorf("stdout = %q, want it to confirm the task", stdout.String())
	}
}

func TestSetupUnknownRepoIsUsageError(t *testing.T) {
	env, _, stderr := taskEnv(t)
	createTask(t, env, "email")

	code := Setup(context.Background(), env, []string{"email", "--repo", "nope"})
	if code != ExitUsage {
		t.Fatalf("exit = %d, want %d\nstderr: %s", code, ExitUsage, stderr)
	}
	if !strings.Contains(stderr.String(), "backend") || !strings.Contains(stderr.String(), "shared") {
		t.Errorf("stderr = %q, want it to name the task's actual repos", stderr.String())
	}
}

func TestSetupUnknownTaskExitsNotFound(t *testing.T) {
	env, _, stderr := taskEnv(t)
	code := Setup(context.Background(), env, []string{"nope"})
	if code != ExitNotFound {
		t.Fatalf("exit = %d, want %d\nstderr: %s", code, ExitNotFound, stderr)
	}
}

// Attaching is seeing the task, so its bell marker must not survive.
func TestAttachClearsTheTasksBellMarker(t *testing.T) {
	env, _, stderr, c := sessionEnv(t)
	env.Paths.Bells = filepath.Join(t.TempDir(), "bell")
	writeSessionTask(t, env, &task.File{Slug: "email", Agent: "fake", Primary: "repo",
		Repos: []task.RepoRef{{Name: "repo", Worktree: t.TempDir()}}})
	startSession(t, c, task.SessionName("email"))
	if _, err := notify.Record(env.Paths.Bells, "email", time.Now(), 0); err != nil {
		t.Fatalf("Record: %v", err)
	}
	captureExec(t)

	if code := Attach(context.Background(), env, []string{"email"}); code != ExitFailure {
		t.Fatalf("exit = %d, want %d from the captured exec\nstderr: %s", code, ExitFailure, stderr)
	}
	if pending, _ := notify.Pending(env.Paths.Bells); len(pending) != 0 {
		t.Errorf("markers = %v after attaching, want none", pending)
	}
}

// A task's shell opens in its worktree, so reaching it is seeing the task too.
func TestShellClearsTheTasksBellMarker(t *testing.T) {
	env, _, stderr, _ := sessionEnv(t)
	env.Paths.Bells = filepath.Join(t.TempDir(), "bell")
	writeSessionTask(t, env, &task.File{Slug: "email", Agent: "fake", Primary: "repo",
		Repos: []task.RepoRef{{Name: "repo", Worktree: t.TempDir()}}})
	if _, err := notify.Record(env.Paths.Bells, "email", time.Now(), 0); err != nil {
		t.Fatalf("Record: %v", err)
	}
	captureExec(t)

	if code := Shell(context.Background(), env, []string{"email"}); code != ExitFailure {
		t.Fatalf("exit = %d, want %d from the captured exec\nstderr: %s", code, ExitFailure, stderr)
	}
	if pending, _ := notify.Pending(env.Paths.Bells); len(pending) != 0 {
		t.Errorf("markers = %v after opening the shell, want none", pending)
	}
}

// A missing tmux binary showed nothing, so the marker must survive.
func TestAttachWithNoTmuxBinaryLeavesTheMarker(t *testing.T) {
	env, _, _, c := sessionEnv(t)
	env.Paths.Bells = filepath.Join(t.TempDir(), "bell")
	env.LookPath = func(string) (string, error) { return "", os.ErrNotExist }
	writeSessionTask(t, env, &task.File{Slug: "email", Agent: "fake", Primary: "repo",
		Repos: []task.RepoRef{{Name: "repo", Worktree: t.TempDir()}}})
	startSession(t, c, task.SessionName("email"))
	if _, err := notify.Record(env.Paths.Bells, "email", time.Now(), 0); err != nil {
		t.Fatalf("Record: %v", err)
	}

	if code := Attach(context.Background(), env, []string{"email"}); code != ExitToolMissing {
		t.Fatalf("exit = %d, want %d", code, ExitToolMissing)
	}
	if pending, _ := notify.Pending(env.Paths.Bells); len(pending) != 1 {
		t.Errorf("markers = %v with no tmux to hand over to, want the marker kept", pending)
	}
}
