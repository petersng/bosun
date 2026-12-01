package tmux

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/petersng/bosun/internal/testutil"
)

// nextKey and prevKey are the default cycle keys as bind and send-keys take them.
const (
	nextKey = "M-."
	prevKey = "M-,"
)

// cycleSessions are in tmux's cycle order: a task, its shell, a second task, and a
// non-bosun session.
var cycleSessions = []string{
	SessionPrefix + "a", SessionPrefix + "a" + ShellSuffix, SessionPrefix + "b", "scratch",
}

func newCycleServer(t *testing.T) Client {
	t.Helper()
	c := newTestClient(t)
	dir := t.TempDir()
	userConfPath := filepath.Join(dir, "user.conf")
	if err := os.WriteFile(userConfPath, []byte(popupUserConf), 0o600); err != nil {
		t.Fatal(err)
	}
	c.ConfPath = filepath.Join(dir, "tmux.conf")
	opts := ConfOptions{
		DetachKey: []string{"C-]"}, TerminalKey: []string{terminalKey},
		NextKey: []string{nextKey}, PrevKey: []string{prevKey},
		Popup: DefaultPopupSize, UserConfPath: userConfPath,
	}
	if err := EnsureConf(ctx(t), c, c.ConfPath, opts); err != nil {
		t.Fatalf("EnsureConf: %v", err)
	}
	for _, name := range cycleSessions {
		newSession(t, c, name, 80, 24, "cat")
	}
	return c
}

func clientSession(t *testing.T, c Client, client string) string {
	t.Helper()
	out, err := c.run(ctx(t), "display-message", "-p", "-c", client, "#{client_session}")
	if err != nil {
		t.Fatalf("display-message -c %s: %v", client, err)
	}
	return strings.TrimSpace(string(out))
}

// waitSession waits for client to land on want, since a key press is asynchronous.
func waitSession(t *testing.T, c Client, client, want, msg string) {
	t.Helper()
	testutil.WaitUntil(t, popupTimeout, msg, func() bool {
		return clientSession(t, c, client) == want
	})
}

// The shell sorts between the two tasks and must be hopped over both ways.
func TestCycleKeysStepPastATaskShell(t *testing.T) {
	c := newCycleServer(t)
	_, client := attachClient(t, c, "attach", "-t", SessionTarget(cycleSessions[0]))

	sendKey(t, c, client, nextKey)
	waitSession(t, c, client, SessionPrefix+"b", "the next key never left the first task, or stopped at its shell")

	sendKey(t, c, client, prevKey)
	waitSession(t, c, client, SessionPrefix+"a", "the previous key never came back, or stopped at the shell")
}

// Root-table bindings reach every session, so non-bosun sessions must keep the key.
func TestCycleKeysDoNothingOutsideABosunSession(t *testing.T) {
	c := newCycleServer(t)
	_, client := attachClient(t, c, "attach", "-t", SessionTarget("scratch"))

	sendKey(t, c, client, nextKey)
	sendKey(t, c, client, prevKey)

	if got := clientSession(t, c, client); got != "scratch" {
		t.Errorf("client session = %q after both cycle keys, want scratch: the keys fired outside bosun", got)
	}
}
