package task

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/petersng/bosun/internal/agent"
	"github.com/petersng/bosun/internal/config"
	"github.com/petersng/bosun/internal/events"
	"github.com/petersng/bosun/internal/notify"
	"github.com/petersng/bosun/internal/tmux"
	"github.com/petersng/bosun/internal/xexec"
)

// AgentAvailable resolves name and confirms its binary is on PATH before any launch.
// A nil lookPath means exec.LookPath. An unknown name is allowed, but its error
// points at a likely typo, since cmd then defaulted to the name.
func AgentAvailable(lookPath func(string) (string, error), cfg *config.Config, name string) (agent.Definition, error) {
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	def, err := agent.Resolve(name, cfg.Agents[name])
	if err != nil {
		return def, err
	}
	if _, err := lookPath(def.Cmd); err == nil {
		return def, nil
	}
	if !agent.Known(name, cfg) {
		return def, fmt.Errorf("%w: no preset or config block names agent %q, so its cmd defaulted to %q, which is not on PATH; configured agents: %s",
			ErrAgentUnavailable, name, def.Cmd, strings.Join(agent.Names(cfg), ", "))
	}
	return def, fmt.Errorf("%w: agent %q needs %q on PATH", ErrAgentUnavailable, name, def.Cmd)
}

// Launcher creates, stops, and restarts an agent's session on Bosun's private tmux server.
type Launcher struct {
	Tmux   tmux.Client
	Cfg    *config.Config
	Runner xexec.Runner // for Restart's own branch sync, ahead of relaunching
	Events *events.Writer
	Now    func() time.Time
	Self   string // path to the bosun binary

	// BellDir holds per-task bell markers; a restart clears its task's. Empty
	// leaves every marker alone.
	BellDir string

	// LookPath resolves an agent's binary. Nil means exec.LookPath.
	LookPath func(string) (string, error)

	// KillAfter is how long StopPane waits after SIGTERM before SIGKILL.
	// Zero means defaultKillAfter.
	KillAfter time.Duration

	// ConfigOverride and SocketOverride forward --config and --socket so
	// agent-exec does not silently resolve a different config.
	ConfigOverride string
	SocketOverride string
}

// agentExecArgv builds the tmux argv for a task's session, shared by Start and
// Restart. It never carries anything derived from the prompt.
func (l Launcher) agentExecArgv(slug string, resume bool) []string {
	argv := append([]string{l.Self}, OverrideArgs(l.ConfigOverride, l.SocketOverride)...)
	argv = append(argv, "agent-exec")
	if resume {
		argv = append(argv, ResumeFlag)
	}
	return append(argv, slug)
}

// requireSelf refuses a launch with no path to the bosun binary, which runs agent-exec.
func (l Launcher) requireSelf(slug string) error {
	if l.Self == "" {
		return fmt.Errorf("task %s: launcher has no path to the bosun binary", slug)
	}
	return nil
}

// ResumeFlag tells agent-exec to launch the agent's resume_args instead of its prompt.
const ResumeFlag = "--resume"

// OverrideArgs spells non-empty --config and --socket flags, so a bosun process
// started on the caller's behalf uses the same config and tmux server.
func OverrideArgs(config, socket string) []string {
	var args []string
	if config != "" {
		args = append(args, "--config", config)
	}
	if socket != "" {
		args = append(args, "--socket", socket)
	}
	return args
}

// anyOutput is DeliverPrompt's ready pattern for an agent that declares none.
var anyOutput = regexp.MustCompile(`\S`)

// sessionWidth and sessionHeight fix a generous pane size, so the preview crops
// rather than taking whichever client attaches first's size.
const (
	sessionWidth  = 200
	sessionHeight = 50
)

// Start creates the task's session in dir and types the prompt if the agent
// needs it. A failed delivery is logged, never fatal.
func (l Launcher) Start(ctx context.Context, f *File, dir string) error {
	if err := l.requireSelf(f.Slug); err != nil {
		return err
	}
	def, err := agent.Resolve(f.Agent, l.Cfg.Agents[f.Agent])
	if err != nil {
		return err
	}
	opts, err := l.agentPaneOptions(f, false)
	if err != nil {
		return err
	}
	pane, err := l.launchAgent(ctx, dir, opts, tmux.Pane{}, false)
	if err != nil {
		return err
	}
	l.Events.Log(events.Event{
		Event: events.AgentStarted, Slug: f.Slug,
		Agent: f.Agent, Session: SessionName(f.Slug),
	})
	l.deliverPromptLogged(ctx, pane, f, def)
	return nil
}

// agentPaneOptions describes the pane running f's agent in its primary worktree.
func (l Launcher) agentPaneOptions(f *File, resume bool) (tmux.NewSessionOptions, error) {
	dir, err := f.PrimaryWorktree()
	if err != nil {
		return tmux.NewSessionOptions{}, err
	}
	return tmux.NewSessionOptions{
		Name:  SessionName(f.Slug),
		Dir:   dir,
		Argv:  l.agentExecArgv(f.Slug, resume),
		Width: sessionWidth, Height: sessionHeight,
	}, nil
}

// launchAgent runs agent-exec over pane, or in a new session or window when
// either is gone. The environment travels in a file, since /proc exposes tmux's argv.
func (l Launcher) launchAgent(ctx context.Context, dir string, opts tmux.NewSessionOptions, pane tmux.Pane, hasSession bool) (string, error) {
	envFile, err := writeLaunchEnv(dir, os.Environ())
	if err != nil {
		return "", err
	}
	opts.Env = []string{LaunchEnvVar + "=" + envFile}
	target := pane.Target
	switch {
	case !hasSession:
		target, err = l.Tmux.NewSession(ctx, opts)
	case target == "":
		target, err = l.Tmux.NewWindow(ctx, opts)
	default:
		err = l.Tmux.RespawnPane(ctx, target, opts.Env, opts.Argv)
	}
	if err != nil {
		_ = os.Remove(envFile)
		return "", err
	}
	return target, nil
}

