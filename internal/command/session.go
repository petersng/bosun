package command

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"syscall"

	"github.com/petersng/bosun/internal/config"
	"github.com/petersng/bosun/internal/notify"
	"github.com/petersng/bosun/internal/task"
	"github.com/petersng/bosun/internal/tmux"
)

// execve is a variable so a test can capture the argv instead of being replaced.
var execve = syscall.Exec

// TaskEnvVar names the task in an agent's own environment.
const TaskEnvVar = "BOSUN_TASK"

// AttachPlan returns the argv to attach to session on socket. Render it with
// xexec.ShellJoin, since its target starts with "=".
func AttachPlan(socket, session string) []string {
	return []string{"tmux", "-L", socket, "attach", "-t", tmux.SessionTarget(session)}
}

// ShellPlan returns the argv that creates or attaches a task's shell session in
// dir, with the popup binding's session options.
func ShellPlan(socket, session, dir string) []string {
	return append([]string{"tmux", "-L", socket}, tmux.ShellSessionArgs(session, dir)...)
}

// AttachHint names the key back to bosun, and the terminal key when bound.
func AttachHint(cfg *config.Config) string {
	hint := cfg.DetachKey.String() + " returns to bosun"
	if len(cfg.TerminalKey) > 0 {
		hint += ", " + cfg.TerminalKey.String() + " opens a shell"
	}
	return hint
}

// ShellHint names every key that leaves a shell.
func ShellHint(cfg *config.Config) string {
	return leaveKeys(cfg) + " returns to bosun"
}

// errNested leads NestedRefusal, so the CLI can tell it apart and name the task.
var errNested = errors.New("already inside bosun's tmux")

// NestedRefusal is the error for an attach or shell typed inside bosun's own
// tmux, shared by the CLI and dashboard.
func NestedRefusal(cfg *config.Config) error {
	return fmt.Errorf("%w; leave with %s first", errNested, leaveKeys(cfg))
}

// leaveKeys names the keys out of bosun's tmux, the terminal key first.
func leaveKeys(cfg *config.Config) string {
	return append(slices.Clone(cfg.TerminalKey), cfg.DetachKey...).String()
}

// NoLiveSession is the error for attaching to a task with no session, shared by
// the CLI and dashboard.
func NoLiveSession(slug string) error {
	return fmt.Errorf("%s has no live session to attach to", slug)
}

// AttachRefusal refuses handing the terminal to slug's session when the
// session is gone or tmuxVar names bosun's own server, where the client would
// nest.
// A failed session check refuses nothing, leaving tmux attach to report it.
func AttachRefusal(ctx context.Context, client tmux.Client, tmuxVar string, cfg *config.Config, slug string) error {
	if has, err := client.HasSession(ctx, task.SessionName(slug)); err == nil && !has {
		return NoLiveSession(slug)
	}
	if client.IsInside(ctx, tmuxVar) {
		return NestedRefusal(cfg)
	}
	return nil
}

// AttachArgv is AttachPlan carrying AttachHint, as the CLI and dashboard run it.
func AttachArgv(socket, session string, cfg *config.Config) []string {
	return tmux.WithHint(AttachPlan(socket, session), AttachHint(cfg))
}

// Attach runs AttachRefusal, then execs tmux attach with the exit-key
// hint, so bosun does not sit between the user and their agent.
func Attach(ctx context.Context, env Env, args []string) int {
	slug, _, _, code := onlyTask(env, "attach", args)
	if code != ExitOK {
		return code
	}
	if code := handOffAllowed(ctx, env, "attach", task.ActionAttach, slug); code != ExitOK {
		return code
	}
	if err := AttachRefusal(ctx, env.Tmux, env.TmuxVar, env.Cfg, slug); err != nil {
		return reportRefusal(env, "attach", slug, err)
	}
	return execTmux(env, "attach", slug, AttachArgv(env.Tmux.Socket, task.SessionName(slug), env.Cfg))
}

