package testutil

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// Cleanup stops the server and removes its socket file.
func TestNewTmuxSocketRemovesSocketFileOnCleanup(t *testing.T) {
	RequireTmux(t)

	var path string
	t.Run("child", func(t *testing.T) {
		socket, _ := NewTmuxSocket(t)
		if out, err := exec.Command("tmux", "-L", socket, "-f", "/dev/null",
			"new-session", "-d", "-s", "mysess", "cat").CombinedOutput(); err != nil {
			t.Fatalf("new-session: %v\n%s", err, out)
		}
		path = tmuxSocketPath(socket)
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("socket file %s missing before cleanup even ran: %v", path, err)
		}
	})

	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("socket file %s still present after cleanup: stat err = %v", path, err)
	}
}

// gateHelperVar runs TestRequireTmuxGate in a re-executed test binary.
const gateHelperVar = "BOSUN_TEST_TMUX_GATE_HELPER"

// This gate runs only in TestTmuxAbsenceFailsWhenRequired's child process, where its
// "fails" half should fail.
func TestRequireTmuxGate(t *testing.T) {
	if os.Getenv(gateHelperVar) == "" {
		t.Skip("helper for TestTmuxAbsenceFailsWhenRequired")
	}
	t.Run("skips", func(t *testing.T) {
		t.Setenv(RequireTmuxVar, "")
		RequireTmux(t)
	})
	t.Run("fails", func(t *testing.T) {
		t.Setenv(RequireTmuxVar, "1")
		RequireTmux(t)
	})
}

// A missing tmux fails the test when RequireTmuxVar is set, and skips it otherwise.
func TestTmuxAbsenceFailsWhenRequired(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run=^TestRequireTmuxGate$", "-test.v")
	cmd.Env = []string{"PATH=", gateHelperVar + "=1"}
	out, err := cmd.CombinedOutput()

	if err == nil {
		t.Fatalf("the gate passed with %s set, so a tmux-less CI would still report green:\n%s", RequireTmuxVar, out)
	}
	for _, want := range []string{
		"--- SKIP: TestRequireTmuxGate/skips",
		"--- FAIL: TestRequireTmuxGate/fails",
		RequireTmuxVar,
		"not found",
	} {
		if !strings.Contains(string(out), want) {
			t.Errorf("child output is missing %q:\n%s", want, out)
		}
	}
}
