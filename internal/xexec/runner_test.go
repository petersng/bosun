package xexec

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestRunnerCapturesStdout(t *testing.T) {
	out, err := NewTimed(2, 0)(context.Background(), "", "echo", "hello")
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(out)) != "hello" {
		t.Errorf("out = %q", out)
	}
}

func TestRunnerExitErrorCarriesCodeAndStderr(t *testing.T) {
	out, err := NewTimed(2, 0)(context.Background(), "", "sh", "-c", "echo hello; echo boom >&2; exit 3")
	var exit *ExitError
	if !errors.As(err, &exit) {
		t.Fatalf("err = %v, want *ExitError", err)
	}
	if exit.Code != 3 {
		t.Errorf("Code = %d, want 3", exit.Code)
	}
	if !strings.Contains(exit.Stderr, "boom") {
		t.Errorf("Stderr = %q, want it to carry the message", exit.Stderr)
	}
	if !strings.Contains(string(out), "hello") {
		t.Errorf("stdout = %q, want it to carry the output", out)
	}
}

// Both runners must name a failed command the way ShellJoin does, keeping a sh -c script one word.
func TestExitErrorRendersAMultiWordArgumentAsOneWord(t *testing.T) {
	const script = "echo start && exit 7"
	want := "sh -c " + ShellQuote(script)

	for _, tc := range []struct {
		name string
		run  func() error
	}{
		{"Runner", func() error {
			_, err := NewTimed(2, 0)(context.Background(), "", "sh", "-c", script)
			return err
		}},
		{"StreamRunner", func() error {
			var buf syncBuffer
			return NewStreamTimed(2, 0)(context.Background(), "", &buf, "sh", "-c", script)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var exit *ExitError
			if err := tc.run(); !errors.As(err, &exit) {
				t.Fatalf("err = %v, want *ExitError", err)
			}
			if exit.Cmd != want {
				t.Errorf("Cmd = %q, want %q", exit.Cmd, want)
			}
			if !strings.Contains(exit.Error(), want) {
				t.Errorf("Error() = %q, want it to carry %q", exit.Error(), want)
			}
		})
	}
}

func TestRunnerRunsInDir(t *testing.T) {
	dir := t.TempDir()
	out, err := NewTimed(2, 0)(context.Background(), dir, "pwd")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), dir) {
		t.Errorf("pwd = %q, want %q", out, dir)
	}
}

// A call queued behind another gets its whole timeout once it runs.
func TestNewTimedStartsTheTimeoutOnceACallHoldsASlot(t *testing.T) {
	r := NewTimed(1, time.Second)
	first := make(chan error, 1)
	go func() {
		_, err := r(context.Background(), "", "sleep", "0.7")
		first <- err
	}()
	time.Sleep(100 * time.Millisecond)

	start := time.Now()
	_, err := r(context.Background(), "", "sleep", "0.7")
	if err != nil {
		t.Errorf("queued call: %v, want its full timeout after the wait", err)
	}
	if waited := time.Since(start); waited < time.Second {
		t.Errorf("queued call took %v, want it to wait for the first call's slot", waited)
	}
	if err := <-first; err != nil {
		t.Errorf("first call: %v", err)
	}
}

// A stream call queued behind another gets its whole timeout once it runs, so
// one task's slow setup never eats into the next one's setup_timeout.
func TestNewStreamTimedStartsTheTimeoutOnceACallHoldsASlot(t *testing.T) {
	r := NewStreamTimed(1, time.Second)
	first := make(chan error, 1)
	go func() {
		first <- r(context.Background(), "", io.Discard, "sleep", "0.7")
	}()
	time.Sleep(100 * time.Millisecond)

	start := time.Now()
	if err := r(context.Background(), "", io.Discard, "sleep", "0.7"); err != nil {
		t.Errorf("queued call: %v, want its full timeout after the wait", err)
	}
	if waited := time.Since(start); waited < time.Second {
		t.Errorf("queued call took %v, want it to wait for the first call's slot", waited)
	}
	if err := <-first; err != nil {
		t.Errorf("first call: %v", err)
	}
}

func TestNewTimedBoundsARun(t *testing.T) {
	_, err := NewTimed(1, 50*time.Millisecond)(context.Background(), "", "sleep", "5")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v, want context.DeadlineExceeded", err)
	}
	if err != nil && !strings.Contains(err.Error(), "timed out") {
		t.Errorf("err message = %q, want it to say timed out", err.Error())
	}
}

func TestCancelledContextRetursCancelledError(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := NewTimed(2, 0)(ctx, "", "echo", "hello")
	if err == nil {
		t.Fatal("want an error when context is cancelled")
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want errors.Is(err, context.Canceled)", err)
	}
	if !strings.Contains(err.Error(), "cancel") {
		t.Errorf("err message = %q, want it to mention cancellation", err.Error())
	}
}

func TestGenuineExitErrorNotReportedAsTimeout(t *testing.T) {
	out, err := NewTimed(2, 0)(context.Background(), "", "sh", "-c", "echo output; echo stderr >&2; exit 5")
	var exit *ExitError
	if !errors.As(err, &exit) {
		t.Fatalf("err = %v, want *ExitError", err)
	}
	if exit.Code != 5 {
		t.Errorf("Code = %d, want 5", exit.Code)
	}
	if !strings.Contains(exit.Stderr, "stderr") {
		t.Errorf("Stderr = %q, want stderr", exit.Stderr)
	}
	if !strings.Contains(string(out), "output") {
		t.Errorf("stdout = %q, want output", out)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		t.Error("should not report genuine exit as timeout")
	}
}

