// Package xexec is where Bosun runs external programs: bounded runners for git,
// tmux, gh and setup commands, plus pasteable argv rendering.
package xexec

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
	"syscall"
	"time"
)

// Runner runs a program and returns its stdout. An empty dir means the current one.
type Runner func(ctx context.Context, dir, name string, args ...string) ([]byte, error)

// ExitError is a non-zero exit, carrying enough to render a footer message.
type ExitError struct {
	Cmd    string
	Code   int
	Stderr string
}

func (e *ExitError) Error() string {
	msg := strings.TrimSpace(e.Stderr)
	if msg == "" {
		return fmt.Sprintf("%s exited %d", e.Cmd, e.Code)
	}
	return fmt.Sprintf("%s exited %d: %s", e.Cmd, e.Code, msg)
}

// ExitCode is err's exit code when err is a command exit; ok is false otherwise.
func ExitCode(err error) (code int, ok bool) {
	var exit *ExitError
	if !errors.As(err, &exit) {
		return 0, false
	}
	return exit.Code, true
}

// ExitedWith reports whether err is a command exit with the given code.
func ExitedWith(err error, code int) bool {
	got, ok := ExitCode(err)
	return ok && got == code
}

// StderrContains reports whether err is a command exit whose stderr holds any of subs.
func StderrContains(err error, subs ...string) bool {
	var exit *ExitError
	if !errors.As(err, &exit) {
		return false
	}
	return slices.ContainsFunc(subs, func(s string) bool { return strings.Contains(exit.Stderr, s) })
}

// NewTimed returns a Runner allowing at most limit concurrent subprocesses, each
// bounded by d from when it takes a slot, so time spent queued never counts
// against it. Zero d sets no bound. Each Runner has its own independent limit.
func NewTimed(limit int, d time.Duration) Runner {
	sem := make(chan struct{}, limit)
	return func(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
		ctx, release, err := acquire(ctx, sem, d)
		if err != nil {
			return nil, err
		}
		defer release()

		start := time.Now()
		cmd := command(ctx, dir, name, args)
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr

		if err := cmd.Run(); err != nil {
			return stdout.Bytes(), runError(ctx, err, start, name, args, stderr.String())
		}
		return stdout.Bytes(), nil
	}
}

// runError classifies a failed run: a timeout or cancellation when ctx ended, an
// *ExitError for a non-zero exit, else err prefixed with the program name.
func runError(ctx context.Context, err error, start time.Time, name string, args []string, stderr string) error {
	cmdStr := ShellJoin(append([]string{name}, args...))
	if ctxErr := ctx.Err(); ctxErr != nil {
		switch {
		case errors.Is(ctxErr, context.DeadlineExceeded):
			return fmt.Errorf("%s timed out after %v: %w", cmdStr, time.Since(start), context.DeadlineExceeded)
		case errors.Is(ctxErr, context.Canceled):
			return fmt.Errorf("%s was cancelled: %w", cmdStr, context.Canceled)
		}
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return &ExitError{Cmd: cmdStr, Code: ee.ExitCode(), Stderr: stderr}
	}
	return fmt.Errorf("%s: %w", name, err)
}

// gitRepoEnv names variables that pick a repository regardless of the working
// directory, which would override `git -C <worktree>` and fool a removal gate.
var gitRepoEnv = []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_COMMON_DIR"}

// gitLocale pins git's messages to the C locale, replacing the caller's LANG and LC_*:
// a translated "N files changed" line would parse as a repo with no changes.
const gitLocale = "LC_ALL=C"

// localeEnv reports whether key is one of the variables gitLocale replaces.
func localeEnv(key string) bool {
	return key == "LANG" || strings.HasPrefix(key, "LC_")
}

// childEnv is a subprocess's environment: the process's own, minus gitRepoEnv and
// the locale for git. Nothing else is filtered, since git runs as the user.
func childEnv(name string) []string {
	if filepath.Base(name) != "git" {
		return nil // nil means inherit, which is what every other program wants
	}
	environ := os.Environ()
	kept := make([]string, 0, len(environ)+1)
	for _, kv := range environ {
		key, _, _ := strings.Cut(kv, "=")
		if !slices.Contains(gitRepoEnv, key) && !localeEnv(key) {
			kept = append(kept, kv)
		}
	}
	return append(kept, gitLocale)
}

// acquire waits for a slot in sem, returning ctx bounded by d from that moment
// (zero d sets no bound) and the func that frees the slot.
func acquire(ctx context.Context, sem chan struct{}, d time.Duration) (context.Context, func(), error) {
	select {
	case <-ctx.Done():
		return nil, nil, ctx.Err()
	case sem <- struct{}{}:
	}
	if d <= 0 {
		return ctx, func() { <-sem }, nil
	}
	ctx, cancel := context.WithTimeout(ctx, d)
	return ctx, func() { cancel(); <-sem }, nil
}

// command builds the Cmd both runners start, in its own process group killed whole on
// cancellation, since a grandchild holding a pipe open can hang Wait; WaitDelay
// forces the pipes closed too.
func command(ctx context.Context, dir, name string, args []string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.Env = childEnv(name)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = 5 * time.Second
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return os.ErrProcessDone
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	return cmd
}

// StreamRunner runs a program, writing combined stdout and stderr to out as they
// arrive. An empty dir means the current one.
type StreamRunner func(ctx context.Context, dir string, out io.Writer, name string, args ...string) error

// NewStreamTimed returns a StreamRunner with its own semaphore, so long setup
// commands neither starve nor are starved by NewTimed's git and tmux calls. Each run
// is bounded by d from when it takes a slot; zero d sets no bound.
func NewStreamTimed(limit int, d time.Duration) StreamRunner {
	sem := make(chan struct{}, limit)
	return func(ctx context.Context, dir string, out io.Writer, name string, args ...string) error {
		ctx, release, err := acquire(ctx, sem, d)
		if err != nil {
			return err
		}
		defer release()

		start := time.Now()
		cmd := command(ctx, dir, name, args)
		cmd.Stdout, cmd.Stderr = out, out

		if err := cmd.Run(); err != nil {
			// Stderr went to out, so the exit error carries none.
			return runError(ctx, err, start, name, args, "")
		}
		return nil
	}
}
