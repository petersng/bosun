package tmux

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/petersng/bosun/internal/testutil"
	"github.com/petersng/bosun/internal/xexec"
)

// newSession creates a detached session through the tmux binary directly, as a
// raw fixture for Client to observe.
func newSession(t *testing.T, c Client, name string, width, height int, command string) {
	t.Helper()
	cmd := exec.Command("tmux", "-L", c.Socket, "-f", c.ConfPath,
		"new-session", "-d", "-s", name, "-x", strconv.Itoa(width), "-y", strconv.Itoa(height), command)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("new-session: %v\n%s", err, out)
	}
}

func TestHasServerFalseBeforeAnySession(t *testing.T) {
	c := newTestClient(t)
	if c.HasServer(ctx(t)) {
		t.Error("HasServer = true, want false before any session exists")
	}
}

// An exec failure is not an *xexec.ExitError; only a real tmux exit may answer otherwise.
func TestHasServerFalseWhenTmuxBinaryMissing(t *testing.T) {
	dir := t.TempDir() // deliberately empty: no tmux anywhere on this PATH
	t.Setenv("PATH", dir)

	c := Client{
		Socket: "bosun-missing-binary-test", ConfPath: "/dev/null",
		Runner: testutil.GitRunner(),
	}
	if c.HasServer(ctx(t)) {
		t.Error("HasServer = true, want false: tmux itself is not even on PATH")
	}
}

// A Client with no Runner, a test's zero value, sees no sessions, but is never
// taken for a server that is gone.
func TestZeroClientSeesNoSessions(t *testing.T) {
	var c Client
	if c.HasServer(ctx(t)) {
		t.Error("HasServer = true, want false")
	}
	if c.IsInside(ctx(t), "/tmp/tmux-1000/bosun,1,$0") {
		t.Error("IsInside = true, want false")
	}
	if ok, err := c.HasSession(ctx(t), "bosun/a"); ok || err != nil {
		t.Errorf("HasSession = %v, %v, want false, nil", ok, err)
	}
	if panes, err := c.Panes(ctx(t)); len(panes) != 0 || err != nil {
		t.Errorf("Panes = %v, %v, want none, nil", panes, err)
	}
	if err := c.KillSession(ctx(t), "bosun/a"); err != nil {
		t.Errorf("KillSession = %v, want nil", err)
	}
	if err := c.Announce(ctx(t), "bosun/a", "hi"); err != nil {
		t.Errorf("Announce = %v, want nil", err)
	}
	if c.ServerGone(ctx(t)) {
		t.Error("ServerGone = true, want false")
	}
	if isNoServer(errNoRunner) {
		t.Error("isNoServer(errNoRunner) = true, want false")
	}
	if err := c.CopyToClipboard(ctx(t), "x"); !errors.Is(err, errNoRunner) {
		t.Errorf("CopyToClipboard = %v, want errNoRunner", err)
	}
}

func TestPanesEmptyWithNoServer(t *testing.T) {
	c := newTestClient(t)
	panes, err := c.Panes(ctx(t))
	if err != nil {
		t.Fatalf("Panes err = %v, want nil: no server is a state, not an error", err)
	}
	if len(panes) != 0 {
		t.Errorf("Panes = %v, want empty", panes)
	}
}

func TestPanesReportsGeometryActivityAndPID(t *testing.T) {
	c := newTestClient(t)
	newSession(t, c, "mysess", 80, 24, "cat")

	panes, err := c.Panes(ctx(t))
	if err != nil {
		t.Fatal(err)
	}
	pane, ok := panes["mysess"]
	if !ok {
		t.Fatalf("panes = %+v, want an entry for mysess", panes)
	}
	if pane.Width != 80 || pane.Height != 24 {
		t.Errorf("Width,Height = %d,%d, want 80,24", pane.Width, pane.Height)
	}
	if pane.PID == 0 {
		t.Error("PID = 0, want a real pid")
	}
	if pane.Dead {
		t.Error("Dead = true, want a live pane")
	}
	if age := time.Since(pane.Activity); age < 0 || age > time.Minute {
		t.Errorf("Activity = %v (age %v), want a recent timestamp", pane.Activity, age)
	}
}

