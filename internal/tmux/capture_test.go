package tmux

import (
	"context"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/petersng/bosun/internal/xexec"
)

// chainRunner fakes a tmux server running a chained call in order, abandoning the
// rest at the first missing pane. It records every call.
type chainRunner struct {
	screens map[string][]string
	calls   [][]string
}

func (r *chainRunner) run(_ context.Context, _, _ string, args ...string) ([]byte, error) {
	r.calls = append(r.calls, args)
	var out strings.Builder
	for cmd := range strings.SplitSeq(strings.Join(args[4:], "\x00"), "\x00;\x00") {
		f := strings.Split(cmd, "\x00")
		target := f[slices.Index(f, "-t")+1]
		if f[0] == "display-message" {
			out.WriteString(f[len(f)-1] + "\n")
			continue
		}
		screen, ok := r.screens[target]
		if !ok {
			return []byte(out.String()), &xexec.ExitError{Cmd: "tmux", Code: 1, Stderr: "can't find pane: " + target + "\n"}
		}
		out.WriteString(strings.Join(screen, "\n") + "\n")
	}
	return []byte(out.String()), nil
}

func TestCaptureManyReadsEveryPaneInOneCall(t *testing.T) {
	r := &chainRunner{screens: map[string][]string{
		"%1": {"one", "", "(y/n)"},
		"%2": {"", ""},
		"%3": {"three"},
	}}
	c := Client{Socket: "sock", ConfPath: "/dev/null", Runner: r.run}

	got, err := c.CaptureMany(ctx(t), []string{"%1", "%2", "%3"})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, r.screens) {
		t.Errorf("CaptureMany = %q, want %q", got, r.screens)
	}
	if len(r.calls) != 1 {
		t.Errorf("tmux ran %d times, want 1", len(r.calls))
	}
}

// The chain tmux abandoned at the missing pane is resumed past it.
func TestCaptureManyFallsBackPastAMissingPane(t *testing.T) {
	r := &chainRunner{screens: map[string][]string{
		"%1": {"one"},
		"%3": {"three"},
		"%4": {"four"},
	}}
	c := Client{Socket: "sock", ConfPath: "/dev/null", Runner: r.run}

	got, err := c.CaptureMany(ctx(t), []string{"%1", "%2", "%3", "%4"})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, r.screens) {
		t.Errorf("CaptureMany = %q, want %q with the missing %%2 left out", got, r.screens)
	}
	if len(r.calls) != 3 {
		t.Errorf("tmux ran %d times, want 3: the chain, %%2 alone, then the rest", len(r.calls))
	}
}

// Only a missing pane is stepped past; other failures keep what came back.
func TestCaptureManyReturnsOtherFailures(t *testing.T) {
	calls := 0
	c := Client{Socket: "sock", ConfPath: "/dev/null", Runner: func(context.Context, string, string, ...string) ([]byte, error) {
		calls++
		return nil, &xexec.ExitError{Cmd: "tmux", Code: 1, Stderr: "no server running on /tmp/tmux-1000/sock\n"}
	}}

	got, err := c.CaptureMany(ctx(t), []string{"%1", "%2"})
	if !isNoServer(err) || len(got) != 0 {
		t.Errorf("CaptureMany = %q, %v, want nothing and the no-server error", got, err)
	}
	if calls != 1 {
		t.Errorf("tmux ran %d times, want 1", calls)
	}
}

func TestCaptureManySplitsALongListIntoChunks(t *testing.T) {
	r := &chainRunner{screens: map[string][]string{}}
	var targets []string
	for i := range 2*captureChunk + 1 {
		target := "%" + strconv.Itoa(i)
		targets = append(targets, target)
		r.screens[target] = []string{"pane " + target}
	}
	c := Client{Socket: "sock", ConfPath: "/dev/null", Runner: r.run}

	got, err := c.CaptureMany(ctx(t), targets)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, r.screens) {
		t.Errorf("CaptureMany read %d screens, want %d", len(got), len(r.screens))
	}
	if len(r.calls) != 3 {
		t.Errorf("tmux ran %d times, want 3 chunks", len(r.calls))
	}
}
