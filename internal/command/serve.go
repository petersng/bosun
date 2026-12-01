package command

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/petersng/bosun/internal/paths"
	"github.com/petersng/bosun/internal/task"
	"github.com/petersng/bosun/internal/tmux"
	"github.com/petersng/bosun/internal/upload"
	"github.com/petersng/bosun/internal/version"
	"github.com/petersng/bosun/internal/xexec"
)

// ServeCommand is the hidden subcommand that runs the upload server, run by the
// conf on every load.
const ServeCommand = tmux.ServeSubcommand

const serveForeground = "--foreground"

// serverShutdown bounds how long a stopping server drains its uploads.
const serverShutdown = 5 * time.Second

// serverWait bounds each wait on a server starting or stopping, longer than
// serverShutdown so a draining upload can finish.
var serverWait = serverShutdown + 2*time.Second

// ensureWait bounds waiting on another ensure: long enough to stop, kill and
// start a server.
var ensureWait = 4*serverWait + time.Second

// maxSocketPath is sun_path's 108 bytes less the terminating NUL.
const maxSocketPath = 107

// serveTmuxCheck is how often the server checks bosun's tmux server is still up.
var serveTmuxCheck = 30 * time.Second

// stopSignal is a variable so a test can stop its in-process server.
var stopSignal = func(pid int, sig syscall.Signal) error { return syscall.Kill(pid, sig) }

// isServerProcess reports whether pid runs a detached upload server.
var isServerProcess = func(pid int) bool {
	args, ok := processArgs(pid)
	return ok && slices.Contains(args, ServeCommand) && slices.Contains(args, serveForeground)
}

// procDir is where processArgs looks for /proc, a variable so a test can hide it.
var procDir = "/proc"

// processArgs reads pid's argv from /proc, or from ps where there is no /proc
// (macOS), whose output splits on spaces inside an argument too.
func processArgs(pid int) (args []string, ok bool) {
	if _, err := os.Stat(procDir + "/self"); err == nil {
		raw, err := os.ReadFile(fmt.Sprintf("%s/%d/cmdline", procDir, pid))
		return strings.Split(string(raw), "\x00"), err == nil
	}
	ps := xexec.NewTimed(1, 2*time.Second)
	out, err := ps(context.Background(), "", "ps", "-o", "args=", "-p", strconv.Itoa(pid))
	return strings.Fields(string(out)), err == nil
}

var errGaveUp = errors.New("gave up waiting")

// Serve leaves this build's upload server answering, replacing another build's.
// With --foreground it is the server, exiting 0 if one already runs.
func Serve(ctx context.Context, env Env, args []string) int {
	switch {
	case len(args) == 0:
		if err := ensureServer(ctx, env); err != nil {
			fmt.Fprintf(env.Stderr, "bosun serve: %v\n", err)
			return ExitFailure
		}
		return ExitOK
	case len(args) == 1 && args[0] == serveForeground:
		if err := runServer(ctx, env); err != nil {
			fmt.Fprintf(env.Stderr, "bosun serve: %v\n", err)
			return ExitFailure
		}
		return ExitOK
	}
	fmt.Fprintln(env.Stderr, "usage: bosun serve")
	return ExitUsage
}

// ensureServer leaves this build's server running, stopping another build's
// first since all share one socket. Ensures serialize, and failures are logged
// since the conf discards their output.
func ensureServer(ctx context.Context, env Env) (err error) {
	defer func() {
		if err != nil {
			logServeFailure(env, err)
		}
	}()
	if err := checkSocketPath(env.Paths.UploadSocket); err != nil {
		return err
	}
	answering := func() (bool, error) {
		got, err := pingServer(ctx, env.Paths.UploadSocket)
		return err == nil && got == buildID(env), nil
	}
	if ok, _ := answering(); ok {
		return nil
	}
	lock, err := waitForLock(ctx, env.Paths.UploadEnsureLock)
	if err != nil {
		return err
	}
	defer lock.Close() //nolint:errcheck // closing releases the lock
	if ok, _ := answering(); ok {
		return nil
	}
	if err := stopServer(ctx, env.Paths.UploadLock); err != nil {
		return err
	}
	if err := startServer(env); err != nil {
		return err
	}
	return waitFor(ctx, serverWait, answering, "the server to answer")
}

