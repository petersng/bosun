package tmux

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/petersng/bosun/internal/testutil"
	"github.com/petersng/bosun/internal/xexec"
)

// popupTimeout bounds every wait on a popup. Each step crosses several tmux
// processes, which a 2-vCPU CI runner under -race can take seconds to run.
const popupTimeout = 10 * time.Second

// terminalKey is the default terminal key as bind and send-keys take it.
const terminalKey = `C-\`

// filesKey and lazygitKey are the default tool keys as bind and send-keys take them.
const (
	filesKey   = `M-e`
	lazygitKey = `M-l`
)

const taskSession = SessionPrefix + "x"

const shellSession = taskSession + ShellSuffix

// popupUserConf keeps the developer's shell out via /bin/sh, and sets the global
// detach-on-destroy off a shell session must override, or the popup's client
// would move into the task's session when its shell exits.
const popupUserConf = "set -g default-shell /bin/sh\nset -g detach-on-destroy off\n"

// newPopupServer starts a server on the generated conf with the default keys and
// one session, name, running cat in a fresh worktree.
func newPopupServer(t *testing.T, name string) (c Client, worktree string) {
	t.Helper()
	return newSizedPopupServer(t, name, PopupSize{})
}

// newSizedPopupServer is newPopupServer with an explicit popup size; extra merges
// its files and lazygit fields into the conf.
func newSizedPopupServer(t *testing.T, name string, popup PopupSize, extra ...ConfOptions) (c Client, worktree string) {
	t.Helper()
	c = newTestClient(t)
	dir := t.TempDir()
	userConfPath := filepath.Join(dir, "user.conf")
	if err := os.WriteFile(userConfPath, []byte(popupUserConf), 0o600); err != nil {
		t.Fatal(err)
	}
	c.ConfPath = filepath.Join(dir, "tmux.conf")
	opts := ConfOptions{DetachKey: []string{"C-]"}, TerminalKey: []string{terminalKey}, Popup: popup, UserConfPath: userConfPath}
	if len(extra) > 0 {
		opts.FilesKey, opts.FilesCommand, opts.FilesPopup = extra[0].FilesKey, extra[0].FilesCommand, extra[0].FilesPopup
		opts.LazygitKey, opts.LazygitCommand, opts.LazygitPopup = extra[0].LazygitKey, extra[0].LazygitCommand, extra[0].LazygitPopup
	}
	if err := EnsureConf(ctx(t), c, c.ConfPath, opts); err != nil {
		t.Fatalf("EnsureConf: %v", err)
	}
	worktree = filepath.Join(dir, "worktree")
	if err := os.Mkdir(worktree, 0o700); err != nil {
		t.Fatal(err)
	}
	session := NewSessionOptions{Name: name, Dir: worktree, Argv: []string{"cat"}, Width: 80, Height: 24}
	if _, err := c.NewSession(ctx(t), session); err != nil {
		t.Fatalf("new-session %s: %v", name, err)
	}
	return c, worktree
}

// attachClient runs `tmux -L <socket> args...` on a pty and waits for it to be the
// only client, returning its name for send-keys -K.
func attachClient(t *testing.T, c Client, args ...string) (p *testutil.PTY, client string) {
	t.Helper()
	return attachClientSized(t, c, 100, 30, args...)
}

// attachClientSized is attachClient on a terminal of the given size.
func attachClientSized(t *testing.T, c Client, cols, rows int, args ...string) (p *testutil.PTY, client string) {
	t.Helper()
	p = testutil.StartPTY(t, append([]string{"tmux", "-L", c.Socket}, args...), clientEnv(), cols, rows)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("tmux state at failure:\n%s", serverState(c))
		}
	})
	waitClients(t, c, 1, "the pty client never attached")
	return p, clientNames(t, c)[0]
}

// clientEnv is the test's environment without TMUX, which would make tmux refuse
// to nest, and with a terminal type and UTF-8 locale.
func clientEnv() []string {
	env := slices.DeleteFunc(os.Environ(), func(kv string) bool {
		name, _, _ := strings.Cut(kv, "=")
		return name == "TMUX" || name == "TERM" || name == "LANG" || strings.HasPrefix(name, "LC_")
	})
	return append(env, "TERM=xterm-256color", "LANG=C.UTF-8")
}

// clientNames lists the attached clients, optionally only those on session.
func clientNames(t *testing.T, c Client, session ...string) []string {
	t.Helper()
	args := []string{"list-clients", "-F", "#{client_name}"}
	for _, s := range session {
		args = append(args, "-t", SessionTarget(s))
	}
	out, err := c.run(ctx(t), args...)
	if err != nil {
		t.Fatalf("list-clients: %v", err)
	}
	return strings.Fields(string(out))
}

// waitClients waits for exactly want clients; an open popup's nested client counts.
func waitClients(t *testing.T, c Client, want int, msg string) {
	t.Helper()
	testutil.WaitUntil(t, popupTimeout, msg, func() bool {
		return len(clientNames(t, c)) == want
	})
}

// sendKey presses key through client's root key table. On tmux 3.4 this fires
// bindings but never types into a pane or popup.
func sendKey(t *testing.T, c Client, client, key string) {
	t.Helper()
	if _, err := c.run(ctx(t), "send-keys", "-K", "-c", client, key); err != nil {
		t.Fatalf("send-keys -K -c %s %s: %v", client, key, err)
	}
}

// shellPane reads the shell session's pane id, never reused while the server
// runs, and whether the shell has exited.
func shellPane(t *testing.T, c Client) (id string, dead bool) {
	t.Helper()
	f, err := c.display(ctx(t), sessionPaneTarget(shellSession), "#{pane_id}", "#{pane_dead}")
	if err != nil {
		t.Fatalf("reading %s's pane: %v", shellSession, err)
	}
	return f[0], f[1] == "1"
}

// serverState describes clients and sessions for a failure message; it runs in
// cleanup, so it must not fail the test.
func serverState(c Client) string {
	var b strings.Builder
	for _, command := range []string{"list-clients", "list-sessions"} {
		out, err := c.run(context.Background(), command)
		fmt.Fprintf(&b, "$ tmux %s (err: %v)\n%s", command, err, out)
	}
	return b.String()
}

// A shell that exits takes its session, so the next press starts a live shell.
func TestTerminalKeyTogglesAPersistentShellPopup(t *testing.T) {
	c, worktree := newPopupServer(t, taskSession)
	_, client := attachClient(t, c, "attach", "-t", SessionTarget(taskSession))
	wantDir, err := filepath.EvalSymlinks(worktree)
	if err != nil {
		t.Fatal(err)
	}

	sendKey(t, c, client, terminalKey)
	waitClients(t, c, 2, "the terminal key never opened the shell popup")
	testutil.WaitUntil(t, popupTimeout, "the shell never reported the worktree as its directory", func() bool {
		f, err := c.display(ctx(t), sessionPaneTarget(shellSession), "#{pane_current_path}")
		return err == nil && f[0] == wantDir
	})
	firstPane, _ := shellPane(t, c)

	// A key pressed in an open popup reaches the shell session's own client.
	sendKey(t, c, clientNames(t, c, shellSession)[0], terminalKey)
	waitClients(t, c, 1, "the terminal key never closed the shell popup")
	sendKey(t, c, client, terminalKey)
	waitClients(t, c, 2, "the terminal key never reopened the shell popup")
	if pane, _ := shellPane(t, c); pane != firstPane {
		t.Fatalf("reopened shell pane = %s, want %s: closing the popup did not keep the shell", pane, firstPane)
	}

	if err := c.SendKeys(ctx(t), sessionPaneTarget(shellSession), "exit\n"); err != nil {
		t.Fatal(err)
	}
	testutil.WaitUntil(t, popupTimeout, "exiting the shell left its session or its popup behind", func() bool {
		alive, err := c.HasSession(ctx(t), shellSession)
		return err == nil && !alive && len(clientNames(t, c)) == 1
	})

	sendKey(t, c, client, terminalKey)
	waitClients(t, c, 2, "the terminal key never opened a new shell after the old one exited")
	if pane, dead := shellPane(t, c); pane == firstPane || dead {
		t.Errorf("shell pane after exit = %s (dead %v), want a live pane other than %s", pane, dead, firstPane)
	}
}

// The popup's nested client width is the width tmux drew it at, less its border.
func TestPopupFillsANarrowTerminal(t *testing.T) {
	const cols = 100
	cases := []struct {
		name      string
		threshold int
		wantMin   int
		wantMax   int
	}{
		{name: "narrow", threshold: cols + 1, wantMin: cols - 4, wantMax: cols},
		{name: "wide", threshold: cols, wantMin: 0, wantMax: cols * 7 / 10},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			popup := PopupSize{WidthPercent: 60, HeightPercent: 60, FullBelowCols: tc.threshold}
			c, _ := newSizedPopupServer(t, taskSession, popup)
			_, client := attachClientSized(t, c, cols, 30, "attach", "-t", SessionTarget(taskSession))

			sendKey(t, c, client, terminalKey)
			waitClients(t, c, 2, "the terminal key never opened the shell popup")

			width := popupWidth(t, c)
			if width < tc.wantMin || width > tc.wantMax {
				t.Errorf("popup client width = %d on a %d column terminal, want %d to %d",
					width, cols, tc.wantMin, tc.wantMax)
			}
		})
	}
}

// popupWidth waits for the width of the popup's client on the shell session.
func popupWidth(t *testing.T, c Client) int {
	t.Helper()
	var width int
	testutil.WaitUntil(t, popupTimeout, "the popup client never reported a width", func() bool {
		out, err := c.run(ctx(t), "list-clients", "-t", SessionTarget(shellSession), "-F", "#{client_width}")
		if err != nil {
			return false
		}
		fields := strings.Fields(string(out))
		if len(fields) != 1 {
			return false
		}
		width, err = strconv.Atoi(fields[0])
		return err == nil && width > 0
	})
	return width
}

// toolStub writes a fake bosun under a dir needing every kind of quoting; it
// records its $TMUX and args to ranPath, then sleeps to keep its window open.
func toolStub(t *testing.T, ranPath string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), `it's a \dir`)
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(dir, "bosun")
	body := "#!/bin/sh\necho \"$TMUX $*\" > " + xexec.ShellQuote(ranPath) + "\nsleep 30\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	return script
}

