package command

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"slices"
	"sort"
	"strings"

	"golang.org/x/sync/errgroup"

	"github.com/petersng/bosun/internal/agent"
	"github.com/petersng/bosun/internal/config"
	"github.com/petersng/bosun/internal/git"
	"github.com/petersng/bosun/internal/notify"
	"github.com/petersng/bosun/internal/repo"
	"github.com/petersng/bosun/internal/task"
	"github.com/petersng/bosun/internal/tmux"
	"github.com/petersng/bosun/internal/xexec"
)

// versionFloor is the oldest release of a tool doctor accepts, why, and how to
// read the installed one.
type versionFloor struct {
	major, minor int
	why          string
	read         func(context.Context, xexec.Runner) (major, minor int, err error)
}

var versionFloors = map[string]versionFloor{
	gitTool: {
		major: 2, minor: 31, read: git.Version,
		why: "needed to report a prunable worktree, and for git diff --merge-base",
	},
	tmuxTool: {
		major: 3, minor: 4, read: tmux.Version,
		why: "the oldest release bosun is tested against",
	},
}

// External tools doctor looks for, each spelled once.
const (
	gitTool  = "git"
	tmuxTool = "tmux"
	ghTool   = "gh"
)

// Doctor reports every diagnostic it finds and exits 1 if any. --fix prunes
// stale worktree admin data and kills orphan sessions, each confirmed unless --quiet.
func Doctor(ctx context.Context, env Env, args []string) int {
	var fix bool
	for _, a := range args {
		if a == "--fix" {
			fix = true
			continue
		}
		fmt.Fprintf(env.Stderr, "bosun doctor: unknown flag %q\n", a)
		return ExitUsage
	}

	findings := reportConfig(env)
	findings += reportTools(ctx, env)
	findings += reportAgents(env)
	findings += reportKeys(ctx, env)
	findings += reportNotify(env)
	reportUpload(ctx, env)

	// Discovered once: it supplies prune targets, name collisions, and the repos
	// whose ignored .bosun.toml is reported.
	discovered, discoveryErrs := task.Discovered(env.Deps())
	findings += reportDiscovered(env, discovered, discoveryErrs)

	tasks, reconcileErr := task.Reconcile(ctx, env.Deps(), env.Panes())
	findings += reportLiveTasks(ctx, env, tasks, reconcileErr)
	orphans := reportOrphans(env, tasks)
	stale := reportStale(ctx, env, tasks, discovered)
	findings += len(orphans) + len(stale)

	if fix {
		findings -= doctorFix(ctx, env, orphans, stale)
	}

	fmt.Fprintf(env.Stdout, "\n%d finding(s)\n", findings)
	if findings > 0 {
		return ExitFailure
	}
	return ExitOK
}

// reportNotify prints the notification section. An unwritable marker directory
// is a finding since the bell hook's output is discarded; an unset
// notify_command is not, since the terminal bell still rings.
func reportNotify(env Env) int {
	fmt.Fprintln(env.Stdout, "\nnotification")
	switch {
	case !env.Cfg.Notify:
		fmt.Fprintln(env.Stdout, "  off, no bell is watched for")
		return 0
	case env.Paths.Bells == "":
		// Only an Env built without paths.Resolve has no state directory.
		fmt.Fprintln(env.Stdout, "  on")
		return 0
	}
	if err := notify.Writable(env.Paths.Bells); err != nil {
		fmt.Fprintf(env.Stdout, "  markers %s: %v\n", env.Paths.Bells, err)
		return 1
	}
	fmt.Fprintf(env.Stdout, "  markers %s\n", env.Paths.Bells)
	if len(env.Cfg.NotifyCommand) == 0 {
		fmt.Fprintln(env.Stdout, "  notify_command unset, so nothing reaches you away from a terminal")
		return 0
	}
	fmt.Fprintf(env.Stdout, "  notify_command %s\n", xexec.ShellJoin(env.Cfg.NotifyCommand))
	return 0
}

// reportUpload prints whether the upload server answers and is this build.
// Neither is a finding, since tmux and upload_key both start it.
func reportUpload(ctx context.Context, env Env) {
	fmt.Fprintln(env.Stdout, "\nupload server")
	socket := env.Paths.UploadSocket
	got, err := pingServer(ctx, socket)
	switch {
	case err != nil:
		fmt.Fprintf(env.Stdout, "  not answering on %s; it starts when tmux loads bosun's conf%s\n", socket, uploadKeyClause(env))
	case got == buildID(env):
		fmt.Fprintf(env.Stdout, "  answering on %s, this build\n", socket)
	default:
		fmt.Fprintf(env.Stdout, "  answering on %s, another build (%s); it is replaced when tmux next loads bosun's conf%s\n", socket, got, uploadKeyClause(env))
	}
}

