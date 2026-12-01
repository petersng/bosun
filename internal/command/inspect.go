package command

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sort"
	"strings"

	"golang.org/x/sync/errgroup"

	"github.com/petersng/bosun/internal/git"
	"github.com/petersng/bosun/internal/history"
	"github.com/petersng/bosun/internal/render"
	"github.com/petersng/bosun/internal/task"
	"github.com/petersng/bosun/internal/xexec"
)

// loadTask is task.Load under env's worktree root.
func loadTask(env Env, slug string) (*task.File, string, error) {
	return task.Load(env.Paths.Worktrees, slug)
}

// writeJSON writes v to stdout as indented JSON and returns the exit code.
func writeJSON(env Env, v any) int {
	enc := json.NewEncoder(env.Stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		fmt.Fprintln(env.Stderr, err)
		return ExitFailure
	}
	return ExitOK
}

// reportTaskError writes err to stderr and returns its exitFor code.
func reportTaskError(env Env, cmd string, err error) int {
	fmt.Fprintf(env.Stderr, "bosun %s: %v\n", cmd, err)
	return exitFor(err)
}

// ColorEnabled reports whether output gets escapes: off for NoColor or a
// non-terminal stdout. Shared with the dashboard.
func ColorEnabled(env Env) bool {
	return !env.NoColor && env.StdoutTTY
}

// sortByStatus orders tasks by render.StatusRank, then slug for determinism.
func sortByStatus(tasks []task.Task) {
	sort.SliceStable(tasks, func(i, j int) bool {
		pi, pj := render.StatusRank(tasks[i].Status), render.StatusRank(tasks[j].Status)
		if pi != pj {
			return pi < pj
		}
		return tasks[i].Slug < tasks[j].Slug
	})
}

// List implements `bosun ls`, writing the table or JSON; --history shows
// listHistory instead.
func List(ctx context.Context, env Env, args []string) int {
	asJSON, historyFlag := false, false
	sortMode := "name"
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--json":
			asJSON = true
		case a == "--history":
			historyFlag = true
		case a == "--sort" || strings.HasPrefix(a, "--sort="):
			v, ok := flagValue(env.Stderr, "ls", "--sort", a, args, &i)
			if !ok {
				return ExitUsage
			}
			sortMode = v
		default:
			fmt.Fprintf(env.Stderr, "bosun ls: unknown flag %q\n", a)
			return ExitUsage
		}
	}
	if sortMode != "name" && sortMode != "status" {
		fmt.Fprintf(env.Stderr, "bosun ls: --sort must be name or status, got %q\n", sortMode)
		return ExitUsage
	}

	if historyFlag {
		return listHistory(env, asJSON)
	}

	tasks, err := task.Reconcile(ctx, env.Deps(), env.Panes())
	if err != nil {
		fmt.Fprintf(env.Stderr, "bosun ls: %v\n", err)
	}
	for _, t := range tasks {
		if t.BranchWarning != "" {
			fmt.Fprintf(env.Stderr, "bosun ls: %s: %s\n", t.Slug, t.BranchWarning)
		}
	}
	if sortMode == "status" {
		sortByStatus(tasks)
	}

	if asJSON {
		if code := writeJSON(env, render.TasksJSON(tasks)); code != ExitOK {
			return code
		}
	} else if tableErr := render.Table(env.Stdout, tasks, ColorEnabled(env)); tableErr != nil {
		fmt.Fprintln(env.Stderr, tableErr)
		return ExitFailure
	}

	if err != nil {
		// A failed pane snapshot reads every live agent as exited, so do not exit 0.
		return exitFor(err)
	}
	return ExitOK
}

// listHistory implements `ls --history`: reconstructed lifetimes, oldest first,
// as a table or JSON; the malformed-line count goes to stderr.
func listHistory(env Env, asJSON bool) int {
	entries, malformed, err := history.Read(env.Paths, history.NoLimit)
	if err != nil {
		fmt.Fprintf(env.Stderr, "bosun ls: %v\n", err)
		return ExitFailure
	}
	records := history.Tasks(entries)

	if asJSON {
		if code := writeJSON(env, render.HistoryJSON(records)); code != ExitOK {
			return code
		}
	} else if tableErr := render.HistoryTable(env.Stdout, records); tableErr != nil {
		fmt.Fprintln(env.Stderr, tableErr)
		return ExitFailure
	}

	if malformed > 0 {
		fmt.Fprintf(env.Stderr, "bosun ls: skipped %d malformed log line(s)\n", malformed)
	}
	return ExitOK
}

