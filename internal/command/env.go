// Package command implements each CLI subcommand.
package command

import (
	"context"
	"io"
	"time"

	"github.com/petersng/bosun/internal/config"
	"github.com/petersng/bosun/internal/events"
	"github.com/petersng/bosun/internal/gh"
	"github.com/petersng/bosun/internal/paths"
	"github.com/petersng/bosun/internal/preview"
	"github.com/petersng/bosun/internal/prstatus"
	"github.com/petersng/bosun/internal/task"
	"github.com/petersng/bosun/internal/tmux"
	"github.com/petersng/bosun/internal/xexec"
)

// Exit codes, stable so scripts can branch on them.
const (
	ExitOK          = 0
	ExitFailure     = 1
	ExitUsage       = 2
	ExitConfig      = 3
	ExitNotFound    = 4
	ExitPrecondFail = 5
	ExitRefused     = 6
	ExitToolMissing = 7
)

// Env is everything a command needs, injected so tests need no filesystem,
// PATH or clock.
type Env struct {
	Paths    paths.Paths
	Cfg      *config.Config
	Diag     config.Diagnostics
	Stdout   io.Writer
	Stderr   io.Writer
	LookPath func(string) (string, error)
	Now      func() time.Time
	Runner   xexec.Runner

	// GHRunner runs gh and git push, on its own limiter bounded by gh.Timeout
	// rather than Runner's shorter git and tmux bound.
	GHRunner xexec.Runner

	// Events is the event log lifecycle commands write to. RunSetup runs repo
	// setup and may be nil where none runs.
	Events   *events.Writer
	RunSetup task.SetupRunner

	// NoColor is the global --no-color flag or a set NO_COLOR; see ColorEnabled.
	NoColor bool

	// StdoutTTY and StdinTTY record whether Stdout and Stdin are interactive
	// terminals, decided once when the Env is built.
	StdoutTTY bool
	StdinTTY  bool

	// Quiet is the global --quiet flag: it hides config warnings and doctor --fix's prompts.
	Quiet bool

	// Refresh is the global --refresh flag, bypassing the repo discovery cache.
	Refresh bool

	// Stdin is where a command reads interactive answers.
	Stdin io.Reader

	// ConfigOverride and SocketOverride are --config and --socket as typed, empty
	// when absent, so only an explicit override is forwarded.
	ConfigOverride string
	SocketOverride string

	// Self is this binary's resolved path, argv[0] of every bosun it starts.
	Self string

	// Tmux is bosun's private tmux server. Its zero value means none is configured.
	Tmux tmux.Client

	// TmuxVar is this process's $TMUX. attach and shell compare it with Tmux's
	// socket to avoid nesting a client inside its own server.
	TmuxVar string
}

// Deps builds the task.Deps every command hands to package task. Launch is
// wired only with a real Tmux client, so a zero Env stays inert.
func (e Env) Deps() task.Deps {
	d := task.Deps{
		Runner: e.Runner, Cfg: e.Cfg, Paths: e.Paths, Events: e.Events,
		Now: e.Now, LookPath: e.LookPath, RunSetup: e.RunSetup, Refresh: e.Refresh,
		HasSession: e.Tmux.HasSession,
	}
	if e.Tmux.Runner != nil {
		d.Launch = e.Launcher().Start
	}
	return d
}

// Overrides returns the typed --config and --socket flags, for a bosun process
// started on this one's behalf.
func (e Env) Overrides() []string {
	return task.OverrideArgs(e.ConfigOverride, e.SocketOverride)
}

// Launcher builds the task.Launcher shared by Stop, Restart, the dashboard and Create.
func (e Env) Launcher() task.Launcher {
	return task.Launcher{
		Tmux: e.Tmux, Cfg: e.Cfg, Runner: e.Runner, Events: e.Events, Now: e.Now, Self: e.Self,
		BellDir:        e.Paths.Bells,
		LookPath:       e.LookPath,
		ConfigOverride: e.ConfigOverride, SocketOverride: e.SocketOverride,
	}
}

// PreviewSource builds the preview.Source for the live preview and `bosun
// follow`. Relay is this binary's hidden preview-relay subcommand.
func (e Env) PreviewSource() preview.Source {
	return preview.Source{
		Tmux: e.Tmux, MaxFPS: e.Cfg.PreviewMaxFPS,
		Relay: []string{e.Self, preview.RelayCommand},
	}
}

// Panes adapts Tmux to task.Panes. A zero Tmux has no sessions, so no panes.
func (e Env) Panes() task.Panes {
	return livePanes{e.Tmux}
}

// PRStatusDeps builds prstatus.Load's deps. Fetch is nil when pr_status is off
// or gh is not on PATH.
func (e Env) PRStatusDeps() prstatus.Deps {
	d := prstatus.Deps{Git: e.Runner, Cache: e.Paths.Cache, Now: e.Now, Interval: time.Duration(e.Cfg.PRInterval)}
	if e.Cfg.PRStatus {
		if _, err := e.LookPath("gh"); err == nil {
			d.Fetch = gh.Client{Runner: e.GHRunner}.PRStatus
		}
	}
	return d
}

// livePanes adapts tmux.Client to task.Panes.
type livePanes struct{ tmux tmux.Client }

// Snapshot passes through, since task.PaneInfo is tmux.Pane.
func (p livePanes) Snapshot(ctx context.Context) (map[string]task.PaneInfo, error) {
	return p.tmux.Panes(ctx)
}

func (p livePanes) Screens(ctx context.Context, targets []string) (map[string][]string, error) {
	return p.tmux.CaptureMany(ctx, targets)
}
