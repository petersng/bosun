package tmux

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/petersng/bosun/internal/testutil"
)

// tmux must expand #{client_width} inside the #() job for the line to fit.
func TestActionsLineRunsWithTheClientsWidth(t *testing.T) {
	c := newTestClient(t)
	dir := t.TempDir()
	c.ConfPath = filepath.Join(dir, "tmux.conf")
	actions := filepath.Join(dir, "actions")
	if err := os.WriteFile(actions, []byte("#!/bin/sh\necho \"width=$1 session=$2\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	bar := StatusBar{Command: []string{"true"}, ActionsCommand: []string{actions}, Interval: time.Second}
	if err := EnsureConf(ctx(t), c, c.ConfPath, ConfOptions{DetachKey: []string{"C-]"}, UserConfPath: filepath.Join(dir, "user.conf"), Status: bar}); err != nil {
		t.Fatalf("EnsureConf: %v", err)
	}
	session := SessionPrefix + "demo"
	newSession(t, c, session, 80, 20, "cat")
	p := testutil.StartPTY(t, []string{"tmux", "-L", c.Socket, "attach", "-t", SessionTarget(session)}, clientEnv(), 97, 20)
	waitForClient(t, c, session)

	waitForOutput(t, p, "width=97 session="+session)
}

// TestActKeyOpensThePopupOnlyWhenTheDirectRunDeclines presses the act key on a
// real client: a direct run that handles the action opens no popup, and one
// that exits non-zero hands over to the popup.
func TestActKeyOpensThePopupOnlyWhenTheDirectRunDeclines(t *testing.T) {
	for _, tc := range []struct {
		name  string
		code  int
		popup bool
	}{
		{"handled", 0, false},
		{"declined", 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newTestClient(t)
			dir := t.TempDir()
			c.ConfPath = filepath.Join(dir, "tmux.conf")
			actions := filepath.Join(dir, "actions")
			script := fmt.Sprintf(`#!/bin/sh
if [ "$1" = "--direct" ]; then echo "$2" > %[1]s/direct; exit %[2]d; fi
if [ "$1" = "--open" ]; then echo "$1 $2 $4x$5" > %[1]s/popup; fi
`, dir, tc.code)
			if err := os.WriteFile(actions, []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			opts := ConfOptions{DetachKey: []string{"C-]"}, ActKey: []string{"M-a"}, ActionsCommand: []string{actions}, UserConfPath: filepath.Join(dir, "user.conf")}
			if err := EnsureConf(ctx(t), c, c.ConfPath, opts); err != nil {
				t.Fatalf("EnsureConf: %v", err)
			}
			session := SessionPrefix + "demo"
			newSession(t, c, session, 80, 20, "cat")
			testutil.StartPTY(t, []string{"tmux", "-L", c.Socket, "attach", "-t", SessionTarget(session)}, clientEnv(), 100, 30)
			waitForClient(t, c, session)

			sendKey(t, c, clientNames(t, c, session)[0], "M-a")
			waitForFile(t, filepath.Join(dir, "direct"), session+"\n")
			if tc.popup {
				waitForFile(t, filepath.Join(dir, "popup"), "--open "+session+" 100x30\n")
				return
			}
			time.Sleep(500 * time.Millisecond)
			if _, err := os.Stat(filepath.Join(dir, "popup")); err == nil {
				t.Error("the popup opened after the direct run handled the action")
			}
		})
	}
}

// waitForFile waits for path to hold want.
func waitForFile(t *testing.T, path, want string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if got, err := os.ReadFile(path); err == nil && string(got) == want {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	got, _ := os.ReadFile(path)
	t.Fatalf("%s = %q, want %q", path, got, want)
}
