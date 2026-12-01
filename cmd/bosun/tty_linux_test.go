package main

import (
	"bytes"
	"io"
	"testing"

	"github.com/petersng/bosun/internal/testutil"
)

// lsOnATerminal runs args through run with stdout on a pty, so color is decided
// exactly as for a user's terminal, and returns what was written there.
func lsOnATerminal(t *testing.T, args ...string) string {
	t.Helper()
	master, slave := testutil.OpenPTY(t)
	read := make(chan string)
	go func() {
		var out bytes.Buffer
		_, _ = io.Copy(&out, master)
		read <- out.String()
	}()
	var errOut bytes.Buffer
	if code := run(args, slave, &errOut); code != 0 {
		t.Fatalf("%v exited %d: %s", args, code, &errOut)
	}
	_ = slave.Close()
	return <-read
}
