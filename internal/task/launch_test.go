package task

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/petersng/bosun/internal/agent"
	"github.com/petersng/bosun/internal/config"
	"github.com/petersng/bosun/internal/events"
	"github.com/petersng/bosun/internal/notify"
	"github.com/petersng/bosun/internal/testutil"
	"github.com/petersng/bosun/internal/tmux"
	"github.com/petersng/bosun/internal/xexec"
)

// paneStartCommand reads target's pane_start_command straight from tmux, for test assertions only.
func paneStartCommand(t *testing.T, c tmux.Client, target string) string {
	t.Helper()
	out, err := exec.Command("tmux", "-L", c.Socket, "-f", c.ConfPath,
		"display-message", "-p", "-t", target, "#{pane_start_command}").Output()
	if err != nil {
		t.Fatalf("display-message: %v", err)
	}
	return strings.TrimSpace(string(out))
}

func TestStartCreatesSessionRunningAgentExec(t *testing.T) {
	c := newTestTmuxClient(t)
	self := fakeBosunScript(t, "exec cat\n")
	l := Launcher{
		Tmux:   c,
		Cfg:    &config.Config{Agents: map[string]config.Agent{"shell": {Cmd: "true"}}},
		Events: events.New(filepath.Join(t.TempDir(), "events.jsonl"), 1<<20, time.Now),
		Now:    time.Now,
		Self:   self,
	}
	f := &File{
		Slug: "probe-start", Agent: "shell", Primary: "repo",
		Repos: []RepoRef{{Name: "repo", Worktree: t.TempDir()}},
	}

	if err := l.Start(context.Background(), f, t.TempDir()); err != nil {
		t.Fatalf("Start: %v", err)
	}

	target := SessionName(f.Slug)
	has, err := c.HasSession(context.Background(), target)
	if err != nil {
		t.Fatal(err)
	}
	if !has {
		t.Fatalf("HasSession(%s) = false, want the session Start just created", target)
	}
	if got := paneStartCommand(t, c, target); !strings.Contains(got, "agent-exec") {
		t.Errorf("pane_start_command = %q, want it to contain %q", got, "agent-exec")
	}
}

func TestStartPlainInvocationOmitsOverrideFlags(t *testing.T) {
	c := newTestTmuxClient(t)
	self := fakeBosunScript(t, "exec cat\n")
	l := Launcher{
		Tmux:   c,
		Cfg:    &config.Config{Agents: map[string]config.Agent{"shell": {Cmd: "true"}}},
		Events: events.New(filepath.Join(t.TempDir(), "events.jsonl"), 1<<20, time.Now),
		Now:    time.Now,
		Self:   self,
	}
	f := &File{
		Slug: "probe-plain", Agent: "shell", Primary: "repo",
		Repos: []RepoRef{{Name: "repo", Worktree: t.TempDir()}},
	}
	if err := l.Start(context.Background(), f, t.TempDir()); err != nil {
		t.Fatalf("Start: %v", err)
	}

	got := paneStartCommand(t, c, SessionName(f.Slug))
	want := self + " agent-exec " + f.Slug
	if got != want {
		t.Errorf("pane_start_command = %q, want exactly %q", got, want)
	}
}

// Start passes the same --config and --socket on to agent-exec.
func TestStartForwardsConfigAndSocketOverrides(t *testing.T) {
	c := newTestTmuxClient(t)
	self := fakeBosunScript(t, "exec cat\n")
	l := Launcher{
		Tmux:           c,
		Cfg:            &config.Config{Agents: map[string]config.Agent{"shell": {Cmd: "true"}}},
		Events:         events.New(filepath.Join(t.TempDir(), "events.jsonl"), 1<<20, time.Now),
		Now:            time.Now,
		Self:           self,
		ConfigOverride: "/tmp/custom-config.toml",
		SocketOverride: "custom-socket",
	}
	f := &File{
		Slug: "probe-overrides", Agent: "shell", Primary: "repo",
		Repos: []RepoRef{{Name: "repo", Worktree: t.TempDir()}},
	}
	if err := l.Start(context.Background(), f, t.TempDir()); err != nil {
		t.Fatalf("Start: %v", err)
	}

	got := paneStartCommand(t, c, SessionName(f.Slug))
	want := self + " --config /tmp/custom-config.toml --socket custom-socket agent-exec " + f.Slug
	if got != want {
		t.Errorf("pane_start_command = %q, want exactly %q", got, want)
	}
}

// No shell re-parses a --config value.
func TestStartForwardsHostileConfigOverrideAsOneArgvElement(t *testing.T) {
	c := newTestTmuxClient(t)
	dir := t.TempDir()
	argvOut := filepath.Join(dir, "argv.out")
	markerPath := filepath.Join(dir, "pwned")
	hostile := "/tmp/weird path; $(touch " + markerPath + ") 'quoted' \\backslash"

	// "$@" passes each argument through as one word; a shell re-parsing it would split it.
	body := ": > " + argvOut + "\n" +
		"for a in \"$@\"; do\n" +
		"  printf '%s\\n' \"$a\" >> " + argvOut + "\n" +
		"done\n" +
		"exec cat\n"
	self := fakeBosunScript(t, body)

	l := Launcher{
		Tmux:           c,
		Cfg:            &config.Config{Agents: map[string]config.Agent{"shell": {Cmd: "true"}}},
		Events:         events.New(filepath.Join(t.TempDir(), "events.jsonl"), 1<<20, time.Now),
		Now:            time.Now,
		Self:           self,
		ConfigOverride: hostile,
	}
	f := &File{
		Slug: "probe-hostile-config", Agent: "shell", Primary: "repo",
		Repos: []RepoRef{{Name: "repo", Worktree: t.TempDir()}},
	}
	if err := l.Start(context.Background(), f, t.TempDir()); err != nil {
		t.Fatalf("Start: %v", err)
	}

	want := []string{"--config", hostile, "agent-exec", f.Slug}

	// Wait for every line, since a read mid-write can see only the first printf.
	var lines []string
	testutil.WaitUntil(t, 5*time.Second, "the receiving script never wrote the full argv to "+argvOut, func() bool {
		data, err := os.ReadFile(argvOut)
		if err != nil || strings.Count(string(data), "\n") < len(want) {
			return false
		}
		lines = strings.Split(strings.TrimRight(string(data), "\n"), "\n")
		return true
	})

	if diff := cmp.Diff(want, lines); diff != "" {
		t.Errorf("received argv mismatch (-want +got):\n%s", diff)
	}
	if _, err := os.Stat(markerPath); !os.IsNotExist(err) {
		t.Errorf("marker file %s exists: the command substitution in the hostile config path ran somewhere in the chain", markerPath)
	}
}

// stopAgent looks up the agent's pane as bosun stop does, then stops it.
func stopAgent(l Launcher, slug, dir string) error {
	pane, _, err := l.Tmux.AgentPane(context.Background(), SessionName(slug))
	if err != nil {
		return err
	}
	return l.StopPane(context.Background(), slug, dir, pane)
}

