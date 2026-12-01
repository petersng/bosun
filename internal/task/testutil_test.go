package task

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/petersng/bosun/internal/events"
	"github.com/petersng/bosun/internal/git"
	"github.com/petersng/bosun/internal/testutil"
	"github.com/petersng/bosun/internal/tmux"
	"github.com/petersng/bosun/internal/xexec"
)

// realRunner is the bounded runner production wires for git and tmux.
func realRunner() xexec.Runner {
	return testutil.GitRunner()
}

// mkRepo creates a repository at dir with one commit on main holding a go.mod,
// so InferSetup finds a real setup command.
func mkRepo(t *testing.T, dir string) {
	t.Helper()
	testutil.NewGitRepo(t, dir, map[string]string{"go.mod": "module x\n\ngo 1.22\n"})
}

// writeInto writes content to dir/name, creating parent directories.
func writeInto(t *testing.T, dir, name, content string) {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// runGit runs git in dir.
func runGit(t *testing.T, dir string, args ...string) {
	testutil.RunGit(t, dir, args...)
}

// gitList lists repoPath's worktrees through the fixture's runner.
func gitList(t *testing.T, d Deps, repoPath string) []git.Worktree {
	t.Helper()
	list, err := git.List(context.Background(), d.Runner, repoPath)
	if err != nil {
		t.Fatal(err)
	}
	return list
}

// branchExists reports whether branch exists in repoPath.
func branchExists(t *testing.T, d Deps, repoPath, branch string) bool {
	t.Helper()
	exists, err := git.BranchExists(context.Background(), d.Runner, repoPath, branch)
	if err != nil {
		t.Fatal(err)
	}
	return exists
}

// newTestTmuxClient returns a tmux.Client on its own private socket (see
// testutil.NewTmuxSocket).
func newTestTmuxClient(t *testing.T) tmux.Client {
	socket, runner := testutil.NewTmuxSocket(t)
	return tmux.Client{Socket: socket, ConfPath: "/dev/null", Runner: runner}
}

// startCatSession starts a detached session running cat, which idles until killed.
func startCatSession(t *testing.T, c tmux.Client, name string) {
	t.Helper()
	if _, err := c.NewSession(context.Background(), tmux.NewSessionOptions{
		Name: name, Dir: t.TempDir(), Argv: []string{"cat"}, Width: 80, Height: 24,
	}); err != nil {
		t.Fatalf("starting session %s: %v", name, err)
	}
}

// deadPaneTmuxClient returns a tmux.Client with remain-on-exit on, so a dead
// pane stays observable; EnsureConf must run before any session exists.
func deadPaneTmuxClient(t *testing.T) tmux.Client {
	t.Helper()
	c := newTestTmuxClient(t)
	dir := t.TempDir()
	generatedPath := filepath.Join(dir, "tmux.conf")
	userConfPath := filepath.Join(dir, "user.conf") // deliberately absent
	c.ConfPath = generatedPath
	if err := tmux.EnsureConf(context.Background(), c, generatedPath, tmux.ConfOptions{DetachKey: []string{"C-]"}, TerminalKey: []string{"C-\\"}, UserConfPath: userConfPath}); err != nil {
		t.Fatalf("EnsureConf: %v", err)
	}
	return c
}

// splitTaskPane splits target's window with command as a user would,
// returning the new, now active, pane's id.
func splitTaskPane(t *testing.T, c tmux.Client, target, command string) string {
	t.Helper()
	out, err := exec.Command("tmux", "-L", c.Socket, "-f", c.ConfPath,
		"split-window", "-P", "-F", "#{pane_id}", "-t", target, command).CombinedOutput()
	if err != nil {
		t.Fatalf("split-window: %v\n%s", err, out)
	}
	return strings.TrimSpace(string(out))
}

// fakeBosunScript writes an executable stand-in for a Launcher's Self.
func fakeBosunScript(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "fake-bosun")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

// waitForCapture polls target's screen until it contains substr, failing on
// timeout, since a capture right after start can race its output.
func waitForCapture(t *testing.T, c tmux.Client, target, substr string, timeout time.Duration) {
	t.Helper()
	testutil.WaitUntil(t, timeout, fmt.Sprintf("capture on %s never contained %q", target, substr), func() bool {
		lines, err := c.Capture(context.Background(), target, false)
		return err == nil && strings.Contains(strings.Join(lines, "\n"), substr)
	})
}

// readEvents decodes every line of path as an events.Event; a missing file
// is zero events.
func readEvents(t *testing.T, path string) []events.Event {
	t.Helper()
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var out []events.Event
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if line == "" {
			continue
		}
		var e events.Event
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatalf("line is not valid JSON: %v\n%s", err, line)
		}
		out = append(out, e)
	}
	return out
}
