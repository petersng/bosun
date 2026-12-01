package tmux

import (
	"context"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"

	"github.com/petersng/bosun/internal/xexec"
)

// captureChunk bounds the panes per chained call: each adds ~85 bytes of argv, and
// past tmux's ~16KB message limit the whole call fails with "command too long".
const captureChunk = 64

// CaptureMany returns each target's visible screen as Capture reads it, in one tmux
// call. A pane gone since listing is left out; any other failure is returned with
// every screen read before it.
func (c Client) CaptureMany(ctx context.Context, targets []string) (map[string][]string, error) {
	screens := make(map[string][]string, len(targets))
	for len(targets) > 0 {
		chunk := targets[:min(len(targets), captureChunk)]
		done, err := c.captureChain(ctx, chunk, screens)
		if err == nil || done == len(chunk) {
			targets = targets[len(chunk):]
			continue
		}
		if !isNoSuchTarget(err) {
			return screens, err
		}
		// tmux abandons a chain at its first missing pane, so that pane is asked alone
		// before the rest go on.
		failed := targets[done]
		screen, err := c.Capture(ctx, failed, false)
		switch {
		case err == nil:
			screens[failed] = screen
		case !isNoSuchTarget(err):
			return screens, err
		}
		targets = targets[done+1:]
	}
	return screens, nil
}

// captureChain captures targets in one chained call, each screen led by a marker
// holding a per-call nonce. It returns how many screens closed, which on failure is
// the index of the target tmux stopped at.
func (c Client) captureChain(ctx context.Context, targets []string, screens map[string][]string) (int, error) {
	nonce := strconv.FormatUint(rand.Uint64(), 36)
	marker := func(i int) string { return "bosun-capture-" + nonce + "-" + strconv.Itoa(i) }

	var args []string
	for i, t := range targets {
		args = append(args, "display-message", "-p", "-t", t, marker(i), ";", "capture-pane", "-p", "-t", t, ";")
	}
	args = append(args, "display-message", "-p", "-t", targets[len(targets)-1], marker(len(targets)))
	out, err := c.run(ctx, args...)

	lines := strings.Split(string(out), "\n")
	start := slices.Index(lines, marker(0)) + 1
	if start == 0 {
		return 0, err
	}
	for i, t := range targets {
		end := slices.Index(lines[start:], marker(i+1))
		if end < 0 {
			return i, err
		}
		screens[t] = captureLines(lines[start : start+end])
		start += end + 1
	}
	return len(targets), err
}

// captureLines splits a pane like Capture, so an empty pane reads as one empty line.
func captureLines(lines []string) []string {
	if len(lines) == 0 {
		return []string{""}
	}
	return lines
}

// isNoSuchTarget reports whether err is tmux failing to resolve a -t target, such as
// a pane that exited after being listed.
func isNoSuchTarget(err error) bool {
	return xexec.StderrContains(err, "can't find ")
}
