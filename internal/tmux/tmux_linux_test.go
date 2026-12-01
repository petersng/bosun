package tmux

import (
	"encoding/base64"
	"path/filepath"
	"testing"

	"github.com/petersng/bosun/internal/testutil"
)

// The client's TERM has no clipboard in terminfo or tmux defaults, so only the
// conf's declared feature makes set-buffer -w send OSC 52.
func TestCopyToClipboardReachesTheTerminal(t *testing.T) {
	const link = "http://localhost:7780/u/demo/token"
	c := newTestClient(t)
	dir := t.TempDir()
	c.ConfPath = filepath.Join(dir, "tmux.conf")
	if err := EnsureConf(ctx(t), c, c.ConfPath, ConfOptions{DetachKey: []string{"C-]"}, UserConfPath: filepath.Join(dir, "user.conf")}); err != nil {
		t.Fatalf("EnsureConf: %v", err)
	}
	session := SessionPrefix + "demo"
	newSession(t, c, session, 80, 20, "cat")
	env := append(clientEnv(), "TERM=screen-256color")
	p := testutil.StartPTY(t, []string{"tmux", "-L", c.Socket, "attach", "-t", SessionTarget(session)}, env, 80, 20)
	waitForClient(t, c, session)

	if err := c.CopyToClipboard(ctx(t), link); err != nil {
		t.Fatalf("CopyToClipboard: %v", err)
	}
	waitForOutput(t, p, "\x1b]52;")
	waitForOutput(t, p, base64.StdEncoding.EncodeToString([]byte(link)))
}
