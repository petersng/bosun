package preview

import (
	"context"
	"errors"

	"github.com/petersng/bosun/internal/task"
)

// TargetKind is a task's stream shape: a live pipe, a dead pane's capture, a tailed
// setup log, or none for a broken or orphaned task.
type TargetKind int

const (
	TargetLive TargetKind = iota
	TargetDead
	TargetLog
	TargetExplain
)

// KindForStatus maps a task's status to its stream shape. Interrupted is treated as
// Setup, since both come from a running setup state.
func KindForStatus(s task.Status) TargetKind {
	switch s {
	case task.StatusExited, task.StatusStopped:
		return TargetDead
	case task.StatusSetup, task.StatusInterrupted:
		return TargetLog
	case task.StatusBroken, task.StatusOrphan:
		return TargetExplain
	default:
		return TargetLive
	}
}

// errNoAgentPane means no session, or a session that lost its agent pane.
var errNoAgentPane = errors.New("preview: the agent has no pane to show")

// ErrExplainOnly is OpenForTask's answer for a status shown by ExplainTask instead.
// An orphan still records a live pane, so this refusal keeps it from streaming.
var ErrExplainOnly = errors.New("preview: this task's state has no stream to show")

// SetupTailTarget picks the repo to tail: the failed one, else the first unfinished,
// else the first declared, so a header never goes blank.
func SetupTailTarget(worktrees string, t task.Task) (path, repo string) {
	if t.File == nil || len(t.File.Repos) == 0 {
		return "", ""
	}
	dir, err := task.TaskDir(worktrees, t.Slug)
	if err != nil {
		return "", ""
	}
	repo = t.File.SetupFailedRepo()
	if repo == "" {
		for _, ref := range t.File.Repos {
			rs, ok := t.File.Setup.Repos[ref.Name]
			if !ok || !rs.State.Finished() {
				repo = ref.Name
				break
			}
		}
	}
	if repo == "" {
		repo = t.File.Repos[0].Name
	}
	return task.SetupLogPath(dir, repo), repo
}

// ExplainTask names the fault and fix for a broken or orphan task, ok true; other
// statuses report ok false, meaning stream instead.
func ExplainTask(t task.Task) (reason string, ok bool) {
	switch t.Status {
	case task.StatusBroken:
		return "task.json is unreadable; remove and recreate this task", true
	case task.StatusOrphan:
		return "session has no task directory; remove it to clear this row", true
	default:
		return "", false
	}
}

// OpenForTask opens the stream for t by KindForStatus. Nothing to stream fails with
// ErrExplainOnly, no agent pane with errNoAgentPane, both before tmux is asked.
func (s Source) OpenForTask(ctx context.Context, t task.Task, worktrees string) (*Stream, error) {
	kind := KindForStatus(t.Status)
	if kind == TargetExplain {
		return nil, ErrExplainOnly
	}
	if kind == TargetLog {
		path, _ := SetupTailTarget(worktrees, t)
		return s.OpenLog(ctx, path)
	}
	// Never the session's current pane, which may be a shell the user split off.
	target := t.Pane.Target
	if target == "" {
		return nil, errNoAgentPane
	}
	if kind == TargetDead {
		return s.OpenDead(ctx, target)
	}
	return s.Open(ctx, target, t.Pane.Width, t.Pane.Height)
}
