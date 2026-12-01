// Command bosun manages coding agents running in git worktrees.
package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/petersng/bosun/internal/agent"
	"github.com/petersng/bosun/internal/command"
	"github.com/petersng/bosun/internal/config"
	"github.com/petersng/bosun/internal/events"
	"github.com/petersng/bosun/internal/gh"
	"github.com/petersng/bosun/internal/notify"
	"github.com/petersng/bosun/internal/paths"
	"github.com/petersng/bosun/internal/preview"
	"github.com/petersng/bosun/internal/prstatus"
	"github.com/petersng/bosun/internal/task"
	"github.com/petersng/bosun/internal/tmux"
	"github.com/petersng/bosun/internal/topic"
	"github.com/petersng/bosun/internal/tui"
	"github.com/petersng/bosun/internal/version"
	"github.com/petersng/bosun/internal/xexec"
)

// eventLogMaxBytes bounds events.jsonl before it rotates.
const eventLogMaxBytes = 8 << 20

// Concurrency limits, separate so slow gh and topic-check calls never hold the
// slots git and tmux polls and preview opens need.
const (
	gitTmuxConcurrency = 8
	ghConcurrency      = 4
	topicConcurrency   = 2
)

// gitTmuxTimeout bounds every git and tmux call; a var so tests can shorten it.
var gitTmuxTimeout = 10 * time.Second

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// commandSpec describes one CLI subcommand and how run dispatches it.
type commandSpec struct {
	name    string
	aliases []string
	hidden  bool // dispatched, but never suggested or listed
	tmux    bool
	// hangup ignores SIGHUP for the command's duration. The disposition is
	// process-wide and survives fork and exec, so setup's children survive too.
	hangup bool
	// discardStderr drops stderr, since tmux shows a status job's, hook's or run-shell's output.
	discardStderr bool
	// holdFailure keeps a popup or tool window open on failure until enter.
	holdFailure bool
	// ignoreConfigErrors runs the handler with a broken config, skipping tmux and hangup.
	ignoreConfigErrors bool
	handler            func(ctx context.Context, env command.Env, args []string) int
}

// commandSpecs sets hangup on lifecycle mutations; agent-exec is out, since its
// agent must die with its pane. Hidden commands are reached from tmux.
var commandSpecs = []commandSpec{
	{name: "doctor", ignoreConfigErrors: true, handler: command.Doctor},
	{name: "agents", handler: command.Agents},
	{name: "ls", tmux: true, handler: command.List},
	{name: "path", handler: command.Path},
	{name: "diff", handler: command.Diff},
	{name: "new", tmux: true, hangup: true, handler: runNew},
	{name: "rm", aliases: []string{"kill"}, tmux: true, hangup: true, handler: command.Remove},
	{name: "attach", tmux: true, handler: command.Attach},
	{name: "shell", tmux: true, handler: command.Shell},
	{name: "stop", tmux: true, hangup: true, handler: command.Stop},
	{name: "restart", tmux: true, hangup: true, handler: command.Restart},
	{name: "follow", tmux: true, handler: runFollow},
	{name: "setup", tmux: true, hangup: true, handler: command.Setup},
	{name: "log", handler: command.Log},
	{name: "pr", handler: command.PR},
	{name: "agent-exec", hidden: true, handler: command.AgentExec},
	{name: command.StatusLineCommand, hidden: true, discardStderr: true, handler: command.StatusLine},
	{name: command.PRRecordCommand, hidden: true, handler: command.PRRecord},
	{name: command.PRLinkCommand, hidden: true, handler: runBranches},
	{name: command.RenameCommand, hidden: true, handler: command.Rename},
	{name: command.FilesCommand, hidden: true, holdFailure: true, handler: runFiles},
	{name: command.LazygitCommand, hidden: true, holdFailure: true, handler: command.Lazygit},
	{name: command.UploadLinkCommand, hidden: true, holdFailure: true, handler: command.UploadLink},
	{name: command.ActionsCommand, hidden: true, holdFailure: true, handler: runActions},
	{name: command.SessionHelpCommand, hidden: true, holdFailure: true, handler: command.SessionHelp},
	{name: command.FlagCommand, hidden: true, handler: command.Flag},
	{name: command.PRRefreshCommand, hidden: true, handler: command.PRRefresh},
	// Like every command tmux runs itself, these take no tmux flag: preparing the
	// conf again could re-source it from inside tmux.
	{name: command.ServeCommand, hidden: true, discardStderr: true, handler: command.Serve},
	{name: notify.Command, hidden: true, discardStderr: true, handler: command.Notify},
}

