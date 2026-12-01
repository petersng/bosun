package xexec_test

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/petersng/bosun/internal/testutil"
	"github.com/petersng/bosun/internal/xexec"
)

// neverExits prints a background child's pid and blocks, so a test can check the whole tree died.
const neverExits = "sleep 300 & echo $!; wait"

// The deadline must kill the process tree, not merely stop waiting for it.
func TestNewTimedKillsACommandThatWouldNeverExit(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("process groups are not portable to windows")
	}
	var out []byte
	err := runWithin(t, 5*time.Second, func() error {
		var runErr error
		out, runErr = xexec.NewTimed(2, 100*time.Millisecond)(context.Background(), "", "sh", "-c", neverExits)
		return runErr
	})
	assertTimedOut(t, err)
	assertProcessGone(t, backgroundPID(t, string(out)))
}

// setup_timeout is all that stops a wedged install hanging `bosun new`.
func TestNewStreamTimedKillsACommandThatWouldNeverExit(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("process groups are not portable to windows")
	}
	var buf xexec.SyncBuffer
	err := runWithin(t, 5*time.Second, func() error {
		return xexec.NewStreamTimed(2, 100*time.Millisecond)(context.Background(), "", &buf, "sh", "-c", neverExits)
	})
	assertTimedOut(t, err)
	assertProcessGone(t, backgroundPID(t, buf.String()))
}

// runWithin runs call on a goroutine so a hang fails as an assertion, not a binary timeout.
func runWithin(t *testing.T, limit time.Duration, call func() error) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- call() }()
	select {
	case err := <-done:
		return err
	case <-time.After(limit):
		t.Fatalf("the call had not returned after %v: nothing bounded a command that never exits", limit)
		return nil
	}
}

// assertTimedOut checks a timeout is distinguishable from a command failing on its own.
func assertTimedOut(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("want an error once the timeout elapses, got nil")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v, want errors.Is(err, context.DeadlineExceeded)", err)
	}
	var exit *xexec.ExitError
	if errors.As(err, &exit) {
		t.Errorf("err = %v, reads as a command that exited %d rather than as a timeout", err, exit.Code)
	}
}

// backgroundPID reads the pid neverExits printed.
func backgroundPID(t *testing.T, out string) int {
	t.Helper()
	pid, err := strconv.Atoi(strings.TrimSpace(out))
	if err != nil {
		t.Fatalf("output = %q, want the background pid: %v", out, err)
	}
	return pid
}

// assertProcessGone waits for pid to exit, counting a zombie as exited.
func assertProcessGone(t *testing.T, pid int) {
	t.Helper()
	testutil.WaitUntil(t, 5*time.Second, fmt.Sprintf("pid %d is still running: the timeout returned but left the process tree behind", pid), func() bool {
		return testutil.ProcessExited(pid)
	})
}