// recordingTmux wraps c's runner to keep every tmux argv it runs.
func recordingTmux(c tmux.Client) (tmux.Client, func() []string) {
	var (
		mu    sync.Mutex
		calls []string
	)
	run := c.Runner
	c.Runner = func(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
		mu.Lock()
		calls = append(calls, strings.Join(args, " "))
		mu.Unlock()
		return run(ctx, dir, name, args...)
	}
	return c, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), calls...)
	}
}

// handoffFixture returns a Launcher whose Self records the pane's handoff path, and that record's path.
func handoffFixture(t *testing.T, c tmux.Client) (Launcher, string) {
	t.Helper()
	got := filepath.Join(t.TempDir(), "handoff-path")
	self := fakeBosunScript(t, `printf '%s' "$`+LaunchEnvVar+`" > `+got+"\nexec cat\n")
	return Launcher{
		Tmux: c, Cfg: &config.Config{Agents: map[string]config.Agent{"shell": {Cmd: "true"}}},
		Runner: testutil.FakeRunner(nil),
		Events: events.New(filepath.Join(t.TempDir(), "events.jsonl"), 1<<20, time.Now),
		Now:    time.Now, Self: self,
	}, got
}

// readHandoff waits for the handoff path, checks it is a 0600 file in dir, and returns its content.
func readHandoff(t *testing.T, got, dir string) map[string]string {
	t.Helper()
	var path []byte
	testutil.WaitUntil(t, 5*time.Second, "the pane never reported a handoff path", func() bool {
		path, _ = os.ReadFile(got)
		return len(path) > 0
	})
	if filepath.Dir(string(path)) != dir {
		t.Errorf("handoff file %s, want it in the task directory %s", path, dir)
	}
	info, err := os.Stat(string(path))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("handoff file mode = %v, want 0600", info.Mode().Perm())
	}
	environ, err := ConsumeLaunchEnv(string(path))
	if err != nil {
		t.Fatal(err)
	}
	m := map[string]string{}
	for _, kv := range environ {
		k, v, _ := strings.Cut(kv, "=")
		m[k] = v
	}
	return m
}

// No environment value appears in tmux's argv.
func TestStartHandsItsEnvironmentThroughAFile(t *testing.T) {
	t.Setenv("BOSUN_TEST_SECRET", "s3cret-value")
	c, calls := recordingTmux(newTestTmuxClient(t))
	l, got := handoffFixture(t, c)
	f := &File{Slug: "probe-env", Agent: "shell", Primary: "repo", Repos: []RepoRef{{Name: "repo", Worktree: t.TempDir()}}}
	dir := t.TempDir()

	if err := l.Start(context.Background(), f, dir); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if env := readHandoff(t, got, dir); env["BOSUN_TEST_SECRET"] != "s3cret-value" {
		t.Errorf("handoff BOSUN_TEST_SECRET = %q, want the launching invocation's value", env["BOSUN_TEST_SECRET"])
	}
	for _, call := range calls() {
		if strings.Contains(call, "s3cret-value") {
			t.Errorf("tmux argv carried an environment value: %s", call)
		}
	}
}

func TestRestartHandsItsOwnEnvironment(t *testing.T) {
	c := newTestTmuxClient(t)
	l, got := handoffFixture(t, c)
	f := &File{Slug: "probe-env-restart", Agent: "shell", Primary: "repo", Repos: []RepoRef{{Name: "repo", Worktree: t.TempDir()}}}
	dir := t.TempDir()
	if err := f.Write(dir); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AWS_PROFILE", "prod")
	if err := l.Start(context.Background(), f, dir); err != nil {
		t.Fatalf("Start: %v", err)
	}
	readHandoff(t, got, dir)
	if err := os.Remove(got); err != nil {
		t.Fatal(err)
	}

	t.Setenv("AWS_PROFILE", "dev")
	if err := l.Restart(context.Background(), f.Slug, dir, "", "", true); err != nil {
		t.Fatalf("Restart: %v", err)
	}
	if env := readHandoff(t, got, dir); env["AWS_PROFILE"] != "dev" {
		t.Errorf("restart handed over AWS_PROFILE = %q, want the restarting invocation's dev", env["AWS_PROFILE"])
	}
}

func TestDeliverPromptWaitsThenTypes(t *testing.T) {
	c := newTestTmuxClient(t)
	target, err := c.NewSession(context.Background(), tmux.NewSessionOptions{
		Name: SessionName("probe-deliver"), Dir: t.TempDir(),
		Argv:  []string{"bash", "-c", "sleep 0.3; echo READY; exec cat"},
		Width: 80, Height: 24,
	})
	if err != nil {
		t.Fatal(err)
	}

	l := Launcher{Tmux: c, Now: time.Now}
	f := &File{Slug: "probe-deliver", Prompt: "hello agent"}
	def := agent.Definition{PromptMode: "send_keys", Ready: regexp.MustCompile(`READY`), ReadyTimeout: 5 * time.Second}

	if err := l.DeliverPrompt(context.Background(), target, f, def); err != nil {
		t.Fatalf("DeliverPrompt: %v", err)
	}
	waitForCapture(t, c, target, "hello agent", 5*time.Second)
}

func TestDeliverPromptTimeoutLogsPromptSendFailed(t *testing.T) {
	c := newTestTmuxClient(t)
	c.PollInterval = 20 * time.Millisecond
	self := fakeBosunScript(t, "exec cat\n")
	eventsPath := filepath.Join(t.TempDir(), "events.jsonl")
	l := Launcher{
		Tmux: c,
		Cfg: &config.Config{Agents: map[string]config.Agent{"waiter": {
			Cmd: "true", PromptMode: "send_keys",
			ReadyPattern: `NEVER_MATCHES_XYZ`,
			ReadyTimeout: config.Duration(200 * time.Millisecond),
		}}},
		Events: events.New(eventsPath, 1<<20, time.Now),
		Now:    time.Now,
		Self:   self,
	}
	f := &File{
		Slug: "probe-timeout", Agent: "waiter", Prompt: "hello", Primary: "repo",
		Repos: []RepoRef{{Name: "repo", Worktree: t.TempDir()}},
	}

	if err := l.Start(context.Background(), f, t.TempDir()); err != nil {
		t.Fatalf("Start: %v", err)
	}

	found := false
	for _, e := range readEvents(t, eventsPath) {
		if e.Event == events.PromptSendFailed {
			found = true
		}
	}
	if !found {
		t.Errorf("event log has no %s entry", events.PromptSendFailed)
	}

	// The session is still there to retry the prompt by hand.
	has, err := c.HasSession(context.Background(), SessionName(f.Slug))
	if err != nil || !has {
		t.Errorf("HasSession = %v, %v, want the session to still exist", has, err)
	}
}