// splitPane splits target's window with command as a user would, returning the
// new pane's id; it becomes the window's active pane.
func splitPane(t *testing.T, c Client, target, command string) string {
	t.Helper()
	out, err := exec.Command("tmux", "-L", c.Socket, "-f", c.ConfPath,
		"split-window", "-P", "-F", "#{pane_id}", "-t", target, command).CombinedOutput()
	if err != nil {
		t.Fatalf("split-window: %v\n%s", err, out)
	}
	return strings.TrimSpace(string(out))
}

// The snapshot follows the pane NewSession recorded, not whichever tmux lists last.
func TestPanesKeepsTheAgentPaneOverAUserSplit(t *testing.T) {
	c := newTestClient(t)
	agent, err := c.NewSession(ctx(t), NewSessionOptions{Name: "bosun/a", Dir: t.TempDir(), Argv: []string{"cat"}, Width: 80, Height: 24})
	if err != nil {
		t.Fatal(err)
	}
	split := splitPane(t, c, agent, "cat")

	panes, err := c.Panes(ctx(t))
	if err != nil {
		t.Fatal(err)
	}
	if got := panes["bosun/a"].Target; got != agent {
		t.Errorf("Panes()[bosun/a].Target = %q, want the agent pane %q, not the split %q", got, agent, split)
	}
	p, ok, err := c.AgentPane(ctx(t), "bosun/a")
	if err != nil || !ok || p.Target != agent {
		t.Errorf("AgentPane(bosun/a) = %+v, %v, %v, want the agent pane %q", p, ok, err, agent)
	}
}

// A user's split keeps the session alive, but nothing may stand in for the agent.
func TestAgentPaneGoneLeavesAnEmptyTarget(t *testing.T) {
	c := newTestClient(t)
	agent, err := c.NewSession(ctx(t), NewSessionOptions{Name: "bosun/a", Dir: t.TempDir(), Argv: []string{"cat"}, Width: 80, Height: 24})
	if err != nil {
		t.Fatal(err)
	}
	splitPane(t, c, agent, "cat")
	if _, err := c.run(ctx(t), "kill-pane", "-t", agent); err != nil {
		t.Fatal(err)
	}

	p, ok, err := c.AgentPane(ctx(t), "bosun/a")
	if err != nil || !ok || p.Target != "" {
		t.Errorf("AgentPane(bosun/a) = %+v, %v, %v, want the session found with an empty Target", p, ok, err)
	}
	panes, err := c.Panes(ctx(t))
	if err != nil {
		t.Fatal(err)
	}
	if p, ok := panes["bosun/a"]; !ok || p.Target != "" {
		t.Errorf("Panes()[bosun/a] = %+v, %v, want the session listed with an empty Target", p, ok)
	}
}

// A session with no recorded agent pane treats its first pane as the agent.
func TestUnrecordedSessionKeepsItsOldestPane(t *testing.T) {
	c := newTestClient(t)
	newSession(t, c, "bosun/old", 80, 24, "cat")
	panes, err := c.Panes(ctx(t))
	if err != nil {
		t.Fatal(err)
	}
	first := panes["bosun/old"].Target
	splitPane(t, c, first, "cat")

	p, ok, err := c.AgentPane(ctx(t), "bosun/old")
	if err != nil || !ok || p.Target != first {
		t.Errorf("AgentPane(bosun/old) = %+v, %v, %v, want its first pane %q", p, ok, err, first)
	}
}

// tmux swaps the separator out of the title before the line is split.
func TestPanesReadsATitleHoldingTheFieldSeparator(t *testing.T) {
	c := newTestClient(t)
	newSession(t, c, "bosun/a", 80, 24, "printf '\\033]2;✳ a | b\\033\\\\'; exec cat")

	var title string
	testutil.WaitUntil(t, 5*time.Second, "the pane title never appeared", func() bool {
		panes, err := c.Panes(ctx(t))
		if err != nil {
			t.Fatal(err)
		}
		title = panes["bosun/a"].Title
		return strings.HasPrefix(title, "✳")
	})
	if want := "✳ a ¦ b"; title != want {
		t.Errorf("Title = %q, want %q", title, want)
	}
}

func TestAgentPaneNeverPrefixMatches(t *testing.T) {
	c := newTestClient(t)
	newSession(t, c, "bosun/api-v2", 80, 24, "cat")
	if p, ok, err := c.AgentPane(ctx(t), "bosun/api"); err != nil || ok {
		t.Errorf("AgentPane(bosun/api) = %+v, %v, %v, want no session with only bosun/api-v2 alive", p, ok, err)
	}
}