// uploadKeyClause names upload_key as another way to start the server, or "".
func uploadKeyClause(env Env) string {
	if len(env.Cfg.UploadKey) == 0 {
		return ""
	}
	return fmt.Sprintf(", or when you press %s (upload_key)", env.Cfg.UploadKey)
}

// reportConfig prints the config section and returns its finding count, one
// per config.Load diagnostic.
func reportConfig(env Env) int {
	fmt.Fprintf(env.Stdout, "config %s\n", env.Paths.Config)
	for _, d := range env.Diag.Errors {
		fmt.Fprintf(env.Stdout, "  error   %s: %s\n", d.Where(), d.Message)
	}
	for _, d := range env.Diag.Warnings {
		fmt.Fprintf(env.Stdout, "  warning %s: %s\n", d.Where(), d.Message)
	}
	if len(env.Diag.Errors)+len(env.Diag.Warnings) == 0 {
		fmt.Fprintln(env.Stdout, "  ok")
	}
	// A fresh install has no config file, so name the remedy.
	if _, statErr := os.Stat(env.Paths.Config); errors.Is(statErr, fs.ErrNotExist) {
		fmt.Fprintln(env.Stdout, "  create it: declare a [[repo]] with a path, or set scan_roots to a directory holding your repos")
	}
	return len(env.Diag.Errors) + len(env.Diag.Warnings)
}

// reportTools prints the tools section and returns its finding count. gh is
// only used for pull requests, so its absence is reported but never a finding.
func reportTools(ctx context.Context, env Env) int {
	fmt.Fprintln(env.Stdout, "\ntools")
	findings := 0
	for _, tool := range []struct {
		name     string
		required bool
	}{{gitTool, true}, {tmuxTool, true}, {ghTool, false}} {
		path, err := env.LookPath(tool.name)
		if err != nil {
			fmt.Fprintf(env.Stdout, "  %-5s not found on PATH\n", tool.name)
			if tool.required {
				findings++
			}
			continue
		}
		fmt.Fprintf(env.Stdout, "  %-5s %s\n", tool.name, path)
		if floor, ok := versionFloors[tool.name]; ok {
			findings += reportVersion(ctx, env, tool.name, floor)
		}
	}
	return findings
}

// reportVersion reports a tool older than its floor, or with an unreadable version.
func reportVersion(ctx context.Context, env Env, tool string, floor versionFloor) int {
	major, minor, err := floor.read(ctx, env.Runner)
	if err != nil {
		fmt.Fprintf(env.Stdout, "  %-5s could not determine version: %v\n", tool, err)
		return 1
	}
	if major > floor.major || (major == floor.major && minor >= floor.minor) {
		return 0
	}
	fmt.Fprintf(env.Stdout, "  %-5s %d.%d is older than the required %d.%d (%s)\n",
		tool, major, minor, floor.major, floor.minor, floor.why)
	return 1
}

// reportAgents prints the agents section and returns its finding count. A missing
// binary is a finding only for a configured or default agent.
func reportAgents(env Env) int {
	fmt.Fprintln(env.Stdout, "\nagents")
	findings := 0
	for _, name := range agent.Names(env.Cfg) {
		d, err := agent.Resolve(name, env.Cfg.Agents[name])
		if err != nil {
			fmt.Fprintf(env.Stdout, "  %-12s unusable: %v\n", name, err)
			findings++
			continue
		}
		path, lookErr := env.LookPath(d.Cmd)
		if lookErr == nil {
			fmt.Fprintf(env.Stdout, "  %-12s %s\n", name, path)
			continue
		}
		fmt.Fprintf(env.Stdout, "  %-12s %q not found on PATH\n", name, d.Cmd)
		if _, configured := env.Cfg.Agents[name]; configured || name == env.Cfg.DefaultAgent {
			findings++
		}
	}
	return findings
}