// Waited is the real elapsed time, not ReadyTimeout.
func TestPromptSendFailedRecordsActualElapsedTime(t *testing.T) {
	immediateFailure := func(context.Context, string, string, ...string) ([]byte, error) {
		return nil, &xexec.ExitError{Cmd: "tmux", Code: 1, Stderr: "can't find session: probe-elapsed"}
	}
	c := tmux.Client{Socket: "unused", ConfPath: "/dev/null", Runner: immediateFailure}
	eventsPath := filepath.Join(t.TempDir(), "events.jsonl")
	l := Launcher{
		Tmux:   c,
		Events: events.New(eventsPath, 1<<20, time.Now),
		Now:    time.Now,
	}
	f := &File{Slug: "probe-elapsed", Agent: "waiter", Prompt: "hello"}
	def := agent.Definition{
		PromptMode: "send_keys",
		// Large on purpose, so a regression to reporting it trips the bound below.
		ReadyTimeout: 5 * time.Second,
	}

	start := time.Now()
	l.deliverPromptLogged(context.Background(), "%0", f, def)
	elapsed := time.Since(start)
	if elapsed >= 5*time.Second {
		t.Fatalf("deliverPromptLogged took %s, want it to fail fast rather than actually waiting out ReadyTimeout", elapsed)
	}

	var recorded string
	for _, e := range readEvents(t, eventsPath) {
		if e.Event == events.PromptSendFailed {
			recorded = e.Waited
		}
	}
	if recorded == "" {
		t.Fatal("no prompt_send_failed event logged")
	}
	waited, err := time.ParseDuration(recorded)
	if err != nil {
		t.Fatalf("Waited = %q, not a parseable duration: %v", recorded, err)
	}
	if waited >= 5*time.Second {
		t.Errorf("Waited = %s, want it close to the real (near-instant) failure, not the 5s configured ReadyTimeout", waited)
	}
}

// With no ready check, prompt delivery waits for the pane's first output.
func TestDeliverPromptWithNilReadyWaitsForFirstOutput(t *testing.T) {
	c := newTestTmuxClient(t)
	const delay = 300 * time.Millisecond
	target, err := c.NewSession(context.Background(), tmux.NewSessionOptions{
		Name: SessionName("probe-nilready-wait"), Dir: t.TempDir(),
		Argv:  []string{"bash", "-c", "sleep 0.3; echo something; exec cat"},
		Width: 80, Height: 24,
	})
	if err != nil {
		t.Fatal(err)
	}

	l := Launcher{Tmux: c, Now: time.Now}
	f := &File{Slug: "probe-nilready-wait", Prompt: "hello agent"}
	def := agent.Definition{PromptMode: "send_keys", ReadyTimeout: 5 * time.Second} // Ready left nil

	start := time.Now()
	if err := l.DeliverPrompt(context.Background(), target, f, def); err != nil {
		t.Fatalf("DeliverPrompt: %v", err)
	}
	elapsed := time.Since(start)

	if elapsed < delay/2 {
		t.Errorf("DeliverPrompt returned after %s, want it to have waited near the pane's %s startup delay instead of typing immediately", elapsed, delay)
	}
	if elapsed >= def.ReadyTimeout {
		t.Errorf("DeliverPrompt took %s, want it to return once output appeared rather than waiting out the whole %s timeout", elapsed, def.ReadyTimeout)
	}
	waitForCapture(t, c, target, "hello agent", 5*time.Second)
}

// A silent pane still gets the prompt after the timeout, and the start fails.
func TestDeliverPromptWithNilReadyTimesOutTypesAnywayAndFailsStart(t *testing.T) {
	c := newTestTmuxClient(t)
	c.PollInterval = 20 * time.Millisecond
	self := fakeBosunScript(t, "exec cat\n")
	eventsPath := filepath.Join(t.TempDir(), "events.jsonl")
	l := Launcher{
		Tmux: c,
		Cfg: &config.Config{Agents: map[string]config.Agent{"silent": {
			Cmd: "true", PromptMode: "send_keys",
			ReadyTimeout: config.Duration(200 * time.Millisecond),
		}}},
		Events: events.New(eventsPath, 1<<20, time.Now),
		Now:    time.Now,
		Self:   self,
	}
	f := &File{
		Slug: "probe-nilready-timeout", Agent: "silent", Prompt: "hello there", Primary: "repo",
		Repos: []RepoRef{{Name: "repo", Worktree: t.TempDir()}},
	}

	if err := l.Start(context.Background(), f, t.TempDir()); err != nil {
		t.Fatalf("Start: %v", err)
	}

	found := false
	for _, e := range readEvents(t, eventsPath) {
		if e.Event == events.PromptSendFailed {
			found = true
		}
	}
	if !found {
		t.Errorf("event log has no %s entry", events.PromptSendFailed)
	}

	waitForCapture(t, c, SessionName(f.Slug), "hello there", 5*time.Second)
}

func TestStopKeepsThePaneAndSetsStoppedAt(t *testing.T) {
	c := deadPaneTmuxClient(t)
	dir := t.TempDir()
	f := &File{Slug: "probe-stop"}
	// Stop re-reads task.json before stamping it, so one must exist on disk.
	if err := f.Write(dir); err != nil {
		t.Fatal(err)
	}
	target := SessionName(f.Slug)

	if _, err := c.NewSession(context.Background(), tmux.NewSessionOptions{
		Name: target, Dir: t.TempDir(),
		Argv:  []string{"bash", "-c", "echo working; exec cat"},
		Width: 80, Height: 24,
	}); err != nil {
		t.Fatal(err)
	}
	waitForCapture(t, c, target, "working", 5*time.Second)

	eventsPath := filepath.Join(t.TempDir(), "events.jsonl")
	l := Launcher{Tmux: c, Events: events.New(eventsPath, 1<<20, time.Now), Now: time.Now}

	if err := stopAgent(l, f.Slug, dir); err != nil {
		t.Fatalf("Stop: %v", err)
	}

	_, dead, err := c.PaneStatus(context.Background(), target)
	if err != nil {
		t.Fatal(err)
	}
	if !dead {
		t.Errorf("PaneStatus dead = false, want true after Stop")
	}

	lines, err := c.Capture(context.Background(), target, false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(lines, "\n"), "working") {
		t.Errorf("Capture after Stop = %v, want the pre-stop output preserved", lines)
	}

	got, err := Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got.StoppedAt == nil {
		t.Error("task.json has no stopped_at after Stop")
	}
	if !got.ExitLogged {
		t.Error("task.json ExitLogged = false, want true after Stop")
	}

	stopped := false
	for _, e := range readEvents(t, eventsPath) {
		if e.Event == events.AgentStopped && e.Reason == "stopped" {
			stopped = true
		}
	}
	if !stopped {
		t.Error("event log has no agent_stopped entry with reason \"stopped\"")
	}
}