// newToolServer is newPopupServer with the files and lazygit keys running toolStub.
func newToolServer(t *testing.T, name string) (c Client, ran func(Tool) string) {
	t.Helper()
	dir := t.TempDir()
	ran = func(tool Tool) string { return filepath.Join(dir, string(tool)) }
	c, _ = newSizedPopupServer(t, name, PopupSize{}, ConfOptions{
		FilesKey: []string{filesKey}, FilesCommand: []string{toolStub(t, ran(ToolFiles)), FilesSubcommand}, FilesPopup: DefaultPopupSize,
		LazygitKey: []string{lazygitKey}, LazygitCommand: []string{toolStub(t, ran(ToolLazygit)), LazygitSubcommand},
	})
	return c, ran
}

// assertToolRan checks toolStub ran in the task's shell session with its subcommand intact.
func assertToolRan(t *testing.T, c Client, ranPath string, tool Tool) {
	t.Helper()
	var got []byte
	testutil.WaitUntil(t, popupTimeout, "the "+string(tool)+" window never ran its command", func() bool {
		var err error
		got, err = os.ReadFile(ranPath)
		return err == nil && len(got) > 0
	})
	want, err := c.display(ctx(t), sessionPaneTarget(shellSession), "#{session_id}")
	if err != nil {
		t.Fatalf("reading %s's id: %v", shellSession, err)
	}
	tmuxVar, args, _ := strings.Cut(strings.TrimSpace(string(got)), " ")
	if id := "$" + sessionIDFromTMUX(tmuxVar); id != want[0] || args != string(tool) {
		t.Errorf("tool ran in session %q with %q, want %s's %q with %q", id, args, shellSession, want[0], tool)
	}
}

