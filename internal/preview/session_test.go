package preview

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/petersng/bosun/internal/testutil"
	"github.com/petersng/bosun/internal/tmux"
)

// newTestClient returns a tmux.Client on its own private socket; see testutil.NewTmuxSocket.
func newTestClient(t *testing.T) tmux.Client {
	socket, runner := testutil.NewTmuxSocket(t)
	return tmux.Client{Socket: socket, ConfPath: "/dev/null", Runner: runner}
}

// ctx returns a context bounded well past anything a test should take.
func ctx(t *testing.T) context.Context {
	return testutil.Context(t)
}

// newSession creates a detached session through the tmux binary, bypassing Client.
func newSession(t *testing.T, c tmux.Client, name string, width, height int, command string) {
	t.Helper()
	cmd := exec.Command("tmux", "-L", c.Socket, "-f", c.ConfPath,
		"new-session", "-d", "-s", name, "-x", strconv.Itoa(width), "-y", strconv.Itoa(height), command)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("new-session: %v\n%s", err, out)
	}
}

// deadPaneClient returns a Client whose conf sets remain-on-exit on, so a dead pane
// stays observable instead of vanishing.
func deadPaneClient(t *testing.T) tmux.Client {
	t.Helper()
	c := newTestClient(t)
	dir := t.TempDir()
	generatedPath := filepath.Join(dir, "tmux.conf")
	userConfPath := filepath.Join(dir, "user.conf") // deliberately absent
	c.ConfPath = generatedPath
	if err := tmux.EnsureConf(ctx(t), c, generatedPath, tmux.ConfOptions{DetachKey: []string{"C-]"}, TerminalKey: []string{"C-\\"}, UserConfPath: userConfPath}); err != nil {
		t.Fatalf("EnsureConf: %v", err)
	}
	return c
}

// This test binary doubles as the relay binary: liveSource points a Source at it, as
// cmd/bosun dispatches it in production.
func TestMain(m *testing.M) {
	if len(os.Args) == 3 && os.Args[1] == RelayCommand {
		if err := Relay(os.Stdin, os.Args[2]); err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// liveSource is a Source for c whose relay is this test binary; see TestMain.
func liveSource(t *testing.T, c tmux.Client, maxFPS int) Source {
	t.Helper()
	return Source{Tmux: c, MaxFPS: maxFPS, Relay: testRelay(t)}
}

// testRelay is the relay argv that runs this test binary as the relay.
func testRelay(t *testing.T) []string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("locating the test binary: %v", err)
	}
	return []string{exe, RelayCommand}
}

// waitForFrame reads frames until one matches cond or timeout fails the test. Frames
// coalesce, so tests poll rather than assume an index.
func waitForFrame(t *testing.T, ch <-chan Frame, timeout time.Duration, cond func(Frame) bool) Frame {
	t.Helper()
	deadline := time.After(timeout)
	for {
		select {
		case f, ok := <-ch:
			if !ok {
				t.Fatal("frames channel closed before a matching frame arrived")
			}
			if cond(f) {
				return f
			}
		case <-deadline:
			t.Fatal("timed out waiting for a frame matching the condition")
		}
	}
}

// deliveryTimeout bounds one write reaching a frame; generous so a loaded machine
// does not fail a correct build.
const deliveryTimeout = 5 * time.Second

// sendOnce types literal into target once; a resend would hide the loss tests catch.
func sendOnce(t *testing.T, c tmux.Client, target, literal string) {
	t.Helper()
	if err := c.SendKeys(ctx(t), target, literal); err != nil {
		t.Fatal(err)
	}
}

// frameShows reports whether a frame containing marker arrives within timeout,
// without failing, so a stress test can count losses.
func frameShows(ch <-chan Frame, marker string, timeout time.Duration) bool {
	deadline := time.After(timeout)
	for {
		select {
		case f, ok := <-ch:
			if !ok {
				return false
			}
			if strings.Contains(joinLines(f.Lines), marker) {
				return true
			}
		case <-deadline:
			return false
		}
	}
}

// lostWrites sends n uniquely marked lines once each, waiting for each frame, and
// returns the markers that never arrived.
func lostWrites(t *testing.T, c tmux.Client, target string, st *Stream, prefix string, n int) []string {
	t.Helper()
	var lost []string
	for i := 0; i < n; i++ {
		marker := fmt.Sprintf("%s-%03d", prefix, i)
		sendOnce(t, c, target, marker+"\r")
		if !frameShows(st.Frames(), marker, deliveryTimeout) {
			lost = append(lost, marker)
		}
	}
	return lost
}

// waitForLivePane blocks until target's process runs, so a first write cannot race startup.
func waitForLivePane(t *testing.T, c tmux.Client, target string) {
	t.Helper()
	testutil.WaitUntil(t, 5*time.Second, "the pane's process never started running", func() bool {
		_, dead, err := c.PaneStatus(ctx(t), target)
		return err == nil && !dead
	})
}

// waitForPaneText blocks until target's screen shows want.
func waitForPaneText(t *testing.T, c tmux.Client, target, want string) {
	t.Helper()
	msg := fmt.Sprintf("%q never appeared on %s's screen", want, target)
	testutil.WaitUntil(t, 5*time.Second, msg, func() bool {
		lines, err := c.Capture(ctx(t), target, false)
		return err == nil && strings.Contains(strings.Join(lines, "\n"), want)
	})
}

func panePipeActive(t *testing.T, c tmux.Client, target string) bool {
	t.Helper()
	out, err := exec.Command("tmux", "-L", c.Socket, "-f", c.ConfPath,
		"display-message", "-p", "-t", target, "#{pane_pipe}").Output()
	if err != nil {
		t.Fatalf("checking pane_pipe: %v", err)
	}
	return strings.TrimSpace(string(out)) == "1"
}

// fakeTmux answers Open's and Close's tmux calls, pinning what Open does between pipe
// and seed. onPipe and onCapture run during that call, given the fifo's path.
type fakeTmux struct {
	t         *testing.T
	seed      []string
	onPipe    func(fifoPath string)
	onCapture func(fifoPath string)

	mu      sync.Mutex
	stopped int // StopPipe calls, which is how a test sees what Close owed the pane
}

// client is a tmux.Client that reaches no tmux server at all.
func (f *fakeTmux) client() tmux.Client {
	return tmux.Client{Socket: "fake", ConfPath: "/dev/null", Runner: f.run}
}

// run answers one tmux invocation; Client.run prepends -L and -f, so the subcommand is at index 4.
func (f *fakeTmux) run(_ context.Context, _, _ string, args ...string) ([]byte, error) {
	cmd := args[4:]
	switch {
	case cmd[0] == "pipe-pane" && len(cmd) > 3:
		f.hook(f.onPipe)
		return nil, nil
	case cmd[0] == "pipe-pane": // StopPipe, which passes no command
		f.mu.Lock()
		f.stopped++
		f.mu.Unlock()
		return nil, nil
	case cmd[0] == "capture-pane":
		f.hook(f.onCapture)
		// Without -e a real capture drops color, so fail rather than fake it.
		if !slices.Contains(cmd, "-e") {
			f.t.Errorf("capture-pane ran without -e, so the seed loses the pane's color: %v", cmd)
		}
		return []byte(strings.Join(f.seed, "\n") + "\n"), nil
	case cmd[0] == "display-message" && strings.Contains(cmd[4], "pane_pid"):
		return []byte("%1|4242|0"), nil
	case cmd[0] == "display-message": // PaneCursor: home, primary screen
		return []byte("%1|0|0|0"), nil
	}
	return nil, fmt.Errorf("fake tmux: unexpected call %v", cmd)
}

