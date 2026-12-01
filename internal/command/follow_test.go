package command

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/petersng/bosun/internal/config"
	"github.com/petersng/bosun/internal/paths"
	"github.com/petersng/bosun/internal/task"
	"github.com/petersng/bosun/internal/tmux"
	"github.com/petersng/bosun/internal/xexec"
)

// followEnv builds an Env with one real task and a failing tmux client, which
// Reconcile tolerates.
func followEnv(t *testing.T, slug string) (Env, *bytes.Buffer) {
	t.Helper()
	worktrees := t.TempDir()
	dir := filepath.Join(worktrees, slug)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	f := &task.File{Slug: slug, Workspace: "app", Branch: "you/" + slug, Base: "main", Agent: "claude"}
	if err := f.Write(dir); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	failing := func(context.Context, string, string, ...string) ([]byte, error) {
		return nil, errors.New("tmux unavailable")
	}
	env := Env{
		Paths:  paths.Paths{Worktrees: worktrees},
		Cfg:    &config.Config{},
		Stdout: &bytes.Buffer{}, Stderr: &stderr,
		Now:      func() time.Time { return time.Unix(0, 0) },
		LookPath: func(string) (string, error) { return "", errors.New("not found") },
		Runner:   xexec.Runner(failing),
		Tmux:     tmux.Client{Socket: "bosun-follow-test", Runner: xexec.Runner(failing)},
	}
	return env, &stderr
}

func TestFollowUsageRequiresExactlyOneArg(t *testing.T) {
	var stderr bytes.Buffer
	env := Env{Stderr: &stderr}
	if code := Follow(context.Background(), env, nil, nil); code != ExitUsage {
		t.Fatalf("code = %d, want ExitUsage", code)
	}
	if !strings.Contains(stderr.String(), "usage") {
		t.Errorf("stderr = %q, want a usage message", stderr.String())
	}
}

func TestFollowUnknownTask(t *testing.T) {
	var stderr bytes.Buffer
	env := Env{
		Stderr: &stderr,
		Paths:  paths.Paths{Worktrees: t.TempDir()},
		Tmux:   tmux.Client{}, // no Runner: never reached, loadTask fails first
	}
	code := Follow(context.Background(), env, []string{"nope"}, nil)
	if code != ExitNotFound {
		t.Fatalf("code = %d, want ExitNotFound", code)
	}
}

// The renderer gets the live row, whose pane geometry and status pick the stream,
// even when tmux fails.
func TestFollowRendersTheTaskItResolved(t *testing.T) {
	env, stderr := followEnv(t, "demo")
	var got task.Task
	code := Follow(context.Background(), env, []string{"demo"}, func(t task.Task) (bool, error) {
		got = t
		return false, nil
	})
	if code != ExitOK {
		t.Fatalf("code = %d, want ExitOK\nstderr: %s", code, stderr)
	}
	if got.Slug != "demo" || got.File == nil {
		t.Errorf("renderer got %+v, want the reconciled row for demo", got)
	}
	if !strings.Contains(stderr.String(), "tmux unavailable") {
		t.Errorf("stderr = %q, want the unreadable pane snapshot reported, not swallowed", stderr.String())
	}
}

// Enter in the preview runs the attach path.
func TestFollowEscalatesToAttach(t *testing.T) {
	env, stderr := followEnv(t, "demo")
	code := Follow(context.Background(), env, []string{"demo"}, func(task.Task) (bool, error) {
		return true, nil
	})
	if code == ExitOK {
		t.Fatalf("code = %d, want the attach's own failure code: this tmux client cannot attach", code)
	}
	if !strings.Contains(stderr.String(), "bosun attach") {
		t.Errorf("stderr = %q, want it to show the attach being attempted", stderr.String())
	}
}

// A render failure is reported, not a quiet success.
func TestFollowReportsARenderFailure(t *testing.T) {
	env, stderr := followEnv(t, "demo")
	code := Follow(context.Background(), env, []string{"demo"}, func(task.Task) (bool, error) {
		return false, errors.New("no tty")
	})
	if code != ExitFailure {
		t.Fatalf("code = %d, want ExitFailure", code)
	}
	if !strings.Contains(stderr.String(), "no tty") {
		t.Errorf("stderr = %q, want the render failure's own reason", stderr.String())
	}
}