// dashboardSpec is the no-argument entry point. It catches SIGHUP rather than
// ignoring it, so in-process mutations finish and it then quits (tui/hangup.go).
var dashboardSpec = commandSpec{
	name:    "dashboard",
	tmux:    true,
	handler: func(_ context.Context, env command.Env, _ []string) int { return runDashboard(env) },
}

var commandLookup = buildCommandLookup(commandSpecs)

func buildCommandLookup(specs []commandSpec) map[string]commandSpec {
	m := make(map[string]commandSpec, len(specs)*2)
	for _, s := range specs {
		m[s.name] = s
		for _, alias := range s.aliases {
			m[alias] = s
		}
	}
	return m
}

// run dispatches a command and returns the process exit code. Global flags are
// recognized on either side of the subcommand.
func run(args []string, stdout, stderr io.Writer) int {
	gf, args, flagErr := extractGlobalFlags(globalFlags{}, args, true)
	if flagErr != "" {
		fmt.Fprint(stderr, flagErr)
		return command.ExitUsage
	}

	if len(args) == 0 {
		if gf.json {
			// The dashboard has no JSON form, so --json alone means no command was typed.
			fmt.Fprint(stderr, "bosun: --json needs a command, try: bosun ls --json\n")
			return command.ExitUsage
		}
		return runConfigCommand(dashboardSpec, nil, gf, stdout, stderr)
	}
	switch args[0] {
	case "--version", "version":
		fmt.Fprintln(stdout, version.Version)
		return command.ExitOK
	case "-h", "--help", "help":
		fmt.Fprintln(stdout, usage)
		return command.ExitOK
	case preview.RelayCommand:
		// Loads no config, so a config error cannot cut an open preview off its pane.
		return runRelay(args[1:], stderr)
	}

	spec, ok := commandLookup[args[0]]
	if !ok {
		fmt.Fprintf(stderr, "bosun: unknown command %q\n\n%s\n", args[0], usage)
		return command.ExitUsage
	}
	if args[0] == command.PRRecordCommand && len(args) == 1 {
		return runPRRecordHook(spec, gf, os.Stdin)
	}
	// The act key's screenless try runs from if-shell, where a failure only
	// means "open the popup", so nothing may print or wait.
	direct := slices.Contains(args[1:], tmux.ActionsDirectFlag)
	// A fitted popup's open step runs from run-shell, which has no keyboard to wait on.
	opening := len(args) > 1 && args[1] == tmux.PopupOpenFlag
	if spec.discardStderr || direct {
		stderr = io.Discard
	}
	code := runConfigCommand(spec, args[1:], gf, stdout, stderr)
	if spec.holdFailure && !direct && !opening {
		return holdFailure(code, os.Getenv("TMUX"), os.Stdin, stderr)
	}
	return code
}

// runPRRecordHook runs pr-record as a Claude Code hook. Most Bash calls are not
// a `gh pr create`, so those return before any config work. The rest run with
// config errors ignored, output dropped and the exit forced to 0, since a hook
// that prints or fails disturbs the agent.
func runPRRecordHook(spec commandSpec, gf globalFlags, stdin io.Reader) int {
	input, ok := command.HookInput(stdin)
	if !ok {
		return command.ExitOK
	}
	spec.ignoreConfigErrors = true
	handler := spec.handler
	spec.handler = func(ctx context.Context, env command.Env, args []string) int {
		env.Stdin = bytes.NewReader(input)
		return handler(ctx, env, args)
	}
	runConfigCommand(spec, nil, gf, io.Discard, io.Discard)
	return command.ExitOK
}