func TestOuterContextDeadlinePreemptsTheRunnersBound(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	r := NewTimed(2, 5*time.Second)
	_, err := r(ctx, "", "sleep", "10")
	if err == nil {
		t.Fatal("want an error when outer context times out")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v, want errors.Is(err, context.DeadlineExceeded)", err)
	}
}

// An exported GIT_DIR could make a removal's safety gate read the wrong repo.
func TestGitSubprocessIgnoresRepositoryEnvironment(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_SYSTEM", "/dev/null")

	r := NewTimed(2, 0)
	elsewhere, target := t.TempDir(), t.TempDir()
	for _, dir := range []string{elsewhere, target} {
		if _, err := r(context.Background(), dir, "git", "init", "-q"); err != nil {
			t.Fatal(err)
		}
	}

	t.Setenv("GIT_DIR", filepath.Join(elsewhere, ".git"))
	t.Setenv("GIT_WORK_TREE", elsewhere)
	t.Setenv("GIT_INDEX_FILE", filepath.Join(elsewhere, ".git", "index"))
	t.Setenv("GIT_COMMON_DIR", filepath.Join(elsewhere, ".git"))

	out, err := r(context.Background(), target, "git", "rev-parse", "--show-toplevel")
	if err != nil {
		t.Fatal(err)
	}
	got, err := filepath.EvalSymlinks(strings.TrimSpace(string(out)))
	if err != nil {
		t.Fatal(err)
	}
	want, err := filepath.EvalSymlinks(target)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Errorf("git resolved to %q, want %q: the ambient GIT_DIR overrode the directory selection", got, want)
	}
}

// A background grandchild holding the pipes keeps Wait from seeing EOF unless the group dies.
func TestRunnerKillsWholeProcessGroupOnCancel(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("process groups are not portable to windows")
	}
	r := NewTimed(2, 0)
	ctx, cancel := context.WithCancel(context.Background())

	done := make(chan error, 1)
	go func() {
		_, err := r(ctx, "", "sh", "-c", "sleep 30 & wait")
		done <- err
	}()

	time.Sleep(300 * time.Millisecond) // let the shell fork its background child
	cancel()

	select {
	case err := <-done:
		if err == nil {
			t.Error("want an error from a cancelled command")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("runner call did not return after cancellation: a grandchild is still holding the output pipe open")
	}
}

// A caller must see a line before the command exits.
func TestStreamWritesOutputAsItArrivesRatherThanBuffering(t *testing.T) {
	stream := NewStreamTimed(2, 0)
	var buf syncBuffer
	done := make(chan error, 1)
	go func() {
		done <- stream(context.Background(), "", &buf, "sh", "-c", "echo first; sleep 0.3; echo second")
	}()

	// The gap between the two lines is the observation window, so poll rather than sleep.
	deadline := time.Now().Add(250 * time.Millisecond)
	for !strings.Contains(buf.String(), "first") && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if !strings.Contains(buf.String(), "first") {
		t.Fatal("\"first\" never arrived before the command finished: output is being buffered, not streamed")
	}
	if strings.Contains(buf.String(), "second") {
		t.Error("\"second\" arrived too early: the sleep between the two lines was not respected")
	}

	if err := <-done; err != nil {
		t.Fatalf("Stream: %v", err)
	}
	if !strings.Contains(buf.String(), "second") {
		t.Errorf("final output = %q, want both lines", buf.String())
	}
}

// syncBuffer is a bytes.Buffer safe for one writer and one polling reader.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.String()
}

// Setup commands and agents depend on the inherited environment, so only git is scrubbed.
func TestNonGitSubprocessKeepsTheEnvironment(t *testing.T) {
	t.Setenv("GIT_DIR", "/somewhere/else/.git")
	out, err := NewTimed(2, 0)(context.Background(), "", "sh", "-c", "printf %s \"$GIT_DIR\"")
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != "/somewhere/else/.git" {
		t.Errorf("GIT_DIR reached sh as %q, want it untouched", out)
	}
}

// A translated git's "N files changed" summary would parse as a repo with no changes.
func TestGitRunsInTheCLocale(t *testing.T) {
	t.Setenv("LANG", "fr_FR.UTF-8")
	t.Setenv("LC_ALL", "fr_FR.UTF-8")
	t.Setenv("LC_MESSAGES", "fr_FR.UTF-8")

	env := childEnv("git")

	if !slices.Contains(env, "LC_ALL=C") {
		t.Errorf("git env does not pin the locale: %v", env)
	}
	for _, kv := range env {
		if strings.Contains(kv, "fr_FR") {
			t.Errorf("git env keeps the caller's locale %q", kv)
		}
	}
	if childEnv("less") != nil {
		t.Error("a program other than git no longer inherits the environment")
	}
}

func TestExitErrorMatchers(t *testing.T) {
	exit := fmt.Errorf("wrapped: %w", &ExitError{Cmd: "git", Code: 128, Stderr: "fatal: bad revision 'x'"})
	plain := errors.New("bad revision")

	if !ExitedWith(exit, 128) || ExitedWith(exit, 1) || ExitedWith(plain, 128) {
		t.Error("ExitedWith matched the wrong errors")
	}
	if !StderrContains(exit, "no merge base", "bad revision") || StderrContains(exit, "no merge base") || StderrContains(plain, "bad revision") {
		t.Error("StderrContains matched the wrong errors")
	}
	if code, ok := ExitCode(exit); code != 128 || !ok {
		t.Errorf("ExitCode(exit) = %d, %v, want 128, true", code, ok)
	}
	if code, ok := ExitCode(plain); code != 0 || ok {
		t.Errorf("ExitCode(plain) = %d, %v, want 0, false", code, ok)
	}
}
