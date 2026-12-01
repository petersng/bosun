package command

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/petersng/bosun/internal/paths"
	"github.com/petersng/bosun/internal/task"
	"github.com/petersng/bosun/internal/testutil"
	"github.com/petersng/bosun/internal/tmux"
	"github.com/petersng/bosun/internal/xexec"
)

// serveEnv is statusLineEnv with server files under a short temp dir, since a
// socket path is capped at 108 bytes. Self is a plain file nothing can run.
func serveEnv(t *testing.T) (Env, *bytes.Buffer, *task.File) {
	t.Helper()
	env, stdout, f := statusLineEnv(t)
	dir, err := os.MkdirTemp("", "bu")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	env.Paths.UploadSocket = filepath.Join(dir, "upload.sock")
	env.Paths.UploadLock = filepath.Join(dir, "upload.lock")
	env.Paths.UploadEnsureLock = filepath.Join(dir, "upload.lock.ensure")
	env.Paths.UploadLog = filepath.Join(dir, "upload.log")
	env.Paths.UploadUsed = filepath.Join(dir, "upload.used")
	env.Self = filepath.Join(dir, "bosun")
	if err := os.WriteFile(env.Self, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	env.Cfg.UploadURLBase = "http://localhost:7780"
	return env, stdout, f
}

// setVar sets *p to v until the test ends.
func setVar[T any](t *testing.T, p *T, v T) {
	t.Helper()
	old := *p
	*p = v
	t.Cleanup(func() { *p = old })
}

// shortTmuxCheck checks bosun's tmux server every 10ms.
func shortTmuxCheck(t *testing.T) {
	t.Helper()
	setVar(t, &serveTmuxCheck, 10*time.Millisecond)
}

// startTestServer runs runServer until it answers with this build's id. stop
// cancels it and returns its error.
func startTestServer(t *testing.T, env Env) (stop func() error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- runServer(ctx, env) }()
	stopped := false
	stop = func() error {
		if stopped {
			return nil
		}
		stopped = true
		cancel()
		select {
		case err := <-done:
			return err
		case <-time.After(5 * time.Second):
			t.Fatal("runServer did not return after its context was canceled")
			return nil
		}
	}
	t.Cleanup(func() { _ = stop() })
	want := buildID(env)
	testutil.WaitUntil(t, 5*time.Second, "the server never answered with this build", func() bool {
		got, err := pingServer(context.Background(), env.Paths.UploadSocket)
		return err == nil && got == want
	})
	return stop
}

// listenPrivate replaces a crashed server's leftover socket and allows only the
// owner access.
func TestListenPrivateIsOwnerOnlyAndReplacesAStaleFile(t *testing.T) {
	env, _, _ := serveEnv(t)
	path := env.Paths.UploadSocket
	if err := os.WriteFile(path, []byte("stale"), 0o666); err != nil {
		t.Fatal(err)
	}

	ln, err := listenPrivate(path)
	if err != nil {
		t.Fatalf("listenPrivate over a stale file: %v", err)
	}
	defer ln.Close()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Type() != fs.ModeSocket {
		t.Errorf("mode = %v, want a socket in place of the stale file", info.Mode())
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		t.Errorf("permissions = %v, want the owner's alone", perm)
	}
}

// The lookup reads the name, token, uploads dir and session from task.json.
func TestUploadTasksLookupReadsTheTaskJSON(t *testing.T) {
	env, _, f := statusLineEnv(t)
	dir := filepath.Join(env.Paths.Worktrees, f.Slug)
	if _, err := task.Update(dir, func(f *task.File) {
		f.Name = "Email Work"
		f.UploadToken = "tok"
	}); err != nil {
		t.Fatal(err)
	}

	got, found, err := uploadTasks{env}.Lookup(f.Slug)
	if err != nil || !found {
		t.Fatalf("found = %v, err = %v, want the task found", found, err)
	}
	if got.Slug != f.Slug || got.UploadDir != task.UploadDir(dir) || got.Name != "Email Work" || got.Token != "tok" || got.Session != task.SessionName(f.Slug) {
		t.Errorf("task = %+v, want it read from task.json", got)
	}
}

// An unknown or invalid slug is a plain miss (404), not a server error.
func TestUploadTasksLookupMissesQuietly(t *testing.T) {
	env, _, _ := statusLineEnv(t)
	for _, slug := range []string{"no-such-task", "../x"} {
		if _, found, err := (uploadTasks{env}).Lookup(slug); found || err != nil {
			t.Errorf("%q: found = %v, err = %v, want a quiet miss", slug, found, err)
		}
	}
}

