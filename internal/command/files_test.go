package command

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/petersng/bosun/internal/config"
	"github.com/petersng/bosun/internal/paths"
	"github.com/petersng/bosun/internal/task"
	"github.com/petersng/bosun/internal/testutil"
	"github.com/petersng/bosun/internal/tmux"
)

// filesEnv builds an Env with task "amber" on disk, stderr captured, an
// always-succeeding LookPath and a zero Tmux each test wires as needed.
func filesEnv(t *testing.T) (env Env, stdout, stderr *bytes.Buffer, f *task.File) {
	t.Helper()
	stdout, stderr = &bytes.Buffer{}, &bytes.Buffer{}
	env = Env{
		Paths:    paths.Paths{Worktrees: t.TempDir()},
		Cfg:      &config.Config{},
		Stdout:   stdout,
		Stderr:   stderr,
		LookPath: func(name string) (string, error) { return "/usr/bin/" + name, nil },
	}
	f = &task.File{Slug: "amber", Workspace: "amber", Branch: "you/amber", Primary: "repo",
		Repos: []task.RepoRef{{Name: "repo", Worktree: t.TempDir()}}}
	writeSessionTask(t, env, f)
	return env, stdout, stderr, f
}

// recordingRenderer records the task Files resolved.
func recordingRenderer(got *task.Task) FilesRenderer {
	return func(t task.Task) error {
		*got = t
		return nil
	}
}

// bosun files takes the task from its argument with no tmux.
func TestFilesTakesTheTaskFromItsArgument(t *testing.T) {
	env, _, stderr, _ := filesEnv(t)
	var got task.Task

	if code := Files(context.Background(), env, []string{"amber"}, recordingRenderer(&got)); code != ExitOK {
		t.Fatalf("exit = %d, want %d: %s", code, ExitOK, stderr)
	}
	if got.Slug != "amber" || got.File == nil || got.File.Slug != "amber" {
		t.Errorf("render got %+v, want the task amber", got)
	}
}

// tmuxSocketPathKey is IsInside's socket-path query.
func tmuxSocketPathKey(socket string) testutil.Key {
	return testutil.Key{Line: "tmux -L " + socket + " -f  display-message -p #{socket_path}"}
}

// tmuxSessionNameKey is SessionName's query for the session $TMUX's id names.
func tmuxSessionNameKey(socket, id string) testutil.Key {
	return testutil.Key{Line: "tmux -L " + socket + " -f  display-message -p -t $" + id + " #{pane_id}|#{session_name}"}
}

// bosun files resolves the task from the tmux session, task or shell, since
// display-popup expands no formats.
func TestFilesTakesTheTaskFromTmux(t *testing.T) {
	for _, session := range []string{task.SessionName("amber"), task.ShellSessionName("amber")} {
		env, _, stderr, _ := filesEnv(t)
		env.TmuxVar = "/tmp/sock,123,7"
		env.Tmux = tmux.Client{Socket: "s", Runner: testutil.FakeRunner(map[testutil.Key]testutil.Result{
			tmuxSocketPathKey("s"):       {Stdout: "/tmp/sock\n"},
			tmuxSessionNameKey("s", "7"): {Stdout: "%1|" + session + "\n"},
		})}
		var got task.Task

		if code := Files(context.Background(), env, nil, recordingRenderer(&got)); code != ExitOK {
			t.Fatalf("session %s: exit = %d, want %d: %s", session, code, ExitOK, stderr)
		}
		if got.Slug != "amber" {
			t.Errorf("session %s: slug = %q, want %q", session, got.Slug, "amber")
		}
	}
}

// Another tmux server's session is never the task.
func TestFilesIgnoresAForeignTmux(t *testing.T) {
	env, _, stderr, _ := filesEnv(t)
	env.TmuxVar = "/tmp/other,999,3"
	env.Tmux = tmux.Client{Socket: "s", Runner: testutil.FakeRunner(map[testutil.Key]testutil.Result{
		tmuxSocketPathKey("s"): {Stdout: "/tmp/sock\n"},
	})}

	if code := Files(context.Background(), env, nil, nil); code != ExitUsage {
		t.Fatalf("exit = %d, want %d: %s", code, ExitUsage, stderr)
	}
}

// bosun files with no task, extra args, or a flag is a usage error.
func TestFilesWithNoTaskIsAUsageError(t *testing.T) {
	env, _, stderr, _ := filesEnv(t)
	for _, args := range [][]string{nil, {"a", "b"}, {"--force"}} {
		stderr.Reset()
		if code := Files(context.Background(), env, args, nil); code != ExitUsage {
			t.Errorf("args %q: exit = %d, want %d", args, code, ExitUsage)
		}
		want := filesUsage + "\n"
		if args == nil {
			want = "bosun files: " + noTaskOutside + "\n" + want
		}
		if got := stderr.String(); got != want {
			t.Errorf("args %q: stderr = %q, want %q", args, got, want)
		}
	}
}

// An unknown task exits with the not-found code.
func TestFilesUnknownTaskIsNotFound(t *testing.T) {
	env, _, stderr, _ := filesEnv(t)
	if code := Files(context.Background(), env, []string{"no-such-task"}, nil); code != ExitNotFound {
		t.Fatalf("exit = %d, want %d: %s", code, ExitNotFound, stderr)
	}
	if got := stderr.String(); !strings.HasPrefix(got, "bosun files: ") || !strings.Contains(got, "no-such-task") {
		t.Errorf("stderr = %q, want the command and the task it could not find", got)
	}
}
