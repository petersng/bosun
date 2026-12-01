package tmux

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/petersng/bosun/internal/testutil"
)

// scrubLocale unsets LANG, LC_*, and TMUX (which would mask the locale), reproducing
// the C locale tmux hits under cron, systemd, and minimal containers.
func scrubLocale(t *testing.T) {
	t.Helper()
	for _, kv := range os.Environ() {
		name, value, ok := strings.Cut(kv, "=")
		if !ok || (name != "LANG" && name != "TMUX" && !strings.HasPrefix(name, "LC_")) {
			continue
		}
		os.Unsetenv(name)
		t.Cleanup(func() { os.Setenv(name, value) })
	}
}

// Under the C locale tmux's -F can replace a tab delimiter with an underscore.
func TestPanesSurvivesPOSIXLocale(t *testing.T) {
	scrubLocale(t)
	c := newTestClient(t)
	newSession(t, c, "mysess", 80, 24, "cat")

	panes, err := c.Panes(ctx(t))
	if err != nil {
		t.Fatalf("Panes err = %v, want nil under a scrubbed locale", err)
	}
	pane, ok := panes["mysess"]
	if !ok {
		t.Fatalf("panes = %+v, want an entry for mysess even with no locale set", panes)
	}
	if pane.Dead {
		t.Error("Dead = true, want a live pane")
	}
}

func TestPaneStatusSurvivesPOSIXLocale(t *testing.T) {
	scrubLocale(t)
	c := newTestClient(t)
	newSession(t, c, "mysess", 80, 24, "cat")

	pid, dead, err := c.PaneStatus(ctx(t), "mysess")
	if err != nil {
		t.Fatalf("PaneStatus err = %v, want nil under a scrubbed locale", err)
	}
	if dead {
		t.Error("dead = true, want a live pane")
	}
	if pid == 0 {
		t.Error("pid = 0, want a real pid")
	}
}

// The cursor is moved first so each field is checked, not just zeros.
func TestPaneCursorSurvivesPOSIXLocale(t *testing.T) {
	scrubLocale(t)
	c := newTestClient(t)
	newSession(t, c, "mysess", 80, 24, "cat")
	if err := c.SendKeys(ctx(t), "mysess", "abc"); err != nil {
		t.Fatal(err)
	}

	var x, y int
	var alt bool
	var err error
	testutil.WaitUntil(t, 5*time.Second, "PaneCursor never reported the cursor at column 3", func() bool {
		x, y, alt, err = c.PaneCursor(ctx(t), "mysess")
		return err != nil || x == 3
	})
	if err != nil {
		t.Fatalf("PaneCursor err = %v, want nil under a scrubbed locale", err)
	}
	if x != 3 || y != 0 || alt {
		t.Errorf("PaneCursor = (%d, %d, %v), want (3, 0, false) after typing three characters", x, y, alt)
	}
}

func TestPanesFieldCountMismatchIsAnError(t *testing.T) {
	const collapsed = "mysess_mysess:0.0_0_0_1700000000_80_24_12345"
	c := Client{
		Socket: "unused", ConfPath: "/dev/null",
		Runner: func(context.Context, string, string, ...string) ([]byte, error) {
			return []byte(collapsed + "\n"), nil
		},
	}
	panes, err := c.Panes(context.Background())
	if err == nil {
		t.Fatalf("Panes = %+v, %v, want an error for a line with the wrong field count", panes, err)
	}
	if !strings.Contains(err.Error(), collapsed) {
		t.Errorf("err = %v, want it to name the offending line %q", err, collapsed)
	}
}