// The server answers with this build's id, records its pid, and removes its socket
// on stop.
func TestRunServerAnswersThenCleansUp(t *testing.T) {
	env, _, _ := serveEnv(t)
	stop := startTestServer(t, env)
	if raw, _ := os.ReadFile(env.Paths.UploadLock); string(raw) != strconv.Itoa(os.Getpid()) {
		t.Errorf("lock holds %q, want the server's pid", raw)
	}

	if err := stop(); err != nil {
		t.Fatalf("runServer returned %v, want a clean shutdown", err)
	}
	if _, err := os.Stat(env.Paths.UploadSocket); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("socket still there after shutdown: %v", err)
	}
}

// On a conf reload the second server returns at once and the first keeps answering.
func TestRunServerLeavesARunningServerAlone(t *testing.T) {
	env, _, _ := serveEnv(t)
	startTestServer(t, env)

	done := make(chan error, 1)
	go func() { done <- runServer(context.Background(), env) }()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("second runServer = %v, want nil", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("second runServer did not return while the first held the lock")
	}
	if got, err := pingServer(context.Background(), env.Paths.UploadSocket); err != nil || got != buildID(env) {
		t.Errorf("ping after the second copy = %q, %v, want the first still answering", got, err)
	}
}

// A server of this build is kept; Self cannot run, so any restart would fail.
func TestEnsureServerLeavesThisBuildRunning(t *testing.T) {
	env, _, _ := serveEnv(t)
	startTestServer(t, env)

	if err := ensureServer(context.Background(), env); err != nil {
		t.Errorf("ensureServer = %v, want the running server kept", err)
	}
	if code := Serve(context.Background(), env, nil); code != ExitOK {
		t.Errorf("Serve = %d, want %d with this build answering", code, ExitOK)
	}
}

// Unknown arguments get usage rather than a server.
func TestServeRejectsUnknownArguments(t *testing.T) {
	env, _, _ := serveEnv(t)
	var stderr bytes.Buffer
	env.Stderr = &stderr

	if code := Serve(context.Background(), env, []string{"--nope"}); code != ExitUsage {
		t.Errorf("exit = %d, want %d", code, ExitUsage)
	}
	if !strings.Contains(stderr.String(), "usage") {
		t.Errorf("stderr = %q, want the usage", stderr.String())
	}
}

// The detached server keeps --config and --socket, and gets neither when none was
// typed.
func TestServerArgvForwardsTheInvocationsOverrides(t *testing.T) {
	env := Env{ConfigOverride: "/c.toml", SocketOverride: "other"}
	want := []string{"--config", "/c.toml", "--socket", "other", ServeCommand, serveForeground}
	if got := serverArgv(env); !slices.Equal(got, want) {
		t.Errorf("serverArgv = %q, want %q", got, want)
	}
	if got, want := serverArgv(Env{}), []string{ServeCommand, serveForeground}; !slices.Equal(got, want) {
		t.Errorf("serverArgv = %q, want %q", got, want)
	}
}

// A failed start is logged once, since tmux discards serve's output.
func TestServeLogsItsFailure(t *testing.T) {
	env, _, _ := serveEnv(t)

	if code := Serve(context.Background(), env, nil); code != ExitFailure {
		t.Fatalf("Serve = %d, want %d: Self cannot be run", code, ExitFailure)
	}
	raw, err := os.ReadFile(env.Paths.UploadLog)
	if err != nil || strings.Count(string(raw), "bosun serve: ") != 1 {
		t.Errorf("upload log = %q, %v, want the failure once", raw, err)
	}
}

// The server and its socket end with tmux.
func TestRunServerExitsOnceTmuxIsGone(t *testing.T) {
	env, _, _ := serveEnv(t)
	env.Tmux = tmux.Client{Socket: "sock", ConfPath: "/dev/null", Runner: testutil.FakeRunner(map[testutil.Key]testutil.Result{
		{Line: "tmux -L sock -f /dev/null list-sessions"}: {Err: &xexec.ExitError{Code: 1, Stderr: "no server running on /tmp/tmux-1000/sock"}},
	})}
	shortTmuxCheck(t)

	done := make(chan error, 1)
	go func() { done <- runServer(context.Background(), env) }()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("runServer = %v, want a clean shutdown", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("runServer kept running with tmux gone")
	}
	if _, err := os.Stat(env.Paths.UploadSocket); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("socket still there after shutdown: %v", err)
	}
}

