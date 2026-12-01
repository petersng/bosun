package tmux

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/petersng/bosun/internal/testutil"
)

// TestFlagKeyDetachesOnlyOnceTheFlagIsWritten presses the flag key on a real
// client: a flag that lands detaches it, and one that fails keeps it attached.
func TestFlagKeyDetachesOnlyOnceTheFlagIsWritten(t *testing.T) {
	for _, tc := range []struct {
		name     string
		code     int
		detaches bool
	}{
		{"flagged", 0, true},
		{"failed", 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newTestClient(t)
			dir := t.TempDir()
			c.ConfPath = filepath.Join(dir, "tmux.conf")
			flag := filepath.Join(dir, "flag")
			script := fmt.Sprintf("#!/bin/sh\necho \"$1\" > %s/flagged\nexit %d\n", dir, tc.code)
			if err := os.WriteFile(flag, []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			opts := ConfOptions{DetachKey: []string{"C-]"}, FlagKey: []string{"M-x"}, FlagCommand: []string{flag}, UserConfPath: filepath.Join(dir, "user.conf")}
			if err := EnsureConf(ctx(t), c, c.ConfPath, opts); err != nil {
				t.Fatalf("EnsureConf: %v", err)
			}
			session := SessionPrefix + "demo"
			newSession(t, c, session, 80, 20, "cat")
			p := testutil.StartPTY(t, []string{"tmux", "-L", c.Socket, "attach", "-t", SessionTarget(session)}, clientEnv(), 100, 30)
			waitForClient(t, c, session)

			sendKey(t, c, clientNames(t, c, session)[0], "M-x")
			waitForFile(t, filepath.Join(dir, "flagged"), session+"\n")
			if tc.detaches {
				testutil.WaitUntil(t, 5*time.Second, "client still attached after the flag", func() bool {
					return len(clientNames(t, c, session)) == 0
				})
				return
			}
			// The failure message proves the binding finished without detaching.
			waitForOutput(t, p, "could not flag this task")
			if len(clientNames(t, c, session)) == 0 {
				t.Error("client detached although the flag failed")
			}
		})
	}
}