// sessionIDFromTMUX extracts the session id from "<socket>,<pid>,<session id>".
func sessionIDFromTMUX(tmux string) string {
	i := strings.LastIndex(tmux, ",")
	if i < 0 {
		return tmux
	}
	return tmux[i+1:]
}

// shellWindows lists the shell session's window names, the active one marked with *.
func shellWindows(t *testing.T, c Client) []string {
	t.Helper()
	out, err := c.run(ctx(t), "list-windows", "-t", SessionTarget(shellSession), "-F", "#{window_name}#{?window_active,*,}")
	if err != nil {
		t.Fatalf("list-windows %s: %v", shellSession, err)
	}
	names := strings.Fields(string(out))
	slices.Sort(names)
	return names
}

func waitWindows(t *testing.T, c Client, msg string, want ...string) {
	t.Helper()
	slices.Sort(want)
	testutil.WaitUntil(t, popupTimeout, fmt.Sprintf("%s: want windows %q", msg, want), func() bool {
		return slices.Equal(shellWindows(t, c), want)
	})
}

// popupClient is the open popup's nested client, which keys typed inside reach.
func popupClient(t *testing.T, c Client) string {
	t.Helper()
	clients := clientNames(t, c, shellSession)
	if len(clients) != 1 {
		t.Fatalf("clients on %s = %q, want the one popup client", shellSession, clients)
	}
	return clients[0]
}