// list-panes -a covers every session, so a name shaped like a row must not break parsing.
func TestPanesSurvivesAForeignSessionNamedLikeARow(t *testing.T) {
	c := newTestClient(t)
	agent, err := c.NewSession(ctx(t), NewSessionOptions{Name: "bosun/a", Dir: t.TempDir(), Argv: []string{"cat"}, Width: 80, Height: 24})
	if err != nil {
		t.Fatal(err)
	}
	foreign := "a|b|%9|1|1|1|1|1|%9"
	newSession(t, c, foreign, 80, 24, "cat")

	panes, err := c.Panes(ctx(t))
	if err != nil {
		t.Fatalf("Panes err = %v, want nil: a session named %q is the user's own business, not a parse failure", err, foreign)
	}
	if got := panes["bosun/a"].Target; got != agent {
		t.Errorf("Panes()[bosun/a].Target = %q, want the agent pane %q kept alongside the foreign session", got, agent)
	}
	if p, ok := panes[foreign]; !ok || p.Target == "" {
		t.Errorf("Panes()[%q] = %+v, %v, want the foreign session keyed by its whole name", foreign, p, ok)
	}
}

// Every field after the name is a pane id or number, so the name is what is left.
func TestAgentPanesSplitsFieldsFromTheRight(t *testing.T) {
	cases := []struct{ name, session string }{
		{name: "plain", session: "bosun/a"},
		{name: "one pipe", session: "a|b"},
		{name: "shaped like a row", session: "a|%1|0|0|1|80|24|7|%1|title"},
		{name: "trailing pipe", session: "a|"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			line := c.session + "|%3|0||1700000000|80|24|4242|%3|"
			panes, err := agentPanes([]byte(line))
			if err != nil {
				t.Fatalf("agentPanes err = %v, want nil", err)
			}
			p, ok := panes[c.session]
			if !ok {
				t.Fatalf("agentPanes = %+v, want an entry keyed %q", panes, c.session)
			}
			if p.Target != "%3" || p.PID != 4242 || p.Width != 80 || p.Height != 24 {
				t.Errorf("pane = %+v, want target %%3, pid 4242, 80x24", p)
			}
		})
	}
}

func TestAgentPanesReadsThePaneTitle(t *testing.T) {
	out := "bosun/a|%3|0||1700000000|80|24|4242|%3|✳ Fix ¦ bell hook\n"

	panes, err := agentPanes([]byte(out))
	if err != nil {
		t.Fatalf("agentPanes err = %v, want nil", err)
	}
	if got, want := panes["bosun/a"].Title, "✳ Fix ¦ bell hook"; got != want {
		t.Errorf("Title = %q, want %q", got, want)
	}
}

// One unreadable line, likely someone else's, must not drop every task.
func TestAgentPanesSkipsAnUnparseableLine(t *testing.T) {
	out := "truncated|line\nbosun/a|%3|0||1700000000|80|24|4242|%3|\n"

	panes, err := agentPanes([]byte(out))
	if err != nil {
		t.Fatalf("agentPanes err = %v, want nil", err)
	}
	if got := panes["bosun/a"].Target; got != "%3" {
		t.Errorf("agentPanes = %+v, want bosun/a kept with target %%3", panes)
	}
	if len(panes) != 1 {
		t.Errorf("agentPanes = %+v, want only the readable line", panes)
	}
}

// An empty answer would claim every task exited, so unreadable output is an error.
func TestAgentPanesErrorsWhenNothingParses(t *testing.T) {
	if _, err := agentPanes([]byte("nothing\nrecognizable\n")); err == nil {
		t.Error("agentPanes err = nil, want an error when no line is readable")
	}
}

func TestPaneStatusReportsAMissingPane(t *testing.T) {
	c := newTestClient(t)
	newSession(t, c, "mysess", 80, 24, "cat")
	if _, _, err := c.PaneStatus(ctx(t), "%999"); err == nil || !strings.Contains(err.Error(), "can't find pane") {
		t.Errorf("PaneStatus(%%999) err = %v, want it to report the pane missing", err)
	}
}