// checkSocketPath refuses a socket path too long to listen on or dial.
func checkSocketPath(path string) error {
	if len(path) > maxSocketPath {
		return fmt.Errorf("upload socket path too long (%d bytes, max %d): %s", len(path), maxSocketPath, path)
	}
	return nil
}

// waitForLock takes the lock at path, waiting up to ensureWait.
func waitForLock(ctx context.Context, path string) (lock *os.File, err error) {
	err = waitFor(ctx, ensureWait, func() (held bool, err error) {
		lock, held, err = paths.TryLock(path)
		return held, err
	}, "another bosun serve to finish")
	return lock, err
}

// stopServer signals the server whose pid the lock records and waits for the
// lock to free, killing one that ignores it. A free lock means none runs.
func stopServer(ctx context.Context, lockPath string) error {
	var pid int
	err := waitFor(ctx, serverWait, func() (bool, error) {
		free, err := lockFree(lockPath)
		if free || err != nil {
			return true, err
		}
		pid, err = lockHolder(lockPath)
		return pid != 0, err
	}, "the running server's pid")
	if err != nil || pid == 0 {
		return err
	}
	err = signalAndWait(ctx, lockPath, pid, syscall.SIGTERM)
	if !errors.Is(err, errGaveUp) {
		return err
	}
	if now, _ := lockHolder(lockPath); now != pid {
		return err
	}
	return signalAndWait(ctx, lockPath, pid, syscall.SIGKILL)
}