// holdFailure keeps a tool window's or popup's failure on screen until enter,
// since tmux closes it the moment its command exits.
func holdFailure(code int, tmuxVar string, stdin io.Reader, stderr io.Writer) int {
	if code != command.ExitOK && tmuxVar != "" {
		command.PromptClose(stderr, stdin)
	}
	return code
}

// runRelay copies the pane's pipe-pane output from stdin into a preview fifo.
func runRelay(args []string, stderr io.Writer) int {
	if len(args) != 1 {
		fmt.Fprintf(stderr, "usage: bosun %s <fifo>\n", preview.RelayCommand)
		return command.ExitUsage
	}
	if err := preview.Relay(os.Stdin, args[0]); err != nil {
		fmt.Fprintf(stderr, "bosun %s: %v\n", preview.RelayCommand, err)
		return command.ExitFailure
	}
	return command.ExitOK
}

// globalFlagSpec describes one global flag. Extraction reads this one table on
// both sides of the subcommand, so the two cannot drift.
type globalFlagSpec struct {
	name      string
	takesArg  bool
	valueNoun string // e.g. "path"
}

var globalFlagSpecs = []globalFlagSpec{
	{"--config", true, "path"},
	{"--json", false, ""},
	{"--no-color", false, ""},
	{"--quiet", false, ""},
	{"--verbose", false, ""},
	{"--socket", true, "name"},
	{"--refresh", false, ""},
}

// runConfigCommand runs spec's handler with a loaded Env, handling trailing
// global flags and config loading once for every subcommand.
func runConfigCommand(spec commandSpec, subArgs []string, gf globalFlags, stdout, stderr io.Writer) int {
	gf, subArgs, flagErr := extractGlobalFlags(gf, subArgs, false)
	if flagErr != "" {
		fmt.Fprint(stderr, flagErr)
		return command.ExitUsage
	}
	if gf.json {
		// --json is global by name but per-command in meaning.
		subArgs = append(subArgs, "--json")
	}

	env, code, ok := buildEnv(gf, stdout, stderr)
	if !ok {
		return code
	}

	ctx := context.Background()

	if spec.ignoreConfigErrors {
		return spec.handler(ctx, env, subArgs)
	}
	if !gf.quiet {
		for _, d := range env.Diag.Warnings {
			fmt.Fprintln(stderr, configLine(d))
		}
	}
	if env.Diag.HasErrors() {
		for _, d := range env.Diag.Errors {
			fmt.Fprintln(stderr, configLine(d))
		}
		return command.ExitConfig
	}

	if spec.tmux {
		ensureTmuxConf(ctx, env, gf.verbose, stderr)
	}
	if spec.hangup {
		signal.Ignore(syscall.SIGHUP)
		defer signal.Reset(syscall.SIGHUP)
	}
	return spec.handler(ctx, env, subArgs)
}

// runNew cancels its context on SIGINT, so task.Create rolls back cleanly.
func runNew(ctx context.Context, env command.Env, args []string) int {
	ctx, stop := signal.NotifyContext(ctx, syscall.SIGINT)
	defer stop()

	return command.New(ctx, env, args)
}

// runFollow adapts command.Follow's renderer callback to the handler shape.
func runFollow(ctx context.Context, env command.Env, args []string) int {
	return command.Follow(ctx, env, args, func(t task.Task) (bool, error) {
		return tui.Follow(dashboardDeps(env), t)
	})
}

// runFiles adapts command.Files' renderer callback to the plain handler shape.
func runFiles(ctx context.Context, env command.Env, args []string) int {
	return command.Files(ctx, env, args, func(t task.Task) error {
		return tui.Files(dashboardDeps(env), t)
	})
}

// runBranches adapts command.PRLink's picker callback to the plain handler
// shape, with the popup's keys from the config's branches table. The open
// flag sizes and opens the popup instead.
func runBranches(ctx context.Context, env command.Env, args []string) int {
	b := env.Cfg.Bindings
	if len(args) > 0 && args[0] == tmux.PopupOpenFlag {
		return command.OpenBranches(ctx, env, args[1:], func(menu command.BranchesMenu) (int, int) {
			return tui.BranchesPopupSize(menu, b)
		})
	}
	color := command.ColorEnabled(env)
	return command.PRLink(ctx, env, args, func(popup command.BranchesPopup) error {
		return tui.Branches(popup, b, color)
	})
}

