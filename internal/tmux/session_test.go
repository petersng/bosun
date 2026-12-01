package tmux

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/petersng/bosun/internal/testutil"
	"github.com/petersng/bosun/internal/xexec"
)

// deadPaneClient returns a Client on a generated conf with remain-on-exit on, the
// only way a pane's death is observable.
func deadPaneClient(t *testing.T) Client {
	t.Helper()
	c := newTestClient(t)
	dir := t.TempDir()
	generatedPath := filepath.Join(dir, "tmux.conf")
	userConfPath := filepath.Join(dir, "user.conf") // deliberately absent
	c.ConfPath = generatedPath
	if err := EnsureConf(ctx(t), c, generatedPath, ConfOptions{DetachKey: []string{"C-]"}, TerminalKey: []string{"C-\\"}, UserConfPath: userConfPath}); err != nil {
		t.Fatalf("EnsureConf: %v", err)
	}
	return c
}

// Argv arrives as separate exec arguments and Env via -e.
func TestNewSessionRunsArgvAndSetsEnv(t *testing.T) {
	c := newTestClient(t)

	_, err := c.NewSession(ctx(t), NewSessionOptions{
		Name:   "mysess",
		Dir:    t.TempDir(),
		Env:    []string{"MYVAR=hello-world"},
		Argv:   []string{"bash", "-c", `echo "got: $0 / $MYVAR"; exec cat`, "two words"},
		Width:  80,
		Height: 24,
	})
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}

	var lines []string
	testutil.WaitUntil(t, 5*time.Second, "the session never echoed the argv and env line", func() bool {
		var err error
		lines, err = c.Capture(ctx(t), "mysess", false)
		return err == nil && strings.Contains(strings.Join(lines, "\n"), "got:")
	})

	joined := strings.Join(lines, "\n")
	if !strings.Contains(joined, "got: two words / hello-world") {
		t.Errorf("captured = %q, want the argv element %q intact as $0 and MYVAR from Env", joined, "two words")
	}
}

// This alone does not pin -l; TestSendKeysExactKeyNamesAreTyped does.
func TestSendKeysIsLiteral(t *testing.T) {
	c := newTestClient(t)
	newSession(t, c, "mysess", 80, 24, "cat")

	if err := c.SendKeys(ctx(t), "mysess", "C-c and Enter are just words"); err != nil {
		t.Fatalf("SendKeys: %v", err)
	}
	if err := c.SendEnter(ctx(t), "mysess"); err != nil {
		t.Fatalf("SendEnter: %v", err)
	}

	testutil.WaitUntil(t, 5*time.Second, "the typed sentence never appeared in the pane", func() bool {
		lines, err := c.Capture(ctx(t), "mysess", false)
		return err == nil && strings.Contains(strings.Join(lines, "\n"), "C-c and Enter are just words")
	})
}

// Without -l, "Enter" presses Return and "C-c" kills cat.
func TestSendKeysExactKeyNamesAreTyped(t *testing.T) {
	c := newTestClient(t)
	newSession(t, c, "mysess", 80, 24, "cat")

	if err := c.SendKeys(ctx(t), "mysess", "Enter"); err != nil {
		t.Fatalf("SendKeys(Enter): %v", err)
	}
	if err := c.SendEnter(ctx(t), "mysess"); err != nil {
		t.Fatal(err)
	}
	if err := c.SendKeys(ctx(t), "mysess", "C-c"); err != nil {
		t.Fatalf("SendKeys(C-c): %v", err)
	}
	if err := c.SendEnter(ctx(t), "mysess"); err != nil {
		t.Fatal(err)
	}

	testutil.WaitUntil(t, 5*time.Second, "the literal C-c never appeared in the pane", func() bool {
		lines, err := c.Capture(ctx(t), "mysess", false)
		return err == nil && strings.Contains(strings.Join(lines, "\n"), "C-c")
	})

	lines, err := c.Capture(ctx(t), "mysess", false)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(lines, "\n")
	if !strings.Contains(joined, "Enter") {
		t.Errorf("captured = %q, want the literal word Enter typed as text", joined)
	}
	if !strings.Contains(joined, "C-c") {
		t.Errorf("captured = %q, want the literal C-c typed as text, not sent as an interrupt", joined)
	}

	if _, dead, err := c.PaneStatus(ctx(t), "mysess"); err != nil || dead {
		t.Errorf("PaneStatus = dead=%v, err=%v, want the pane still alive: a real C-c interrupt would have killed cat", dead, err)
	}
}