// stops reports how many StopPipe calls this client has answered.
func (f *fakeTmux) stops() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.stopped
}

// hook runs a call hook against the one preview fifo in TMPDIR, where Open's newFIFO put it.
func (f *fakeTmux) hook(h func(string)) {
	if h == nil {
		return
	}
	matches, err := filepath.Glob(filepath.Join(os.TempDir(), fifoPrefix+"*.fifo"))
	if err != nil || len(matches) != 1 {
		f.t.Errorf("want exactly one preview fifo under TMPDIR, got %v (%v)", matches, err)
		return
	}
	h(matches[0])
}

// writeToFIFO writes p and closes, as a relay attaching, sending and leaving does.
func writeToFIFO(path string, p []byte) error {
	fd, err := syscall.Open(path, syscall.O_WRONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer syscall.Close(fd)
	_, err = syscall.Write(fd, p)
	return err
}

// takeFromFIFO drains the fifo through a second read end, so a fake call can see
// whether Open drained it yet.
func takeFromFIFO(path string) []byte {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil
	}
	defer syscall.Close(fd)
	buf := make([]byte, 4096)
	n, err := syscall.Read(fd, buf)
	if err != nil || n <= 0 {
		return nil
	}
	return buf[:n]
}

// With no relay, the capture call is the only writer, so its bytes reach the screen
// only via the buffered replay, and their color only through capture -e.
func TestOpenStreamsThenSeedsThenReplays(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())

	fake := &fakeTmux{t: t, seed: []string{"\x1b[31mbefore-text\x1b[0m"}}
	fake.onCapture = func(path string) {
		if err := writeToFIFO(path, []byte("\r\nafter-text")); err != nil {
			t.Errorf("writing the pane's in-flight output into the fifo: %v", err)
		}
	}

	src := Source{Tmux: fake.client(), MaxFPS: 20, Relay: testRelay(t)}
	st, err := src.Open(ctx(t), "%1", 40, 10)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	f := <-st.Frames() // the seeded frame, emitted before any feeder can run
	if !strings.Contains(f.Lines[0], "\x1b[31mbefore-text") {
		t.Errorf("seeded row = %q, want the captured screen's red SGR kept: the capture must pass -e", f.Lines[0])
	}
	if !strings.Contains(joinLines(f.Lines), "after-text") {
		t.Errorf("seed frame = %q, want the bytes buffered during the capture replayed on top", f.Lines)
	}
}

// Bytes written before the capture sit in the fifo during it; draining early only
// collects what the seed already shows.
func TestOpenDrainsThePipeOnlyAfterTheCapture(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())

	var pendingAtCapture string
	fake := &fakeTmux{t: t, seed: []string{"screen"}}
	fake.onPipe = func(path string) {
		if err := writeToFIFO(path, []byte("early")); err != nil {
			t.Errorf("writing the pane's output into the fifo: %v", err)
		}
	}
	fake.onCapture = func(path string) { pendingAtCapture = string(takeFromFIFO(path)) }

	src := Source{Tmux: fake.client(), MaxFPS: 20, Relay: testRelay(t)}
	st, err := src.Open(ctx(t), "%1", 40, 10)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	if pendingAtCapture != "early" {
		t.Errorf("the fifo held %q when the capture ran, want \"early\" still buffered: the drain belongs after the capture", pendingAtCapture)
	}
}

func TestOpenSizesEmulatorToThePane(t *testing.T) {
	c := newTestClient(t)
	newSession(t, c, "mysess", 100, 30, "cat")
	waitForLivePane(t, c, "mysess")

	src := liveSource(t, c, 10)
	st, err := src.Open(ctx(t), "mysess", 100, 30)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	f := <-st.Frames()
	if f.Width != 100 || f.Height != 30 {
		t.Fatalf("Frame geometry = %dx%d, want 100x30", f.Width, f.Height)
	}
	if len(f.Lines) != 30 {
		t.Fatalf("len(Lines) = %d, want 30", len(f.Lines))
	}
}

func TestOpenDeadUsesCaptureOnly(t *testing.T) {
	c := deadPaneClient(t)
	newSession(t, c, "mysess", 40, 10, "bash -c 'echo dead-marker'")

	testutil.WaitUntil(t, 5*time.Second, "the pane never died, so there is no preserved screen to capture", func() bool {
		_, dead, err := c.PaneStatus(ctx(t), "mysess")
		return err == nil && dead
	})

	src := Source{Tmux: c, MaxFPS: 10}
	st, err := src.Open(ctx(t), "mysess", 40, 10)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	if st.State() != Final {
		t.Errorf("State = %v, want Final", st.State())
	}

	f := <-st.Frames()
	if !strings.Contains(joinLines(f.Lines), "dead-marker") {
		t.Errorf("frame = %v, want the preserved dead-marker output", f.Lines)
	}

	if panePipeActive(t, c, "mysess") {
		t.Error("pane_pipe is active, want Open to never call pipe-pane on a dead pane")
	}
}

func TestCloseStopsThePipe(t *testing.T) {
	c := newTestClient(t)
	newSession(t, c, "mysess", 40, 10, "cat")

	src := liveSource(t, c, 10)
	st, err := src.Open(ctx(t), "mysess", 40, 10)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if !panePipeActive(t, c, "mysess") {
		t.Fatal("pane_pipe is not active right after Open, want 1")
	}

	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	if panePipeActive(t, c, "mysess") {
		t.Error("pane_pipe is still active after Close, want 0 so the next Open elsewhere is clean")
	}
	assertFifoTornDown(t, st)
}

// A second stream displaces the first one's pipe, and closing the first must not stop it.
func TestCloseLeavesAPipeAnotherStreamTookOver(t *testing.T) {
	c := newTestClient(t)
	newSession(t, c, "mysess", 40, 10, "cat")
	waitForLivePane(t, c, "mysess")

	src := liveSource(t, c, 10)
	displaced, err := src.Open(ctx(t), "mysess", 40, 10)
	if err != nil {
		t.Fatalf("Open displaced: %v", err)
	}
	sendOnce(t, c, "mysess", "first-owner\r")
	if !frameShows(displaced.Frames(), "first-owner", deliveryTimeout) {
		t.Fatal("the first stream never went live")
	}

	owner, err := src.Open(ctx(t), "mysess", 40, 10)
	if err != nil {
		t.Fatalf("Open owner: %v", err)
	}
	defer owner.Close()

	testutil.WaitUntil(t, 5*time.Second, "the displaced stream stayed Live after another viewer took the pipe, want Stale", func() bool {
		return displaced.State() == Stale
	})
	if err := displaced.Close(); err != nil {
		t.Fatalf("Close displaced: %v", err)
	}

	if !panePipeActive(t, c, "mysess") {
		t.Fatal("pane_pipe is off after closing the displaced stream, want the owner's pipe left alone")
	}
	sendOnce(t, c, "mysess", "second-owner\r")
	if !frameShows(owner.Frames(), "second-owner", deliveryTimeout) {
		t.Error("a write after closing the displaced stream never reached the owner")
	}
}