// runDashboard opens the TUI.
func runDashboard(env command.Env) int {
	deps := dashboardDeps(env)
	// A failed read only costs the conflict marks; doctor reports it.
	deps.KeyConflicts, _ = command.KeyConflicts(context.Background(), env)
	for _, c := range deps.KeyConflicts {
		deps.ConfigWarnings = append(deps.ConfigWarnings, c.String())
	}
	if err := tui.Run(deps); err != nil {
		fmt.Fprintf(env.Stderr, "bosun: %v\n", err)
		return command.ExitFailure
	}
	return command.ExitOK
}

// dashboardDeps builds the TUI's deps from the shared Env, so the CLI, dashboard
// and `bosun follow` agree about what a task looks like.
func dashboardDeps(env command.Env) tui.Deps {
	barDeps := prStatusDeps(env)
	prDeps := barDeps()
	d := tui.Deps{
		Task:     env.Deps(),
		Launcher: env.Launcher(),
		Preview:  env.PreviewSource(),
		NoColor:  !command.ColorEnabled(env),
		TmuxVar:  env.TmuxVar,
		Reconcile: func(ctx context.Context) ([]task.Task, error) {
			return task.Reconcile(ctx, env.Deps(), env.Panes())
		},
		ReconcileStatus: func(ctx context.Context) ([]task.Task, error) {
			return task.ReconcileStatus(ctx, env.Deps(), env.Panes())
		},
		PRStatus: func(ctx context.Context, t task.Task, force bool) prstatus.Bar {
			return prstatus.Load(ctx, barDeps(), t, force)
		},
		// The dashboard is no tmux client, so the notify hook cannot reach it; it
		// alerts itself. A bell or notification is one write that never moves the
		// cursor, so it is safe beside Bubble Tea's renderer.
		Bell: func(names []string) { notify.Ring(env.Stdout, notify.Alert(names)) },
	}
	for _, w := range env.Diag.Warnings {
		d.ConfigWarnings = append(d.ConfigWarnings, configLine(w))
	}
	d.TopicDue, d.CheckTopic = topicChecks(env)
	if prDeps.Fetch != nil {
		rowDeps := prDeps
		rowDeps.Interval = prstatus.RowInterval(prDeps.Interval)
		rowDeps.SkipDirty = true
		d.PRRow = func(ctx context.Context, t task.Task, force bool) prstatus.Bar {
			return prstatus.Load(ctx, rowDeps, t, force)
		}
	}
	return d
}

// prStatusDeps returns env's PR status deps, looking gh up again on each call
// while it is missing, so a gh installed mid-session shows in the bar.
func prStatusDeps(env command.Env) func() prstatus.Deps {
	var mu sync.Mutex
	d := env.PRStatusDeps()
	return func() prstatus.Deps {
		mu.Lock()
		defer mu.Unlock()
		if d.Fetch == nil && env.Cfg.PRStatus {
			d = env.PRStatusDeps()
		}
		return d
	}
}

// topicChecks wires the dashboard's topic checks to package topic. The label
// command gets topic.CheckTimeout on its own limiter, since one holds its slot
// for seconds.
func topicChecks(env command.Env) (func(task.Task) bool, func(context.Context, task.Task) (task.TopicOutcome, error)) {
	deps := topic.Deps{
		Cfg: env.Cfg,
		Run: xexec.NewTimed(topicConcurrency, topic.CheckTimeout),
		Capture: func(ctx context.Context, target string) ([]string, error) {
			return env.Tmux.Capture(ctx, target, false)
		},
		Now:       env.Now,
		ClaudeDir: agent.ClaudeDir(os.Getenv),
	}
	resolve := func(t task.Task) (agent.Definition, bool) {
		if t.File == nil {
			return agent.Definition{}, false
		}
		def, err := agent.Resolve(t.File.Agent, env.Cfg.Agents[t.File.Agent])
		return def, err == nil
	}
	due := func(t task.Task) bool {
		def, ok := resolve(t)
		return ok && topic.Due(deps, t, def)
	}
	check := func(ctx context.Context, t task.Task) (task.TopicOutcome, error) {
		def, ok := resolve(t)
		if !ok {
			return task.TopicOutcome{}, fmt.Errorf("agent %q does not resolve", t.File.Agent)
		}
		return topic.Check(ctx, deps, t, def)
	}
	return due, check
}