// Another build's server is stopped via its lock pid before starting this one, whose
// Self cannot run.
func TestEnsureServerStopsAnotherBuild(t *testing.T) {
	for _, tc := range []struct {
		name  string
		other func(t *testing.T, e *Env)
	}{
		{"another binary", func(t *testing.T, e *Env) {
			e.Self += "-new"
			if err := os.WriteFile(e.Self, nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{"another socket", func(_ *testing.T, e *Env) { e.Tmux.Socket = "other" }},
		{"another config", func(_ *testing.T, e *Env) { e.Paths.Config += ".other" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env, _, _ := serveEnv(t)
			stop := startTestServer(t, env)
			var signaled []int
			setVar(t, &isServerProcess, func(int) bool { return true })
			setVar(t, &stopSignal, func(pid int, _ syscall.Signal) error {
				signaled = append(signaled, pid)
				return stop()
			})

			other := env
			tc.other(t, &other)
			err := ensureServer(context.Background(), other)
			if !errors.Is(err, fs.ErrPermission) {
				t.Errorf("ensureServer = %v, want the start of an unrunnable Self to fail", err)
			}
			if !slices.Equal(signaled, []int{os.Getpid()}) {
				t.Errorf("signaled %v, want the pid in the lock, %d", signaled, os.Getpid())
			}
			if _, err := pingServer(context.Background(), env.Paths.UploadSocket); err == nil {
				t.Error("the old build's server still answers")
			}
		})
	}
}

// holdLock takes the lock at path as a server would, recording pid there.
func holdLock(t *testing.T, path, pid string) *os.File {
	t.Helper()
	lock, held, err := paths.TryLock(path)
	if err != nil || !held {
		t.Fatalf("taking %s: held = %v, err = %v", path, held, err)
	}
	t.Cleanup(func() { lock.Close() })
	if _, err := lock.WriteAt([]byte(pid), 0); err != nil {
		t.Fatal(err)
	}
	return lock
}

// stopServer kills a frozen lock holder that ignores the signal.
func TestStopServerKillsAServerThatIgnoresTheSignal(t *testing.T) {
	env, _, _ := serveEnv(t)
	setVar(t, &serverWait, 300*time.Millisecond)
	setVar(t, &isServerProcess, func(int) bool { return true })
	lock := holdLock(t, env.Paths.UploadLock, "4242")
	var sent []syscall.Signal
	setVar(t, &stopSignal, func(pid int, sig syscall.Signal) error {
		sent = append(sent, sig)
		if sig == syscall.SIGKILL {
			lock.Close()
		}
		return nil
	})

	if err := stopServer(context.Background(), env.Paths.UploadLock); err != nil {
		t.Errorf("stopServer = %v, want the frozen server killed", err)
	}
	if want := []syscall.Signal{syscall.SIGTERM, syscall.SIGKILL}; !slices.Equal(sent, want) {
		t.Errorf("sent %v, want %v", sent, want)
	}
}

// A starting server's empty lock is waited on, then the pid is signaled.
func TestStopServerWaitsForTheServerToWriteItsPid(t *testing.T) {
	env, _, _ := serveEnv(t)
	setVar(t, &isServerProcess, func(int) bool { return true })
	lock := holdLock(t, env.Paths.UploadLock, "")
	signaled := make(chan int, 1)
	setVar(t, &stopSignal, func(pid int, _ syscall.Signal) error {
		signaled <- pid
		return lock.Close()
	})

	done := make(chan error, 1)
	go func() { done <- stopServer(context.Background(), env.Paths.UploadLock) }()
	select {
	case err := <-done:
		t.Fatalf("stopServer = %v before the pid was written, want it waiting", err)
	case pid := <-signaled:
		t.Fatalf("signaled pid %d before one was written", pid)
	case <-time.After(200 * time.Millisecond):
	}
	if _, err := lock.WriteAt([]byte("4242"), 0); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("stopServer = %v, want nil", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("stopServer never returned")
	}
	if pid := <-signaled; pid != 4242 {
		t.Errorf("signaled pid %d, want 4242", pid)
	}
}

// An unreadable lock is reported as the lock error, not a stuck server.
func TestStopServerReportsAnUnreadableLock(t *testing.T) {
	env, _, _ := serveEnv(t)
	setVar(t, &serverWait, 300*time.Millisecond)
	setVar(t, &isServerProcess, func(int) bool { return true })
	path := env.Paths.UploadLock
	lock := holdLock(t, path, "4242")
	setVar(t, &stopSignal, func(int, syscall.Signal) error {
		lock.Close()
		if err := os.Remove(path); err != nil {
			return err
		}
		return os.Mkdir(path, 0o700)
	})

	if err := stopServer(context.Background(), path); !errors.Is(err, syscall.EISDIR) {
		t.Errorf("stopServer = %v, want the lock's own error", err)
	}
}

// A reused pid is never signaled, reading /proc or, where there is none, ps.
func TestIsServerProcessReadsTheCmdline(t *testing.T) {
	cases := []struct{ name, procDir string }{
		{name: "proc", procDir: "/proc"},
		{name: "ps", procDir: filepath.Join(t.TempDir(), "none")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := os.Stat(tc.procDir + "/self"); err != nil && tc.name == "proc" {
				t.Skip("no /proc")
			}
			setVar(t, &procDir, tc.procDir)
			if isServerProcess(os.Getpid()) {
				t.Error("the test binary counts as a server")
			}
			cmd := exec.Command("sh", "-c", "sleep 5; :", "sh", ServeCommand, serveForeground)
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				cmd.Process.Kill()
				cmd.Wait()
			})
			testutil.WaitUntil(t, 5*time.Second, "a process run as the server never counted as one", func() bool {
				return isServerProcess(cmd.Process.Pid)
			})
		})
	}
}