// Without care, send-keys reads a leading "-" as a flag, or as a -t naming another pane.
func TestSendKeysTypesPromptsThatLookLikeFlags(t *testing.T) {
	c := newTestClient(t)
	newSession(t, c, "mysess", 80, 24, "cat")
	newSession(t, c, "other", 80, 24, "cat")

	for _, prompt := range []string{"- add tests", "-t=elsewhere hello"} {
		if err := c.SendKeys(ctx(t), "mysess", prompt); err != nil {
			t.Fatalf("SendKeys(%q): %v", prompt, err)
		}
		if err := c.SendEnter(ctx(t), "mysess"); err != nil {
			t.Fatal(err)
		}
		testutil.WaitUntil(t, 5*time.Second, fmt.Sprintf("the prompt %q never appeared in the pane", prompt), func() bool {
			lines, err := c.Capture(ctx(t), "mysess", false)
			return err == nil && strings.Contains(strings.Join(lines, "\n"), prompt)
		})
	}
	if lines, err := c.Capture(ctx(t), "other", false); err != nil || strings.TrimSpace(strings.Join(lines, "")) != "" {
		t.Errorf("other pane = %q, %v, want nothing typed into it", lines, err)
	}
}

func TestSendKeysEmbeddedNewlineArrivesIntactInRawMode(t *testing.T) {
	c := newTestClient(t)
	newSession(t, c, "mysess", 80, 24, `bash -c 'stty raw -echo; exec cat'`)

	if err := c.SendKeys(ctx(t), "mysess", "line-one\nline-two"); err != nil {
		t.Fatalf("SendKeys: %v", err)
	}

	testutil.WaitUntil(t, 5*time.Second, "line-two never arrived in the raw-mode pane", func() bool {
		lines, err := c.Capture(ctx(t), "mysess", false)
		return err == nil && strings.Contains(strings.Join(lines, "\n"), "line-two")
	})

	lines, err := c.Capture(ctx(t), "mysess", false)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(lines, "\n")
	if !strings.Contains(joined, "line-one") || !strings.Contains(joined, "line-two") {
		t.Errorf("captured = %q, want both lines delivered intact from one SendKeys call in raw mode", joined)
	}
}

func TestWaitForPatternReturnsOnMatch(t *testing.T) {
	c := newTestClient(t)
	newSession(t, c, "mysess", 80, 24, `bash -c 'sleep 0.3; echo ready-marker; exec cat'`)

	if err := c.WaitForPattern(ctx(t), "mysess", regexp.MustCompile(`ready-marker`), 5*time.Second); err != nil {
		t.Fatalf("WaitForPattern: %v", err)
	}
}

// Callers need a distinct error to log prompt_send_failed rather than hang.
func TestWaitForPatternTimesOutWithErrNotReady(t *testing.T) {
	c := newTestClient(t)
	c.PollInterval = 10 * time.Millisecond
	newSession(t, c, "mysess", 80, 24, "cat")

	err := c.WaitForPattern(ctx(t), "mysess", regexp.MustCompile(`will-never-appear`), 100*time.Millisecond)
	if !errors.Is(err, ErrNotReady) {
		t.Errorf("WaitForPattern err = %v, want errors.Is(err, ErrNotReady)", err)
	}
}