// Pressing the key again inside ends the tool and its session.
func TestToolKeyOpensAPopupOnItsWindow(t *testing.T) {
	for _, tc := range []struct {
		tool Tool
		key  string
	}{{ToolFiles, filesKey}, {ToolLazygit, lazygitKey}} {
		t.Run(string(tc.tool), func(t *testing.T) {
			c, ran := newToolServer(t, taskSession)
			_, client := attachClient(t, c, "attach", "-t", SessionTarget(taskSession))

			sendKey(t, c, client, tc.key)
			assertToolRan(t, c, ran(tc.tool), tc.tool)
			waitWindows(t, c, "the popup opened on the wrong window", string(tc.tool)+"*")

			sendKey(t, c, popupClient(t, c), tc.key)
			waitClients(t, c, 1, "the tool key never closed its own popup")
			if alive, err := c.HasSession(ctx(t), shellSession); err != nil || alive {
				t.Errorf("HasSession(%s) = %v, %v, want false: nothing but the closed tool was open", shellSession, alive, err)
			}
		})
	}
}

// Transient tools end once another shows; the shell outlives them all.
func TestToolKeysSwitchInsideThePopup(t *testing.T) {
	c, ran := newToolServer(t, taskSession)
	_, client := attachClient(t, c, "attach", "-t", SessionTarget(taskSession))

	sendKey(t, c, client, terminalKey)
	waitClients(t, c, 2, "the terminal key never opened the shell popup")
	waitWindows(t, c, "the popup opened on the wrong window", "shell*")
	nested := popupClient(t, c)

	sendKey(t, c, nested, filesKey)
	assertToolRan(t, c, ran(ToolFiles), ToolFiles)
	waitWindows(t, c, "the files key never switched to files", "shell", "files*")

	sendKey(t, c, nested, lazygitKey)
	assertToolRan(t, c, ran(ToolLazygit), ToolLazygit)
	waitWindows(t, c, "the lazygit key never replaced files", "shell", "lazygit*")

	sendKey(t, c, nested, filesKey)
	waitWindows(t, c, "the files key never replaced lazygit", "shell", "files*")

	sendKey(t, c, nested, terminalKey)
	waitWindows(t, c, "the terminal key never switched back to the shell", "shell*")
	if got := popupClient(t, c); got != nested {
		t.Errorf("popup client = %s, want %s: a switch must stay in the same popup", got, nested)
	}

	sendKey(t, c, nested, lazygitKey)
	waitWindows(t, c, "the lazygit key never opened lazygit", "shell", "lazygit*")
	sendKey(t, c, nested, "C-]")
	waitClients(t, c, 1, "the detach key never closed the popup")
	waitWindows(t, c, "closing the popup did not end lazygit alone", "shell*")
}

// A tool exiting on its own closes the popup and leaves the shell running.
func TestAToolQuittingClosesThePopup(t *testing.T) {
	c, _ := newSizedPopupServer(t, taskSession, PopupSize{}, ConfOptions{
		FilesKey: []string{filesKey}, FilesCommand: []string{"sleep", "1"}, FilesPopup: DefaultPopupSize,
	})
	_, client := attachClient(t, c, "attach", "-t", SessionTarget(taskSession))
	sendKey(t, c, client, terminalKey)
	waitClients(t, c, 2, "the terminal key never opened the shell popup")

	sendKey(t, c, popupClient(t, c), filesKey)
	waitWindows(t, c, "the files key never switched to files", "shell", "files*")
	waitClients(t, c, 1, "the tool quitting never closed the popup")
	waitWindows(t, c, "the tool quitting took the shell with it", "shell*")
}

// pane-exited is a pane hook, so it must be set on every tool's own window.
func TestAToolQuittingClosesThePopupAfterItsOpenerEnded(t *testing.T) {
	c, _ := newSizedPopupServer(t, taskSession, PopupSize{}, ConfOptions{
		FilesKey: []string{filesKey}, FilesCommand: []string{"sleep", "2"}, FilesPopup: DefaultPopupSize,
		LazygitKey: []string{lazygitKey}, LazygitCommand: []string{"sleep", "30"},
	})
	_, client := attachClient(t, c, "attach", "-t", SessionTarget(taskSession))
	sendKey(t, c, client, lazygitKey)
	waitClients(t, c, 2, "the lazygit key never opened its popup")
	nested := popupClient(t, c)

	sendKey(t, c, nested, terminalKey)
	waitWindows(t, c, "the terminal key never replaced lazygit", "shell*")
	sendKey(t, c, nested, filesKey)
	waitWindows(t, c, "the files key never switched to files", "shell", "files*")
	waitClients(t, c, 1, "the tool quitting never closed the popup")
}

