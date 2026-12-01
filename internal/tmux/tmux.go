// Package tmux is Bosun's client for its own private tmux server: pane
// snapshots, screen captures, and session lifecycle on one socket.
package tmux

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/petersng/bosun/internal/paths"
	"github.com/petersng/bosun/internal/xexec"
)

// ErrNotReady reports that a pattern did not appear on a pane before the wait timed out.
var ErrNotReady = errors.New("pattern did not appear before the timeout")

// ErrPaneAlive reports that a pane's process outlived a wait for its exit.
var ErrPaneAlive = errors.New("pane did not exit before the timeout")

// Client runs tmux on one private socket. ConfPath goes via -f on every call, since
// any call may start the server; a running server needs source-file to see changes.
type Client struct {
	Socket   string
	ConfPath string
	// Runner runs tmux. A zero Client has none: its session queries (Panes,
	// AgentPane, HasSession, KillSession, Clients, Announce) read as no sessions,
	// while every other call fails and ServerGone stays false.
	Runner xexec.Runner
	// PollInterval is how often WaitForPattern and WaitPaneDead re-read the pane.
	// Zero means 150ms; a short timeout wants a shorter interval to get several looks.
	PollInterval time.Duration
}

// Pane is a session's agent pane from one list-panes line. Target is its pane id,
// never reused while the server runs, and empty when the recorded agent pane is gone.
type Pane struct {
	Session, Target string
	Dead            bool
	DeadStatus      int
	Activity        time.Time
	Width, Height   int
	PID             int
	// Title is what the pane's program last set as its terminal title, with
	// any paneFieldSep swapped for titleSepStandIn.
	Title string
}

// agentPaneOption is the session option recording the agent pane, so a pane the
// user splits beside it is never mistaken for it.
const agentPaneOption = "@bosun_pane"

// paneFieldSep separates format fields. Not a tab: under the C locale -F turns a tab
// into an underscore. A session name may hold a pipe, so lines split from the right.
const paneFieldSep = "|"

// titleSepStandIn replaces paneFieldSep inside a pane title, which a program
// may set to anything, so the title cannot shift the fields beside it.
const titleSepStandIn = "¦"

// paneFields are one list-panes line: the pane's state plus its session's recorded agent pane.
var paneFields = []string{
	"#{session_name}", "#{pane_id}", "#{pane_dead}", "#{pane_dead_status}", "#{window_activity}",
	"#{pane_width}", "#{pane_height}", "#{pane_pid}", "#{" + agentPaneOption + "}",
	"#{s/[" + paneFieldSep + "]/" + titleSepStandIn + "/:pane_title}",
}

var paneFormat = strings.Join(paneFields, paneFieldSep)

// HasServer reports whether a server listens on this client's socket. Only a genuine
// tmux exit counts; any other failure, such as tmux missing, answers false.
func (c Client) HasServer(ctx context.Context) bool {
	_, err := c.run(ctx, "list-sessions")
	if err == nil {
		return true
	}
	if _, exited := xexec.ExitCode(err); !exited {
		return false
	}
	return !isNoServer(err)
}

// IsInside reports whether tmuxVar, a process's $TMUX, names this client's server,
// where attaching would nest. An empty tmuxVar or no server answers false.
func (c Client) IsInside(ctx context.Context, tmuxVar string) bool {
	socketPath, ok := tmuxVarSocket(tmuxVar)
	if !ok {
		return false
	}
	out, err := c.run(ctx, "display-message", "-p", "#{socket_path}")
	return err == nil && strings.TrimSpace(string(out)) == socketPath
}

// tmuxVarSocket cuts the socket path off a "<socket path>,<server pid>,<session id>"
// $TMUX value, from the right since the path may hold a comma.
func tmuxVarSocket(tmuxVar string) (string, bool) {
	pidStart := strings.LastIndex(tmuxVar, ",")
	if pidStart < 0 {
		return "", false
	}
	pathEnd := strings.LastIndex(tmuxVar[:pidStart], ",")
	if pathEnd <= 0 {
		return "", false
	}
	return tmuxVar[:pathEnd], true
}

// Panes returns every session's agent pane by session name. No server reads as none;
// any other failure is returned, since an empty answer would claim every task exited.
func (c Client) Panes(ctx context.Context) (map[string]Pane, error) {
	out, err := c.run(ctx, "list-panes", "-a", "-F", paneFormat)
	if err != nil {
		if noSessions(err) {
			return map[string]Pane{}, nil
		}
		return nil, err
	}
	return agentPanes(out)
}

// AgentPane returns session's agent pane, false when the session does not exist. A lost
// pane yields an empty Target, which no caller may replace with another pane.
func (c Client) AgentPane(ctx context.Context, session string) (Pane, bool, error) {
	out, err := c.run(ctx, "list-panes", "-s", "-t", sessionPaneTarget(session), "-F", paneFormat)
	switch {
	case noSessions(err) || isNoSuchSession(err):
		return Pane{}, false, nil
	case err != nil:
		return Pane{}, false, err
	}
	panes, err := agentPanes(out)
	if err != nil {
		return Pane{}, false, err
	}
	p, ok := panes[session]
	return p, ok, nil
}