func TestStopOnAlreadyDeadPaneIsANoOp(t *testing.T) {
	c := deadPaneTmuxClient(t)
	dir := t.TempDir()
	f := &File{Slug: "probe-stop-dead"}
	if err := f.Write(dir); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(filepath.Join(dir, FileName))
	if err != nil {
		t.Fatal(err)
	}
	target := SessionName(f.Slug)

	if _, err := c.NewSession(context.Background(), tmux.NewSessionOptions{
		Name: target, Dir: t.TempDir(), Argv: []string{"true"}, Width: 80, Height: 24,
	}); err != nil {
		t.Fatal(err)
	}
	waitForPaneDead(t, c, target, 5*time.Second)

	eventsPath := filepath.Join(t.TempDir(), "events.jsonl")
	l := Launcher{Tmux: c, Events: events.New(eventsPath, 1<<20, time.Now), Now: time.Now}

	if err := stopAgent(l, f.Slug, dir); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if got, err := Read(dir); err != nil || got.StoppedAt != nil {
		t.Errorf("stopped_at = %v (err %v) after stopping an already-dead pane, want it left nil", got.StoppedAt, err)
	}
	after, err := os.Stat(filepath.Join(dir, FileName))
	if err != nil {
		t.Fatal(err)
	}
	if !after.ModTime().Equal(before.ModTime()) {
		t.Error("Stop on an already-dead pane rewrote task.json, want no write at all")
	}
	if evs := readEvents(t, eventsPath); len(evs) != 0 {
		t.Errorf("events = %v, want none logged for a no-op stop", evs)
	}
}

// A user's split shell is never signalled.
func TestStopSignalsOnlyTheAgentPane(t *testing.T) {
	c := deadPaneTmuxClient(t)
	f := &File{Slug: "probe-split"}
	agent, err := c.NewSession(context.Background(), tmux.NewSessionOptions{
		Name: SessionName(f.Slug), Dir: t.TempDir(),
		Argv: []string{"bash", "-c", "echo agent; exec cat"}, Width: 80, Height: 24,
	})
	if err != nil {
		t.Fatal(err)
	}
	waitForCapture(t, c, agent, "agent", 5*time.Second)
	shell := splitTaskPane(t, c, agent, "cat")

	dir := t.TempDir()
	if err := f.Write(dir); err != nil {
		t.Fatal(err)
	}
	l := Launcher{Tmux: c, Events: events.New(filepath.Join(t.TempDir(), "events.jsonl"), 1<<20, time.Now), Now: time.Now}
	if err := stopAgent(l, f.Slug, dir); err != nil {
		t.Fatalf("Stop: %v", err)
	}

	if _, dead, err := c.PaneStatus(context.Background(), agent); err != nil || !dead {
		t.Errorf("agent pane dead = %v, %v after Stop, want it stopped", dead, err)
	}
	if _, dead, err := c.PaneStatus(context.Background(), shell); err != nil || dead {
		t.Errorf("user's pane dead = %v, %v after Stop, want it untouched", dead, err)
	}
}

// Stopping api never touches bosun/api-v2, a live session sharing its prefix.
func TestStopNeverReachesAPrefixSibling(t *testing.T) {
	c := deadPaneTmuxClient(t)
	sibling, err := c.NewSession(context.Background(), tmux.NewSessionOptions{
		Name: SessionName("api-v2"), Dir: t.TempDir(), Argv: []string{"cat"}, Width: 80, Height: 24,
	})
	if err != nil {
		t.Fatal(err)
	}
	f := &File{Slug: "api"}
	dir := t.TempDir()
	if err := f.Write(dir); err != nil {
		t.Fatal(err)
	}
	l := Launcher{Tmux: c, Events: events.New(filepath.Join(t.TempDir(), "events.jsonl"), 1<<20, time.Now), Now: time.Now}

	if err := stopAgent(l, f.Slug, dir); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if _, dead, err := c.PaneStatus(context.Background(), sibling); err != nil || dead {
		t.Errorf("api-v2's pane dead = %v, %v after stopping api, want it untouched", dead, err)
	}
	if got, err := Read(dir); err != nil || got.StoppedAt != nil {
		t.Errorf("stopped_at = %v (err %v) on api, which had no session to stop", got.StoppedAt, err)
	}
}

// An agent ignoring SIGTERM still ends up dead.
func TestStopEscalatesToSIGKILL(t *testing.T) {
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skipf("no /bin/sh to ignore SIGTERM with: %v", err)
	}
	c := deadPaneTmuxClient(t)
	dir := t.TempDir()
	f := &File{Slug: "probe-stop-stubborn"}
	if err := f.Write(dir); err != nil {
		t.Fatal(err)
	}
	target := SessionName(f.Slug)
	if _, err := c.NewSession(context.Background(), tmux.NewSessionOptions{
		Name: target, Dir: t.TempDir(),
		Argv:  []string{"/bin/sh", "-c", "trap '' TERM; echo stubborn; while :; do sleep 0.05; done"},
		Width: 80, Height: 24,
	}); err != nil {
		t.Fatal(err)
	}
	waitForCapture(t, c, target, "stubborn", 5*time.Second)
	pid, _, err := c.PaneStatus(context.Background(), target)
	if err != nil {
		t.Fatal(err)
	}

	l := Launcher{
		Tmux: c, Events: events.New(filepath.Join(t.TempDir(), "events.jsonl"), 1<<20, time.Now),
		Now: time.Now, KillAfter: 250 * time.Millisecond,
	}
	if err := stopAgent(l, f.Slug, dir); err != nil {
		t.Fatalf("Stop: %v", err)
	}

	// The pid leads the pane's process group, so only SIGKILL can have taken it.
	testutil.WaitUntil(t, 2*time.Second,
		fmt.Sprintf("the agent (pid %d) survived Stop: SIGTERM was never escalated to SIGKILL", pid),
		func() bool { return testutil.ProcessExited(pid) })
	waitForPaneDead(t, c, target, 2*time.Second)

	if got, err := Read(dir); err != nil || got.StoppedAt == nil {
		t.Errorf("task.json stopped_at = %v (err %v), want it stamped", got.StoppedAt, err)
	}
}

func waitForPaneDead(t *testing.T, c tmux.Client, target string, timeout time.Duration) {
	t.Helper()
	testutil.WaitUntil(t, timeout, fmt.Sprintf("pane %s never went dead", target), func() bool {
		_, dead, err := c.PaneStatus(context.Background(), target)
		return err == nil && dead
	})
}