// reportKeys prints the attached keys, counting each one the running tmux
// server took back. A key unbound by a collision is already a config warning.
func reportKeys(ctx context.Context, env Env) int {
	fmt.Fprintln(env.Stdout, "\nkeys while attached")
	for _, a := range env.Cfg.AttachedKeys() {
		fmt.Fprintf(env.Stdout, "  %-12s %s\n", a.Setting, a.Keys.StringOrNone())
	}
	conflicts, err := KeyConflicts(ctx, env)
	if err != nil {
		fmt.Fprintf(env.Stdout, "  could not read tmux's bindings: %v\n", err)
		return 1
	}
	for _, c := range conflicts {
		fmt.Fprintf(env.Stdout, "  conflict %s\n", c)
	}
	if len(conflicts) > 0 {
		fmt.Fprintf(env.Stdout, "  check %s, which loads after bosun's own bindings\n", env.Paths.UserTmuxConf)
	}
	return len(conflicts)
}

// reportLiveTasks prints every task with a live session, and its shell, so a
// broken bosun can never trap a running agent. A list error is a finding, since
// an unreadable task root would otherwise look clean.
func reportLiveTasks(ctx context.Context, env Env, tasks []task.Task, err error) int {
	fmt.Fprintln(env.Stdout, "\nlive tasks")
	findings := 0
	if err != nil {
		fmt.Fprintf(env.Stdout, "  error   %v\n", err)
		findings = 1
	}
	live := 0
	for _, t := range tasks {
		if t.Pane.Session == "" {
			continue
		}
		argv := AttachPlan(env.Tmux.Socket, task.SessionName(t.Slug))
		line := fmt.Sprintf("  %-20s %s", t.Slug, xexec.ShellJoin(argv))
		if t.Pane.Dead {
			// remain-on-exit keeps the pane after the agent exits; that is not running.
			line += "  (exited, kept by remain-on-exit)"
		}
		fmt.Fprintln(env.Stdout, line)
		// A failed lookup only drops the shell's line.
		shell := task.ShellSessionName(t.Slug)
		if has, _ := env.Tmux.HasSession(ctx, shell); has {
			fmt.Fprintf(env.Stdout, "  %-20s %s\n", t.Slug+" shell", xexec.ShellJoin(AttachPlan(env.Tmux.Socket, shell)))
		}
		live++
	}
	if live == 0 && findings == 0 {
		fmt.Fprintln(env.Stdout, "  none")
	}
	return findings
}

// reportOrphans prints the orphan-sessions section and returns the orphans for --fix.
func reportOrphans(env Env, tasks []task.Task) []task.Task {
	var orphans []task.Task
	for _, t := range tasks {
		if t.Status == task.StatusOrphan {
			orphans = append(orphans, t)
		}
	}
	fmt.Fprintln(env.Stdout, "\norphan sessions")
	if len(orphans) == 0 {
		fmt.Fprintln(env.Stdout, "  none")
	}
	for _, o := range orphans {
		fmt.Fprintf(env.Stdout, "  %s: running, no task directory\n", o.Session)
	}
	return orphans
}

// reportStale prints the prunable-worktrees section and returns the entries
// git flags prunable, for --fix to clear.
func reportStale(ctx context.Context, env Env, tasks []task.Task, discovered []config.Repo) []staleWorktree {
	stale := findStaleRepos(ctx, env, tasks, discovered)
	fmt.Fprintln(env.Stdout, "\nprunable worktrees")
	if len(stale) == 0 {
		fmt.Fprintln(env.Stdout, "  none")
	}
	for _, s := range stale {
		fmt.Fprintf(env.Stdout, "  %s: stale worktree admin data for %s\n", s.name, s.path)
	}
	return stale
}

// reportDiscovered prints the discovery section and returns its finding count.
// A collision is a finding; a skipped .bosun.toml is the trust rule working.
func reportDiscovered(env Env, discovered []config.Repo, errs []error) int {
	fmt.Fprintln(env.Stdout, "\ndiscovered repos")
	if len(discovered) == 0 && len(errs) == 0 {
		fmt.Fprintln(env.Stdout, "  none")
	}
	for _, err := range errs {
		fmt.Fprintf(env.Stdout, "  error   %v\n", err)
	}
	for _, r := range discovered {
		line := fmt.Sprintf("  %-20s %s", r.Name, r.Path)
		if repo.HasLocalConfig(r.Path) {
			line += fmt.Sprintf("  (%s ignored, not declared as a [[repo]])", repo.LocalConfigName)
		}
		fmt.Fprintln(env.Stdout, line)
	}
	return len(errs)
}

type repoTarget struct {
	source string
	name   string
}

// staleWorktree is one worktree admin entry git reports as prunable.
type staleWorktree struct {
	source string
	name   string
	path   string
}

