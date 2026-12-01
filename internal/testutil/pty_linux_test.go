package testutil

import (
	"os"
	"strings"
	"testing"
	"time"
)

// StartPTY gives the child a sized controlling terminal, and Wait's code and Output come
// back.
func TestStartPTYGivesTheChildASizedControllingTerminal(t *testing.T) {
	script := `[ -t 0 ] && stty size </dev/tty && exit 7`
	p := StartPTY(t, []string{"sh", "-c", script}, []string{"PATH=" + os.Getenv("PATH")}, 100, 30)

	if code, exited := p.Wait(10 * time.Second); !exited || code != 7 {
		t.Fatalf("Wait = %d, %v, want 7, true: the child's stdin was not a terminal", code, exited)
	}
	WaitUntil(t, 10*time.Second, "Output never showed the child's 30 by 100 terminal", func() bool {
		return strings.Contains(p.Output(), "30 100")
	})
}

func TestPTYWaitReportsAChildStillRunning(t *testing.T) {
	p := StartPTY(t, []string{"sleep", "30"}, []string{"PATH=" + os.Getenv("PATH")}, 80, 24)

	if code, exited := p.Wait(100 * time.Millisecond); exited {
		t.Errorf("Wait = %d, true, want false while sleep is still running", code)
	}
}