// The marker appears on the tenth look, so the budget is counted in polls, not
// wall-clock time.
func TestWaitForPatternHonorsCustomPollInterval(t *testing.T) {
	const marker, appearsOnPoll = "late-marker", 10
	var polls atomic.Int64
	c := Client{
		Socket: "sock", ConfPath: "/dev/null", PollInterval: 5 * time.Millisecond,
		Runner: func(context.Context, string, string, ...string) ([]byte, error) {
			if polls.Add(1) < appearsOnPoll {
				return []byte("still starting up\n"), nil
			}
			return []byte(marker + "\n"), nil
		},
	}

	// Ten 5ms intervals need 50ms of the window; ten default ones need 1.35s.
	const window = 500 * time.Millisecond
	if err := c.WaitForPattern(ctx(t), "%1", regexp.MustCompile(marker), window); err != nil {
		t.Fatalf("WaitForPattern: %v, want poll %d reached well inside %v", err, appearsOnPoll, window)
	}
	if got := polls.Load(); got != appearsOnPoll {
		t.Errorf("polls = %d, want exactly %d: the wait must keep looking until the marker appears and stop once it has", got, appearsOnPoll)
	}
}

func TestWaitPaneDeadReturnsWhenThePaneExits(t *testing.T) {
	c := deadPaneClient(t)
	c.PollInterval = 10 * time.Millisecond
	newSession(t, c, "mysess", 80, 24, `bash -c 'sleep 0.1'`)

	if err := c.WaitPaneDead(ctx(t), "mysess", 5*time.Second); err != nil {
		t.Fatalf("WaitPaneDead: %v", err)
	}
	if _, dead, err := c.PaneStatus(ctx(t), "mysess"); err != nil || !dead {
		t.Errorf("PaneStatus = dead=%v, err=%v, want the pane already reported dead when the wait returned", dead, err)
	}
}

// A SIGTERM the agent ignores leaves the pane alive past the window.
func TestWaitPaneDeadReportsAPaneStillRunning(t *testing.T) {
	c := newTestClient(t)
	c.PollInterval = 10 * time.Millisecond
	newSession(t, c, "mysess", 80, 24, "cat")

	err := c.WaitPaneDead(ctx(t), "mysess", 100*time.Millisecond)
	if !errors.Is(err, ErrPaneAlive) {
		t.Errorf("WaitPaneDead err = %v, want errors.Is(err, ErrPaneAlive)", err)
	}
}

// An unreadable pane is neither dead nor alive, so the wait spends its whole window.
func TestWaitPaneDeadKeepsPollingThroughAFailedRead(t *testing.T) {
	polls := 0
	c := Client{
		Socket: "sock", ConfPath: "/dev/null", PollInterval: 10 * time.Millisecond,
		Runner: func(context.Context, string, string, ...string) ([]byte, error) {
			polls++
			return nil, errors.New("tmux is busy")
		},
	}

	err := c.WaitPaneDead(ctx(t), "%1", 100*time.Millisecond)
	if !errors.Is(err, ErrPaneAlive) {
		t.Errorf("WaitPaneDead err = %v, want errors.Is(err, ErrPaneAlive): a failed read is not an answer", err)
	}
	if polls < 3 {
		t.Errorf("polls = %d, want several: a 10ms PollInterval fits many into a 100ms window, where the %v default fits one", polls, defaultPollInterval)
	}
}

func TestWaitPaneDeadStopsWhenTheContextEnds(t *testing.T) {
	c := Client{Socket: "sock", ConfPath: "/dev/null", Runner: func(context.Context, string, string, ...string) ([]byte, error) {
		return []byte("%1|4242|0\n"), nil
	}}
	cancelled, cancel := context.WithCancel(ctx(t))
	cancel()

	if err := c.WaitPaneDead(cancelled, "%1", time.Minute); !errors.Is(err, context.Canceled) {
		t.Errorf("WaitPaneDead err = %v, want context.Canceled", err)
	}
}