func TestCaptureReturnsVisibleScreenOnly(t *testing.T) {
	c := newTestClient(t)
	newSession(t, c, "mysess", 80, 10, `bash -c 'for i in $(seq 1 40); do echo line-$i; done; exec cat'`)

	var lines []string
	testutil.WaitUntil(t, 5*time.Second, "the pane never printed line-40", func() bool {
		var err error
		lines, err = c.Capture(ctx(t), "mysess", false)
		return err == nil && strings.Contains(strings.Join(lines, "\n"), "line-40")
	})

	if len(lines) > 10 {
		t.Errorf("len(lines) = %d, want at most 10 (the pane height)", len(lines))
	}
	found := false
	for _, l := range lines {
		if strings.Contains(l, "line-40") {
			found = true
		}
	}
	if !found {
		t.Errorf("lines = %v, want the last printed line among them", lines)
	}
}

func TestCaptureWithEscapesKeepsColor(t *testing.T) {
	c := newTestClient(t)
	newSession(t, c, "mysess", 80, 24, `bash -c 'printf "\033[1mBOLD\033[0m\n"; exec cat'`)

	var lines []string
	testutil.WaitUntil(t, 5*time.Second, "the pane never printed BOLD", func() bool {
		var err error
		lines, err = c.Capture(ctx(t), "mysess", true)
		return err == nil && strings.Contains(strings.Join(lines, "\n"), "BOLD")
	})

	if !strings.Contains(strings.Join(lines, "\n"), "\x1b[") {
		t.Errorf("lines = %v, want an escape sequence preserved by -e", lines)
	}
}

// tmux strips trailing spaces itself, so status patterns must never require one.
func TestCaptureStripsTrailingSpaces(t *testing.T) {
	c := newTestClient(t)
	newSession(t, c, "mysess", 40, 5, `bash -c 'printf "> "; exec cat'`)

	var lines []string
	testutil.WaitUntil(t, 5*time.Second, "the pane never drew its prompt", func() bool {
		var err error
		lines, err = c.Capture(ctx(t), "mysess", false)
		return err == nil && len(lines) > 0 && lines[0] != ""
	})

	if lines[0] != ">" {
		t.Errorf("first line = %q, want %q: tmux should have stripped the trailing space", lines[0], ">")
	}
}

func TestKillSessionThenHasSessionFalse(t *testing.T) {
	c := newTestClient(t)
	newSession(t, c, "mysess", 80, 24, "cat")

	has, err := c.HasSession(ctx(t), "mysess")
	if err != nil || !has {
		t.Fatalf("HasSession = %v, %v, want true, nil before killing", has, err)
	}

	if err := c.KillSession(ctx(t), "mysess"); err != nil {
		t.Fatal(err)
	}

	has, err = c.HasSession(ctx(t), "mysess")
	if err != nil {
		t.Fatalf("HasSession err = %v, want nil after killing", err)
	}
	if has {
		t.Error("HasSession = true, want false after KillSession")
	}
}

// A bare target would resolve bosun/api to bosun/api-v2 by unique prefix.
func TestSessionCallsNeverPrefixMatch(t *testing.T) {
	c := newTestClient(t)
	newSession(t, c, "bosun/api-v2", 80, 24, "cat")

	if has, err := c.HasSession(ctx(t), "bosun/api"); err != nil || has {
		t.Errorf("HasSession(bosun/api) = %v, %v, want false with only bosun/api-v2 alive", has, err)
	}
	if err := c.KillSession(ctx(t), "bosun/api"); err != nil {
		t.Fatalf("KillSession(bosun/api): %v", err)
	}
	if has, err := c.HasSession(ctx(t), "bosun/api-v2"); err != nil || !has {
		t.Errorf("HasSession(bosun/api-v2) = %v, %v after KillSession(bosun/api), want it untouched", has, err)
	}
}

// An empty -t would make tmux act on its most recently used pane.
func TestRunRefusesAnEmptyTarget(t *testing.T) {
	called := false
	c := Client{Socket: "unused", ConfPath: "/dev/null", Runner: func(context.Context, string, string, ...string) ([]byte, error) {
		called = true
		return nil, nil
	}}
	if _, err := c.Capture(ctx(t), "", false); !errors.Is(err, errEmptyTarget) {
		t.Errorf("Capture(\"\") err = %v, want errEmptyTarget", err)
	}
	if called {
		t.Error("tmux ran with an empty -t, want it refused before running")
	}
}