// execTmux execs the tmux client argv, clearing slug's bell marker on the way.
// It returns only when the exec failed, with the exit code.
func execTmux(env Env, cmd, slug string, argv []string) int {
	binary, err := env.LookPath(argv[0])
	if err != nil {
		err = missingTool(err)
		return reportTaskError(env, cmd, err)
	}
	// Only once the hand-over is about to happen: a missing binary showed nothing.
	_ = notify.Seen(env.Paths.Bells, slug)
	if err := execve(binary, argv, os.Environ()); err != nil {
		fmt.Fprintf(env.Stderr, "bosun %s: %v\n", cmd, err)
		return ExitFailure
	}
	return ExitFailure // unreachable on success: Exec replaced this process
}

// Shell opens a task's persistent shell session, created in the primary
// worktree on first use. Like Attach it execs tmux and logs no event.
func Shell(ctx context.Context, env Env, args []string) int {
	slug, f, _, code := onlyTask(env, "shell", args)
	if code != ExitOK {
		return code
	}
	if code := handOffAllowed(ctx, env, "shell", task.ActionShell, slug); code != ExitOK {
		return code
	}
	dir, err := f.ShellDir()
	if err != nil {
		fmt.Fprintf(env.Stderr, "bosun shell: %s: %v\n", slug, err)
		return exitFor(err)
	}
	if env.Tmux.IsInside(ctx, env.TmuxVar) {
		return reportRefusal(env, "shell", slug, NestedRefusal(env.Cfg))
	}
	argv := tmux.WithHint(ShellPlan(env.Tmux.Socket, task.ShellSessionName(slug), dir), ShellHint(env.Cfg))
	return execTmux(env, "shell", slug, argv)
}

// handOffAllowed reconciles slug and returns ExitOK when cmd (attach or shell)
// may run on it. No hand-off refusal reads a pane, so a failed pane snapshot is
// only reported.
func handOffAllowed(ctx context.Context, env Env, cmd string, a task.Action, slug string) int {
	t, paneErr := task.ReconcileOne(ctx, env.Deps(), env.Panes(), slug)
	if paneErr != nil {
		fmt.Fprintf(env.Stderr, "bosun %s: %v\n", cmd, paneErr)
	}
	return checkAllowed(env, cmd, a, t)
}

// reportRefusal prints a hand-off refusal and returns exit 5. The nesting
// message does not name the task, so slug leads it.
func reportRefusal(env Env, cmd, slug string, err error) int {
	if errors.Is(err, errNested) {
		err = fmt.Errorf("%s: %w", slug, err)
	}
	fmt.Fprintf(env.Stderr, "bosun %s: %v\n", cmd, err)
	return ExitPrecondFail
}

// Stop signals the agent's process and keeps its pane, preserving the final screen.
func Stop(ctx context.Context, env Env, args []string) int {
	slug, _, dir, code := onlyTask(env, "stop", args)
	if code != ExitOK {
		return code
	}
	t, code, paneErr := gateAction(ctx, env, "stop", task.ActionStop, slug)
	if code != ExitOK {
		return code
	}
	// A failed snapshot leaves no pane to signal.
	if paneErr != nil {
		fmt.Fprintf(env.Stderr, "bosun stop: %v\n", paneErr)
		return exitFor(paneErr)
	}

	if err := env.Launcher().StopPane(ctx, slug, dir, t.Pane); err != nil {
		return reportTaskError(env, "stop", err)
	}
	fmt.Fprintf(env.Stdout, "stopped %s\n", slug)
	return ExitOK
}