// With -o the second pipe-pane would close the first, leaving none.
func TestPipePaneReplacesRatherThanToggling(t *testing.T) {
	c := newTestClient(t)
	newSession(t, c, "mysess", 80, 24, "cat")
	dir := t.TempDir()
	file1 := filepath.Join(dir, "one.out")
	file2 := filepath.Join(dir, "two.out")

	if err := c.PipePane(ctx(t), "mysess", fmt.Sprintf("cat > %s", file1)); err != nil {
		t.Fatalf("PipePane (first): %v", err)
	}
	if err := c.PipePane(ctx(t), "mysess", fmt.Sprintf("cat > %s", file2)); err != nil {
		t.Fatalf("PipePane (second): %v", err)
	}

	if err := c.SendKeys(ctx(t), "mysess", "after-replace"); err != nil {
		t.Fatal(err)
	}
	if err := c.SendEnter(ctx(t), "mysess"); err != nil {
		t.Fatal(err)
	}

	testutil.WaitUntil(t, 5*time.Second, "the second pipe's file never received the line typed after the replace", func() bool {
		b, err := os.ReadFile(file2)
		return err == nil && strings.Contains(string(b), "after-replace")
	})

	b1, err := os.ReadFile(file1)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if strings.Contains(string(b1), "after-replace") {
		t.Errorf("file1 = %q, want only the second PipePane's target to receive output after the replace", b1)
	}
}

// Callers rely on this error to fall back to a capture-only path.
func TestPipePaneOnDeadPaneFails(t *testing.T) {
	c := deadPaneClient(t)
	newSession(t, c, "mysess", 80, 24, "true")

	testutil.WaitUntil(t, 5*time.Second, "the pane never reported dead after running true", func() bool {
		_, dead, err := c.PaneStatus(ctx(t), "mysess")
		return err == nil && dead
	})

	err := c.PipePane(ctx(t), "mysess", "cat > "+filepath.Join(t.TempDir(), "out"))
	if err == nil {
		t.Fatal("PipePane on a dead pane = nil, want an error")
	}
	if !strings.Contains(err.Error(), "target pane has exited") {
		t.Errorf("PipePane err = %v, want it to mention the pane has exited", err)
	}
}

// remain-on-exit keeps the pane and its output around for Capture.
func TestSignalPaneStopsTheProcessButKeepsThePane(t *testing.T) {
	c := deadPaneClient(t)
	newSession(t, c, "mysess", 80, 24, `bash -c 'echo before-signal; exec cat'`)

	testutil.WaitUntil(t, 5*time.Second, "the pane never printed before-signal", func() bool {
		lines, err := c.Capture(ctx(t), "mysess", false)
		return err == nil && strings.Contains(strings.Join(lines, "\n"), "before-signal")
	})

	if err := c.SignalPane(ctx(t), "mysess", syscall.SIGTERM); err != nil {
		t.Fatalf("SignalPane: %v", err)
	}

	testutil.WaitUntil(t, 5*time.Second, "the pane never reported dead after the SIGTERM", func() bool {
		_, dead, err := c.PaneStatus(ctx(t), "mysess")
		return err == nil && dead
	})

	lines, err := c.Capture(ctx(t), "mysess", false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(lines, "\n"), "before-signal") {
		t.Errorf("Capture after signal = %v, want the pre-signal output preserved", lines)
	}
}

// tmux keeps reporting a dead pane's last pid, which the kernel may have reused.
func TestSignalPaneLeavesAReusedPidAlone(t *testing.T) {
	innocent := exec.Command("sleep", "30")
	if err := innocent.Start(); err != nil {
		t.Fatalf("starting the unrelated process: %v", err)
	}
	exited := make(chan struct{})
	go func() {
		_ = innocent.Wait()
		close(exited)
	}()
	t.Cleanup(func() {
		_ = innocent.Process.Kill()
		<-exited
	})

	c := Client{Socket: "sock", ConfPath: "/dev/null", Runner: func(context.Context, string, string, ...string) ([]byte, error) {
		return []byte(fmt.Sprintf("%%1|%d|1\n", innocent.Process.Pid)), nil
	}}

	if err := c.SignalPane(ctx(t), "%1", syscall.SIGTERM); err != nil {
		t.Fatalf("SignalPane on a dead pane = %v, want nil: the process is already gone, which is what the caller asked for", err)
	}

	select {
	case <-exited:
		t.Fatal("the unrelated process holding the dead pane's pid exited, so SignalPane signalled it")
	case <-time.After(300 * time.Millisecond):
	}
}

