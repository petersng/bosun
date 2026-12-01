package testutil

import (
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/petersng/bosun/internal/xexec"
)

// RequireTmuxVar turns a tmux-absent run from a skip into a failure, so CI
// cannot quietly lose all tmux coverage and still pass.
const RequireTmuxVar = "BOSUN_TEST_REQUIRE_TMUX"

// RequireTmux skips the test when tmux is absent, or fails it when
// RequireTmuxVar asks for that instead.
func RequireTmux(t *testing.T) {
	t.Helper()
	_, err := exec.LookPath("tmux")
	if err == nil {
		return
	}
	if os.Getenv(RequireTmuxVar) != "" {
		t.Fatalf("tmux is not installed and %s is set: %v", RequireTmuxVar, err)
	}
	t.Skip("tmux not installed")
}

// NewTmuxSocket returns a fresh bosun-test-<random> socket. It returns raw
// values, not a tmux.Client, to avoid an import cycle with tmux's tests.
func NewTmuxSocket(t *testing.T) (socket string, runner xexec.Runner) {
	t.Helper()
	RequireTmux(t)
	socket = fmt.Sprintf("bosun-test-%x", rand.Uint64())
	t.Cleanup(func() {
		_ = exec.Command("tmux", "-L", socket, "kill-server").Run()
		if err := os.Remove(tmuxSocketPath(socket)); err != nil && !os.IsNotExist(err) {
			t.Errorf("removing test socket file: %v", err)
		}
	})
	return socket, GitRunner()
}

// tmuxSocketPath mirrors tmux's resolution: tmux-<uid>/name under TMUX_TMPDIR
// when it exists, else /tmp.
func tmuxSocketPath(name string) string {
	base := "/tmp"
	if dir := os.Getenv("TMUX_TMPDIR"); dir != "" {
		if info, err := os.Stat(dir); err == nil && info.IsDir() {
			base = dir
		}
	}
	return filepath.Join(base, fmt.Sprintf("tmux-%d", os.Getuid()), name)
}