func TestOpeningFromOutsideEndsALeftoverTool(t *testing.T) {
	c, _ := newToolServer(t, taskSession)
	if _, err := c.run(ctx(t), "new-session", "-d", "-s", shellSession, "-n", "shell", ";",
		"new-window", "-d", "-t", SessionTarget(shellSession)+":", "-n", "lazygit", "sleep", "30"); err != nil {
		t.Fatal(err)
	}
	_, client := attachClient(t, c, "attach", "-t", SessionTarget(taskSession))

	sendKey(t, c, client, terminalKey)
	waitClients(t, c, 2, "the terminal key never opened the shell popup")
	waitWindows(t, c, "opening the shell left lazygit running", "shell*")
}

// An older single unnamed shell window is adopted rather than joined by a second shell.
func TestOpeningAdoptsAShellFromBeforeTheToolsSession(t *testing.T) {
	for _, tc := range []struct {
		name string
		open func(t *testing.T, c Client)
		want []string
	}{
		{"from outside", func(t *testing.T, c Client) {
			_, client := attachClient(t, c, "attach", "-t", SessionTarget(taskSession))
			sendKey(t, c, client, terminalKey)
		}, []string{"shell*"}},
		{"from inside", func(t *testing.T, c Client) {
			_, client := attachClient(t, c, "attach", "-t", SessionTarget(shellSession))
			sendKey(t, c, client, filesKey)
		}, []string{"shell", "files*"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := newToolServer(t, taskSession)
			if _, err := c.run(ctx(t), "new-session", "-d", "-s", shellSession, "sleep", "30"); err != nil {
				t.Fatal(err)
			}
			tc.open(t, c)
			waitWindows(t, c, "the old shell was not adopted", tc.want...)
		})
	}
}

// The stubs sleep, so any popup opened would stay open.
func TestToolKeysOutsideBosunSessionsOpenNothing(t *testing.T) {
	const session = "mine"
	c, ran := newToolServer(t, session)
	p, client := attachClient(t, c, "attach", "-t", SessionTarget(session))

	sendKey(t, c, client, filesKey)
	sendKey(t, c, client, lazygitKey)
	// The detach key marks when the keys were handled; an open popup would take it.
	sendKey(t, c, client, "C-]")
	if code, exited := p.Wait(popupTimeout); !exited || code != 0 {
		t.Fatalf("client Wait = %d, %v, want 0, true: the detach key never reached the session", code, exited)
	}
	for _, tool := range []Tool{ToolFiles, ToolLazygit} {
		if _, err := os.Stat(ran(tool)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("stat %s = %v, want not exist: the %s key ran outside a bosun session", ran(tool), err, tool)
		}
	}
}

func TestTerminalKeyOutsideBosunSessionsOpensNothing(t *testing.T) {
	const session = "mine"
	c, _ := newPopupServer(t, session)
	p, client := attachClient(t, c, "attach", "-t", SessionTarget(session))

	sendKey(t, c, client, terminalKey)
	// The detach key marks when the key was handled; an open popup would take it.
	sendKey(t, c, client, "C-]")
	if code, exited := p.Wait(popupTimeout); !exited || code != 0 {
		t.Fatalf("client Wait = %d, %v, want 0, true: the detach key never reached the session", code, exited)
	}
	if alive, err := c.HasSession(ctx(t), session+ShellSuffix); err != nil || alive {
		t.Errorf("HasSession(%s) = %v, %v, want false", session+ShellSuffix, alive, err)
	}
}

func TestTerminalKeyWithAMissingWorktreeCreatesNoShell(t *testing.T) {
	c, worktree := newPopupServer(t, taskSession)
	if err := os.RemoveAll(worktree); err != nil {
		t.Fatal(err)
	}
	p, client := attachClient(t, c, "attach", "-t", SessionTarget(taskSession))

	sendKey(t, c, client, terminalKey)
	// The refusal is the popup command's last act.
	testutil.WaitUntil(t, popupTimeout, "the popup never showed the missing worktree refusal", func() bool {
		return strings.Contains(p.Output(), "worktree missing")
	})

	if alive, err := c.HasSession(ctx(t), shellSession); err != nil || alive {
		t.Errorf("HasSession(%s) = %v, %v, want false for a missing worktree", shellSession, alive, err)
	}
	if n := len(clientNames(t, c)); n != 1 {
		t.Errorf("clients = %d, want 1: a shell client attached despite the missing worktree", n)
	}
}

