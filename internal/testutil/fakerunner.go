// Package testutil holds shared test fixtures: a fake runner, git repos, tmux
// sockets and ptys. Only *_test.go files should import it.
package testutil

import (
	"context"
	"fmt"
	"strings"

	"github.com/petersng/bosun/internal/xexec"
)

// Key identifies one recorded command. Dir is part of it so a command run in
// the wrong worktree finds no recording.
type Key struct {
	Dir  string
	Line string
}

// Result is one recorded answer for FakeRunner.
type Result struct {
	Stdout string
	Err    error
}

// FakeRunner returns an xexec.Runner answering from recorded output, keyed by
// dir and the space-joined command line. An unrecorded command is an error.
func FakeRunner(recorded map[Key]Result) xexec.Runner {
	return func(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
		key := Key{Dir: dir, Line: strings.Join(append([]string{name}, args...), " ")}
		res, ok := recorded[key]
		if !ok {
			return nil, fmt.Errorf("testutil.FakeRunner: no recorded result for %q in %q", key.Line, key.Dir)
		}
		return []byte(res.Stdout), res.Err
	}
}