// repoTargets collects every repo doctor may clear worktree admin data in:
// declared, discovered, and any an on-disk task references. Discovered repos
// count since a hand-deleted task dir leaves no other route to the entry.
func repoTargets(env Env, tasks []task.Task, discovered []config.Repo) []repoTarget {
	seen := map[string]bool{}
	var out []repoTarget
	add := func(source, name string) {
		if source == "" || seen[source] {
			return
		}
		seen[source] = true
		out = append(out, repoTarget{source: source, name: name})
	}
	for _, r := range env.Cfg.Repos {
		add(r.Path, r.Name)
	}
	for _, r := range discovered {
		add(r.Path, r.Name)
	}
	for _, t := range tasks {
		if t.File == nil {
			continue
		}
		for _, r := range t.File.Repos {
			add(r.Source, r.Name)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].source < out[j].source })
	return out
}

// findStaleRepos lists every repoTarget concurrently and reports entries git
// flags prunable, even when a task dir was deleted by hand. Results keep
// repoTargets' order.
func findStaleRepos(ctx context.Context, env Env, tasks []task.Task, discovered []config.Repo) []staleWorktree {
	targets := repoTargets(env, tasks, discovered)
	found := make([][]staleWorktree, len(targets))
	g, gctx := errgroup.WithContext(ctx)
	for i, target := range targets {
		g.Go(func() error {
			entries, err := git.List(gctx, env.Runner, target.source)
			if err != nil {
				return nil // a repo git cannot list holds no entry doctor may clear
			}
			for _, e := range entries {
				if e.Prunable {
					found[i] = append(found[i], staleWorktree{source: target.source, name: target.name, path: e.Path})
				}
			}
			return nil
		})
	}
	_ = g.Wait() // every branch above returns nil
	return slices.Concat(found...)
}

// doctorFix performs --fix's mutations, each gated by confirmFix, and returns
// how many findings it actually resolved.
func doctorFix(ctx context.Context, env Env, orphans []task.Task, stale []staleWorktree) int {
	fixed := 0
	for _, o := range orphans {
		question := fmt.Sprintf("%s is running with no task directory; kill it?", o.Session)
		doing := fmt.Sprintf("killing orphan session %s (running, no task directory)", o.Session)
		if !confirmFix(env, question, doing) {
			continue
		}
		if err := env.Tmux.KillSession(ctx, o.Session); err != nil {
			fmt.Fprintf(env.Stderr, "bosun doctor --fix: killing %s: %v\n", o.Session, err)
			continue
		}
		fixed++
	}

	// Asked once per repo but cleared per entry, since `git worktree prune` would
	// also discard another task's half-registered worktree.
	var sources []string
	bySource := map[string][]staleWorktree{}
	for _, s := range stale {
		if _, ok := bySource[s.source]; !ok {
			sources = append(sources, s.source)
		}
		bySource[s.source] = append(bySource[s.source], s)
	}
	for _, source := range sources {
		entries := bySource[source]
		question := fmt.Sprintf("clear %d stale worktree entr(ies) in %s?", len(entries), entries[0].name)
		doing := fmt.Sprintf("clearing stale worktree admin data in %s (%s)", entries[0].name, source)
		if !confirmFix(env, question, doing) {
			continue
		}
		for _, e := range entries {
			if err := git.PruneWorktree(ctx, env.Runner, source, e.path); err != nil {
				fmt.Fprintf(env.Stderr, "bosun doctor --fix: clearing %s in %s: %v\n", e.path, source, err)
				continue
			}
			fixed++
		}
	}
	return fixed
}

// confirmFix reports whether to go ahead: --quiet proceeds and prints doing to
// stderr, a non-terminal stdin refuses, otherwise question needs an explicit y.
func confirmFix(env Env, question, doing string) bool {
	if env.Quiet {
		fmt.Fprintln(env.Stderr, doing)
		return true
	}
	if !env.StdinTTY {
		fmt.Fprintf(env.Stderr, "bosun doctor --fix: refusing, no terminal to confirm on: %s\n", doing)
		return false
	}
	fmt.Fprintf(env.Stderr, "%s [y/N] ", question)
	return readYes(env.Stdin)
}

func readYes(r io.Reader) bool {
	scanner := bufio.NewScanner(r)
	if !scanner.Scan() {
		return false
	}
	answer := strings.ToLower(strings.TrimSpace(scanner.Text()))
	return answer == "y" || answer == "yes"
}