// configLine spells one config diagnostic the way the CLI prints it.
func configLine(d config.Diagnostic) string {
	return fmt.Sprintf("config %s: %s", d.Where(), d.Message)
}

// ensureTmuxConf writes or refreshes the generated tmux conf before a
// tmux-touching command runs. Commands the conf runs are left out when
// confBinary has no path. Failure is swallowed unless --verbose.
func ensureTmuxConf(ctx context.Context, env command.Env, verbose bool, stderr io.Writer) {
	cfg := env.Cfg
	opts := tmux.ConfOptions{
		DetachKey:    cfg.DetachKey,
		NextKey:      cfg.NextKey,
		PrevKey:      cfg.PrevKey,
		PRKey:        cfg.PRKey,
		RenameKey:    cfg.RenameKey,
		UploadKey:    cfg.UploadKey,
		ActKey:       cfg.ActKey,
		HelpKey:      cfg.HelpKey,
		FlagKey:      cfg.FlagKey,
		PRRefreshKey: cfg.PRRefreshKey,
		TerminalKey:  cfg.TerminalKey,
		FilesKey:     cfg.FilesKey,
		LazygitKey:   cfg.LazygitKey,
		Popup:        popupSize(cfg.TerminalWidth, cfg.TerminalHeight, cfg.TerminalFullBelow),
		FilesPopup:   popupSize(cfg.FilesWidth, cfg.FilesHeight, cfg.FilesFullBelow),
		LazygitPopup: popupSize(cfg.LazygitWidth, cfg.LazygitHeight, cfg.LazygitFullBelow),
		UserConfPath: env.Paths.UserTmuxConf,
	}
	if self := confBinary(env.Self, env.LookPath); self != "" {
		argv := func(subcommand string) []string { return hookArgv(env, self, subcommand) }
		status := argv(command.StatusLineCommand)
		opts.Status = tmux.StatusBar{
			Command:        status,
			Interval:       prstatus.FastInterval(time.Duration(cfg.PRInterval)),
			ActionsCommand: append(slices.Clip(status), command.ActionsFlag),
		}
		opts.PRLinkCommand = argv(command.PRLinkCommand)
		opts.RenameCommand = argv(command.RenameCommand)
		opts.UploadLinkCommand = argv(command.UploadLinkCommand)
		opts.ActionsCommand = argv(command.ActionsCommand)
		opts.SessionHelpCommand = argv(command.SessionHelpCommand)
		opts.FlagCommand = argv(command.FlagCommand)
		opts.PRRefreshCommand = argv(command.PRRefreshCommand)
		opts.FilesCommand = argv(command.FilesCommand)
		opts.LazygitCommand = argv(command.LazygitCommand)
		opts.ServeCommand = argv(command.ServeCommand)
		// Left out with notify off, so tmux keeps its own bell defaults.
		if cfg.Notify {
			opts.NotifyCommand = argv(notify.Command)
		}
	}
	if err := tmux.EnsureConf(ctx, env.Tmux, env.Paths.GeneratedTmuxConf, opts); err != nil && verbose {
		fmt.Fprintf(stderr, "bosun: preparing tmux: %v\n", err)
	}
}

func popupSize(width, height, fullBelow int) tmux.PopupSize {
	return tmux.PopupSize{WidthPercent: width, HeightPercent: height, FullBelowCols: fullBelow}
}