// -L resolves a name under /tmp/tmux-$UID/, so a separator would move the server elsewhere.
func TestValidateSocketAcceptsOnlyAPlainName(t *testing.T) {
	cases := []struct {
		socket string
		ok     bool
	}{
		{socket: "bosun", ok: true},
		{socket: "bosun-test", ok: true},
		{socket: "work", ok: true},
		{socket: "bosun-test-3f2a9c", ok: true},
		{socket: "bosun.1", ok: true},
		{socket: "cli_override", ok: true},
		{socket: ""},
		{socket: "."},
		{socket: ".."},
		{socket: "../evil"},
		{socket: "a/b"},
		{socket: `a\b`},
		{socket: "/tmp/tmux-1000/bosun"},
		{socket: "has space"},
		{socket: "semi;colon"},
		{socket: "new\nline"},
		{socket: "dollar$sign"},
	}
	for _, c := range cases {
		err := ValidateSocket(c.socket)
		if (err == nil) != c.ok {
			t.Errorf("ValidateSocket(%q) = %v, want ok = %v", c.socket, err, c.ok)
		}
		if err != nil && !errors.Is(err, ErrInvalidSocket) {
			t.Errorf("ValidateSocket(%q) err = %v, want every rejection to wrap ErrInvalidSocket", c.socket, err)
		}
	}
}

func TestRunRefusesASocketThatIsNotAPlainName(t *testing.T) {
	calls := 0
	c := Client{Socket: "../../tmp/evil", ConfPath: "/dev/null", Runner: func(context.Context, string, string, ...string) ([]byte, error) {
		calls++
		return nil, nil
	}}
	if _, err := c.run(ctx(t), "list-sessions"); !errors.Is(err, ErrInvalidSocket) {
		t.Errorf("run err = %v, want ErrInvalidSocket", err)
	}
	if calls != 0 {
		t.Errorf("runner calls = %d, want 0: tmux ran with a socket outside /tmp/tmux-$UID/", calls)
	}
}

func TestIsNoServerRejectsGenuineTmuxFailure(t *testing.T) {
	c := newTestClient(t)
	newSession(t, c, "mysess", 80, 24, "cat")

	_, err := c.run(ctx(t), "this-is-not-a-real-tmux-command")
	if err == nil {
		t.Fatal("want an error for an unknown tmux command")
	}
	if isNoServer(err) {
		t.Errorf("isNoServer(%v) = true, want false: this is an unrelated real failure, not an absent server", err)
	}
}

func TestIsNoServerMatchesKnownAbsentSignatures(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{
			name: "stale or bogus socket file",
			err:  &xexec.ExitError{Stderr: "no server running on /tmp/tmux-1000/bosun"},
			want: true,
		},
		{
			name: "socket path never created (first run)",
			err:  &xexec.ExitError{Stderr: "error connecting to /tmp/tmux-1000/bosun (No such file or directory)"},
			want: true,
		},
		{
			name: "server just exited (race right after kill-server)",
			err:  &xexec.ExitError{Stderr: "server exited unexpectedly"},
			want: true,
		},
		{
			name: "permission problem is a real failure",
			err:  &xexec.ExitError{Stderr: "error connecting to /tmp/tmux-1000/bosun (Permission denied)"},
			want: false,
		},
		{
			name: "unrelated exit error",
			err:  &xexec.ExitError{Stderr: "some other failure"},
			want: false,
		},
		{
			name: "not an ExitError at all",
			err:  errors.New("boom"),
			want: false,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := isNoServer(c.err); got != c.want {
				t.Errorf("isNoServer(%v) = %v, want %v", c.err, got, c.want)
			}
		})
	}
}

func TestIsInsideRecognizesAPaneOfItsOwnServer(t *testing.T) {
	c := newTestClient(t)
	varFile := filepath.Join(t.TempDir(), "tmux-var")
	newSession(t, c, "inside", 80, 24, `echo "$TMUX" > `+varFile+`; exec cat`)

	var tmuxVar string
	testutil.WaitUntil(t, 5*time.Second, "the pane never wrote its $TMUX", func() bool {
		out, err := os.ReadFile(varFile)
		tmuxVar = strings.TrimSpace(string(out))
		return err == nil && tmuxVar != ""
	})

	if !c.IsInside(ctx(t), tmuxVar) {
		t.Errorf("IsInside(%q) = false, want true for a pane of this server", tmuxVar)
	}
	other := newTestClient(t)
	newSession(t, other, "other", 80, 24, "cat")
	if other.IsInside(ctx(t), tmuxVar) {
		t.Errorf("IsInside(%q) = true on another server, want false", tmuxVar)
	}
}