// The terminal key returns a full-screen shell client, and WithHint's hint reaches its
// screen.
func TestTerminalKeyReturnsAFullScreenShellClient(t *testing.T) {
	c, worktree := newPopupServer(t, taskSession)
	args := WithHint(ShellSessionArgs(shellSession, worktree), `C-\ or C-] returns to bosun`)
	p, client := attachClient(t, c, args...)

	testutil.WaitUntil(t, popupTimeout, "the attach hint never reached the client", func() bool {
		return strings.Contains(p.Output(), "returns to bosun")
	})

	sendKey(t, c, client, terminalKey)
	if code, exited := p.Wait(popupTimeout); !exited || code != 0 {
		t.Fatalf("shell client Wait = %d, %v, want 0, true: the terminal key did not detach it", code, exited)
	}
	if alive, err := c.HasSession(ctx(t), shellSession); err != nil || !alive {
		t.Errorf("HasSession(%s) = %v, %v, want true: detaching must leave the shell running", shellSession, alive, err)
	}
}

// Each piece can look right alone and still leave a plain URL if the conf stops
// declaring hyperlink support.
func TestPRPopupLinkReachesTheTerminal(t *testing.T) {
	const url = "https://github.com/o/r/pull/7"
	// display-popup args are not format expanded, so a doubled # would make exec
	// miss the file and the popup close silently.
	dir := filepath.Join(t.TempDir(), "ho#me")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	emitter := filepath.Join(dir, "prlink")
	// A quoted heredoc passes the escape bytes through untouched.
	c := newTestClient(t)
	// Like bosun, the binding's run-shell step opens the popup on the client.
	open := `[ "$2" = --open ] && exec tmux -L '` + c.Socket + `' display-popup -c "$4" -B -E -w 40 -h 6 "$0" "$1"` + "\n"
	body := "#!/bin/sh\n" + open + "cat <<'XEOF'\nPOPUP-START\n\x1b]8;;" + url + "\x1b\\" + url + "\x1b]8;;\x1b\\\nPOPUP-END\nXEOF\nread x\n"
	if err := os.WriteFile(emitter, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}

	confDir := t.TempDir()
	c.ConfPath = filepath.Join(confDir, "tmux.conf")
	opts := ConfOptions{
		DetachKey: []string{"C-]"}, TerminalKey: []string{"C-\\"}, PRKey: []string{"M-g"},
		PRLinkCommand: []string{emitter, PRLinkSubcommand},
		UserConfPath:  filepath.Join(confDir, "user.conf"),
	}
	if err := EnsureConf(ctx(t), c, c.ConfPath, opts); err != nil {
		t.Fatalf("EnsureConf: %v", err)
	}
	session := SessionPrefix + "demo"
	newSession(t, c, session, 80, 20, "cat")
	p, _ := attachClientSized(t, c, 80, 20, "attach", "-t", SessionTarget(session))
	waitForClient(t, c, session)

	if _, err := c.run(ctx(t), "send-keys", "-t", sessionPaneTarget(session), "-K", "M-g"); err != nil {
		t.Fatalf("send the pull request key: %v", err)
	}
	waitForOutput(t, p, "POPUP-END")

	out := p.Output()
	if !strings.Contains(out, "\x1b]8;") || !strings.Contains(out, url) {
		t.Errorf("the popup's hyperlink did not reach the terminal as one:\n%q", out)
	}
}

// waitForClient blocks until a client is attached to session, since keys sent
// before then reach nothing.
func waitForClient(t *testing.T, c Client, session string) {
	t.Helper()
	testutil.WaitUntil(t, 5*time.Second, "no client attached to "+session, func() bool {
		return len(clientNames(t, c, session)) > 0
	})
}

// waitForOutput blocks until the client's output holds want.
func waitForOutput(t *testing.T, p *testutil.PTY, want string) {
	t.Helper()
	ok, _ := xexec.PollUntil(t.Context(), 5*time.Second, 20*time.Millisecond, func() (bool, error) {
		return strings.Contains(p.Output(), want), nil
	})
	if !ok {
		t.Fatalf("timed out waiting for %q in:\n%s", want, p.Output())
	}
}
