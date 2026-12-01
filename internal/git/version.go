package git

import (
	"context"
	"regexp"

	"github.com/petersng/bosun/internal/xexec"
)

// versionPattern reads the major.minor leading the third field of `git --version`,
// ignoring any platform suffix such as "(Apple Git-1)".
var versionPattern = regexp.MustCompile(`^\S+\s+\S+\s+(\d+)\.(\d+)(?:\.|\s|$)`)

// Version returns git's major and minor version from `git --version`.
func Version(ctx context.Context, r xexec.Runner) (major, minor int, err error) {
	return xexec.Version(ctx, r, versionPattern, "git", "--version")
}