func TestRestartRespawnsAndUpdatesTaskFile(t *testing.T) {
	c := newTestTmuxClient(t)
	dir := t.TempDir()
	f := &File{
		Slug: "probe-restart", Agent: "old", Prompt: "old prompt", Primary: "repo",
		Repos: []RepoRef{{Name: "repo", Worktree: t.TempDir()}},
	}
	if err := f.Write(dir); err != nil {
		t.Fatal(err)
	}

	target := SessionName(f.Slug)
	if _, err := c.NewSession(context.Background(), tmux.NewSessionOptions{
		Name: target, Dir: t.TempDir(), Argv: []string{"bash", "-c", "exec cat"}, Width: 80, Height: 24,
	}); err != nil {
		t.Fatal(err)
	}

	self := fakeBosunScript(t, "echo RESTARTED; exec cat\n")
	eventsPath := filepath.Join(t.TempDir(), "events.jsonl")
	cfg := &config.Config{Agents: map[string]config.Agent{
		"new": {Cmd: "true", PromptMode: "argv", PromptArgs: []string{"{prompt}"}},
	}}
	l := Launcher{Tmux: c, Cfg: cfg, Runner: testutil.FakeRunner(nil), Events: events.New(eventsPath, 1<<20, time.Now), Now: time.Now, Self: self}

	if err := l.Restart(context.Background(), f.Slug, dir, "new", "new prompt", true); err != nil {
		t.Fatalf("Restart: %v", err)
	}

	got, err := Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got.Agent != "new" || got.Prompt != "new prompt" {
		t.Errorf("file = %+v, want agent %q prompt %q", got, "new", "new prompt")
	}
	if got.StoppedAt != nil {
		t.Errorf("file.StoppedAt = %v, want nil after Restart", got.StoppedAt)
	}
	if got.ExitLogged {
		t.Error("file.ExitLogged = true, want false after Restart")
	}

	waitForCapture(t, c, target, "RESTARTED", 5*time.Second)

	replaced := false
	for _, e := range readEvents(t, eventsPath) {
		if e.Event == events.AgentStopped && e.Reason == "replaced" {
			replaced = true
		}
	}
	if !replaced {
		t.Error("event log has no agent_stopped entry with reason \"replaced\"")
	}
}

// Restart forwards --config and --socket through Start's agentExecArgv.
func TestRestartForwardsConfigAndSocketOverrides(t *testing.T) {
	c := newTestTmuxClient(t)
	dir := t.TempDir()
	f := &File{
		Slug: "probe-restart-overrides", Agent: "old", Primary: "repo",
		Repos: []RepoRef{{Name: "repo", Worktree: t.TempDir()}},
	}
	if err := f.Write(dir); err != nil {
		t.Fatal(err)
	}

	target := SessionName(f.Slug)
	if _, err := c.NewSession(context.Background(), tmux.NewSessionOptions{
		Name: target, Dir: t.TempDir(), Argv: []string{"bash", "-c", "exec cat"}, Width: 80, Height: 24,
	}); err != nil {
		t.Fatal(err)
	}

	self := fakeBosunScript(t, "exec cat\n")
	cfg := &config.Config{Agents: map[string]config.Agent{"old": {Cmd: "true"}}}
	l := Launcher{
		Tmux: c, Cfg: cfg, Runner: testutil.FakeRunner(nil),
		Events: events.New(filepath.Join(t.TempDir(), "events.jsonl"), 1<<20, time.Now),
		Now:    time.Now, Self: self,
		ConfigOverride: "/tmp/custom-config.toml",
		SocketOverride: "custom-socket",
	}

	if err := l.Restart(context.Background(), f.Slug, dir, "", "", true); err != nil {
		t.Fatalf("Restart: %v", err)
	}

	got := paneStartCommand(t, c, target)
	want := self + " --config /tmp/custom-config.toml --socket custom-socket agent-exec " + f.Slug
	if got != want {
		t.Errorf("pane_start_command = %q, want exactly %q", got, want)
	}
}

// Restarting api never touches bosun/api-v2, a live session sharing its prefix.
func TestRestartNeverReachesAPrefixSibling(t *testing.T) {
	c := newTestTmuxClient(t)
	sibling, err := c.NewSession(context.Background(), tmux.NewSessionOptions{
		Name: SessionName("api-v2"), Dir: t.TempDir(), Argv: []string{"bash", "-c", "exec cat"}, Width: 80, Height: 24,
	})
	if err != nil {
		t.Fatal(err)
	}
	before := paneStartCommand(t, c, sibling)

	dir := t.TempDir()
	f := &File{Slug: "api", Agent: "old", Primary: "repo", Repos: []RepoRef{{Name: "repo", Worktree: t.TempDir()}}}
	if err := f.Write(dir); err != nil {
		t.Fatal(err)
	}
	l := Launcher{
		Tmux: c, Cfg: &config.Config{Agents: map[string]config.Agent{"old": {Cmd: "true"}}},
		Runner: testutil.FakeRunner(nil),
		Events: events.New(filepath.Join(t.TempDir(), "events.jsonl"), 1<<20, time.Now),
		Now:    time.Now, Self: fakeBosunScript(t, "exec cat\n"),
	}
	if err := l.Restart(context.Background(), f.Slug, dir, "", "", true); err != nil {
		t.Fatalf("Restart: %v", err)
	}

	if got := paneStartCommand(t, c, sibling); got != before {
		t.Errorf("api-v2's pane now runs %q, want it untouched (%q)", got, before)
	}
	if has, err := c.HasSession(context.Background(), SessionName("api")); err != nil || !has {
		t.Errorf("HasSession(bosun/api) = %v, %v, want api restarted in a session of its own", has, err)
	}
}

// restartFixture writes a task with a real primary worktree and a Launcher whose Self prints marker.
func restartFixture(t *testing.T, c tmux.Client, slug, marker string) (*File, string, Launcher) {
	t.Helper()
	dir := t.TempDir()
	f := &File{Slug: slug, Agent: "old", Primary: "repo", Repos: []RepoRef{{Name: "repo", Worktree: t.TempDir()}}}
	if err := f.Write(dir); err != nil {
		t.Fatal(err)
	}
	l := Launcher{
		Tmux: c, Cfg: &config.Config{Agents: map[string]config.Agent{"old": {Cmd: "true"}}},
		Runner: testutil.FakeRunner(nil),
		Events: events.New(filepath.Join(t.TempDir(), "events.jsonl"), 1<<20, time.Now),
		Now:    time.Now, Self: fakeBosunScript(t, "echo "+marker+"; exec cat\n"),
	}
	return f, dir, l
}

// Restart creates the session when there is no tmux server, as after a reboot.
func TestRestartCreatesTheSessionWhenNoneExists(t *testing.T) {
	c := newTestTmuxClient(t)
	f, dir, l := restartFixture(t, c, "probe-reboot", "RELAUNCHED")

	if err := l.Restart(context.Background(), f.Slug, dir, "", "", true); err != nil {
		t.Fatalf("Restart with no server: %v", err)
	}
	pane, ok, err := c.AgentPane(context.Background(), SessionName(f.Slug))
	if err != nil || !ok || pane.Target == "" {
		t.Fatalf("AgentPane = %+v, %v, %v, want a new session with its agent pane recorded", pane, ok, err)
	}
	waitForCapture(t, c, pane.Target, "RELAUNCHED", 5*time.Second)
}

