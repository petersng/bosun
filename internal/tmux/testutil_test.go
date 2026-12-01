package tmux

import (
	"context"
	"testing"

	"github.com/petersng/bosun/internal/testutil"
)

// newTestClient returns a Client on its own private socket (see testutil.NewTmuxSocket).
func newTestClient(t *testing.T) Client {
	socket, runner := testutil.NewTmuxSocket(t)
	return Client{Socket: socket, ConfPath: "/dev/null", Runner: runner}
}

// ctx returns a bounded context so a hung tmux fails the test instead of the suite.
func ctx(t *testing.T) context.Context {
	return testutil.Context(t)
}
