package tmux

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/petersng/bosun/internal/xexec"
)

// NewSessionOptions configures NewSession. A zero Width or Height keeps tmux's default size.
type NewSessionOptions struct {
	Name, Dir     string
	Env           []string
	Argv          []string
	Width, Height int
}

// NewSession creates a detached session running argv, records its pane as the agent
// pane, and returns its id. argv goes as separate arguments, so no shell sees a prompt.
func (c Client) NewSession(ctx context.Context, o NewSessionOptions) (string, error) {
	args := []string{"new-session", "-d", "-P", "-F", "#{pane_id}", "-s", o.Name, "-c", o.Dir}
	if o.Width > 0 && o.Height > 0 {
		args = append(args, "-x", strconv.Itoa(o.Width), "-y", strconv.Itoa(o.Height))
	}
	return c.spawnAgent(ctx, args, o)
}

// NewWindow opens a window running argv in session o.Name, records it as the agent
// pane, and returns its id. Width and Height are ignored.
func (c Client) NewWindow(ctx context.Context, o NewSessionOptions) (string, error) {
	args := []string{"new-window", "-P", "-F", "#{pane_id}", "-t", sessionPaneTarget(o.Name), "-c", o.Dir}
	return c.spawnAgent(ctx, args, o)
}

// spawnAgent runs a pane-creating command that prints the pane id, then records that
// pane as its session's agent.
func (c Client) spawnAgent(ctx context.Context, args []string, o NewSessionOptions) (string, error) {
	out, err := c.run(ctx, withCommand(args, o.Env, o.Argv)...)
	if err != nil {
		return "", err
	}
	pane := strings.TrimSpace(string(out))
	if _, err := c.run(ctx, "set-option", "-t", pane, agentPaneOption, pane); err != nil {
		return "", fmt.Errorf("recording %s as the agent pane: %w", pane, err)
	}
	return pane, nil
}

// withCommand appends one -e per env entry, then argv after --, so tmux execs argv directly.
func withCommand(args, env, argv []string) []string {
	for _, kv := range env {
		args = append(args, "-e", kv)
	}
	return append(append(args, "--"), argv...)
}

// SendKeys types text literally: without -l tmux reads "Enter" as a key name, and
// without -- a leading "-" is read as a flag.
func (c Client) SendKeys(ctx context.Context, target, literal string) error {
	_, err := c.run(ctx, "send-keys", "-t", target, "-l", "--", literal)
	return err
}

// SendEnter submits separately from SendKeys, so a raw-mode reader does not submit a
// multi-line prompt at its first newline.
func (c Client) SendEnter(ctx context.Context, target string) error {
	_, err := c.run(ctx, "send-keys", "-t", target, "Enter")
	return err
}

// RespawnPane replaces target's process with argv, adding env. -k replaces a live
// process too; a caller that must not interrupt one checks PaneStatus first.
func (c Client) RespawnPane(ctx context.Context, target string, env, argv []string) error {
	_, err := c.run(ctx, withCommand([]string{"respawn-pane", "-k", "-t", target}, env, argv)...)
	return err
}

// PaneStatus reads target's process id and whether it has exited.
func (c Client) PaneStatus(ctx context.Context, target string) (pid int, dead bool, err error) {
	f, err := c.display(ctx, target, "#{pane_pid}", "#{pane_dead}")
	if err != nil {
		return 0, false, err
	}
	pid, err = atoiField("pane_pid", f[0])
	if err != nil {
		return 0, false, err
	}
	return pid, f[1] == "1", nil
}

// PaneWidth reads target's current width in columns.
func (c Client) PaneWidth(ctx context.Context, target string) (int, error) {
	f, err := c.display(ctx, target, "#{pane_width}")
	if err != nil {
		return 0, err
	}
	return atoiField("pane_width", f[0])
}

// PaneCursor reads target's cursor position and alternate screen state in one call,
// so the preview can seed an emulator at the pane's actual state.
func (c Client) PaneCursor(ctx context.Context, target string) (x, y int, altScreen bool, err error) {
	f, err := c.display(ctx, target, "#{cursor_x}", "#{cursor_y}", "#{alternate_on}")
	if err != nil {
		return 0, 0, false, err
	}
	if x, err = atoiField("cursor_x", f[0]); err != nil {
		return 0, 0, false, err
	}
	if y, err = atoiField("cursor_y", f[1]); err != nil {
		return 0, 0, false, err
	}
	return x, y, f[2] == "1", nil
}

// atoiField parses s, the value display read for the format named name.
func atoiField(name, s string) (int, error) {
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0, fmt.Errorf("parsing %s %q: %w", name, s, err)
	}
	return n, nil
}