// A user's surviving split is left alone.
func TestRestartOpensANewWindowWhenTheAgentPaneIsGone(t *testing.T) {
	c := newTestTmuxClient(t)
	f, dir, l := restartFixture(t, c, "probe-gone", "RELAUNCHED")
	agent, err := c.NewSession(context.Background(), tmux.NewSessionOptions{
		Name: SessionName(f.Slug), Dir: t.TempDir(), Argv: []string{"cat"}, Width: 80, Height: 24,
	})
	if err != nil {
		t.Fatal(err)
	}
	shell := splitTaskPane(t, c, agent, "cat")
	if out, err := exec.Command("tmux", "-L", c.Socket, "kill-pane", "-t", agent).CombinedOutput(); err != nil {
		t.Fatalf("kill-pane: %v\n%s", err, out)
	}

	if err := l.Restart(context.Background(), f.Slug, dir, "", "", true); err != nil {
		t.Fatalf("Restart: %v", err)
	}
	pane, ok, err := c.AgentPane(context.Background(), SessionName(f.Slug))
	if err != nil || !ok || pane.Target == "" || pane.Target == shell {
		t.Fatalf("AgentPane = %+v, %v, %v, want a new agent pane that is not the user's %s", pane, ok, err, shell)
	}
	waitForCapture(t, c, pane.Target, "RELAUNCHED", 5*time.Second)
	if got := paneStartCommand(t, c, shell); got != "cat" {
		t.Errorf("user's pane now runs %q, want it untouched", got)
	}
}

func TestRestartRefusesUnknownAgentBeforeTouchingTheLivePane(t *testing.T) {
	c := newTestTmuxClient(t)
	dir := t.TempDir()
	f := &File{
		Slug: "probe-restart-bad", Agent: "old", Primary: "repo",
		Repos: []RepoRef{{Name: "repo", Worktree: t.TempDir()}},
	}
	if err := f.Write(dir); err != nil {
		t.Fatal(err)
	}

	target := SessionName(f.Slug)
	if _, err := c.NewSession(context.Background(), tmux.NewSessionOptions{
		Name: target, Dir: t.TempDir(), Argv: []string{"bash", "-c", "echo alive; exec cat"}, Width: 80, Height: 24,
	}); err != nil {
		t.Fatal(err)
	}
	waitForCapture(t, c, target, "alive", 5*time.Second)

	l := Launcher{Tmux: c, Cfg: &config.Config{}, Runner: testutil.FakeRunner(nil), Events: events.New(filepath.Join(t.TempDir(), "events.jsonl"), 1<<20, time.Now), Now: time.Now, Self: "/bin/true"}

	if err := l.Restart(context.Background(), f.Slug, dir, "does-not-exist", "", true); err == nil {
		t.Fatal("Restart with an unresolvable agent = nil error, want a failure before anything is touched")
	}

	// The live pane must still run the original process.
	_, dead, err := c.PaneStatus(context.Background(), target)
	if err != nil {
		t.Fatal(err)
	}
	if dead {
		t.Error("PaneStatus dead = true, want the live pane left alone after a rejected Restart")
	}
	got, err := Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got.Agent != "old" {
		t.Errorf("file.Agent = %q, want %q (unchanged)", got.Agent, "old")
	}
}

func TestRestartRefusesAPromptThatWouldBecomeAFlag(t *testing.T) {
	c := newTestTmuxClient(t)
	f, dir, l := restartFixture(t, c, "probe-restart-flag", "RELAUNCHED")
	l.Cfg.Agents["old"] = config.Agent{Cmd: "true", PromptMode: "argv", PromptArgs: []string{"{prompt}"}}
	agent, err := c.NewSession(context.Background(), tmux.NewSessionOptions{
		Name: SessionName(f.Slug), Dir: t.TempDir(), Argv: []string{"bash", "-c", "echo alive; exec cat"}, Width: 80, Height: 24,
	})
	if err != nil {
		t.Fatal(err)
	}
	waitForCapture(t, c, agent, "alive", 5*time.Second)

	if err := l.Restart(context.Background(), f.Slug, dir, "", "--dangerously-skip-permissions", true); err == nil {
		t.Fatal("Restart accepted a prompt that would reach the agent as a flag")
	}
	if got := paneStartCommand(t, c, agent); got != `bash -c "echo alive; exec cat"` {
		t.Errorf("agent pane now runs %q, want the live agent left alone", got)
	}
	if got, err := Read(dir); err != nil || got.Prompt != "" {
		t.Errorf("task.json prompt = %q, %v, want it unchanged", got.Prompt, err)
	}
}

// Restart refuses an agent not on PATH first, since respawn-pane -k has no guard of its own.
func TestRestartRefusesAgentNotOnPATHBeforeTouchingTheLivePane(t *testing.T) {
	c := newTestTmuxClient(t)
	dir := t.TempDir()
	f := &File{
		Slug: "probe-restart-nopath", Agent: "old", Primary: "repo",
		Repos: []RepoRef{{Name: "repo", Worktree: t.TempDir()}},
	}
	if err := f.Write(dir); err != nil {
		t.Fatal(err)
	}

	target := SessionName(f.Slug)
	if _, err := c.NewSession(context.Background(), tmux.NewSessionOptions{
		Name: target, Dir: t.TempDir(), Argv: []string{"bash", "-c", "echo alive; exec cat"}, Width: 80, Height: 24,
	}); err != nil {
		t.Fatal(err)
	}
	waitForCapture(t, c, target, "alive", 5*time.Second)

	cfg := &config.Config{Agents: map[string]config.Agent{
		"ghost": {Cmd: "bosun-launch-test-nonexistent-binary-xyz"},
	}}
	l := Launcher{Tmux: c, Cfg: cfg, Runner: testutil.FakeRunner(nil), Events: events.New(filepath.Join(t.TempDir(), "events.jsonl"), 1<<20, time.Now), Now: time.Now, Self: "/bin/true"}

	if err := l.Restart(context.Background(), f.Slug, dir, "ghost", "", true); err == nil {
		t.Fatal("Restart with an agent not on PATH = nil error, want a failure before anything is touched")
	}

	// The live pane must still show its original output.
	_, dead, err := c.PaneStatus(context.Background(), target)
	if err != nil {
		t.Fatal(err)
	}
	if dead {
		t.Error("PaneStatus dead = true, want the live pane left alone after a rejected Restart")
	}
	lines, err := c.Capture(context.Background(), target, false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(lines, "\n"), "alive") {
		t.Errorf("Capture after a rejected Restart = %v, want the original output still there", lines)
	}
	got, err := Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got.Agent != "old" {
		t.Errorf("file.Agent = %q, want %q (unchanged)", got.Agent, "old")
	}
}

// Start never depends on the tmux server's PATH for "bosun".
func TestStartRefusesEmptySelf(t *testing.T) {
	c := newTestTmuxClient(t)
	l := Launcher{
		Tmux:   c,
		Cfg:    &config.Config{Agents: map[string]config.Agent{"shell": {Cmd: "true"}}},
		Events: events.New(filepath.Join(t.TempDir(), "events.jsonl"), 1<<20, time.Now),
		Now:    time.Now,
	}
	f := &File{
		Slug: "probe-empty-self", Agent: "shell", Primary: "repo",
		Repos: []RepoRef{{Name: "repo", Worktree: t.TempDir()}},
	}

	if err := l.Start(context.Background(), f, t.TempDir()); err == nil {
		t.Fatal("Start with an empty Self = nil error, want a failure")
	}

	has, err := c.HasSession(context.Background(), SessionName(f.Slug))
	if err != nil {
		t.Fatal(err)
	}
	if has {
		t.Error("Start with an empty Self created a session, want none")
	}
}