// Restart replaces a task's agent in place, optionally switching agent or
// prompt, else resuming unless --fresh. Waiting, exited or stopped tasks need --yes.
func Restart(ctx context.Context, env Env, args []string) int {
	var yes, fresh bool
	var newAgent, newPrompt string
	var positional []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--yes":
			yes = true
		case a == "--fresh":
			fresh = true
		case a == "--agent" || strings.HasPrefix(a, "--agent="):
			v, ok := flagValue(env.Stderr, "restart", "--agent", a, args, &i)
			if !ok {
				return ExitUsage
			}
			newAgent = v
		case a == "--prompt" || strings.HasPrefix(a, "--prompt="):
			v, ok := flagValue(env.Stderr, "restart", "--prompt", a, args, &i)
			if !ok {
				return ExitUsage
			}
			newPrompt = v
		case strings.HasPrefix(a, "--"):
			fmt.Fprintf(env.Stderr, "bosun restart: unknown flag %q\n", a)
			return ExitUsage
		default:
			positional = append(positional, a)
		}
	}
	if len(positional) != 1 {
		fmt.Fprintln(env.Stderr, "usage: bosun restart <task> [--agent NAME] [--prompt TEXT] [--fresh] [--yes]")
		return ExitUsage
	}
	slug := positional[0]

	_, dir, err := loadTask(env, slug)
	if err != nil {
		return reportTaskError(env, "restart", err)
	}

	// One live pass decides whether restart applies and whether it would discard a
	// preserved screen. A failed snapshot only silences the second question.
	t, code, paneErr := gateAction(ctx, env, "restart", task.ActionRestart, slug)
	if code != ExitOK {
		return code
	}
	if paneErr == nil && !yes && task.NeedsRestartConfirm(t.Status) {
		fmt.Fprintf(env.Stderr,
			"bosun restart: %s is %s; restarting discards the preserved final screen, rerun with --yes to confirm\n",
			slug, t.Status)
		return ExitPrecondFail
	}

	if err := env.Launcher().Restart(ctx, slug, dir, newAgent, newPrompt, fresh); err != nil {
		return reportTaskError(env, "restart", err)
	}
	fmt.Fprintf(env.Stdout, "restarted %s\n", slug)
	return ExitOK
}

// gateAction refuses, with exit 5, an action the task's state does not
// support, using the dashboard's rules. A failed pane snapshot makes every
// status read exited, so it never refuses then and returns the failure instead.
func gateAction(ctx context.Context, env Env, cmd string, a task.Action, slug string) (task.Task, int, error) {
	t, paneErr := task.ReconcileOne(ctx, env.Deps(), env.Panes(), slug)
	if paneErr != nil {
		return t, ExitOK, paneErr
	}
	return t, checkAllowed(env, cmd, a, t), nil
}

// checkAllowed prints why task.Allow refuses a on t, with a remedy, and returns
// exit 5, or ExitOK when allowed.
func checkAllowed(env Env, cmd string, a task.Action, t task.Task) int {
	ok, why := task.Allow(a, t)
	if ok {
		return ExitOK
	}
	fmt.Fprintf(env.Stderr, "bosun %s: %s: %s\n", cmd, t.Slug, why)
	if remedy := stateRemedy(t); remedy != "" {
		fmt.Fprintln(env.Stderr, remedy)
	}
	return ExitPrecondFail
}

// stateRemedy names the action left open for a degraded task, or "" when none.
func stateRemedy(t task.Task) string {
	switch {
	case t.Prunable:
		return fmt.Sprintf("run bosun rm %s to remove it and prune the worktree admin data git still holds", t.Slug)
	case t.Status == task.StatusBroken:
		return fmt.Sprintf("run bosun rm %s: an unreadable task.json leaves removal as the only action", t.Slug)
	case t.Status == task.StatusOrphan:
		return fmt.Sprintf("run bosun rm %s to kill the orphan session", t.Slug)
	}
	return ""
}

// Setup reruns a task's setup for every repo, or only --repo's, via task.RerunSetup.
func Setup(ctx context.Context, env Env, args []string) int {
	repoFilter, positional, code := parseSlugAndRepoFlag(env, "setup", args)
	if code != ExitOK {
		return code
	}
	if len(positional) != 1 {
		fmt.Fprintln(env.Stderr, "usage: bosun setup <task> [--repo NAME]")
		return ExitUsage
	}
	slug := positional[0]

	f, err := task.RerunSetup(ctx, env.Deps(), slug, repoFilter, func(ev task.ProgressEvent) { printProgress(env.Stderr, ev) })
	if err != nil {
		return reportTaskError(env, "setup", err)
	}
	if f.Setup.State == task.SetupFailed {
		reportSetupFailure(env, "setup", f)
		return ExitFailure
	}
	fmt.Fprintln(env.Stdout, task.SetupResult(env.Paths.Worktrees, f))
	return ExitOK
}

// reportSetupFailure names the failed task, repo and step, in the dashboard's wording.
func reportSetupFailure(env Env, cmd string, f *task.File) {
	fmt.Fprintf(env.Stderr, "bosun %s: %s\n", cmd, task.SetupResult(env.Paths.Worktrees, f))
}
