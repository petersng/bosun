package tmux

import (
	"context"
	"regexp"

	"github.com/petersng/bosun/internal/xexec"
)

// versionPattern keeps only the leading major.minor of `tmux -V`, which may read
// "tmux 3.3a", "tmux 3.5-rc" or "tmux next-3.6".
var versionPattern = regexp.MustCompile(`^tmux (?:next-)?(\d+)\.(\d+)`)

// Version returns the major and minor of the tmux on PATH, not a Client's server,
// since the next command may start a newer binary than the running server.
func Version(ctx context.Context, r xexec.Runner) (major, minor int, err error) {
	return xexec.Version(ctx, r, versionPattern, "tmux", "-V")
}