func TestRestartRefusesEmptySelf(t *testing.T) {
	c := newTestTmuxClient(t)
	dir := t.TempDir()
	f := &File{
		Slug: "probe-restart-empty-self", Agent: "old", Primary: "repo",
		Repos: []RepoRef{{Name: "repo", Worktree: t.TempDir()}},
	}
	if err := f.Write(dir); err != nil {
		t.Fatal(err)
	}
	l := Launcher{
		Tmux:   c,
		Cfg:    &config.Config{Agents: map[string]config.Agent{"old": {Cmd: "true"}}},
		Events: events.New(filepath.Join(t.TempDir(), "events.jsonl"), 1<<20, time.Now),
		Now:    time.Now,
	}

	if err := l.Restart(context.Background(), f.Slug, dir, "", "", true); err == nil {
		t.Fatal("Restart with an empty Self = nil error, want a failure")
	}

	has, err := c.HasSession(context.Background(), SessionName(f.Slug))
	if err != nil {
		t.Fatal(err)
	}
	if has {
		t.Error("Restart with an empty Self created a session, want none")
	}
	got, err := Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got.Agent != "old" {
		t.Errorf("file.Agent = %q, want %q (unchanged)", got.Agent, "old")
	}
}

// Stopping never leaves the secrets file on disk.
func TestStopClearsAStaleLaunchEnvFile(t *testing.T) {
	c := deadPaneTmuxClient(t)
	dir := t.TempDir()
	f := &File{Slug: "probe-stop-handoff"}
	if err := f.Write(dir); err != nil {
		t.Fatal(err)
	}
	stale, err := writeLaunchEnv(dir, []string{"SECRET=shh"})
	if err != nil {
		t.Fatal(err)
	}

	l := Launcher{Tmux: c, Events: events.New(filepath.Join(t.TempDir(), "events.jsonl"), 1<<20, time.Now), Now: time.Now}
	if err := stopAgent(l, f.Slug, dir); err != nil {
		t.Fatalf("Stop with no session is a no-op: %v", err)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Errorf("the launch-env handoff survived Stop: %v", err)
	}
}

// Only the new launch's handoff file remains.
func TestRestartClearsAStaleLaunchEnvFile(t *testing.T) {
	c := deadPaneTmuxClient(t)
	dir := t.TempDir()
	f := &File{Slug: "probe-restart-handoff", Agent: "claude", Primary: "repo",
		Repos: []RepoRef{{Name: "repo", Worktree: t.TempDir()}}}
	if err := f.Write(dir); err != nil {
		t.Fatal(err)
	}
	stale, err := writeLaunchEnv(dir, []string{"SECRET=shh"})
	if err != nil {
		t.Fatal(err)
	}

	l := Launcher{
		Tmux: c, Cfg: &config.Config{Agents: map[string]config.Agent{"claude": {Cmd: "true"}}},
		Runner: testutil.FakeRunner(nil),
		Events: events.New(filepath.Join(t.TempDir(), "events.jsonl"), 1<<20, time.Now),
		Now:    time.Now, Self: fakeBosunScript(t, "exec cat\n"),
	}
	if err := l.Restart(context.Background(), f.Slug, dir, "", "", true); err != nil {
		t.Fatalf("Restart: %v", err)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Errorf("the replaced agent's launch-env handoff survived Restart: %v", err)
	}
}

// BOSUN_BRANCH is the branch actually checked out.
func TestRestartSyncsARenamedBranchBeforeRelaunching(t *testing.T) {
	c := newTestTmuxClient(t)
	d, f, dir := emailTask(t)
	renameTaskBranch(t, f.Repos, "you/email-renamed")

	target := SessionName(f.Slug)
	if _, err := c.NewSession(context.Background(), tmux.NewSessionOptions{
		Name: target, Dir: t.TempDir(), Argv: []string{"bash", "-c", "exec cat"}, Width: 80, Height: 24,
	}); err != nil {
		t.Fatal(err)
	}

	l := Launcher{
		Tmux: c, Cfg: d.Cfg, Runner: d.Runner,
		Events: events.New(filepath.Join(t.TempDir(), "events.jsonl"), 1<<20, time.Now),
		Now:    time.Now, Self: fakeBosunScript(t, "exec cat\n"),
	}

	if err := l.Restart(context.Background(), f.Slug, dir, "", "", true); err != nil {
		t.Fatalf("Restart: %v", err)
	}
	if got := recordedBranch(t, dir); got != "you/email-renamed" {
		t.Errorf("task.json branch = %q, want you/email-renamed synced before relaunch", got)
	}
}

// A stop writes back only the fields it owns.
func TestStopKeepsWhatChangedOnDiskWhileStopping(t *testing.T) {
	c := deadPaneTmuxClient(t)
	dir := t.TempDir()
	f := &File{Slug: "probe-stop-fresh", Prompt: "original"}
	if err := f.Write(dir); err != nil {
		t.Fatal(err)
	}
	target := SessionName(f.Slug)
	if _, err := c.NewSession(context.Background(), tmux.NewSessionOptions{
		Name: target, Dir: t.TempDir(),
		Argv:  []string{"bash", "-c", "echo working; exec cat"},
		Width: 80, Height: 24,
	}); err != nil {
		t.Fatal(err)
	}
	waitForCapture(t, c, target, "working", 5*time.Second)

	// Another process records a setup failure after the caller's snapshot was taken.
	if _, err := Update(dir, func(cur *File) { cur.Setup.State = SetupFailed }); err != nil {
		t.Fatal(err)
	}

	l := Launcher{Tmux: c, Events: events.New(filepath.Join(t.TempDir(), "events.jsonl"), 1<<20, time.Now), Now: time.Now}
	if err := stopAgent(l, f.Slug, dir); err != nil {
		t.Fatalf("Stop: %v", err)
	}

	got, err := Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got.StoppedAt == nil {
		t.Error("task.json has no stopped_at after Stop")
	}
	if got.Setup.State != SetupFailed {
		t.Errorf("Setup.State = %q, want failed: a stop must not write back state it read before the signal", got.Setup.State)
	}
}

