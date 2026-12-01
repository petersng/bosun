// Package version carries the build identity of the binary.
package version

import (
	"runtime/debug"
	"strings"
)

const dev = "0.0.0-dev"

// Version is set at release time with
// -ldflags "-X github.com/petersng/bosun/internal/version.Version=...".
// Any build without it reports the module version Go recorded instead: a
// release tag for `go install`, or a VCS pseudo-version for a plain `go build`
// in a git checkout.
var Version = dev

func init() {
	if info, ok := debug.ReadBuildInfo(); ok {
		Version = resolve(Version, info.Main.Version)
	}
}

// resolve returns linked unless it is the dev default and the module version
// names a real release or pseudo-version.
func resolve(linked, module string) string {
	if linked != dev || module == "" || module == "(devel)" {
		return linked
	}
	return strings.TrimPrefix(module, "v")
}
