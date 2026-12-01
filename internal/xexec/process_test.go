package xexec_test

import (
	"os"
	"testing"

	"github.com/petersng/bosun/internal/testutil"
	"github.com/petersng/bosun/internal/xexec"
)

func TestProcessAlive(t *testing.T) {
	if !xexec.ProcessAlive(os.Getpid()) {
		t.Error("ProcessAlive = false for the running test process")
	}
	// pid 1 belongs to root, so kill(1, 0) answers EPERM for anyone else.
	if !xexec.ProcessAlive(1) {
		t.Error("ProcessAlive = false for pid 1")
	}
	if xexec.ProcessAlive(0) || xexec.ProcessAlive(-1) {
		t.Error("ProcessAlive = true for a pid that names a process group")
	}
	if xexec.ProcessAlive(testutil.DeadPID(t)) {
		t.Error("ProcessAlive = true for a reaped process")
	}
}