// unrelatedGroup starts two processes in their own group and returns the non-leader's
// pid, so an escaped signal is observable instead of killing the test run.
func unrelatedGroup(t *testing.T) (member int, memberExited <-chan struct{}) {
	t.Helper()
	start := func(attr *syscall.SysProcAttr) (int, chan struct{}) {
		t.Helper()
		cmd := exec.Command("sleep", "30")
		cmd.SysProcAttr = attr
		if err := cmd.Start(); err != nil {
			t.Fatalf("starting an unrelated process: %v", err)
		}
		exited := make(chan struct{})
		go func() {
			_ = cmd.Wait()
			close(exited)
		}()
		t.Cleanup(func() {
			_ = cmd.Process.Kill()
			<-exited
		})
		return cmd.Process.Pid, exited
	}

	// setpgid runs in the forked child, so the group must exist before joining it.
	leader, _ := start(&syscall.SysProcAttr{Setpgid: true})
	testutil.WaitUntil(t, 5*time.Second, "the unrelated group's leader never took a group of its own", func() bool {
		pgid, err := syscall.Getpgid(leader)
		return err == nil && pgid == leader
	})

	member, exited := start(&syscall.SysProcAttr{Setpgid: true, Pgid: leader})
	if pgid, err := syscall.Getpgid(member); err != nil || pgid != leader {
		t.Fatalf("member pgid = %d, %v, want the leader's %d: the case this fixture exists for was never built", pgid, err, leader)
	}
	return member, exited
}

// A live pane whose pid now sits in an unrelated group must be refused by the pgid check.
func TestSignalPaneRefusesAPidThatNoLongerLeadsItsPaneGroup(t *testing.T) {
	member, exited := unrelatedGroup(t)
	c := Client{Socket: "sock", ConfPath: "/dev/null", Runner: func(context.Context, string, string, ...string) ([]byte, error) {
		return []byte(fmt.Sprintf("%%1|%d|0\n", member)), nil
	}}

	err := c.SignalPane(ctx(t), "%1", syscall.SIGTERM)
	if err == nil || !strings.Contains(err.Error(), "process group") {
		t.Errorf("SignalPane = %v, want a refusal saying the pid no longer leads a pane's process group", err)
	}
	select {
	case <-exited:
		t.Fatal("the unrelated process holding the recycled pid exited, so SignalPane signalled a group it does not own")
	case <-time.After(300 * time.Millisecond):
	}
}

func TestSignalPaneSkipsADeadPane(t *testing.T) {
	c := deadPaneClient(t)
	newSession(t, c, "mysess", 80, 24, "true")

	testutil.WaitUntil(t, 5*time.Second, "the pane never reported dead after running true", func() bool {
		_, dead, err := c.PaneStatus(ctx(t), "mysess")
		return err == nil && dead
	})

	if err := c.SignalPane(ctx(t), "mysess", syscall.SIGTERM); err != nil {
		t.Errorf("SignalPane on a dead pane = %v, want nil with nothing signalled", err)
	}
}