// agentPanes keeps each session's recorded agentPaneOption pane, or its oldest pane
// when nothing is recorded.
func agentPanes(out []byte) (map[string]Pane, error) {
	panes := map[string]Pane{}
	unreadable := false
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if line == "" {
			continue
		}
		f, ok := splitPaneLine(line)
		if !ok {
			unreadable = true
			continue
		}
		activity, _ := strconv.ParseInt(f[4], 10, 64)
		w, _ := strconv.Atoi(f[5])
		h, _ := strconv.Atoi(f[6])
		pid, _ := strconv.Atoi(f[7])
		deadStatus, _ := strconv.Atoi(f[3])
		p := Pane{
			Session: f[0], Target: f[1],
			Dead: f[2] == "1", DeadStatus: deadStatus,
			Activity: time.Unix(activity, 0),
			Width:    w, Height: h, PID: pid,
			Title: f[9],
		}
		kept, seen := panes[p.Session]
		switch recorded := f[8]; {
		case recorded == p.Target:
			panes[p.Session] = p
		case recorded != "":
			if !seen {
				panes[p.Session] = Pane{Session: p.Session}
			}
		case !seen || paneNumber(p.Target) < paneNumber(kept.Target):
			panes[p.Session] = p
		}
	}
	// An unreadable line is from a session bosun did not create. No readable line at
	// all means an unparseable format, which must not read as every task having exited.
	if unreadable && len(panes) == 0 {
		return nil, fmt.Errorf("unexpected list-panes output %q, want %d fields separated by %q", out, len(paneFields), paneFieldSep)
	}
	return panes, nil
}

// splitPaneLine cuts one list-panes line into paneFields from the right, since only
// the leading session name can hold paneFieldSep. An empty name makes it unreadable.
func splitPaneLine(line string) ([]string, bool) {
	n := len(paneFields)
	fields := make([]string, n)
	for i := n - 1; i > 0; i-- {
		cut := strings.LastIndex(line, paneFieldSep)
		if cut < 0 {
			return nil, false
		}
		fields[i], line = line[cut+len(paneFieldSep):], line[:cut]
	}
	fields[0] = line
	return fields, line != ""
}

// paneNumber orders pane ids by creation: tmux numbers them "%N" upward.
func paneNumber(id string) int {
	n, _ := strconv.Atoi(strings.TrimPrefix(id, "%"))
	return n
}

// SessionPrefix starts every bosun session name. It lives here because the generated
// conf matches session names and this package cannot import task.
const SessionPrefix = "bosun/"

// ShellSuffix turns a task's session name into its shell session's. A slug never holds a slash.
const ShellSuffix = "/shell"

// SessionTarget is name as an exact-match target. A bare name prefix-matches, so
// "bosun/api" would reach "bosun/api-v2".
func SessionTarget(name string) string { return "=" + name }

// sessionPaneTarget addresses name's current pane exactly: a window or pane -t reads a
// bare "=name" as a window, and only the trailing colon pins the session.
func sessionPaneTarget(name string) string { return SessionTarget(name) + ":" }

// HasSession reports whether name is a live session. A missing session or server is
// false with no error.
func (c Client) HasSession(ctx context.Context, name string) (bool, error) {
	_, err := c.run(ctx, "has-session", "-t", SessionTarget(name))
	return sessionPresent(err)
}

// sessionPresent reads a command's err as whether its session exists: a missing
// session or server is ok false with no error.
func sessionPresent(err error) (ok bool, _ error) {
	switch {
	case err == nil:
		return true, nil
	case noSessions(err) || isNoSuchSession(err):
		return false, nil
	default:
		return false, err
	}
}

// Capture returns target's visible screen, one string per line. Never -J, which
// breaks column geometry; tmux strips trailing spaces, so no pattern may need one.
func (c Client) Capture(ctx context.Context, target string, withEscapes bool) ([]string, error) {
	args := []string{"capture-pane", "-p", "-t", target}
	if withEscapes {
		args = append(args, "-e")
	}
	out, err := c.run(ctx, args...)
	if err != nil {
		return nil, err
	}
	return strings.Split(strings.TrimSuffix(string(out), "\n"), "\n"), nil
}

// KillSession kills name. A missing server or session is success.
func (c Client) KillSession(ctx context.Context, name string) error {
	_, err := c.run(ctx, "kill-session", "-t", SessionTarget(name))
	_, err = sessionPresent(err)
	return err
}

// errEmptyTarget refuses an empty -t, which tmux resolves to its most recent pane,
// possibly another task's.
var errEmptyTarget = errors.New("tmux: refusing an empty -t target")