// Path writes a task directory, or with --repo that worktree, as the only line
// on stdout, for `cd $(bosun path x)`.
func Path(_ context.Context, env Env, args []string) int {
	repoFilter, positional, code := parseSlugAndRepoFlag(env, "path", args)
	if code != ExitOK {
		return code
	}
	if len(positional) != 1 {
		fmt.Fprintln(env.Stderr, "usage: bosun path <task> [--repo NAME]")
		return ExitUsage
	}
	slug := positional[0]

	f, dir, err := loadTask(env, slug)
	if err != nil {
		return reportTaskError(env, "path", err)
	}

	out := dir
	if repoFilter != "" {
		repos, code := selectRepos(env, "path", slug, f, repoFilter)
		if code != ExitOK {
			return code
		}
		out = repos[0].Worktree
	}
	fmt.Fprintln(env.Stdout, out)
	return ExitOK
}

// flagValue reads a flag's value from "--name=value" or the next arg, advancing
// *i. ok is false, after writing an error, when there is none.
func flagValue(stderr io.Writer, cmdName, flagName, a string, args []string, i *int) (string, bool) {
	if v, ok := strings.CutPrefix(a, flagName+"="); ok {
		return v, true
	}
	*i++
	if *i >= len(args) {
		fmt.Fprintf(stderr, "bosun %s: %s requires a value\n", cmdName, flagName)
		return "", false
	}
	return args[*i], true
}

// onlySlug parses a task argument for a command with no flags, naming a
// mistyped flag rather than reading it as the slug.
func onlySlug(env Env, cmdName string, args []string) (slug string, code int) {
	var positional []string
	for _, a := range args {
		if strings.HasPrefix(a, "--") {
			fmt.Fprintf(env.Stderr, "bosun %s: unknown flag %q\n", cmdName, a)
			return "", ExitUsage
		}
		positional = append(positional, a)
	}
	if len(positional) != 1 {
		fmt.Fprintf(env.Stderr, "usage: bosun %s <task>\n", cmdName)
		return "", ExitUsage
	}
	return positional[0], ExitOK
}

// onlyTask is onlySlug followed by loadTask.
func onlyTask(env Env, cmdName string, args []string) (slug string, f *task.File, dir string, code int) {
	slug, code = onlySlug(env, cmdName, args)
	if code != ExitOK {
		return "", nil, "", code
	}
	f, dir, err := loadTask(env, slug)
	if err != nil {
		return "", nil, "", reportTaskError(env, cmdName, err)
	}
	return slug, f, dir, ExitOK
}

// selectRepos returns every repo of f, or only repoFilter's. An unknown name is
// a usage error.
func selectRepos(env Env, cmdName, slug string, f *task.File, repoFilter string) ([]task.RepoRef, int) {
	if repoFilter == "" {
		return f.Repos, ExitOK
	}
	ref, ok := f.Repo(repoFilter)
	if !ok {
		fmt.Fprintf(env.Stderr, "bosun %s: %s has no repo %q\n", cmdName, slug, repoFilter)
		return nil, ExitUsage
	}
	return []task.RepoRef{ref}, ExitOK
}

// parseSlugAndRepoFlag pulls --repo out of args, reporting a valueless --repo
// as a usage error itself.
func parseSlugAndRepoFlag(env Env, cmdName string, args []string) (repoFilter string, positional []string, code int) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--repo" || strings.HasPrefix(a, "--repo="):
			v, ok := flagValue(env.Stderr, cmdName, "--repo", a, args, &i)
			if !ok {
				return "", nil, ExitUsage
			}
			repoFilter = v
		case strings.HasPrefix(a, "--"):
			fmt.Fprintf(env.Stderr, "bosun %s: unknown flag %q\n", cmdName, a)
			return "", nil, ExitUsage
		default:
			positional = append(positional, a)
		}
	}
	return repoFilter, positional, ExitOK
}

// Pager is the command a diff streams into; an empty Argv means print directly.
type Pager struct {
	Argv    []string
	Display string
}

// ChoosePager picks $PAGER, then less -R. $PAGER runs through "sh -c" since it
// is a command line, like "less -R".
func ChoosePager(getenv func(string) string, lookPath func(string) (string, error)) Pager {
	if p := strings.TrimSpace(getenv("PAGER")); p != "" {
		return Pager{Argv: []string{"sh", "-c", p}, Display: p}
	}
	if _, err := lookPath("less"); err == nil {
		return Pager{Argv: []string{"less", "-R"}, Display: "less -R"}
	}
	return Pager{}
}

// pagerColorEnv lets less and lv show a colored diff: git's pager defaults
// minus less's F, which would quit a short diff at once. Set only when unset.
var pagerColorEnv = []struct{ name, value string }{{"LESS", "R"}, {"LV", "-c"}}