// deliverPromptLogged types f.Prompt when def needs it, logging a failure
// rather than returning it, since the prompt can be typed by hand.
func (l Launcher) deliverPromptLogged(ctx context.Context, pane string, f *File, def agent.Definition) {
	if f.Prompt == "" || def.PromptMode != config.PromptModeSendKeys {
		return
	}
	started := l.Now()
	err := l.DeliverPrompt(ctx, pane, f, def)
	waited := l.Now().Sub(started)
	if err != nil {
		l.Events.Log(events.Event{
			Event: events.PromptSendFailed, Slug: f.Slug,
			Agent: f.Agent, Waited: waited.String(),
		})
	}
}

// DeliverPrompt waits for the agent to draw its prompt in pane, or anything at
// all with no ready pattern, then types f.Prompt. A timeout still types it and
// returns an error to log: the wrong screen is recoverable, a lost prompt not.
func (l Launcher) DeliverPrompt(ctx context.Context, pane string, f *File, def agent.Definition) error {
	pattern := def.Ready
	if pattern == nil {
		pattern = anyOutput
	}
	waitErr := l.Tmux.WaitForPattern(ctx, pane, pattern, def.ReadyTimeout)
	if err := l.Tmux.SendKeys(ctx, pane, f.Prompt); err != nil {
		return err
	}
	if err := l.Tmux.SendEnter(ctx, pane); err != nil {
		return err
	}
	return waitErr
}

// StopPane signals only the agent's own pane, so remain-on-exit keeps the final
// screen, then stamps stopped_at on a fresh task.json read.
func (l Launcher) StopPane(ctx context.Context, slug, dir string, pane tmux.Pane) error {
	clearLaunchEnv(dir)
	if pane.Target == "" || pane.Dead {
		return nil
	}
	target := pane.Target

	if err := l.Tmux.SignalPane(ctx, target, syscall.SIGTERM); err != nil {
		return err
	}
	if l.Tmux.WaitPaneDead(ctx, target, l.killAfter()) != nil {
		_ = l.Tmux.SignalPane(ctx, target, syscall.SIGKILL)
	}

	now := l.Now().UTC()
	if _, err := Update(dir, func(f *File) {
		f.StoppedAt = &now
		// Keeps a later reconcile from logging this stop as a self-exit.
		f.ExitLogged = true
	}); err != nil {
		return err
	}
	l.Events.Log(events.Event{Event: events.AgentStopped, Slug: slug, Reason: "stopped"})
	return nil
}

// defaultKillAfter is how long StopPane waits after SIGTERM before SIGKILL.
const defaultKillAfter = 5 * time.Second

// killAfter is KillAfter, or defaultKillAfter when unset.
func (l Launcher) killAfter() time.Duration {
	if l.KillAfter <= 0 {
		return defaultKillAfter
	}
	return l.KillAfter
}

// Restart relaunches a task's agent, with non-empty newAgent or newPrompt
// overriding task.json; with neither and fresh unset it resumes when it can.
// Everything is validated first, since respawn-pane -k replaces the agent unguarded.
func (l Launcher) Restart(ctx context.Context, slug, dir, newAgent, newPrompt string, fresh bool) error {
	if err := l.requireSelf(slug); err != nil {
		return err
	}
	f, err := Read(dir)
	if err != nil {
		return err
	}
	// A restart means the user has dealt with whatever the bell rang about.
	if l.BellDir != "" {
		_ = notify.Seen(l.BellDir, slug)
	}
	// BOSUN_BRANCH comes from task.json, so sync a renamed branch now. Its
	// warnings do not fail the restart; the poll already reports drift.
	f, _ = SyncBranch(ctx, Deps{Runner: l.Runner}, dir, f)
	agentName := f.Agent
	if newAgent != "" {
		agentName = newAgent
	}
	def, err := AgentAvailable(l.LookPath, l.Cfg, agentName)
	if err != nil {
		return err
	}
	prompt := f.Prompt
	if newPrompt != "" {
		prompt = newPrompt
	}
	if _, _, err := agent.Argv(def, prompt); err != nil {
		return err
	}
	primary, err := f.PrimaryWorktree()
	if err != nil {
		return err
	}
	resume := !fresh && newAgent == "" && newPrompt == "" && def.CanResume(primary)
	opts, err := l.agentPaneOptions(f, resume)
	if err != nil {
		return err
	}
	pane, hasSession, err := l.Tmux.AgentPane(ctx, opts.Name)
	if err != nil {
		return err
	}
	// A leftover handoff file belongs to the agent being replaced.
	clearLaunchEnv(dir)

	l.Events.Log(events.Event{Event: events.AgentStopped, Slug: f.Slug, Reason: "replaced"})

	f, err = Update(dir, func(cur *File) {
		cur.Agent = agentName
		cur.Prompt = prompt
		cur.StoppedAt = nil
		cur.ExitLogged = false
	})
	if err != nil {
		return err
	}

	target, err := l.launchAgent(ctx, dir, opts, pane, hasSession)
	if err != nil {
		return err
	}
	if !resume {
		l.deliverPromptLogged(ctx, target, f, def)
	}
	return nil
}
