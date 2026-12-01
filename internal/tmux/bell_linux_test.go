package tmux

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/petersng/bosun/internal/testutil"
)

// tmux skips a whole conf over one unreadable flag, and registers a bell only
// under the exact monitor-bell and bell-action pair the conf sets.
func TestBellHookFiresOnARealServer(t *testing.T) {
	c := newTestClient(t)
	dir := t.TempDir()
	c.ConfPath = filepath.Join(dir, "tmux.conf")
	marker := filepath.Join(dir, "fired")
	script := filepath.Join(dir, "notify.sh")
	// Records the session name tmux appends, proving the argument arrives.
	if err := os.WriteFile(script, []byte("#!/bin/sh\nprintf '%s' \"$1\" > "+marker+"\n"), 0o700); err != nil {
		t.Fatalf("writing the notifier: %v", err)
	}
	opts := ConfOptions{
		DetachKey:     []string{"C-]"},
		NotifyCommand: []string{script},
		UserConfPath:  filepath.Join(dir, "user.conf"),
	}
	if err := EnsureConf(ctx(t), c, c.ConfPath, opts); err != nil {
		t.Fatalf("EnsureConf: %v", err)
	}
	newSession(t, c, "bosun/sturdy-badger-0917", 80, 24, "sh")

	if _, err := c.run(ctx(t), "send-keys", "-t", "bosun/sturdy-badger-0917", `printf '\a'`, "Enter"); err != nil {
		t.Fatalf("send-keys: %v", err)
	}
	conf, _ := os.ReadFile(c.ConfPath)
	var got []byte
	testutil.WaitUntil(t, 10*time.Second, "alert-bell hook never ran; tmux may have skipped the conf:\n"+string(conf), func() bool {
		var err error
		got, err = os.ReadFile(marker)
		return err == nil
	})
	if want := "bosun/sturdy-badger-0917"; strings.TrimSpace(string(got)) != want {
		t.Errorf("hook ran with session %q, want %q", got, want)
	}
}

// The tty is where notifications go; the session tells which client tmux already rang.
func TestClientsReadsAnAttachedClientsTerminal(t *testing.T) {
	c := newTestClient(t)
	newSession(t, c, "bosun/one", 80, 24, "sh")
	testutil.StartPTY(t, []string{"tmux", "-L", c.Socket, "-f", c.ConfPath, "attach", "-t", "=bosun/one"},
		[]string{"TERM=xterm-256color", "HOME=" + t.TempDir()}, 80, 24)

	var clients []ClientInfo
	testutil.WaitUntil(t, 10*time.Second, "no client attached to bosun/one", func() bool {
		var err error
		if clients, err = c.Clients(ctx(t)); err != nil {
			t.Fatalf("Clients: %v", err)
		}
		return len(clients) > 0
	})
	if len(clients) != 1 {
		t.Fatalf("Clients = %v, want the one attached client", clients)
	}
	if got := clients[0]; got.Session != "bosun/one" || !strings.HasPrefix(got.TTY, "/dev/") {
		t.Errorf("Clients = %+v, want session bosun/one on a /dev tty", got)
	}
}

func TestClientsIsEmptyWithNoServer(t *testing.T) {
	c := newTestClient(t)
	clients, err := c.Clients(ctx(t))
	if err != nil {
		t.Fatalf("Clients with no server = %v, want no error", err)
	}
	if len(clients) != 0 {
		t.Errorf("Clients = %v with no server, want none", clients)
	}
}

// Any process on the server can name a session, so a name holding ";" must never
// run as shell text.
func TestBellHookDoesNotRunASessionNamesText(t *testing.T) {
	c := newTestClient(t)
	dir := t.TempDir()
	c.ConfPath = filepath.Join(dir, "tmux.conf")
	got, injected := filepath.Join(dir, "argument"), filepath.Join(dir, "injected")
	script := filepath.Join(dir, "notify.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nprintf '%s' \"$1\" > "+got+"\n"), 0o700); err != nil {
		t.Fatalf("writing the notifier: %v", err)
	}
	opts := ConfOptions{DetachKey: []string{"C-]"}, NotifyCommand: []string{script}, UserConfPath: filepath.Join(dir, "user.conf")}
	if err := EnsureConf(ctx(t), c, c.ConfPath, opts); err != nil {
		t.Fatalf("EnsureConf: %v", err)
	}
	session := "bosun/x; touch " + injected
	newSession(t, c, session, 80, 24, "sh")

	// Target by pane id, since the session name holds tmux target punctuation.
	out, err := c.run(ctx(t), "list-panes", "-a", "-F", "#{pane_id}")
	if err != nil {
		t.Fatalf("list-panes: %v", err)
	}
	pane := strings.TrimSpace(string(out))
	if _, err := c.run(ctx(t), "send-keys", "-t", pane, `printf '\a'`, "Enter"); err != nil {
		t.Fatalf("send-keys: %v", err)
	}
	var arg []byte
	testutil.WaitUntil(t, 10*time.Second, "the hook never ran for a session whose name holds a semicolon", func() bool {
		var err error
		arg, err = os.ReadFile(got)
		return err == nil
	})
	if string(arg) != session {
		t.Errorf("hook argument = %q, want the whole session name %q", arg, session)
	}
	if _, err := os.Stat(injected); !os.IsNotExist(err) {
		t.Errorf("os.Stat(%s) = %v, want the session name never run as a command", injected, err)
	}
}