// confBinary is the bosun path the generated conf calls back into. A binary
// under the temp dir (`go run`, smoke builds) defers to the bosun on PATH, since
// the shared conf outlives it and every hook would exit 127 once it is deleted.
func confBinary(self string, lookPath func(string) (string, error)) string {
	if !underTempDir(self) {
		return self
	}
	if installed, err := lookPath("bosun"); err == nil {
		if abs, err := filepath.Abs(installed); err == nil {
			return abs
		}
	}
	return self
}

// underTempDir reports whether path lies inside os.TempDir, resolving symlinks
// since the temp dir is one on macOS.
func underTempDir(path string) bool {
	if path == "" {
		return false
	}
	tmp, err := filepath.EvalSymlinks(os.TempDir())
	if err != nil {
		return false
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		path = resolved
	}
	return paths.Within(tmp, path, true)
}

// hookArgv is the argv the conf runs subcommand with, carrying this invocation's
// --config and --socket so every job, hook and popup uses the same config and server.
func hookArgv(env command.Env, self, subcommand string) []string {
	return append(append([]string{self}, env.Overrides()...), subcommand)
}

// globalFlags holds every global flag recognized on either side of the subcommand.
type globalFlags struct {
	configOverride string
	json           bool
	noColor        bool
	quiet          bool
	verbose        bool
	socket         string
	refresh        bool
}

// extractGlobalFlags merges the global flags in args into gf and returns the
// other tokens. With leading set it stops at the first other token; otherwise
// globals are taken anywhere, so a value that looks like one must be joined
// (--prompt=--quiet). err is non-empty when a value-taking flag has no value.
func extractGlobalFlags(gf globalFlags, args []string, leading bool) (_ globalFlags, rest []string, err string) {
	for len(args) > 0 {
		spec, known := findGlobalFlag(flagName(args[0]))
		switch {
		case known:
			if gf, args, err = consumeGlobalFlag(gf, spec, args); err != "" {
				return globalFlags{}, nil, err
			}
		case leading:
			return gf, args, ""
		default:
			rest = append(rest, args[0])
			args = args[1:]
		}
	}
	return gf, rest, ""
}

// consumeGlobalFlag applies args[0], which spec describes, to gf and returns the
// remaining args. err is non-empty when a value-taking flag has none.
func consumeGlobalFlag(gf globalFlags, spec globalFlagSpec, args []string) (_ globalFlags, rest []string, err string) {
	_, value, hasEq := strings.Cut(args[0], "=")
	if spec.takesArg {
		switch {
		case hasEq && value != "":
		case hasEq, len(args) == 1:
			return globalFlags{}, nil, fmt.Sprintf("bosun: %s requires a %s\n", spec.name, spec.valueNoun)
		default:
			value = args[1]
			args = args[1:] // drop the extra token consumed as the value
		}
	}
	switch spec.name {
	case "--config":
		gf.configOverride = value
	case "--json":
		gf.json = true
	case "--no-color":
		gf.noColor = true
	case "--quiet":
		gf.quiet = true
	case "--verbose":
		gf.verbose = true
	case "--socket":
		gf.socket = value
	case "--refresh":
		gf.refresh = true
	}
	return gf, args[1:], ""
}

func flagName(arg string) string {
	name, _, _ := strings.Cut(arg, "=")
	return name
}

func findGlobalFlag(name string) (globalFlagSpec, bool) {
	for _, g := range globalFlagSpecs {
		if g.name == name {
			return g, true
		}
	}
	return globalFlagSpec{}, false
}