// With stdin delivery the agent is the pane process's child; signalling the pane
// pid alone would orphan it.
func TestSignalPaneReachesTheAgentUnderAResidentWrapper(t *testing.T) {
	c := deadPaneClient(t)
	dir := t.TempDir()
	marker := filepath.Join(dir, "agent-term")
	agentScript := filepath.Join(dir, "agent.sh")
	wrapperScript := filepath.Join(dir, "wrapper.sh")
	write := func(path, body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// The pid is published by rename after the traps are installed; otherwise
	// SignalPane could kill the agent with TERM's default action.
	ready := filepath.Join(dir, "agent-ready")
	write(agentScript, "trap '' HUP\ntrap 'echo terminated > "+marker+"; exit 0' TERM\n"+
		"echo $$ > "+ready+".tmp\nmv "+ready+".tmp "+ready+"\nwhile :; do sleep 0.05; done\n")
	write(wrapperScript, "sh "+agentScript+" &\nwait\n")

	newSession(t, c, "mysess", 80, 24, "sh "+wrapperScript)

	var agentPID int
	testutil.WaitUntil(t, 5*time.Second, "the agent never reported its traps installed", func() bool {
		b, err := os.ReadFile(ready)
		if err != nil {
			return false
		}
		agentPID, _ = strconv.Atoi(strings.TrimSpace(string(b)))
		return agentPID != 0
	})
	t.Cleanup(func() { _ = syscall.Kill(agentPID, syscall.SIGKILL) })

	if err := c.SignalPane(ctx(t), "mysess", syscall.SIGTERM); err != nil {
		t.Fatalf("SignalPane: %v", err)
	}

	testutil.WaitUntil(t, 5*time.Second, "the agent never recorded a SIGTERM, so it outlived the stop as an orphan: the signal reached the resident wrapper only", func() bool {
		_, err := os.Stat(marker)
		return err == nil
	})
	testutil.WaitUntil(t, 5*time.Second, "the agent is still running after recording the SIGTERM", func() bool {
		return testutil.ProcessExited(agentPID)
	})
}

func TestRespawnPaneRevivesADeadPane(t *testing.T) {
	c := deadPaneClient(t)
	newSession(t, c, "mysess", 80, 24, "true")

	testutil.WaitUntil(t, 5*time.Second, "the pane never reported dead after running true", func() bool {
		_, dead, err := c.PaneStatus(ctx(t), "mysess")
		return err == nil && dead
	})

	if err := c.RespawnPane(ctx(t), "mysess", nil, []string{"bash", "-c", "echo revived; exec cat"}); err != nil {
		t.Fatalf("RespawnPane: %v", err)
	}

	testutil.WaitUntil(t, 5*time.Second, "the respawned pane never reported alive again", func() bool {
		_, dead, err := c.PaneStatus(ctx(t), "mysess")
		return err == nil && !dead
	})
	testutil.WaitUntil(t, 5*time.Second, "the respawned pane never printed revived", func() bool {
		lines, err := c.Capture(ctx(t), "mysess", false)
		return err == nil && strings.Contains(strings.Join(lines, "\n"), "revived")
	})
}

// The text follows --, so a leading - is not a flag.
func TestTypeLiteralTypesIntoTheSessionsPane(t *testing.T) {
	c := Client{Socket: "sock", ConfPath: "/dev/null", Runner: testutil.FakeRunner(map[testutil.Key]testutil.Result{
		{Line: "tmux -L sock -f /dev/null send-keys -t =bosun/x: -l -- -a file"}: {},
	})}

	ok, err := c.TypeLiteral(ctx(t), "bosun/x", "-a file")
	if !ok || err != nil {
		t.Errorf("TypeLiteral = %v, %v, want true, nil", ok, err)
	}
}

func TestTypeLiteralReportsAGoneSession(t *testing.T) {
	cases := []struct {
		name    string
		stderr  string
		wantErr bool
	}{
		{name: "no session", stderr: "can't find session: bosun/x"},
		{name: "no server", stderr: "no server running on /tmp/tmux-1000/sock"},
		{name: "other", stderr: "not a terminal", wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := Client{Socket: "sock", ConfPath: "/dev/null", Runner: testutil.FakeRunner(map[testutil.Key]testutil.Result{
				{Line: "tmux -L sock -f /dev/null send-keys -t =bosun/x: -l -- hi"}: {Err: &xexec.ExitError{Code: 1, Stderr: tc.stderr}},
			})}

			ok, err := c.TypeLiteral(ctx(t), "bosun/x", "hi")
			if ok || (err != nil) != tc.wantErr {
				t.Errorf("TypeLiteral = %v, %v, want false with error %v", ok, err, tc.wantErr)
			}
		})
	}
}

