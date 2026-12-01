package tmux

import (
	"strings"
	"testing"
	"time"

	"github.com/petersng/bosun/internal/testutil"
)

// A # in the message must be shown, not expanded.
func TestAnnounceReachesOnlyTheSessionsClients(t *testing.T) {
	c := newTestClient(t)
	newSession(t, c, "bosun/one", 80, 24, "sh")
	newSession(t, c, "bosun/two", 80, 24, "sh")
	one, _ := attachClient(t, c, "attach", "-t", "=bosun/one")
	two := testutil.StartPTY(t, []string{"tmux", "-L", c.Socket, "attach", "-t", "=bosun/two"}, clientEnv(), 100, 30)
	waitClients(t, c, 2, "the second client never attached")

	if err := c.Announce(ctx(t), "bosun/one", "bosun: one setup #S done"); err != nil {
		t.Fatalf("Announce: %v", err)
	}
	waitForOutput(t, one, "setup #S done")
	time.Sleep(200 * time.Millisecond)
	if strings.Contains(two.Output(), "setup #S done") {
		t.Errorf("a client on another session saw the announcement:\n%s", two.Output())
	}
}

func TestAnnounceWithNobodyAttachedIsNotAnError(t *testing.T) {
	c := newTestClient(t)
	newSession(t, c, "bosun/one", 80, 24, "sh")
	if err := c.Announce(ctx(t), "bosun/one", "done"); err != nil {
		t.Errorf("Announce with no clients = %v, want nil", err)
	}
}