// display reads formats for target in one display-message call, split by paneFieldSep.
// tmux prints an empty line for a gone pane, so the pane id is read alongside.
func (c Client) display(ctx context.Context, target string, formats ...string) ([]string, error) {
	out, err := c.run(ctx, "display-message", "-p", "-t", target,
		strings.Join(append([]string{"#{pane_id}"}, formats...), paneFieldSep))
	if err != nil {
		return nil, err
	}
	f := strings.Split(strings.TrimSpace(string(out)), paneFieldSep)
	if len(f) != len(formats)+1 {
		return nil, fmt.Errorf("unexpected display-message output %q", out)
	}
	if f[0] == "" {
		return nil, fmt.Errorf("can't find pane: %s", target)
	}
	return f[1:], nil
}

// SignalPane signals the process group of target's pane, reaching an agent under a
// wrapper. A dead pane is skipped, since its pid may have been reused.
func (c Client) SignalPane(ctx context.Context, target string, sig syscall.Signal) error {
	pid, dead, err := c.PaneStatus(ctx, target)
	if err != nil {
		return err
	}
	if dead {
		return nil
	}
	pgid, err := syscall.Getpgid(pid)
	switch {
	case errors.Is(err, syscall.ESRCH):
		return nil
	case err != nil:
		return fmt.Errorf("reading the process group of pid %d: %w", pid, err)
	case pgid != pid:
		return fmt.Errorf("refusing to signal pid %d: it no longer leads a pane's process group", pid)
	}
	return syscall.Kill(-pgid, sig)
}

// PipePane streams a pane's output to command. No -o: with it a second call closes
// the existing pipe instead of replacing it.
func (c Client) PipePane(ctx context.Context, target, command string) error {
	_, err := c.run(ctx, "pipe-pane", "-t", target, command)
	return err
}

// StopPipe closes any pipe on a pane.
func (c Client) StopPipe(ctx context.Context, target string) error {
	_, err := c.run(ctx, "pipe-pane", "-t", target)
	return err
}

// defaultPollInterval is used when Client.PollInterval is zero.
const defaultPollInterval = 150 * time.Millisecond

// pollUntil is xexec.PollUntil at c.PollInterval, or defaultPollInterval when unset.
func (c Client) pollUntil(ctx context.Context, timeout time.Duration, check func() (bool, error)) (bool, error) {
	interval := c.PollInterval
	if interval <= 0 {
		interval = defaultPollInterval
	}
	return xexec.PollUntil(ctx, timeout, interval, check)
}

// WaitForPattern polls the visible screen until re matches or timeout, since typing a
// prompt before the agent draws its own loses the input.
func (c Client) WaitForPattern(ctx context.Context, target string, re *regexp.Regexp, timeout time.Duration) error {
	matched, err := c.pollUntil(ctx, timeout, func() (bool, error) {
		lines, err := c.Capture(ctx, target, false)
		if err != nil {
			return false, err
		}
		return slices.ContainsFunc(lines, re.MatchString), nil
	})
	if err != nil || matched {
		return err
	}
	return fmt.Errorf("%w: %s did not appear within %s", ErrNotReady, re, timeout)
}

// WaitPaneDead polls target until its process exits, else ErrPaneAlive. A failed read
// is no proof of life, so it only waits again.
func (c Client) WaitPaneDead(ctx context.Context, target string, within time.Duration) error {
	dead, err := c.pollUntil(ctx, within, func() (bool, error) {
		_, dead, err := c.PaneStatus(ctx, target)
		return err == nil && dead, nil
	})
	if err != nil || dead {
		return err
	}
	return fmt.Errorf("%w: %s was still running after %s", ErrPaneAlive, target, within)
}

// TypeLiteral types text into session's current pane without pressing Enter.
// ok is false, with no error, when the session or the server is gone.
func (c Client) TypeLiteral(ctx context.Context, session, text string) (ok bool, err error) {
	return sessionPresent(c.SendKeys(ctx, sessionPaneTarget(session), text))
}

// PasteText pastes text into session's current pane without pressing Enter, as one
// bracketed paste when the pane's program asked for them, so no character of it
// can answer a single-key prompt. A gone session reads as in TypeLiteral.
func (c Client) PasteText(ctx context.Context, session, text string) (ok bool, err error) {
	buffer := "bosun-paste-" + rand.Text()
	_, err = c.run(ctx, "set-buffer", "-b", buffer, "--", chainArg(text),
		";", "paste-buffer", "-p", "-d", "-b", buffer, "-t", sessionPaneTarget(session))
	if ok, err = sessionPresent(err); !ok {
		_, _ = c.run(ctx, "delete-buffer", "-b", buffer)
	}
	return ok, err
}

// chainArg keeps arg whole in a command chain, where tmux reads a trailing ";"
// as a separator and a trailing "\;" as a literal ";".
func chainArg(arg string) string {
	if before, ok := strings.CutSuffix(arg, ";"); ok {
		return before + `\;`
	}
	return arg
}

// PressEnter submits session's current pane, reporting a gone session like TypeLiteral.
func (c Client) PressEnter(ctx context.Context, session string) (ok bool, err error) {
	return sessionPresent(c.SendEnter(ctx, sessionPaneTarget(session)))
}
