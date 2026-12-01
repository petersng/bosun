package tmux

import (
	"context"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/petersng/bosun/internal/testutil"
)

// capturePanes starts one session per script and returns their pane ids once each
// has printed "ready".
func capturePanes(t *testing.T, c Client, scripts ...string) []string {
	t.Helper()
	var targets []string
	for i, script := range scripts {
		name := "cap" + string(rune('a'+i))
		newSession(t, c, name, 40, 6, `bash -c '`+script+`; echo ready; exec cat'`)
		out, err := c.run(ctx(t), "display-message", "-p", "-t", sessionPaneTarget(name), "#{pane_id}")
		if err != nil {
			t.Fatal(err)
		}
		target := strings.TrimSpace(string(out))
		testutil.WaitUntil(t, 5*time.Second, name+" never printed ready", func() bool {
			lines, err := c.Capture(ctx(t), target, false)
			return err == nil && strings.Contains(strings.Join(lines, "\n"), "ready")
		})
		targets = append(targets, target)
	}
	return targets
}

// countCalls wraps c's runner, counting every tmux process it starts.
func countCalls(c *Client) *atomic.Int64 {
	var n atomic.Int64
	inner := c.Runner
	c.Runner = func(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
		n.Add(1)
		return inner(ctx, dir, name, args...)
	}
	return &n
}

// perPane is what Capture reads for each target, one call apiece.
func perPane(t *testing.T, c Client, targets []string) map[string][]string {
	t.Helper()
	want := map[string][]string{}
	for _, target := range targets {
		lines, err := c.Capture(ctx(t), target, false)
		if err != nil {
			t.Fatal(err)
		}
		want[target] = lines
	}
	return want
}

// CaptureMany matches Capture on a real server, including blank lines, wide runes, and a
// line shaped like the batch markers.
func TestCaptureManyMatchesCaptureOnARealServer(t *testing.T) {
	c := newTestClient(t)
	targets := capturePanes(t, c,
		`printf "first\n\n  indented\n"`,
		`printf "bosun-capture-x-1\nwide 漢字\n"`,
		`printf "Continue? (y/n)\n"`,
	)
	want := perPane(t, c, targets)

	calls := countCalls(&c)
	got, err := c.CaptureMany(ctx(t), targets)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("CaptureMany = %q, want per-pane Capture's %q", got, want)
	}
	if n := calls.Load(); n != 1 {
		t.Errorf("tmux ran %d times, want 1", n)
	}
}

func TestCaptureManySkipsAPaneKilledMidway(t *testing.T) {
	c := newTestClient(t)
	targets := capturePanes(t, c, `echo one`, `echo two`, `echo three`)
	want := perPane(t, c, []string{targets[0], targets[2]})
	if _, err := c.run(ctx(t), "kill-session", "-t", SessionTarget("capb")); err != nil {
		t.Fatal(err)
	}

	got, err := c.CaptureMany(ctx(t), targets)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("CaptureMany = %q, want %q with the killed pane left out", got, want)
	}
}
