//go:build linux

package testutil

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// ptyReapTimeout bounds cleanup's wait for a killed child to be reaped.
const ptyReapTimeout = 10 * time.Second

// PTY is a child on a test-owned pseudo-terminal, since tmux refuses to attach
// a client whose stdin is not a terminal.
type PTY struct {
	done chan struct{}
	code int
	out  syncBuffer
}

// StartPTY runs argv with exactly env as session leader of a cols by rows pty.
// Output is drained as it arrives so the child never blocks on a full terminal.
// Cleanup kills the child if still running.
func StartPTY(t *testing.T, argv, env []string, cols, rows int) *PTY {
	t.Helper()
	master, slave, err := openPTY(cols, rows)
	if err != nil {
		t.Fatalf("opening a pty: %v", err)
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = env
	cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
	// Ctty names a descriptor in the child, where the terminal is stdin.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
	err = cmd.Start()
	// Only the child may hold the terminal side open, or the master never
	// sees the terminal close when the child exits.
	_ = slave.Close()
	if err != nil {
		_ = master.Close()
		t.Fatalf("starting %v on a pty: %v", argv, err)
	}

	p := &PTY{done: make(chan struct{})}
	go func() { _, _ = io.Copy(&p.out, master) }()
	go func() {
		_ = cmd.Wait()
		p.code = cmd.ProcessState.ExitCode()
		close(p.done)
	}()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		if _, exited := p.Wait(ptyReapTimeout); !exited {
			t.Errorf("%v was still running %v after being killed", argv, ptyReapTimeout)
		}
		_ = master.Close()
	})
	return p
}

// Wait waits up to timeout for the child to exit, returning its code (-1 for a
// signal) and true, or false while it still runs.
func (p *PTY) Wait(timeout time.Duration) (code int, exited bool) {
	select {
	case <-p.done:
		return p.code, true
	case <-time.After(timeout):
		return 0, false
	}
}

// Output is everything the child has written so far, escapes included.
func (p *PTY) Output() string {
	return p.out.String()
}

// OpenPTY opens a pty pair for a test that hands the terminal side to code under
// test as its stdout; both ends close when the test ends.
func OpenPTY(t *testing.T) (master, slave *os.File) {
	t.Helper()
	master, slave, err := openPTY(80, 24)
	if err != nil {
		t.Skipf("no pty: %v", err)
	}
	t.Cleanup(func() { _ = master.Close(); _ = slave.Close() })
	return master, slave
}

// openPTY opens a cols by rows pty pair. The master is non-blocking, so
// closing it ends a read in progress.
func openPTY(cols, rows int) (master, slave *os.File, err error) {
	fd, err := unix.Open("/dev/ptmx", unix.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, err
	}
	master = os.NewFile(uintptr(fd), "/dev/ptmx")
	defer func() {
		if err != nil {
			_ = master.Close()
		}
	}()
	if err = unix.IoctlSetPointerInt(fd, unix.TIOCSPTLCK, 0); err != nil {
		return nil, nil, fmt.Errorf("unlocking the terminal side: %w", err)
	}
	n, err := unix.IoctlGetUint32(fd, unix.TIOCGPTN)
	if err != nil {
		return nil, nil, fmt.Errorf("reading the terminal number: %w", err)
	}
	if err = unix.IoctlSetWinsize(fd, unix.TIOCSWINSZ, &unix.Winsize{Col: uint16(cols), Row: uint16(rows)}); err != nil {
		return nil, nil, fmt.Errorf("setting the window size: %w", err)
	}
	slave, err = os.OpenFile(fmt.Sprintf("/dev/pts/%d", n), os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		return nil, nil, err
	}
	return master, slave, nil
}

// syncBuffer is a bytes.Buffer safe for one writer and a concurrent reader.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

// Write appends b.
func (s *syncBuffer) Write(b []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.Write(b)
}

// String returns everything written so far.
func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.String()
}