// ErrInvalidSocket is a socket name this package refuses to put in a tmux -L.
var ErrInvalidSocket = errors.New("invalid tmux socket name")

// socketNamePattern is a plain socket name: wider than a slug since sockets are named
// by hand. A bare "." or ".." is left to paths.ValidateComponent.
var socketNamePattern = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// ValidateSocket rejects a socket that is not a plain name: -L resolves inside
// /tmp/tmux-$UID/, so a separator or dot entry would escape it.
func ValidateSocket(name string) error {
	if err := paths.ValidateComponent(name); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidSocket, err)
	}
	if !socketNamePattern.MatchString(name) {
		return fmt.Errorf("%w: %q is not a plain name of letters, digits, dot, dash, or underscore", ErrInvalidSocket, name)
	}
	return nil
}

// errNoRunner is a zero Client's error. Only noSessions counts it as absent.
var errNoRunner = errors.New("tmux client has no Runner")

// run invokes tmux on Bosun's private socket.
func (c Client) run(ctx context.Context, args ...string) ([]byte, error) {
	if c.Runner == nil {
		return nil, errNoRunner
	}
	if err := ValidateSocket(c.Socket); err != nil {
		return nil, err
	}
	for i, a := range args {
		if a == "-t" && i+1 < len(args) && args[i+1] == "" {
			return nil, errEmptyTarget
		}
	}
	full := append([]string{"-L", c.Socket, "-f", c.ConfPath}, args...)
	return c.Runner(ctx, "", "tmux", full...)
}

// isNoServer reports whether err is tmux saying nothing runs on this socket, which
// tmux phrases three ways.
func isNoServer(err error) bool {
	return xexec.StderrContains(err, "no server running", "server exited unexpectedly") ||
		xexec.StderrContains(err, "error connecting to") && xexec.StderrContains(err, "No such file or directory")
}

// noSessions reports whether err means there are no sessions to see: no server, or
// a zero Client with no Runner.
func noSessions(err error) bool {
	return errors.Is(err, errNoRunner) || isNoServer(err)
}

// isNoSuchSession reports whether err is a missing session rather than a missing server.
func isNoSuchSession(err error) bool {
	return xexec.StderrContains(err, "can't find session")
}

// TargetFromVar is the session id in tmuxVar, a process's $TMUX, as a target like "$3".
// It is all a popup command knows about where it was opened.
func TargetFromVar(tmuxVar string) (string, bool) {
	if _, ok := tmuxVarSocket(tmuxVar); !ok {
		return "", false
	}
	id := tmuxVar[strings.LastIndex(tmuxVar, ",")+1:]
	if id == "" {
		return "", false
	}
	return "$" + id, true
}

// SessionName is target's session name, for a caller holding a session id.
func (c Client) SessionName(ctx context.Context, target string) (string, error) {
	out, err := c.display(ctx, target, "#{session_name}")
	if err != nil {
		return "", err
	}
	return out[0], nil
}

// ClientInfo is one attached client: its terminal and the session it shows.
// Notification rings TTY directly, reaching a user attached to another session.
type ClientInfo struct {
	TTY     string
	Session string
}

// clientFormat is one list-clients line. TTY comes first and holds no separator, so
// the line splits once from the left and a session name may hold one.
var clientFormat = strings.Join([]string{"#{client_tty}", "#{client_session}"}, paneFieldSep)

// Clients returns every attached client. No server means nobody attached, not an error.
func (c Client) Clients(ctx context.Context) ([]ClientInfo, error) {
	out, err := c.run(ctx, "list-clients", "-F", clientFormat)
	if err != nil {
		if noSessions(err) {
			return nil, nil
		}
		return nil, err
	}
	var clients []ClientInfo
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		tty, session, ok := strings.Cut(line, paneFieldSep)
		if !ok || tty == "" {
			continue
		}
		clients = append(clients, ClientInfo{TTY: tty, Session: session})
	}
	return clients, nil
}

// announceMillis keeps an announcement up long enough to notice while typing.
const announceMillis = "5000"

// Announce shows msg on the status line of every client attached to session.
// Nobody attached is not an error.
func (c Client) Announce(ctx context.Context, session, msg string) error {
	clients, err := c.Clients(ctx)
	if err != nil {
		return err
	}
	msg = Escape(msg)
	var errs []error
	for _, cl := range clients {
		if cl.Session != session {
			continue
		}
		if _, err := c.run(ctx, "display-message", "-c", cl.TTY, "-d", announceMillis, msg); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// CopyToClipboard sets tmux's buffer and, through -w, the terminal clipboard via OSC 52.
func (c Client) CopyToClipboard(ctx context.Context, text string) error {
	_, err := c.run(ctx, "set-buffer", "-w", "--", text)
	return err
}

// ServerGone reports whether tmux positively says no server runs on this socket.
// A timeout or any other failure answers false.
func (c Client) ServerGone(ctx context.Context) bool {
	_, err := c.run(ctx, "list-sessions")
	return isNoServer(err)
}
