package testutil

import (
	"os"
	"os/exec"
	"testing"
	"time"
)

// ProcessExited reports a running process as alive and an unreaped zombie as exited.
func TestProcessExited(t *testing.T) {
	if _, err := os.Stat("/proc/self/stat"); err != nil {
		t.Skipf("no /proc to read a zombie's state from: %v", err)
	}

	if ProcessExited(os.Getpid()) {
		t.Errorf("ProcessExited(%d) = true for the running test process", os.Getpid())
	}

	zombie := exec.Command("sh", "-c", "exit 0")
	if err := zombie.Start(); err != nil {
		t.Fatal(err)
	}
	WaitUntil(t, 5*time.Second, "an unreaped child that exited never read as exited", func() bool {
		return ProcessExited(zombie.Process.Pid)
	})
	if err := zombie.Wait(); err != nil {
		t.Fatal(err)
	}
}