// Only ErrPipeClosed is a takeover; a relay that never attached or a failed read leave
// our pipe-pane running on a live pane, aimed at a fifo Close removes.
func TestCloseStopsThePipeUnlessAnotherViewerTookIt(t *testing.T) {
	for _, c := range []struct {
		name   string
		reason error
		want   int
	}{
		{"the relay never attached", ErrRelayNotAttached, 1},
		{"the read failed", fmt.Errorf("preview: reading the pipe: %w", syscall.EIO), 1},
		{"another viewer took the pipe", ErrPipeClosed, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("TMPDIR", t.TempDir())

			fake := &fakeTmux{t: t, seed: []string{"seeded"}}
			src := Source{Tmux: fake.client(), MaxFPS: 20, Relay: []string{"relay"}, relayTimeout: time.Minute}
			st, err := src.Open(ctx(t), "mysess", 40, 10)
			if err != nil {
				t.Fatalf("Open: %v", err)
			}
			st.fail(c.reason)

			if err := st.Close(); err != nil {
				t.Fatalf("Close: %v", err)
			}
			if got := fake.stops(); got != c.want {
				t.Errorf("StopPipe called %d times after %v, want %d", got, c.reason, c.want)
			}
		})
	}
}

// assertFifoTornDown checks feedPipe exited before the descriptor closed and the fifo
// was removed.
func assertFifoTornDown(t *testing.T, st *Stream) {
	t.Helper()
	select {
	case <-st.feedDone:
	default:
		t.Error("feedPipe still running after Close returned, want Close to wait for it")
	}
	if _, err := st.fifo.file.Stat(); !errors.Is(err, os.ErrClosed) {
		t.Errorf("fifo Stat after Close = %v, want os.ErrClosed", err)
	}
	if _, err := os.Stat(st.fifo.path); !os.IsNotExist(err) {
		t.Errorf("fifo path after Close: Stat err = %v, want it removed", err)
	}
}

// A read through a closed fifo must fail rather than steal bytes from a reused descriptor.
func TestClosedFifoCannotReadAReusedDescriptor(t *testing.T) {
	old, err := newFIFO()
	if err != nil {
		t.Fatalf("newFIFO: %v", err)
	}
	if err := old.close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	next, err := newFIFO()
	if err != nil {
		t.Fatalf("newFIFO: %v", err)
	}
	defer next.close()

	w, err := os.OpenFile(next.path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatalf("opening the new fifo's write end: %v", err)
	}
	defer w.Close()
	if _, err := w.WriteString("fresh"); err != nil {
		t.Fatal(err)
	}

	buf := make([]byte, 16)
	if n, err := old.readNow(buf); err == nil {
		t.Fatalf("read through the closed fifo = %q, want an error", buf[:n])
	}
	if n, err := next.readNow(buf); err != nil || string(buf[:n]) != "fresh" {
		t.Fatalf("new fifo read = %q, %v, want its own bytes intact", buf[:n], err)
	}
}

// Without close-on-exec every tmux call during a stream would hold the descriptor.
func TestFifoIsNotInheritedByChildProcesses(t *testing.T) {
	if _, err := os.Stat("/proc/self/fd"); err != nil {
		t.Skip("needs /proc to list a child's descriptors")
	}
	fx, err := newFIFO()
	if err != nil {
		t.Fatalf("newFIFO: %v", err)
	}
	defer fx.close()

	out, err := exec.Command("ls", "-l", "/proc/self/fd").CombinedOutput()
	if err != nil {
		t.Fatalf("listing a child's descriptors: %v\n%s", err, out)
	}
	if strings.Contains(string(out), fx.path) {
		t.Fatalf("a child process inherited the fifo's read end:\n%s", out)
	}
}

// A derivable name could be pre-occupied to deny previews, so it must be random past the pid.
func TestFifoNamesAreUnpredictable(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 3; i++ {
		fx, err := newFIFO()
		if err != nil {
			t.Fatalf("newFIFO: %v", err)
		}
		defer fx.close()

		name := filepath.Base(fx.path)
		ownPrefix := fmt.Sprintf("%s%d-", fifoPrefix, os.Getpid())
		if !strings.HasPrefix(name, ownPrefix) {
			t.Fatalf("fifo name %q does not start with %q, so a stray could never be matched to its owner", name, ownPrefix)
		}
		suffix := strings.TrimSuffix(strings.TrimPrefix(name, ownPrefix), ".fifo")
		if _, err := strconv.Atoi(suffix); err == nil {
			t.Errorf("fifo name %q ends in the guessable counter %q, want unpredictable characters", name, suffix)
		}
		if len(suffix) < 16 {
			t.Errorf("fifo name %q carries only %d random characters, too few to be unguessable", name, len(suffix))
		}
		if seen[suffix] {
			t.Errorf("fifo name %q repeats a suffix an earlier call already used", name)
		}
		seen[suffix] = true
	}
}

// No other local user may open a fifo carrying an agent's screen. The umask is pinned
// so a strict one does not grant the mode by accident.
func TestFifoIsReadableOnlyByItsOwner(t *testing.T) {
	dir := t.TempDir()
	previous := syscall.Umask(0)
	fx, err := newFIFOIn(dir, fifoName)
	syscall.Umask(previous)
	if err != nil {
		t.Fatalf("newFIFOIn: %v", err)
	}
	defer fx.close()

	info, err := os.Lstat(fx.path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("fifo mode = %#o, want 0600: no other local user may read the agent's screen", perm)
	}
}

// A user winning the race between Mkfifo and open could leave a symlink to read the pane.
func TestFifoOpenRefusesASymlink(t *testing.T) {
	dir := t.TempDir()
	pipe := filepath.Join(dir, "real.fifo")
	if err := syscall.Mkfifo(pipe, 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "swapped.fifo")
	if err := os.Symlink(pipe, link); err != nil {
		t.Fatal(err)
	}

	file, err := openFIFORead(link)
	if err == nil {
		file.Close()
		t.Fatal("opening a symlinked path succeeded, want it refused: a fifo swapped for a symlink must never be read through")
	}
	if !errors.Is(err, syscall.ELOOP) {
		t.Errorf("err = %v, want ELOOP: the open must fail because it refused the symlink, not for some other reason", err)
	}
}

// fifoEntry is a named pipe DirEntry with a chosen owner, since another user's file
// needs root to create.
type fifoEntry struct {
	name string
	uid  uint32
}

func (e fifoEntry) Name() string               { return e.name }
func (e fifoEntry) IsDir() bool                { return false }
func (e fifoEntry) Type() os.FileMode          { return os.ModeNamedPipe }
func (e fifoEntry) Info() (os.FileInfo, error) { return e, nil }
func (e fifoEntry) Mode() os.FileMode          { return os.ModeNamedPipe }
func (e fifoEntry) Size() int64                { return 0 }
func (e fifoEntry) ModTime() time.Time         { return time.Time{} }
func (e fifoEntry) Sys() any                   { return &syscall.Stat_t{Uid: e.uid} }

// A name carries only a pid, so another user's live pipe may carry a pid dead here.
func TestStaleFIFOLeavesAnotherUsersPipeAlone(t *testing.T) {
	name := fmt.Sprintf("%s%d-abandoned.fifo", fifoPrefix, testutil.DeadPID(t))

	if !staleFIFO(fifoEntry{name: name, uid: uint32(os.Getuid())}) {
		t.Fatal("setup: our own pipe whose owner has exited is the one case the sweep exists for")
	}
	if staleFIFO(fifoEntry{name: name, uid: uint32(os.Getuid()) + 1}) {
		t.Error("a pipe owned by another user was called stale: removing one is never ours to do, whatever its name says")
	}
}

