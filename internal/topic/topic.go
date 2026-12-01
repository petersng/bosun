// Package topic checks whether a task's session has moved on to other work by
// asking the task's agent, on its small model, to compare recent requests with
// the task's label.
package topic

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/petersng/bosun/internal/agent"
	"github.com/petersng/bosun/internal/config"
	"github.com/petersng/bosun/internal/task"
	"github.com/petersng/bosun/internal/xexec"
)

// CheckTimeout bounds one check's label command, a small model answering one
// short prompt. Deps.Run applies it.
const CheckTimeout = 2 * time.Minute

// screenLines is how much of a pane's screen is read for an agent with no readable transcript.
const screenLines = 40

// Deps is what a check needs from outside.
type Deps struct {
	Cfg *config.Config
	// Run runs the label command and must bound it, as xexec.NewTimed with
	// CheckTimeout does.
	Run       xexec.Runner
	Capture   func(ctx context.Context, target string) ([]string, error)
	Now       func() time.Time
	ClaudeDir string
}

// ErrNoContext is a task with nothing yet to judge its topic by.
var ErrNoContext = errors.New("no context to check the topic against")

// Due reports whether t may be checked now: its mode and agent run checks, it
// has a live agent pane, and topic_interval has passed since its last check.
func Due(d Deps, t task.Task, def agent.Definition) bool {
	if t.File == nil || !d.Cfg.AutoName.ChecksTopic() || !def.ChecksTopic() || t.Pane.Target == "" || t.Pane.Dead {
		return false
	}
	since := t.File.CreatedAt
	if t.File.Topic != nil {
		since = t.File.Topic.CheckedAt
	}
	return d.Now().Sub(since) >= time.Duration(d.Cfg.TopicInterval)
}

// Check runs one topic check for t and records it. Context unchanged since
// the last check records nothing and asks nothing; a failed check still
// restarts the interval, so a broken label_cmd is not retried on every poll.
func Check(ctx context.Context, d Deps, t task.Task, def agent.Definition) (task.TopicOutcome, error) {
	text, mark, err := readContext(ctx, d, t, def)
	if err != nil {
		return task.TopicOutcome{}, err
	}
	// Read fresh: another dashboard may have judged this context since the poll.
	if cur, err := task.Read(t.Dir); err == nil {
		t.File = cur
	}
	if t.File.Topic != nil && t.File.Topic.Mark == mark {
		return task.TopicOutcome{}, nil
	}
	v, askErr := ask(ctx, d.Run, def, prompt(task.DisplayName(t.File, t.Slug), text))
	var verdict *task.Verdict
	if askErr == nil {
		verdict = &v
	}
	out, err := task.RecordTopic(t.Dir, d.Cfg.AutoName, mark, d.Now(), verdict)
	return out, errors.Join(askErr, err)
}

// readContext returns the session's recent context (Claude requests, else the
// pane's screen) and a mark that changes whenever it does.
func readContext(ctx context.Context, d Deps, t task.Task, def agent.Definition) (text, mark string, err error) {
	if filepath.Base(def.Cmd) == "claude" {
		if wt, err := t.File.PrimaryWorktree(); err == nil {
			if msgs := claudeRequests(d.ClaudeDir, wt, t.Pane.Activity); len(msgs) > 0 {
				text := "Recent requests from the user, oldest first:\n- " + strings.Join(msgs, "\n- ")
				return text, markOf(text), nil
			}
		}
	}
	screen, err := d.Capture(ctx, t.Pane.Target)
	if err != nil {
		return "", "", err
	}
	tail := screenTail(screen)
	if tail == "" {
		return "", "", ErrNoContext
	}
	text = "The agent's screen, last lines:\n" + tail
	return text, markOf(text), nil
}

// markOf is a short hash of a check's context.
func markOf(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:8])
}

// screenTail returns the last screenLines non-empty lines of screen.
func screenTail(screen []string) string {
	kept := task.LastNonEmpty(screen, screenLines)
	for i, line := range kept {
		kept[i] = strings.TrimRight(line, " ")
	}
	return strings.Join(kept, "\n")
}

// prompt asks for a verdict on label given the session's context.
func prompt(label, context string) string {
	return `You keep a short title on a coding agent's work session.
Current title: "` + label + `"

` + context + `

Has the session moved on from the current title? Answer "same" if the work
still fits it, "related" if it is a follow-up step of the same work (tests,
review fixes, commits, opening a pull request, docs, debugging what was just
built), and "new" only if the user has clearly moved on to unrelated work.
Reply with one JSON object and nothing else:
{"verdict": "same" | "related" | "new", "label": "<3 to 5 word title for the current work>"}`
}

// ask runs def's label command outside any repo, so no project instructions or hooks load.
func ask(ctx context.Context, run xexec.Runner, def agent.Definition, prompt string) (task.Verdict, error) {
	argv := def.LabelArgv(prompt)
	if len(argv) == 0 {
		return task.Verdict{}, fmt.Errorf("agent %q runs no topic checks", def.Name)
	}
	out, err := run(ctx, os.TempDir(), argv[0], argv[1:]...)
	if err != nil {
		return task.Verdict{}, err
	}
	return parseVerdict(string(out))
}

// parseVerdict reads the JSON object in out, tolerating surrounding prose or a code fence.
func parseVerdict(out string) (task.Verdict, error) {
	start, end := strings.Index(out, "{"), strings.LastIndex(out, "}")
	var v task.Verdict
	if start < 0 || end < start {
		return v, fmt.Errorf("topic check printed no verdict: %q", out)
	}
	if err := json.Unmarshal([]byte(out[start:end+1]), &v); err != nil {
		return v, fmt.Errorf("topic check verdict %q: %w", out[start:end+1], err)
	}
	switch v.Kind {
	case task.VerdictSame, task.VerdictRelated, task.VerdictNew:
		return v, nil
	}
	return v, fmt.Errorf("topic check verdict %q is not same, related or new", v.Kind)
}