// buildEnv resolves paths and loads config into an Env. paths.Resolve runs twice:
// once to find the config, again with cfg.WorktreeRoot.
func buildEnv(gf globalFlags, stdout, stderr io.Writer) (env command.Env, code int, ok bool) {
	p, err := paths.Resolve(os.Getenv, gf.configOverride, "")
	if err != nil {
		fmt.Fprintf(stderr, "bosun: %v\n", err)
		return command.Env{}, command.ExitFailure, false
	}
	cfg, diag, err := config.Load(p.Config, os.Getenv("HOME"))
	if err != nil {
		// An unreadable file becomes a diagnostic so doctor can still report on it.
		message := strings.TrimPrefix(err.Error(), fmt.Sprintf("reading %s: ", p.Config))
		if errors.Is(err, fs.ErrNotExist) {
			message = "no config file here, and nothing generates one"
		}
		defaults := config.Defaults()
		cfg, diag = &defaults, config.Diagnostics{Errors: []config.Diagnostic{{Key: p.Config, Message: message}}}
	}
	p, err = paths.Resolve(os.Getenv, gf.configOverride, cfg.WorktreeRoot)
	if err != nil {
		// Unreachable: the first Resolve already proved HOME is set.
		fmt.Fprintf(stderr, "bosun: %v\n", err)
		return command.Env{}, command.ExitFailure, false
	}
	// Separate runners so one's timeout never clamps another: git/tmux get
	// gitTmuxTimeout, gh and git push gh.Timeout, setup cfg.SetupTimeout.
	gitRunner := xexec.NewTimed(gitTmuxConcurrency, gitTmuxTimeout)
	eventsWriter := events.New(p.Events, eventLogMaxBytes, time.Now)
	self, _ := os.Executable()
	if gf.verbose {
		eventsWriter.ErrorSink = stderr
	}

	socket := cfg.TmuxSocket
	if gf.socket != "" {
		socket = gf.socket
		// tmux -L takes a name under /tmp/tmux-$UID, so a separator would point the
		// private server elsewhere.
		if err := tmux.ValidateSocket(socket); err != nil {
			fmt.Fprintf(stderr, "bosun: --socket: %v\n", err)
			return command.Env{}, command.ExitUsage, false
		}
	}

	// The resolved absolute path, since a relative one would resolve inside the
	// task's worktree, which the repo's content controls.
	configOverride := ""
	if gf.configOverride != "" {
		configOverride = p.Config
	}

	return command.Env{
		Paths:          p,
		Cfg:            cfg,
		Diag:           diag,
		Stdout:         stdout,
		Stderr:         stderr,
		LookPath:       exec.LookPath,
		Now:            time.Now,
		Runner:         gitRunner,
		GHRunner:       xexec.NewTimed(ghConcurrency, gh.Timeout),
		Events:         eventsWriter,
		RunSetup:       task.Shell(xexec.NewStreamTimed(8, time.Duration(cfg.SetupTimeout))),
		NoColor:        gf.noColor || os.Getenv("NO_COLOR") != "",
		StdoutTTY:      command.IsTerminal(stdout),
		StdinTTY:       command.IsTerminal(os.Stdin),
		Quiet:          gf.quiet,
		Refresh:        gf.refresh,
		Stdin:          os.Stdin,
		ConfigOverride: configOverride,
		SocketOverride: gf.socket,
		Self:           self,
		TmuxVar:        os.Getenv("TMUX"),
		Tmux: tmux.Client{
			Socket:   socket,
			ConfPath: p.GeneratedTmuxConf,
			Runner:   gitRunner,
		},
	}, command.ExitOK, true
}

const usage = `usage: bosun [global flags] [command]

  (no command)  open the dashboard
  new           create a task
  ls            list tasks
  path          print a task's directory, or one repo's with --repo
  diff          show a task's changes
  pr            push a task's branches and open pull requests, reusing existing ones
  log           tail the event log
  attach        attach a terminal to a task's agent
  shell         open a shell in a task's primary worktree
  follow        watch a task's live preview full screen
  stop          stop a task's agent, preserving its final screen
  restart       replace a task's agent process in place
  setup         re-run a task's setup, or one repo's with --repo
  rm            remove a task (alias: kill)
  doctor        diagnose configuration and tools
  agents        list agent presets
  version       print the version

global flags, accepted before or after the command:
  --config PATH  use this config file instead of the default location
  --json         machine-readable output, where the command has one
  --no-color     disable colored output
  --quiet        suppress config warnings, and confirmations in doctor --fix
  --verbose      report internal write failures (such as the event log) on stderr
  --socket NAME  use this tmux socket instead of the configured default
  --refresh      bypass the repo discovery cache and rescan now

A global flag wins wherever it appears, so to pass one as another flag's
value, join them: --prompt=--verbose`