// The sweep takes only this user's own pipes whose owner is gone.
func TestNewFIFOSweepsStraysWithNoLiveOwner(t *testing.T) {
	dir := t.TempDir()
	dead := testutil.DeadPID(t)

	stray := filepath.Join(dir, fmt.Sprintf("%s%d-straystraystray.fifo", fifoPrefix, dead))
	live := filepath.Join(dir, fmt.Sprintf("%s%d-mine.fifo", fifoPrefix, os.Getpid()))
	unnamed := filepath.Join(dir, "someone-elses.fifo")
	for _, p := range []string{stray, live, unnamed} {
		if err := syscall.Mkfifo(p, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	notAPipe := filepath.Join(dir, fmt.Sprintf("%s%d-regular.fifo", fifoPrefix, dead))
	if err := os.WriteFile(notAPipe, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	// A symlink to a live fifo: only a non-following check sees it is not itself a pipe.
	symlinked := filepath.Join(dir, fmt.Sprintf("%s%d-symlink.fifo", fifoPrefix, dead))
	if err := os.Symlink(live, symlinked); err != nil {
		t.Fatal(err)
	}

	fx, err := newFIFOIn(dir, fifoName)
	if err != nil {
		t.Fatalf("newFIFOIn: %v", err)
	}
	defer fx.close()

	if _, err := os.Lstat(stray); !os.IsNotExist(err) {
		t.Errorf("the fifo owned by the exited pid %d survived: Lstat err = %v, want it removed", dead, err)
	}
	for _, kept := range []string{live, unnamed, notAPipe, symlinked, fx.path} {
		if _, err := os.Lstat(kept); err != nil {
			t.Errorf("%s was removed, want it kept: %v", filepath.Base(kept), err)
		}
	}
}

// Strays come only from exited processes, so one walk per directory is enough.
func TestNewFIFOSweepsADirectoryOnlyOnce(t *testing.T) {
	dir := t.TempDir()
	dead := testutil.DeadPID(t)

	first, err := newFIFOIn(dir, fifoName)
	if err != nil {
		t.Fatalf("newFIFOIn: %v", err)
	}
	defer first.close()

	late := filepath.Join(dir, fmt.Sprintf("%s%d-late.fifo", fifoPrefix, dead))
	if err := syscall.Mkfifo(late, 0o600); err != nil {
		t.Fatal(err)
	}
	second, err := newFIFOIn(dir, fifoName)
	if err != nil {
		t.Fatalf("second newFIFOIn: %v", err)
	}
	defer second.close()

	if _, err := os.Lstat(late); err != nil {
		t.Errorf("the second newFIFOIn walked %s again: %v", dir, err)
	}
}

// An occupied name, by chance or planted, must be retried rather than fail the preview.
func TestNewFIFORetriesPastAnOccupiedPath(t *testing.T) {
	dir := t.TempDir()
	names := []string{
		fmt.Sprintf("%s%d-taken.fifo", fifoPrefix, os.Getpid()),
		fmt.Sprintf("%s%d-free.fifo", fifoPrefix, os.Getpid()),
	}
	if err := os.WriteFile(filepath.Join(dir, names[0]), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	asked := 0
	fx, err := newFIFOIn(dir, func() string {
		name := names[min(asked, len(names)-1)]
		asked++
		return name
	})
	if err != nil {
		t.Fatalf("newFIFOIn with the first name occupied: %v", err)
	}
	defer fx.close()

	if got := filepath.Base(fx.path); got != names[1] {
		t.Errorf("fifo = %q, want the second name %q", got, names[1])
	}
	if asked != 2 {
		t.Errorf("newFIFOIn asked for %d names, want 2: the occupied one, then a fresh one", asked)
	}
}

// Stream scrollback calls forward to the emulator; emulator_test.go owns their meaning.
func TestStreamScrollbackReachesTheEmulator(t *testing.T) {
	em := NewEmulator(20, 3)
	defer em.Close()
	st := newStream(em, 10) // no pump: nothing here reads frames

	for i := 0; i < 6; i++ {
		if _, err := fmt.Fprintf(em, "line%d\r\n", i); err != nil {
			t.Fatalf("Write: %v", err)
		}
	}
	if em.ScrollbackLen() < 3 {
		t.Fatalf("the emulator holds only %d scrollback lines, too few for a forwarded call to differ from a dropped one", em.ScrollbackLen())
	}

	if got, want := st.ScrollbackLen(), em.ScrollbackLen(); got != want {
		t.Errorf("Stream.ScrollbackLen = %d, want the emulator's own %d", got, want)
	}
	// Asymmetric arguments catch a pass-through that swapped or dropped one.
	if got, want := st.Scrollback(1, 2), em.Scrollback(1, 2); !slices.Equal(got, want) {
		t.Errorf("Stream.Scrollback(1, 2) = %q, want the emulator's own %q", got, want)
	}
}

// countPreviewFifos counts this process's own preview fifos by the pid in their names.
func countPreviewFifos(t *testing.T) int {
	t.Helper()
	pattern := filepath.Join(os.TempDir(), fmt.Sprintf("%s%d-*.fifo", fifoPrefix, os.Getpid()))
	matches, err := filepath.Glob(pattern)
	if err != nil {
		t.Fatal(err)
	}
	return len(matches)
}

func TestReopenOnAnotherPaneLeavesNoOrphanPipe(t *testing.T) {
	c := newTestClient(t)
	newSession(t, c, "sess-one", 40, 10, "cat")
	newSession(t, c, "sess-two", 40, 10, "cat")

	src := liveSource(t, c, 10)
	st1, err := src.Open(ctx(t), "sess-one", 40, 10)
	if err != nil {
		t.Fatalf("Open sess-one: %v", err)
	}
	before := countPreviewFifos(t)
	if err := st1.Close(); err != nil {
		t.Fatalf("Close sess-one: %v", err)
	}

	st2, err := src.Open(ctx(t), "sess-two", 40, 10)
	if err != nil {
		t.Fatalf("Open sess-two: %v", err)
	}
	defer st2.Close()

	sendOnce(t, c, "sess-two", "sess-two-marker\r")
	waitForFrame(t, st2.Frames(), deliveryTimeout, func(f Frame) bool {
		return strings.Contains(joinLines(f.Lines), "sess-two-marker")
	})

	if panePipeActive(t, c, "sess-one") {
		t.Error("sess-one's pane_pipe is still active, want Close to have stopped it")
	}
	if after := countPreviewFifos(t); after > before {
		t.Errorf("fifo count = %d after reopening on another pane, want <= %d: Close must not leave an orphan", after, before)
	}
}

func TestFrameRateIsCapped(t *testing.T) {
	c := newTestClient(t)
	newSession(t, c, "mysess", 40, 10, "cat")

	src := liveSource(t, c, 10)
	st, err := src.Open(ctx(t), "mysess", 40, 10)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	<-st.Frames() // drain the initial seed frame so counting starts clean

	var mu sync.Mutex
	count := 0
	var lastFrame Frame
	stopCounting := make(chan struct{})
	counterDone := make(chan struct{})
	go func() {
		defer close(counterDone)
		for {
			select {
			case f, ok := <-st.Frames():
				if !ok {
					return
				}
				mu.Lock()
				count++
				lastFrame = f
				mu.Unlock()
			case <-stopCounting:
				return
			}
		}
	}()

	start := time.Now()
	last := ""
	for i := 0; time.Since(start) < 500*time.Millisecond; i++ {
		last = fmt.Sprintf("flood-%d", i)
		_ = c.SendKeys(ctx(t), "mysess", last)
		_ = c.SendEnter(ctx(t), "mysess")
	}

	// Wait for the last flood line to reach tmux, then one more pump tick.
	waitForPaneText(t, c, "mysess", last)
	time.Sleep(300 * time.Millisecond)
	close(stopCounting)
	<-counterDone

	mu.Lock()
	gotCount, gotFrame := count, lastFrame
	mu.Unlock()

	if gotCount > 8 {
		t.Errorf("received %d frames, want at most about 6 at MaxFPS 10 over 500ms of flooding", gotCount)
	}
	if !strings.Contains(joinLines(gotFrame.Lines), last) {
		t.Errorf("final frame = %v, want it to contain the last flood line %q: coalescing must never drop bytes, only frames", gotFrame.Lines, last)
	}
}

// A nonblocking read of a never-written fifo reports io.EOF, like a real disconnect.
func TestFeedPipeDistinguishesNoWriterYetFromWriterGone(t *testing.T) {
	fx, err := newFIFO()
	if err != nil {
		t.Fatalf("newFIFO: %v", err)
	}

	em := NewEmulator(80, 24)
	st := newStream(em, 20)
	go st.pump()
	st.feed(fx)
	defer st.Close()

	// No writer has attached yet: State must stay Live despite io.EOF reads.
	time.Sleep(150 * time.Millisecond)
	if st.State() != Live {
		t.Fatalf("State = %v before any writer ever attached, want Live", st.State())
	}

	w, err := os.OpenFile(fx.path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatalf("opening the fifo's write end: %v", err)
	}
	if _, err := w.WriteString("hello"); err != nil {
		t.Fatal(err)
	}

	waitForFrame(t, st.Frames(), 2*time.Second, func(f Frame) bool {
		return strings.Contains(joinLines(f.Lines), "hello")
	})
	if st.State() != Live {
		t.Fatalf("State = %v with a writer attached and sending, want Live", st.State())
	}

	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	testutil.WaitUntil(t, 2*time.Second, "the stream stayed Live after its only writer closed the fifo, want Stale", func() bool {
		return st.State() == Stale
	})
}

// drainFrames reads until none arrives for quiet, so later reads see only newer frames.
func drainFrames(ch <-chan Frame, quiet time.Duration) {
	for {
		select {
		case <-ch:
		case <-time.After(quiet):
			return
		}
	}
}

// Consumers read State only when a frame arrives, so going Stale must emit one.
func TestStaleTransitionEmitsAFrame(t *testing.T) {
	fx, err := newFIFO()
	if err != nil {
		t.Fatalf("newFIFO: %v", err)
	}
	st := newStream(NewEmulator(80, 24), 20)
	go st.pump()
	st.feed(fx)
	defer st.Close()

	w, err := os.OpenFile(fx.path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatalf("opening the fifo's write end: %v", err)
	}
	if _, err := w.WriteString("hello"); err != nil {
		t.Fatal(err)
	}
	waitForFrame(t, st.Frames(), 2*time.Second, func(f Frame) bool {
		return strings.Contains(joinLines(f.Lines), "hello")
	})
	drainFrames(st.Frames(), 250*time.Millisecond)

	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	f := waitForFrame(t, st.Frames(), 2*time.Second, func(Frame) bool { return st.State() == Stale })
	if !strings.Contains(joinLines(f.Lines), "hello") {
		t.Errorf("stale frame = %v, want the last screen kept", f.Lines)
	}
}

func TestStateGoesStaleWhenPipeDies(t *testing.T) {
	c := newTestClient(t)
	newSession(t, c, "mysess", 40, 10, "cat")

	src := liveSource(t, c, 10)
	st, err := src.Open(ctx(t), "mysess", 40, 10)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	sendOnce(t, c, "mysess", "still-alive\r")
	waitForFrame(t, st.Frames(), deliveryTimeout, func(f Frame) bool {
		return strings.Contains(joinLines(f.Lines), "still-alive")
	})

	if st.State() != Live || st.Err() != nil {
		t.Fatalf("State, Err = %v, %v before the session dies, want Live and no error", st.State(), st.Err())
	}

	if err := c.KillSession(ctx(t), "mysess"); err != nil {
		t.Fatalf("KillSession: %v", err)
	}

	testutil.WaitUntil(t, 5*time.Second, "the stream stayed Live after its session was killed, want Stale", func() bool {
		return st.State() == Stale
	})
	if !errors.Is(st.Err(), ErrPipeClosed) {
		t.Errorf("Err = %v, want ErrPipeClosed", st.Err())
	}
}

// Open must still return at once, and the stream must go Stale with a reason.
func TestOpenGoesStaleWhenTheRelayNeverAttaches(t *testing.T) {
	// relayBound is kept short so the test does not wait a production timeout twice.
	// openBudget is generous: Open makes four tmux calls.
	const relayBound = 250 * time.Millisecond
	const openBudget = time.Second

	exitsAtOnce, err := exec.LookPath("true")
	if err != nil {
		t.Skip("true not installed")
	}
	relays := map[string][]string{
		"binary does not exist":          {filepath.Join(t.TempDir(), "no-such-bosun"), RelayCommand},
		"exits without opening the fifo": {exitsAtOnce},
	}
	for name, relay := range relays {
		t.Run(name, func(t *testing.T) {
			c := newTestClient(t)
			newSession(t, c, "mysess", 40, 10, "cat")
			waitForLivePane(t, c, "mysess")

			src := Source{Tmux: c, MaxFPS: 10, Relay: relay, relayTimeout: relayBound}
			start := time.Now()
			st, err := src.Open(ctx(t), "mysess", 40, 10)
			if err != nil {
				t.Fatalf("Open: %v", err)
			}
			defer st.Close()
			if elapsed := time.Since(start); elapsed >= openBudget {
				t.Fatalf("Open took %v, want it to return without waiting for the relay at all", elapsed)
			}
			if st.State() != Live || st.Err() != nil {
				t.Fatalf("State, Err = %v, %v right after Open, want Live and no error yet", st.State(), st.Err())
			}

			testutil.WaitUntil(t, relayBound+5*time.Second, "the stream stayed Live past the bound with a relay that never attached, want Stale", func() bool {
				return st.State() == Stale
			})
			if !errors.Is(st.Err(), ErrRelayNotAttached) {
				t.Errorf("Err = %v, want ErrRelayNotAttached", st.Err())
			}
		})
	}
}

func TestOpenLogTailsASetupLog(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "setup-repo.log")

	src := Source{MaxFPS: 20}
	st, err := src.OpenLog(context.Background(), path)
	if err != nil {
		t.Fatalf("OpenLog: %v", err)
	}
	defer st.Close()

	if st.State() != Setup {
		t.Errorf("State = %v, want Setup", st.State())
	}

	// The file does not exist yet: OpenLog must wait, not error or leave Setup.
	time.Sleep(150 * time.Millisecond)
	if st.State() != Setup {
		t.Errorf("State = %v while the log file does not exist yet, want it to stay Setup", st.State())
	}

	if err := os.WriteFile(path, []byte("line one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	waitForFrame(t, st.Frames(), 5*time.Second, func(f Frame) bool {
		return strings.Contains(joinLines(f.Lines), "line one")
	})

	logFile, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := logFile.WriteString("line two\n"); err != nil {
		t.Fatal(err)
	}
	logFile.Close()

	waitForFrame(t, st.Frames(), 5*time.Second, func(f Frame) bool {
		text := joinLines(f.Lines)
		return strings.Contains(text, "line one") && strings.Contains(text, "line two")
	})

	if st.State() != Setup {
		t.Errorf("State = %v after tailing plain appends, want Setup", st.State())
	}
}

// A setup rerun truncates the log in place; old content must not linger.
func TestOpenLogHandlesTruncateAndRewrite(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "setup-repo.log")
	if err := os.WriteFile(path, []byte("first run: this line is long\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	src := Source{MaxFPS: 20}
	st, err := src.OpenLog(context.Background(), path)
	if err != nil {
		t.Fatalf("OpenLog: %v", err)
	}
	defer st.Close()

	waitForFrame(t, st.Frames(), 5*time.Second, func(f Frame) bool {
		return strings.Contains(joinLines(f.Lines), "first run")
	})

	if err := os.WriteFile(path, []byte("second run\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	waitForFrame(t, st.Frames(), 5*time.Second, func(f Frame) bool {
		text := joinLines(f.Lines)
		return strings.Contains(text, "second run") && !strings.Contains(text, "first run")
	})
}

// Reruns faster than feedLog polls, each longer, so a size-only check would splice runs.
func TestOpenLogRebuildsAfterRapidTruncateAndRefill(t *testing.T) {
	const runs = 40
	dir := t.TempDir()
	path := filepath.Join(dir, "setup-repo.log")
	runLog := func(n int) string {
		return fmt.Sprintf("run %02d\n%s\n", n, strings.Repeat("x", n))
	}
	rerun := func(n int) {
		if err := os.WriteFile(path, []byte(runLog(n)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	rerun(1)

	st, err := Source{MaxFPS: 20}.OpenLog(context.Background(), path)
	if err != nil {
		t.Fatalf("OpenLog: %v", err)
	}
	defer st.Close()

	var f Frame
	settleOn := func(n int) {
		t.Helper()
		want := strings.TrimSuffix(runLog(n), "\n")
		deadline := time.After(5 * time.Second)
		for screenText(f) != want {
			select {
			case f = <-st.Frames():
			case <-deadline:
				t.Fatalf("screen = %q, want exactly run %d's two lines", f.Lines, n)
			}
		}
	}
	settleOn(1)

	for n := 2; n <= runs-3; n++ {
		rerun(n)
		time.Sleep(3 * time.Millisecond)
	}
	settleOn(runs - 3)
	for n := runs - 2; n <= runs; n++ {
		time.Sleep(3 * feedPollInterval)
		rerun(n)
		settleOn(n)
	}
}

// screenText is a frame's text with trailing blanks and blank rows after content dropped.
func screenText(f Frame) string {
	var lines []string
	for _, line := range f.Lines {
		lines = append(lines, strings.TrimRight(line, " "))
	}
	return strings.TrimRight(strings.Join(lines, "\n"), "\n")
}

// A cursor-relative sequence sent after Open must render at the pane's real cursor.
func TestOpenSeedsCursorForRelativeMovement(t *testing.T) {
	c := newTestClient(t)
	// READY marks stty raw taking effect; a payload sent in cooked mode is scrambled by bash.
	newSession(t, c, "mysess", 20, 5, `bash -c 'stty raw -echo; printf READY; exec cat'`)
	waitForPaneText(t, c, "mysess", "READY")

	if err := c.SendKeys(ctx(t), "mysess", "\rrow1\r\nrow2\r\nrow3"); err != nil {
		t.Fatal(err)
	}
	waitForPaneText(t, c, "mysess", "row3")

	// Move the cursor home before Open captures the pane.
	if err := c.SendKeys(ctx(t), "mysess", "\x1b[H"); err != nil {
		t.Fatal(err)
	}
	testutil.WaitUntil(t, 5*time.Second, "the pane's cursor never reached the home position", func() bool {
		x, y, _, err := c.PaneCursor(ctx(t), "mysess")
		return err == nil && x == 0 && y == 0
	})

	src := liveSource(t, c, 10)
	st, err := src.Open(ctx(t), "mysess", 20, 5)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	// Cursor-down from home must land at row 1 col 0, not the bottom row.
	sendOnce(t, c, "mysess", "\x1b[1BX")
	f := waitForFrame(t, st.Frames(), deliveryTimeout, func(fr Frame) bool {
		return strings.Contains(joinLines(fr.Lines), "X")
	})
	if f.Lines[1] != "Xow2"+strings.Repeat(" ", 16) {
		t.Errorf("Lines = %q, want X to have overwritten only row2's first character, leaving \"Xow2\" on row 1", f.Lines)
	}
}

// Seeding the wrong screen would leave the emulator unable to show the primary screen.
func TestOpenSeedsIntoAlternateScreenWhenPaneIsAlternate(t *testing.T) {
	c := newTestClient(t)
	// See TestOpenSeedsCursorForRelativeMovement for why READY guards raw mode.
	newSession(t, c, "mysess", 20, 5, `bash -c 'stty raw -echo; printf READY; exec cat'`)
	waitForPaneText(t, c, "mysess", "READY")

	if err := c.SendKeys(ctx(t), "mysess", "\rprimary-line"); err != nil {
		t.Fatal(err)
	}
	waitForPaneText(t, c, "mysess", "primary-line")

	if err := c.SendKeys(ctx(t), "mysess", "\x1b[?1049halt-line"); err != nil {
		t.Fatal(err)
	}
	testutil.WaitUntil(t, 5*time.Second, "the pane never entered the alternate screen showing alt-line", func() bool {
		_, _, alt, err := c.PaneCursor(ctx(t), "mysess")
		if err != nil || !alt {
			return false
		}
		lines, err := c.Capture(ctx(t), "mysess", false)
		return err == nil && strings.Contains(strings.Join(lines, "\n"), "alt-line")
	})

	src := liveSource(t, c, 10)
	st, err := src.Open(ctx(t), "mysess", 20, 5)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	f := <-st.Frames()
	text := joinLines(f.Lines)
	if !strings.Contains(text, "alt-line") {
		t.Fatalf("seeded frame = %v, want the alternate screen's alt-line", f.Lines)
	}
	if strings.Contains(text, "primary-line") {
		t.Fatalf("seeded frame = %v, want the hidden primary screen's content absent", f.Lines)
	}

	// Exiting the alternate screen must reveal the blank primary screen, not alt-line.
	sendOnce(t, c, "mysess", "\x1b[?1049l")
	f = waitForFrame(t, st.Frames(), deliveryTimeout, func(fr Frame) bool {
		return !strings.Contains(joinLines(fr.Lines), "alt-line")
	})
	if strings.Contains(joinLines(f.Lines), "primary-line") {
		t.Errorf("frame after exiting the alternate screen = %v, want it blank, not the primary screen this stream never captured", f.Lines)
	}
}

// pipe-pane's command, format-expanded by tmux then run by sh -c, must survive an awkward TMPDIR.
func TestOpenQuotesFifoPathForShellAndTmux(t *testing.T) {
	base := t.TempDir()
	weird := filepath.Join(base, `weird dir with a ' quote, #{pane_id} and %s`)
	if err := os.MkdirAll(weird, 0o755); err != nil {
		t.Fatal(err)
	}
	relay := testRelay(t)
	link := filepath.Join(weird, "relay")
	if err := os.Symlink(relay[0], link); err != nil {
		t.Fatal(err)
	}
	relay[0] = link
	t.Setenv("TMPDIR", weird)

	c := newTestClient(t)
	newSession(t, c, "mysess", 40, 10, "cat")

	src := Source{Tmux: c, MaxFPS: 10, Relay: relay}
	st, err := src.Open(ctx(t), "mysess", 40, 10)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	sendOnce(t, c, "mysess", "quoted-tmpdir-marker\r")
	waitForFrame(t, st.Frames(), deliveryTimeout, func(f Frame) bool {
		return strings.Contains(joinLines(f.Lines), "quoted-tmpdir-marker")
	})
}

// A slow stand-in for feedPipe shows whether Close waits before closing the descriptor.
func TestCloseClosesTheFifoOnlyAfterFeedPipeExits(t *testing.T) {
	fx, err := newFIFO()
	if err != nil {
		t.Fatalf("newFIFO: %v", err)
	}
	st := newStream(NewEmulator(80, 24), 10)
	st.fifo, st.feedDone = fx, make(chan struct{})
	openWhenFeedExited := make(chan bool, 1)
	go func() {
		<-st.stopCh
		time.Sleep(100 * time.Millisecond)
		_, err := fx.file.Stat()
		openWhenFeedExited <- err == nil
		close(st.feedDone)
	}()
	go st.pump()

	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	select {
	case <-st.feedDone:
	default:
		t.Fatal("Close returned while feedPipe was still running")
	}
	if !<-openWhenFeedExited {
		t.Fatal("Close closed the fifo while feedPipe was still running")
	}
}

// Close waits for feedPipe but must return, fifo torn down, without waiting on writeLoop's Write.
func TestCloseReturnsPromptlyDuringAStuckWrite(t *testing.T) {
	t.Parallel()
	fx, err := newFIFO()
	if err != nil {
		t.Fatalf("newFIFO: %v", err)
	}
	em := NewEmulator(80, 24)
	st := newStream(em, 10)
	st.feed(fx)

	w, err := os.OpenFile(fx.path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatalf("opening the fifo's write end: %v", err)
	}
	defer w.Close()
	if _, err := w.Write(pathologicalWrite); err != nil {
		t.Fatal(err)
	}
	// pump starts only once the write holds the lock, so its own Frame is not mistaken for it.
	waitForLockHeld(t, em)
	go st.pump()

	start := time.Now()
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 200*time.Millisecond {
		t.Fatalf("Close took %v while a write held the emulator's lock, want well under 200ms", elapsed)
	}
	assertFifoTornDown(t, st)

	if err := st.Close(); err != nil {
		t.Fatalf("second Close, while the write is still stuck: %v", err)
	}

	// Let the stuck write finish so it cannot slow later tests.
	testutil.WaitUntil(t, 30*time.Second, "the stuck write never released the emulator's lock", func() bool {
		if em.mu.TryLock() {
			em.mu.Unlock()
			return true
		}
		return false
	})
}

// stressWrites is long enough that a splicing relay, like uutils cat, would stall on several.
const stressWrites = 60

// stressFPS is the tests' frame rate; the cap itself is TestFrameRateIsCapped's business.
const stressFPS = 200

func TestPipeDeliversEverySingleWrite(t *testing.T) {
	c := newTestClient(t)
	newSession(t, c, "mysess", 80, 24, "cat")
	waitForLivePane(t, c, "mysess")

	st, err := liveSource(t, c, stressFPS).Open(ctx(t), "mysess", 80, 24)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	if lost := lostWrites(t, c, "mysess", st, "steady", stressWrites); len(lost) > 0 {
		t.Fatalf("%d of %d single writes never reached a frame: %v", len(lost), stressWrites, lost)
	}
}

// Sending right after Open is where a pipe not yet live end to end would lose a write.
func TestPipeDeliversAWriteSentRightAfterOpen(t *testing.T) {
	const opens = 25
	c := newTestClient(t)
	newSession(t, c, "mysess", 80, 24, "cat")
	waitForLivePane(t, c, "mysess")

	src := liveSource(t, c, stressFPS)
	var lost []string
	for i := 0; i < opens; i++ {
		st, err := src.Open(ctx(t), "mysess", 80, 24)
		if err != nil {
			t.Fatalf("Open #%d: %v", i, err)
		}
		marker := fmt.Sprintf("open-%03d", i)
		sendOnce(t, c, "mysess", marker+"\r")
		if !frameShows(st.Frames(), marker, deliveryTimeout) {
			lost = append(lost, marker)
		}
		if err := st.Close(); err != nil {
			t.Fatalf("Close #%d: %v", i, err)
		}
	}
	if len(lost) > 0 {
		t.Fatalf("%d of %d writes sent once right after Open never reached a frame: %v", len(lost), opens, lost)
	}
}

// A goroutine or descriptor outliving an earlier Close would interfere with the last stream.
func TestPipeDeliversAfterManyStreamsOpenAndClose(t *testing.T) {
	const churn = 30
	c := newTestClient(t)
	newSession(t, c, "mysess", 80, 24, "cat")
	waitForLivePane(t, c, "mysess")

	src := liveSource(t, c, stressFPS)
	for i := 0; i < churn; i++ {
		st, err := src.Open(ctx(t), "mysess", 80, 24)
		if err != nil {
			t.Fatalf("Open #%d: %v", i, err)
		}
		if i%2 == 0 {
			sendOnce(t, c, "mysess", fmt.Sprintf("churn-%03d\r", i))
		}
		if err := st.Close(); err != nil {
			t.Fatalf("Close #%d: %v", i, err)
		}
	}

	st, err := src.Open(ctx(t), "mysess", 80, 24)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()
	if lost := lostWrites(t, c, "mysess", st, "last", stressWrites); len(lost) > 0 {
		t.Fatalf("after %d streams opened and closed, %d of %d single writes never reached a frame: %v", churn, len(lost), stressWrites, lost)
	}
}

// An unread pending frame is replaced by the newest screen.
func TestNewerFrameReplacesAnUnreadPendingFrame(t *testing.T) {
	em := NewEmulator(40, 4)
	defer em.Close()
	st := newStream(em, 10) // no pump: this test is the only sender

	em.Write([]byte("first screen"))
	st.emit(em.Frame())
	em.Write([]byte("\r\nsecond screen"))
	st.emit(em.Frame())

	select {
	case f := <-st.frames:
		body := joinLines(f.Lines)
		if !strings.Contains(body, "second screen") {
			t.Errorf("pending frame = %q, want the newest screen", body)
		}
	default:
		t.Fatal("no frame is pending at all")
	}
	select {
	case f := <-st.frames:
		t.Fatalf("a second frame was queued behind the first: %q", joinLines(f.Lines))
	default:
	}
}

// Under a flood of writes through the real pump, a slow reader still sees the latest
// screen.
func TestEmitKeepsTheNewestFrameUnderAFloodOfWrites(t *testing.T) {
	em := NewEmulator(40, 4)
	defer em.Close()
	st := newStream(em, 10)

	for i := 0; i < 20; i++ {
		fmt.Fprintf(em, "\r\nline %02d", i)
		st.emit(em.Frame())
	}
	if got := len(st.frames); got != 1 {
		t.Fatalf("frames pending = %d, want exactly 1: the channel holds one coalesced frame", got)
	}
	f := <-st.frames
	if body := joinLines(f.Lines); !strings.Contains(body, "line 19") {
		t.Errorf("frame = %q, want the newest line", body)
	}
}

// The frame reader must get the lock between writes, or the preview freezes for the burst.
func TestHeavyOutputKeepsFramesFresh(t *testing.T) {
	const minFreshFrames = 3
	em := NewEmulator(80, 24)
	st := newStream(em, 30)
	st.chunks = make(chan []byte)
	go st.writeLoop()
	go st.pump()
	defer st.Close()

	go func() {
		for n := 0; ; {
			var b strings.Builder
			for b.Len() < 64*1024 {
				fmt.Fprintf(&b, "burst line %08d\r\n", n)
				n++
			}
			chunk := []byte(b.String())
			select {
			case st.chunks <- chunk:
			case <-st.stopCh:
				return
			}
		}
	}()

	distinct := map[string]bool{}
	deadline := time.After(2 * time.Second)
	for {
		select {
		case f := <-st.Frames():
			distinct[joinLines(f.Lines)] = true
		case <-deadline:
			// The bar sits well below the frame cap, since CI under -race varies widely.
			if len(distinct) < minFreshFrames {
				t.Fatalf("got %d distinct frames during a 2s burst at MaxFPS 30, want at least %d", len(distinct), minFreshFrames)
			}
			t.Logf("%d distinct frames during a 2s burst", len(distinct))
			return
		}
	}
}

// Resending an identical frame would only make the dashboard re-render for nothing.
func TestPumpSkipsAFrameIdenticalToTheLastSent(t *testing.T) {
	em := NewEmulator(40, 4)
	st := newStream(em, 50)
	go st.pump()
	defer st.Close()
	<-st.Frames()

	st.markDirty()
	select {
	case f := <-st.Frames():
		t.Fatalf("an unchanged screen was sent again: %q", joinLines(f.Lines))
	case <-time.After(200 * time.Millisecond):
	}

	em.Write([]byte("changed"))
	st.markDirty()
	waitForFrame(t, st.Frames(), 2*time.Second, func(f Frame) bool {
		return strings.Contains(joinLines(f.Lines), "changed")
	})
}

// A busy tick sends nothing and stays dirty, so the write's screen still arrives.
func TestPumpSendsNoStaleFrameWhileAWriteHoldsTheLock(t *testing.T) {
	em := NewEmulator(40, 4)
	em.Write([]byte("primed"))
	st := newStream(em, 50)
	go st.pump()
	defer st.Close()
	<-st.Frames()

	go em.Write(pathologicalWrite)
	waitForLockHeld(t, em)
	st.markDirty()

	f := waitForFrame(t, st.Frames(), 10*time.Second, func(Frame) bool { return true })
	if !strings.Contains(joinLines(f.Lines), "xxxx") {
		t.Fatalf("frame sent while the write held the lock = %q, want only the screen after it", joinLines(f.Lines))
	}
}

// tailStep is one logTail.next result.
type tailStep struct {
	out       string
	reset, ok bool
}

func nextStep(t *testing.T, tail *logTail) tailStep {
	t.Helper()
	out, reset, ok := tail.next()
	return tailStep{string(out), reset, ok}
}

func writeLog(t *testing.T, path, content string, flag int) {
	t.Helper()
	f, err := os.OpenFile(path, flag|os.O_WRONLY|os.O_CREATE, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(content); err != nil {
		t.Fatal(err)
	}
}

// Corrupting the first byte would reset a tail that rereads the whole file.
func TestLogTailReadsOnlyAppendedBytes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "setup.log")
	head := strings.Repeat("0123456789abcdef", 1024) // 16KB, well past logCheckBytes
	writeLog(t, path, head, os.O_TRUNC)
	tail := logTail{path: path}
	if got := nextStep(t, &tail); got != (tailStep{head, false, true}) {
		t.Fatalf("first read = reset %v ok %v, %d bytes, want the whole file with no reset", got.reset, got.ok, len(got.out))
	}
	if got := nextStep(t, &tail); got.ok {
		t.Fatalf("an unchanged log read again: %+v", got)
	}

	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt([]byte("Z"), 0); err != nil {
		t.Fatal(err)
	}
	f.Close()
	writeLog(t, path, "appended\n", os.O_APPEND)

	if got := nextStep(t, &tail); got != (tailStep{"appended\n", false, true}) {
		t.Fatalf("after an append = %+v, want only the appended bytes", got)
	}
	if len(tail.shown) > logCheckBytes {
		t.Fatalf("tail keeps %d bytes, want at most logCheckBytes", len(tail.shown))
	}
}

func TestLogTailRereadsATruncatedLog(t *testing.T) {
	path := filepath.Join(t.TempDir(), "setup.log")
	writeLog(t, path, "first run, a long line\n", os.O_TRUNC)
	tail := logTail{path: path}
	nextStep(t, &tail)

	writeLog(t, path, "second\n", os.O_TRUNC)
	if got := nextStep(t, &tail); got != (tailStep{"second\n", true, true}) {
		t.Fatalf("after truncation = %+v, want the whole new log after a reset", got)
	}
}

// Neither identity nor size reveals this rewrite; only the bytes at the old offset do.
func TestLogTailRereadsARewriteThatOutgrewTheOffset(t *testing.T) {
	path := filepath.Join(t.TempDir(), "setup.log")
	writeLog(t, path, "run 1\n", os.O_TRUNC)
	tail := logTail{path: path}
	nextStep(t, &tail)

	writeLog(t, path, "run 2 is longer\n", os.O_TRUNC)
	if got := nextStep(t, &tail); got != (tailStep{"run 2 is longer\n", true, true}) {
		t.Fatalf("after a longer rewrite = %+v, want the whole new log after a reset", got)
	}
}

// Only the file's identity says the extended content is not an append.
func TestLogTailRereadsAReplacedFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "setup.log")
	writeLog(t, path, "same start\n", os.O_TRUNC)
	tail := logTail{path: path}
	nextStep(t, &tail)

	next := filepath.Join(dir, "setup.log.new")
	writeLog(t, next, "same start\nand more\n", os.O_TRUNC)
	if err := os.Rename(next, path); err != nil {
		t.Fatal(err)
	}
	if got := nextStep(t, &tail); got != (tailStep{"same start\nand more\n", true, true}) {
		t.Fatalf("after a replacement = %+v, want the whole new file after a reset", got)
	}
}

func TestPumpSendsAStateChangeWhileAWriteHoldsTheLock(t *testing.T) {
	em := NewEmulator(40, 4)
	em.Write([]byte("primed"))
	st := newStream(em, 50)
	go st.pump()
	defer st.Close()
	<-st.Frames()

	em.mu.Lock() // a Write stuck for longer than any frame wait
	defer em.mu.Unlock()
	st.fail(errors.New("pipe closed"))

	select {
	case <-st.Frames():
		if st.State() != Stale {
			t.Errorf("state = %v with the frame, want Stale", st.State())
		}
	case <-time.After(time.Second):
		t.Fatal("no frame carried the Stale state while a write held the lock")
	}
}

func TestAwaitFrameStopsWaitingOnStop(t *testing.T) {
	em := NewEmulator(40, 4)
	em.mu.Lock()
	defer em.mu.Unlock()
	stop := make(chan struct{})
	close(stop)

	start := time.Now()
	if _, fresh := em.awaitFrame(stop); fresh {
		t.Fatal("awaitFrame reported a fresh frame with the lock held")
	}
	if elapsed := time.Since(start); elapsed >= frameWait {
		t.Errorf("awaitFrame waited %v after stop, want well under %v", elapsed, frameWait)
	}
}