// The echoed cursor stays on the first line, where Enter would have moved it down.
func TestTypeLiteralLeavesTheTextUnsubmitted(t *testing.T) {
	c := newTestClient(t)
	newSession(t, c, "bosun/x", 80, 10, "cat")
	target := sessionPaneTarget("bosun/x")

	text := "-p '/tmp/up loads/a#1.png'"
	ok, err := c.TypeLiteral(ctx(t), "bosun/x", text)
	if !ok || err != nil {
		t.Fatalf("TypeLiteral = %v, %v, want true, nil", ok, err)
	}
	testutil.WaitUntil(t, 5*time.Second, "the typed text never reached the pane", func() bool {
		lines, err := c.Capture(ctx(t), target, false)
		return err == nil && lines[0] == text
	})
	if x, y, _, err := c.PaneCursor(ctx(t), target); err != nil || x != len(text) || y != 0 {
		t.Errorf("cursor = %d,%d, %v, want %d,0: the text was submitted", x, y, err, len(text))
	}

	if ok, err := c.TypeLiteral(ctx(t), "bosun/gone", "hi"); ok || err != nil {
		t.Errorf("TypeLiteral into a missing session = %v, %v, want false, nil", ok, err)
	}
}

// pasteRecorder runs a pane program that writes every byte it reads to a file,
// first asking for bracketed paste when bracketed is set, and returns that file.
func pasteRecorder(t *testing.T, c Client, session string, bracketed bool) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "got")
	mode := ""
	if bracketed {
		mode = `printf '\033[?2004h'; `
	}
	newSession(t, c, session, 80, 10, mode+"stty raw -echo; echo ready; exec dd bs=1 of="+out+" 2>/dev/null")
	testutil.WaitUntil(t, 5*time.Second, "the pane program never started", func() bool {
		lines, err := c.Capture(ctx(t), sessionPaneTarget(session), false)
		return err == nil && lines[0] == "ready"
	})
	return out
}

// A digit inside a bracketed paste cannot answer a numbered prompt, and a
// program that never asked for bracketed paste still gets the bare text.
func TestPasteTextBracketsThePasteOnlyWhenAsked(t *testing.T) {
	const text = "-p '/tmp/up 1/a#1.png' 2;"
	cases := []struct {
		name      string
		bracketed bool
		want      string
	}{
		{name: "bracketed", bracketed: true, want: "\x1b[200~" + text + "\x1b[201~"},
		{name: "plain", want: text},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := newTestClient(t)
			out := pasteRecorder(t, c, "bosun/x", tc.bracketed)

			if ok, err := c.PasteText(ctx(t), "bosun/x", text); !ok || err != nil {
				t.Fatalf("PasteText = %v, %v, want true, nil", ok, err)
			}
			var got []byte
			testutil.WaitUntil(t, 5*time.Second, "the paste never reached the pane", func() bool {
				got, _ = os.ReadFile(out)
				return len(got) >= len(tc.want)
			})
			if string(got) != tc.want {
				t.Errorf("pane read %q, want %q", got, tc.want)
			}
			if buffers, err := c.run(ctx(t), "list-buffers"); err != nil || len(buffers) != 0 {
				t.Errorf("list-buffers = %q, %v, want the paste buffer deleted", buffers, err)
			}
		})
	}
}

func TestPasteTextReportsAGoneSessionAndDropsItsBuffer(t *testing.T) {
	c := newTestClient(t)
	newSession(t, c, "bosun/x", 80, 10, "cat")

	if ok, err := c.PasteText(ctx(t), "bosun/gone", "hi"); ok || err != nil {
		t.Errorf("PasteText into a missing session = %v, %v, want false, nil", ok, err)
	}
	if buffers, err := c.run(ctx(t), "list-buffers"); err != nil || len(buffers) != 0 {
		t.Errorf("list-buffers = %q, %v, want no buffer left", buffers, err)
	}
}

func TestChainArgKeepsATrailingSemicolon(t *testing.T) {
	for in, want := range map[string]string{"a": "a", "a;": `a\;`, `a\;`: `a\\;`, "a;b": "a;b"} {
		if got := chainArg(in); got != want {
			t.Errorf("chainArg(%q) = %q, want %q", in, got, want)
		}
	}
}