// A restart writes only agent, prompt, and stop fields.
func TestRestartKeepsWhatChangedOnDiskWhileRestarting(t *testing.T) {
	c := newTestTmuxClient(t)
	l, _ := handoffFixture(t, c)
	dir := t.TempDir()
	stopped := time.Date(2026, 9, 12, 10, 0, 0, 0, time.UTC)
	f := &File{
		Slug: "probe-restart-fresh", Agent: "shell", Primary: "repo",
		Repos: []RepoRef{{Name: "repo", Worktree: t.TempDir()}}, StoppedAt: &stopped,
	}
	if err := f.Write(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := Update(dir, func(cur *File) { cur.Setup.State = SetupFailed }); err != nil {
		t.Fatal(err)
	}

	if err := l.Restart(context.Background(), f.Slug, dir, "", "", true); err != nil {
		t.Fatalf("Restart: %v", err)
	}

	got, err := Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got.StoppedAt != nil {
		t.Errorf("stopped_at = %v, want cleared: a restart owns that field", got.StoppedAt)
	}
	if got.Setup.State != SetupFailed {
		t.Errorf("Setup.State = %q, want failed: a restart must not write back state it never touched", got.Setup.State)
	}
}

// Stop never touches the caller's *File, as the dashboard reads it.
func TestStopLeavesACallersSnapshotAlone(t *testing.T) {
	c := deadPaneTmuxClient(t)
	dir := t.TempDir()
	f := &File{Slug: "probe-stop-race", Prompt: "original"}
	if err := f.Write(dir); err != nil {
		t.Fatal(err)
	}
	target := SessionName(f.Slug)
	if _, err := c.NewSession(context.Background(), tmux.NewSessionOptions{
		Name: target, Dir: t.TempDir(),
		Argv:  []string{"bash", "-c", "echo working; exec cat"},
		Width: 80, Height: 24,
	}); err != nil {
		t.Fatal(err)
	}
	waitForCapture(t, c, target, "working", 5*time.Second)

	snapshot, err := Read(dir) // what a poll hands a renderer
	if err != nil {
		t.Fatal(err)
	}
	reading := make(chan struct{})
	stop := make(chan struct{})
	go func() {
		defer close(reading)
		for {
			select {
			case <-stop:
				return
			default:
			}
			_ = snapshot.Prompt
			_ = snapshot.StoppedAt
			_ = snapshot.ExitLogged
		}
	}()

	l := Launcher{Tmux: c, Events: events.New(filepath.Join(t.TempDir(), "events.jsonl"), 1<<20, time.Now), Now: time.Now}
	err = stopAgent(l, f.Slug, dir)
	close(stop)
	<-reading
	if err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if snapshot.StoppedAt != nil {
		t.Error("Stop mutated the snapshot its caller is still rendering from")
	}
	if got, err := Read(dir); err != nil || got.StoppedAt == nil {
		t.Errorf("task.json stopped_at = %v (err %v), want it stamped on disk", got.StoppedAt, err)
	}
}

// A task whose primary names no repo gets an error.
func TestAgentPaneOptionsRefusesATaskWithNoPrimaryRepo(t *testing.T) {
	f := &File{Slug: "email", Primary: "backend", Repos: []RepoRef{{Name: "shared", Worktree: "/wt/email/shared"}}}

	_, err := Launcher{}.agentPaneOptions(f, false)
	if want := `task email has no primary repo "backend"`; err == nil || err.Error() != want {
		t.Errorf("err = %v, want %q", err, want)
	}
}

func TestRestartClearsTheBellMarker(t *testing.T) {
	c := newTestTmuxClient(t)
	dir := t.TempDir()
	f := &File{
		Slug: "probe-bell", Agent: "new", Primary: "repo",
		Repos: []RepoRef{{Name: "repo", Worktree: t.TempDir()}},
	}
	if err := f.Write(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := c.NewSession(context.Background(), tmux.NewSessionOptions{
		Name: SessionName(f.Slug), Dir: t.TempDir(), Argv: []string{"bash", "-c", "exec cat"}, Width: 80, Height: 24,
	}); err != nil {
		t.Fatal(err)
	}
	bells := filepath.Join(t.TempDir(), "bell")
	if _, err := notify.Record(bells, f.Slug, time.Now(), 0); err != nil {
		t.Fatalf("Record: %v", err)
	}
	cfg := &config.Config{Agents: map[string]config.Agent{"new": {Cmd: "true", PromptMode: "send_keys"}}}
	l := Launcher{Tmux: c, Cfg: cfg, Runner: testutil.FakeRunner(nil), BellDir: bells,
		Events: events.New(filepath.Join(t.TempDir(), "events.jsonl"), 1<<20, time.Now),
		Now:    time.Now, Self: fakeBosunScript(t, "exec cat\n")}

	if err := l.Restart(context.Background(), f.Slug, dir, "", "", true); err != nil {
		t.Fatalf("Restart: %v", err)
	}
	if pending, _ := notify.Pending(bells); len(pending) != 0 {
		t.Errorf("markers = %v after restart, want none", pending)
	}
}

func TestOverrideArgsSpellsOnlyTypedFlags(t *testing.T) {
	for _, c := range []struct {
		config, socket string
		want           []string
	}{
		{"", "", nil},
		{"/c.toml", "", []string{"--config", "/c.toml"}},
		{"", "s", []string{"--socket", "s"}},
		{"/c.toml", "s", []string{"--config", "/c.toml", "--socket", "s"}},
	} {
		if diff := cmp.Diff(c.want, OverrideArgs(c.config, c.socket)); diff != "" {
			t.Errorf("OverrideArgs(%q, %q) mismatch (-want +got):\n%s", c.config, c.socket, diff)
		}
	}
}

// Restart resumes the last conversation only when a transcript exists, and fresh starts over.
func TestRestartResumesTheLastConversation(t *testing.T) {
	worktree := t.TempDir()
	claudeDir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", claudeDir)

	restart := func(slug string, fresh bool) string {
		t.Helper()
		c := newTestTmuxClient(t)
		dir := t.TempDir()
		f := &File{Slug: slug, Agent: "claude", Primary: "repo", Repos: []RepoRef{{Name: "repo", Worktree: worktree}}}
		if err := f.Write(dir); err != nil {
			t.Fatal(err)
		}
		l := Launcher{
			Tmux: c, Cfg: &config.Config{Agents: map[string]config.Agent{"claude": {Cmd: "true"}}},
			Runner: testutil.FakeRunner(nil),
			Events: events.New(filepath.Join(t.TempDir(), "events.jsonl"), 1<<20, time.Now),
			Now:    time.Now, Self: fakeBosunScript(t, "echo \"ARGS $*.\"; exec cat\n"),
		}
		if err := l.Restart(context.Background(), slug, dir, "", "", fresh); err != nil {
			t.Fatalf("Restart: %v", err)
		}
		waitForCapture(t, c, SessionName(slug), "ARGS", 5*time.Second)
		lines, err := c.Capture(context.Background(), SessionName(slug), false)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Join(lines, "\n")
	}

	if got := restart("no-transcript", false); strings.Contains(got, ResumeFlag) {
		t.Errorf("pane ran %q, want no %s with no conversation to continue", got, ResumeFlag)
	}

	project := agent.ClaudeProjectDir(claudeDir, worktree)
	if err := os.MkdirAll(project, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, "s.jsonl"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := restart("resumed", false); !strings.Contains(got, "agent-exec "+ResumeFlag+" resumed.") {
		t.Errorf("pane ran %q, want agent-exec %s", got, ResumeFlag)
	}
	if got := restart("fresh", true); strings.Contains(got, ResumeFlag) {
		t.Errorf("pane ran %q, want a fresh restart to skip %s", got, ResumeFlag)
	}
}
