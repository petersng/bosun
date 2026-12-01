package command

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/petersng/bosun/internal/gh"
	"github.com/petersng/bosun/internal/task"
)

// PRRecordCommand is the hidden subcommand Claude Code's PostToolUse hook runs.
const PRRecordCommand = "pr-record"

const prCreateCommand = "gh pr create"

const prRecordUsage = "usage: bosun pr-record <pull request URL> [--task SLUG]"

// hookPayload is the part of a PostToolUse hook's stdin pr-record reads.
type hookPayload struct {
	ToolName  string `json:"tool_name"`
	ToolInput struct {
		Command string `json:"command"`
	} `json:"tool_input"`
	ToolResponse struct {
		Stdout string `json:"stdout"`
		Stderr string `json:"stderr"`
	} `json:"tool_response"`
}

// PRRecord adds pull requests to a task's branch history. With no arguments it
// is a Claude Code PostToolUse hook: it reads the hook's JSON from stdin, acts
// on a finished `gh pr create` in a bosun task, and always exits 0 silently.
// Otherwise it records the given URL for --task or $BOSUN_TASK.
func PRRecord(ctx context.Context, env Env, args []string) int {
	if len(args) == 0 {
		recordFromHook(ctx, env)
		return ExitOK
	}
	url, slug, ok := parsePRRecordArgs(env, args)
	if !ok {
		return ExitUsage
	}
	f, dir, err := loadTask(env, slug)
	if err != nil {
		return reportTaskError(env, PRRecordCommand, err)
	}
	branch, number, err := recordPRURL(ctx, env, f, dir, url)
	if err != nil {
		fmt.Fprintf(env.Stderr, "bosun %s: %v\n", PRRecordCommand, err)
		return ExitFailure
	}
	fmt.Fprintf(env.Stdout, "recorded #%d on %s\n", number, branch)
	return ExitOK
}

// parsePRRecordArgs reads the URL and the task slug, reporting usage errors.
func parsePRRecordArgs(env Env, args []string) (url, slug string, ok bool) {
	slug = os.Getenv(TaskEnvVar)
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--task" || strings.HasPrefix(a, "--task="):
			v, ok := flagValue(env.Stderr, PRRecordCommand, "--task", a, args, &i)
			if !ok {
				return "", "", false
			}
			slug = v
		case url == "":
			url = a
		default:
			fmt.Fprintln(env.Stderr, prRecordUsage)
			return "", "", false
		}
	}
	if _, _, valid := gh.ParsePRURL(url); !valid || slug == "" {
		fmt.Fprintln(env.Stderr, prRecordUsage)
		return "", "", false
	}
	return url, slug, true
}

// HookInput reads a PostToolUse hook's stdin when it could be a finished
// `gh pr create` in a bosun task, and reports false without reading anything
// when $BOSUN_TASK is unset or stdin is a terminal (a manual run), or after
// reading when the input is plainly another command. A cheap test, so a hook
// that does nothing costs no config load.
func HookInput(stdin io.Reader) (input []byte, ok bool) {
	if os.Getenv(TaskEnvVar) == "" || stdin == nil || IsTerminal(stdin) {
		return nil, false
	}
	input, err := io.ReadAll(io.LimitReader(stdin, 4<<20))
	return input, err == nil && bytes.Contains(input, []byte(prCreateCommand))
}

// recordFromHook records the pull request a `gh pr create` printed, the first
// URL only since a chained command may print others. Every failure is dropped
// (the event log has no event for it), since a hook must never disturb the agent.
func recordFromHook(ctx context.Context, env Env) {
	input, ok := HookInput(env.Stdin)
	if !ok {
		return
	}
	var p hookPayload
	if json.Unmarshal(input, &p) != nil || p.ToolName != "Bash" || !strings.Contains(p.ToolInput.Command, prCreateCommand) {
		return
	}
	urls := gh.FindPRURLs(p.ToolResponse.Stdout + "\n" + p.ToolResponse.Stderr)
	if len(urls) == 0 {
		return
	}
	f, dir, err := loadTask(env, os.Getenv(TaskEnvVar))
	if err != nil {
		return
	}
	_, _, _ = recordPRURL(ctx, env, f, dir, urls[0])
}

// recordPRURL reads the pull request at url and records it under its head
// branch, returning that branch and the PR number. The repo is the task repo
// whose GitHub name matches the URL, empty with none, in which case the primary
// worktree runs gh.
func recordPRURL(ctx context.Context, env Env, f *task.File, dir, url string) (branch string, number int, err error) {
	nameWithOwner, _, _ := gh.ParsePRURL(url)
	client := gh.Client{Runner: env.GHRunner}
	repo, ghDir := "", ""
	for _, r := range f.Repos {
		if name, err := client.NameWithOwner(ctx, r.Worktree); err == nil && strings.EqualFold(name, nameWithOwner) {
			repo, ghDir = r.Name, r.Worktree
			break
		}
	}
	if ghDir == "" {
		primary, ok := f.Repo(f.Primary)
		if !ok {
			return "", 0, fmt.Errorf("%s has no primary repo", f.Slug)
		}
		ghDir = primary.Worktree
	}
	pr, head, err := client.PRByURL(ctx, ghDir, url)
	if err != nil {
		return "", 0, err
	}
	rec, ok := task.RecordedPRFrom(repo, pr)
	if !ok {
		return "", 0, fmt.Errorf("%s is not a pull request URL", pr.URL)
	}
	now := env.Now()
	_, err = task.UpdateHistory(dir, f, func(h *task.History) bool { return h.RecordPR(head, rec, now) })
	return head, pr.Number, err
}