func TestIsInsideFalseForAnEmptyVarOrNoServer(t *testing.T) {
	c := newTestClient(t)
	if c.IsInside(ctx(t), "/tmp/tmux-1000/"+c.Socket+",1234,0") {
		t.Error("IsInside = true with no server running, want false")
	}
	newSession(t, c, "mysess", 80, 24, "cat")
	if c.IsInside(ctx(t), "") {
		t.Error(`IsInside("") = true, want false outside any tmux`)
	}
}

// The socket path is cut from $TMUX from the right like ${TMUX%,*,*}, so a comma in it
// survives.
func TestTmuxVarSocketKeepsACommaInTheSocketPath(t *testing.T) {
	cases := []struct {
		tmuxVar, want string
		ok            bool
	}{
		{tmuxVar: "/tmp/tmux-1000/bosun,1234,5", want: "/tmp/tmux-1000/bosun", ok: true},
		{tmuxVar: "/tmp/a,b/sock,1234,5", want: "/tmp/a,b/sock", ok: true},
		{tmuxVar: "/tmp/tmux-1000/bosun,1234"},
		{tmuxVar: ",1234,5"},
		{tmuxVar: ""},
	}
	for _, c := range cases {
		if got, ok := tmuxVarSocket(c.tmuxVar); got != c.want || ok != c.ok {
			t.Errorf("tmuxVarSocket(%q) = %q, %v, want %q, %v", c.tmuxVar, got, ok, c.want, c.ok)
		}
	}
}

func TestTargetFromVarReadsTheIDFromTmuxVar(t *testing.T) {
	cases := []struct {
		name, in, want string
		ok             bool
	}{
		{"plain", "/tmp/bosun,123,7", "$7", true},
		{"comma in the socket path", "/tmp/a,b/bosun,123,7", "$7", true},
		{"outside tmux", "", "", false},
		{"too few fields", "/tmp/bosun,123", "", false},
		{"no session id", "/tmp/bosun,123,", "", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, ok := TargetFromVar(c.in)
			if got != c.want || ok != c.ok {
				t.Errorf("TargetFromVar(%q) = %q, %v, want %q, %v", c.in, got, ok, c.want, c.ok)
			}
		})
	}
}

func TestCopyToClipboardRunsSetBufferWAndReturnsItsError(t *testing.T) {
	failed := errors.New("boom")
	c := Client{Socket: "sock", ConfPath: "/dev/null", Runner: testutil.FakeRunner(map[testutil.Key]testutil.Result{
		{Line: "tmux -L sock -f /dev/null set-buffer -w -- http://localhost:7780/u/x/t"}: {},
		{Line: "tmux -L sock -f /dev/null set-buffer -w -- -fail"}:                       {Err: failed},
	})}

	if err := c.CopyToClipboard(ctx(t), "http://localhost:7780/u/x/t"); err != nil {
		t.Errorf("CopyToClipboard: %v", err)
	}
	if err := c.CopyToClipboard(ctx(t), "-fail"); !errors.Is(err, failed) {
		t.Errorf("CopyToClipboard err = %v, want %v", err, failed)
	}
}

func TestCopyToClipboardSetsTheBufferOnARealServer(t *testing.T) {
	c := newTestClient(t)
	newSession(t, c, "bosun/x", 80, 10, "cat")

	if err := c.CopyToClipboard(ctx(t), "-link"); err != nil {
		t.Fatalf("CopyToClipboard: %v", err)
	}
	out, err := c.run(ctx(t), "show-buffer")
	if err != nil || string(out) != "-link" {
		t.Errorf("show-buffer = %q, %v, want -link", out, err)
	}
}

// A timeout or missing tmux must not shut the upload server down.
func TestServerGoneOnlyWhenTmuxSaysSo(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{name: "no server", err: &xexec.ExitError{Code: 1, Stderr: "no server running on /tmp/tmux-1000/sock"}, want: true},
		{name: "running"},
		{name: "timeout", err: context.DeadlineExceeded},
		{name: "no tmux", err: exec.ErrNotFound},
		{name: "other exit", err: &xexec.ExitError{Code: 1, Stderr: "lost server"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := Client{Socket: "sock", ConfPath: "/dev/null", Runner: testutil.FakeRunner(map[testutil.Key]testutil.Result{
				{Line: "tmux -L sock -f /dev/null list-sessions"}: {Err: tc.err},
			})}
			if got := c.ServerGone(ctx(t)); got != tc.want {
				t.Errorf("ServerGone = %v, want %v", got, tc.want)
			}
		})
	}
}