// The unauthenticated ping names no path, while a different binary still answers
// with a different id.
func TestBuildIDHidesItsPaths(t *testing.T) {
	env, _, _ := serveEnv(t)
	env.Paths.Config = "/home/someone/.config/bosun/config.toml"
	env.Tmux.Socket = "someone-socket"
	id := buildID(env)
	for _, leak := range []string{env.Self, env.Paths.Config, env.Tmux.Socket, filepath.Base(env.Self)} {
		if strings.Contains(id, leak) {
			t.Errorf("buildID %q holds %q", id, leak)
		}
	}
	other := env
	other.Self += "-other"
	if buildID(other) == id {
		t.Errorf("buildID = %q for two binaries", id)
	}
}

// failStopSignal fails the test if any server is signaled.
func failStopSignal(t *testing.T) {
	t.Helper()
	setVar(t, &stopSignal, func(pid int, _ syscall.Signal) error {
		t.Errorf("signaled pid %d, want no server stopped", pid)
		return nil
	})
}

// Concurrent ensures serialize, and the one that then finds this build answering
// leaves it alone.
func TestEnsureServerWaitsForAnotherEnsure(t *testing.T) {
	env, _, _ := serveEnv(t)
	failStopSignal(t)
	other, held, err := paths.TryLock(env.Paths.UploadEnsureLock)
	if err != nil || !held {
		t.Fatalf("taking the ensure lock: held = %v, err = %v", held, err)
	}

	done := make(chan error, 1)
	go func() { done <- ensureServer(context.Background(), env) }()
	select {
	case err := <-done:
		t.Fatalf("ensureServer = %v while another ensure held the lock, want it waiting", err)
	case <-time.After(200 * time.Millisecond):
	}
	startTestServer(t, env)
	other.Close()

	select {
	case err := <-done:
		if err != nil {
			t.Errorf("ensureServer = %v, want the other ensure's server kept", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("ensureServer never took its turn")
	}
}

// A stale pid in a free lock is never signaled.
func TestEnsureServerSignalsNoOneWhenNoServerRuns(t *testing.T) {
	env, _, _ := serveEnv(t)
	failStopSignal(t)
	if err := os.WriteFile(env.Paths.UploadLock, []byte("42"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := ensureServer(context.Background(), env); !errors.Is(err, fs.ErrPermission) {
		t.Errorf("ensureServer = %v, want the start of an unrunnable Self to fail", err)
	}
}

// Both ensure and server refuse an overlong socket path up front, naming its length.
func TestUploadSocketPathTooLongIsNamed(t *testing.T) {
	env, _, _ := serveEnv(t)
	env.Paths.UploadSocket = "/" + strings.Repeat("s", maxSocketPath)
	want := "upload socket path too long (108 bytes, max 107): " + env.Paths.UploadSocket

	if err := ensureServer(context.Background(), env); err == nil || err.Error() != want {
		t.Errorf("ensureServer = %v, want %q", err, want)
	}
	if err := runServer(context.Background(), env); err == nil || err.Error() != want {
		t.Errorf("runServer = %v, want %q", err, want)
	}

	env.Paths.UploadSocket = "/" + strings.Repeat("s", maxSocketPath-1)
	if err := checkSocketPath(env.Paths.UploadSocket); err != nil {
		t.Errorf("checkSocketPath at the limit = %v, want nil", err)
	}
}

// Only a definite no-server stops the server, never a timeout from a slow tmux.
func TestRunServerOutlivesASlowTmux(t *testing.T) {
	env, _, _ := serveEnv(t)
	checked := make(chan struct{}, 1)
	env.Tmux = tmux.Client{Socket: "sock", ConfPath: "/dev/null", Runner: func(context.Context, string, string, ...string) ([]byte, error) {
		select {
		case checked <- struct{}{}:
		default:
		}
		return nil, context.DeadlineExceeded
	}}
	shortTmuxCheck(t)

	startTestServer(t, env)
	for range 2 {
		select {
		case <-checked:
		case <-time.After(5 * time.Second):
			t.Fatal("the server stopped checking tmux")
		}
	}
	if got, err := pingServer(context.Background(), env.Paths.UploadSocket); err != nil || got != buildID(env) {
		t.Errorf("ping after a slow tmux check = %q, %v, want the server still answering", got, err)
	}
}