// lockHolder reads the lock holder's pid, zero until the starting server has
// written it, since until then the file may name another process.
func lockHolder(lockPath string) (int, error) {
	raw, err := os.ReadFile(lockPath)
	if err != nil {
		return 0, err
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || !isServerProcess(pid) {
		return 0, nil
	}
	return pid, nil
}

// signalAndWait sends sig to pid and waits up to serverWait for the lock to free.
func signalAndWait(ctx context.Context, lockPath string, pid int, sig syscall.Signal) error {
	if err := stopSignal(pid, sig); err != nil && !errors.Is(err, syscall.ESRCH) {
		return err
	}
	return waitFor(ctx, serverWait, func() (bool, error) { return lockFree(lockPath) }, "the old server to stop")
}

func lockFree(path string) (bool, error) {
	lock, held, err := paths.TryLock(path)
	if held {
		_ = lock.Close()
	}
	return held, err
}

// waitFor polls done every 50ms until it holds, fails, or limit passes. Only
// the last returns errGaveUp, naming what it waited for, since stopServer
// escalates on that error alone.
func waitFor(ctx context.Context, limit time.Duration, done func() (bool, error), what string) error {
	ok, err := xexec.PollUntil(ctx, limit, 50*time.Millisecond, done)
	if ok || err != nil {
		return err
	}
	return fmt.Errorf("%w for %s", errGaveUp, what)
}

// startServer runs the server detached in its own process group, logging to
// the upload log, so it outlives its starter.
func startServer(env Env) error {
	log, err := openUploadLog(env)
	if err != nil {
		return err
	}
	defer log.Close() //nolint:errcheck // best-effort log
	cmd := exec.Command(env.Self, serverArgv(env)...)
	cmd.Stdout, cmd.Stderr = log, log
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

// serverArgv carries this invocation's overrides so it serves the same tmux server.
func serverArgv(env Env) []string {
	return append(env.Overrides(), ServeCommand, serveForeground)
}

// logServeFailure appends err to the upload log, since tmux discards conf-time output.
func logServeFailure(env Env, err error) {
	log, openErr := openUploadLog(env)
	if openErr != nil {
		return
	}
	defer log.Close() //nolint:errcheck // best-effort log
	fmt.Fprintf(log, "%s bosun serve: %v\n", time.Now().Format(time.RFC3339), err)
}

func openUploadLog(env Env) (*os.File, error) {
	return os.OpenFile(env.Paths.UploadLog, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
}

// runServer holds the lock with its pid and serves on the socket until bosun's
// tmux server is gone or a signal arrives.
func runServer(ctx context.Context, env Env) error {
	if err := checkSocketPath(env.Paths.UploadSocket); err != nil {
		return err
	}
	lock, held, err := paths.TryLock(env.Paths.UploadLock)
	if err != nil || !held {
		return err
	}
	defer lock.Close() //nolint:errcheck // closing releases the lock
	if err := lock.Truncate(0); err != nil {
		return err
	}
	if _, err := lock.WriteAt([]byte(strconv.Itoa(os.Getpid())), 0); err != nil {
		return err
	}

	ln, err := listenPrivate(env.Paths.UploadSocket)
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(ctx, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	defer stop()
	srv := &http.Server{
		Handler:           upload.NewHandler(uploadTasks{env}, env.Tmux, buildID(env), env.Paths.UploadUsed, env.Cfg.UploadURLBase),
		ReadHeaderTimeout: 10 * time.Second,
	}
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ln) }()

	tick := time.NewTicker(serveTmuxCheck)
	defer tick.Stop()
	for alive := true; alive; {
		select {
		case err := <-served:
			return err
		case <-ctx.Done():
			alive = false
		case <-tick.C:
			alive = !env.Tmux.ServerGone(ctx)
		}
	}
	shutdown, cancel := context.WithTimeout(context.Background(), serverShutdown)
	defer cancel()
	return srv.Shutdown(shutdown)
}

// listenPrivate listens on an owner-only unix socket, replacing a stale one.
// The umask covers the window before any chmod.
func listenPrivate(path string) (net.Listener, error) {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	old := syscall.Umask(0o077)
	defer syscall.Umask(old)
	return net.Listen("unix", path)
}

// buildID hashes this binary (version, path, mtime) plus the tmux socket and
// config it serves, so any difference replaces the server. The unauthenticated
// ping answers with it, so it never shows the paths themselves.
func buildID(env Env) string {
	id := version.Version + " " + env.Self
	if info, err := os.Stat(env.Self); err == nil {
		id += " " + strconv.FormatInt(info.ModTime().UnixNano(), 10)
	}
	sum := sha256.Sum256([]byte(id + " socket=" + env.Tmux.Socket + " config=" + env.Paths.Config))
	return hex.EncodeToString(sum[:8])
}

type uploadTasks struct{ env Env }

// Lookup reads slug's task.json; an invalid name or missing file is not found.
func (t uploadTasks) Lookup(slug string) (upload.Task, bool, error) {
	f, dir, err := loadTask(t.env, slug)
	switch {
	case errors.Is(err, task.ErrInvalidSlug) || errors.Is(err, task.ErrTaskNotFound):
		return upload.Task{}, false, nil
	case err != nil:
		return upload.Task{}, false, err
	}
	return upload.Task{
		Slug:      slug,
		Name:      task.DisplayName(f, slug),
		Token:     f.UploadToken,
		Session:   task.SessionName(slug),
		UploadDir: task.UploadDir(dir),
	}, true, nil
}

func pingServer(ctx context.Context, socket string) (string, error) {
	client := &http.Client{
		Timeout: time.Second,
		Transport: &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		}},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://localhost"+upload.PingPath, nil)
	if err != nil {
		return "", err
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close() //nolint:errcheck // body unread
	return strings.TrimSpace(resp.Header.Get(upload.VersionHeader)), nil
}