// PagerCommand builds the pager process fed text on stdin, adding each
// pagerColorEnv variable the user left unset.
func PagerCommand(ctx context.Context, pager Pager, text string, getenv func(string) string) *exec.Cmd {
	run := exec.CommandContext(ctx, pager.Argv[0], pager.Argv[1:]...)
	run.Stdin = strings.NewReader(text)
	var unset []string
	for _, v := range pagerColorEnv {
		if getenv(v.name) == "" {
			unset = append(unset, v.name+"="+v.value)
		}
	}
	if len(unset) > 0 {
		run.Env = append(run.Environ(), unset...)
	}
	return run
}

// RepoDiffText reads one repo's diff against base, as a stat or in full,
// under a "--- <repo> ---" header. It is "" when the repo has no changes.
func RepoDiffText(ctx context.Context, runner xexec.Runner, repo task.RepoRef, base string, statOnly bool) (string, error) {
	var text string
	if statOnly {
		c, err := git.DiffStat(ctx, runner, repo.Worktree, base)
		if err != nil {
			return "", err
		}
		if c.Stat != "" {
			text = c.Stat + "\n"
		}
	} else {
		out, err := git.Diff(ctx, runner, repo.Worktree, base)
		if err != nil {
			return "", err
		}
		text = string(out)
	}
	if text == "" {
		return "", nil
	}
	return fmt.Sprintf("--- %s ---\n%s", repo.Name, text), nil
}

const diffStatConcurrency = 8

// RepoDiffStat is one repo's git.DiffStat result, or the error reading it.
type RepoDiffStat struct {
	git.Changes
	Err error
}

// DiffStats runs git.DiffStat for every repo concurrently, in repo order, each
// result carrying its own error.
func DiffStats(ctx context.Context, runner xexec.Runner, repos []task.RepoRef, base string) []RepoDiffStat {
	out := make([]RepoDiffStat, len(repos))
	var g errgroup.Group
	g.SetLimit(diffStatConcurrency)
	for i, r := range repos {
		g.Go(func() error {
			out[i].Changes, out[i].Err = git.DiffStat(ctx, runner, r.Worktree, base)
			return nil
		})
	}
	_ = g.Wait() // each repo's failure lands in its own result
	return out
}

// Diff implements `bosun diff`: a --stat summary, then unless --stat the full
// diff in a pager that owns the real terminal.
func Diff(ctx context.Context, env Env, args []string) int {
	var statOnly bool
	var filtered []string
	for _, a := range args {
		if a == "--stat" {
			statOnly = true
			continue
		}
		filtered = append(filtered, a)
	}
	repoFilter, positional, code := parseSlugAndRepoFlag(env, "diff", filtered)
	if code != ExitOK {
		return code
	}
	if len(positional) != 1 {
		fmt.Fprintln(env.Stderr, "usage: bosun diff <task> [--repo NAME] [--stat]")
		return ExitUsage
	}
	slug := positional[0]

	f, _, err := loadTask(env, slug)
	if err != nil {
		return reportTaskError(env, "diff", err)
	}

	repos, code := selectRepos(env, "diff", slug, f, repoFilter)
	if code != ExitOK {
		return code
	}

	anyChange := false
	for i, stat := range DiffStats(ctx, env.Runner, repos, f.Base) {
		r := repos[i]
		if stat.Err != nil {
			fmt.Fprintf(env.Stderr, "bosun diff: %s: %v\n", r.Name, stat.Err)
			return exitFor(stat.Err)
		}
		if stat.Stat == "" {
			continue
		}
		anyChange = true
		fmt.Fprintf(env.Stdout, "%s\n%s\n", r.Name, stat.Stat)
	}
	if !anyChange {
		fmt.Fprintln(env.Stdout, "no changes")
		return ExitOK
	}
	if statOnly {
		return ExitOK
	}

	var full strings.Builder
	for _, r := range repos {
		text, err := RepoDiffText(ctx, env.Runner, r, f.Base, false)
		if err != nil {
			fmt.Fprintf(env.Stderr, "bosun diff: %s: %v\n", r.Name, err)
			return exitFor(err)
		}
		full.WriteString(text)
	}

	pager := ChoosePager(os.Getenv, env.LookPath)
	if len(pager.Argv) == 0 {
		fmt.Fprint(env.Stdout, full.String())
		return ExitOK
	}
	cmd := PagerCommand(ctx, pager, full.String(), os.Getenv)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		fmt.Fprintf(env.Stderr, "bosun diff: pager: %v\n", err)
		return ExitFailure
	}
	return ExitOK
}
