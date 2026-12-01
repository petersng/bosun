package render

import (
	"time"

	"github.com/petersng/bosun/internal/git"
	"github.com/petersng/bosun/internal/history"
	"github.com/petersng/bosun/internal/task"
)

// GitDTO is a worktree's (or task's summed) git counts. Unknown forces Clean
// false, so an ungathered repo never reads as clean.
type GitDTO struct {
	Staged      int  `json:"staged"`
	Unstaged    int  `json:"unstaged"`
	Untracked   int  `json:"untracked"`
	Conflicted  int  `json:"conflicted"`
	AheadBase   int  `json:"ahead_base"`
	AheadRemote int  `json:"ahead_remote"`
	HasUpstream bool `json:"has_upstream"`
	Clean       bool `json:"clean"`
	Unknown     bool `json:"unknown,omitempty"`
}

// SetupDTO is a task's provisioning outcome, separate from status since the
// agent stays launchable after a failed setup.
type SetupDTO struct {
	State      string `json:"state"`
	FailedRepo string `json:"failed_repo,omitempty"`
}

// RepoDTO is one repo's worktree within a task. Error is task.RepoState.Err
// verbatim, empty when Gather read the repo.
type RepoDTO struct {
	Name     string `json:"name"`
	Worktree string `json:"worktree"`
	Branch   string `json:"branch"`
	Git      GitDTO `json:"git"`
	Error    string `json:"error,omitempty"`
}

// TaskDTO is one row of `bosun ls --json`. Stale is its own field so status
// alone never misleads. StatusSince is always present, null when unknown.
type TaskDTO struct {
	Slug string `json:"slug"`
	Name string `json:"name,omitempty"`
	// Label is what the task list shows: Name, else the automatic label.
	// SuggestedName is a topic check's pending suggestion.
	Label         string    `json:"label,omitempty"`
	SuggestedName string    `json:"suggested_name,omitempty"`
	Workspace     string    `json:"workspace,omitempty"`
	Branch        string    `json:"branch,omitempty"`
	Agent         string    `json:"agent,omitempty"`
	Prompt        string    `json:"prompt,omitempty"`
	Status        string    `json:"status"`
	Stale         bool      `json:"stale,omitempty"`
	StatusSince   *string   `json:"status_since"`
	Setup         SetupDTO  `json:"setup"`
	Session       string    `json:"session,omitempty"`
	Dir           string    `json:"dir,omitempty"`
	CreatedAt     string    `json:"created_at,omitempty"`
	Git           GitDTO    `json:"git"`
	Repos         []RepoDTO `json:"repos"`
}

// TasksJSON converts tasks into their stable JSON shape, never nil so zero
// tasks marshal to "[]".
func TasksJSON(tasks []task.Task) []TaskDTO {
	out := make([]TaskDTO, 0, len(tasks))
	for _, t := range tasks {
		out = append(out, taskDTO(t))
	}
	return out
}

// taskDTO converts one task. File is nil for a broken or orphan task, leaving
// every File-derived field zero.
func taskDTO(t task.Task) TaskDTO {
	dto := TaskDTO{
		Slug:        t.Slug,
		Status:      string(t.Status),
		Stale:       RowFor(t).Stale,
		StatusSince: statusSince(t),
		Session:     t.Session,
		Dir:         t.Dir,
		Git:         gitDTO(t.Git, gitUnread(t)),
		Repos:       []RepoDTO{},
	}
	if t.File == nil {
		return dto // no file, so no repos and nothing File-derived to read
	}
	dto.Name = t.File.Name
	dto.Label = task.Label(t.File)
	dto.SuggestedName = t.File.SuggestedName
	dto.Workspace = t.File.Workspace
	dto.Branch = t.File.Branch
	dto.Agent = t.File.Agent
	dto.Prompt = t.File.Prompt
	dto.CreatedAt = t.File.CreatedAt.UTC().Format(time.RFC3339)
	dto.Setup = SetupDTO{State: string(t.File.Setup.State), FailedRepo: t.File.SetupFailedRepo()}
	dto.Repos = repoDTOs(t.File.Repos, t.Repos, t.File.Branch)
	return dto
}

// statusSince is when the current status began, RFC3339 UTC, or nil for a
// status with no recorded transition time.
func statusSince(t task.Task) *string {
	var at time.Time
	switch t.Status {
	case task.StatusIdle:
		at = t.Pane.Activity
	case task.StatusSetup, task.StatusInterrupted:
		if t.File != nil {
			at = t.File.CreatedAt
			if t.File.Setup.StartedAt != nil {
				at = *t.File.Setup.StartedAt
			}
		}
	case task.StatusStopped:
		if t.File != nil && t.File.StoppedAt != nil {
			at = *t.File.StoppedAt
		}
	}
	if at.IsZero() {
		return nil
	}
	s := at.UTC().Format(time.RFC3339)
	return &s
}

// repoDTOs zips repo references with Gather's states, which share f.Repos order.
func repoDTOs(refs []task.RepoRef, states []task.RepoState, branch string) []RepoDTO {
	out := make([]RepoDTO, 0, len(refs))
	for i, r := range refs {
		var st git.Status
		var errText string
		if i < len(states) {
			st = states[i].Status
			errText = ErrMessage(states[i].Err)
		}
		out = append(out, RepoDTO{
			Name: r.Name, Worktree: r.Worktree, Branch: branch,
			Git: gitDTO(st, errText != ""), Error: errText,
		})
	}
	return out
}

// ErrMessage is err's message, or "" for a nil error.
func ErrMessage(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// gitDTO converts s into its JSON shape, forcing Clean false when unknown.
func gitDTO(s git.Status, unknown bool) GitDTO {
	unknown = unknown || s.Unknown
	return GitDTO{
		Staged: s.Staged, Unstaged: s.Unstaged, Untracked: s.Untracked, Conflicted: s.Conflicted,
		AheadBase: s.AheadBase, AheadRemote: s.AheadRemote, HasUpstream: s.HasUpstream,
		Clean: s.Clean() && !unknown, Unknown: unknown,
	}
}

// HistoryDTO is one row of `bosun ls --history --json`. Unknown times are
// omitted, and a nil DurationSeconds means unknown.
type HistoryDTO struct {
	Kind            string `json:"kind"`
	Slug            string `json:"slug"`
	Workspace       string `json:"workspace,omitempty"`
	Branch          string `json:"branch,omitempty"`
	Agent           string `json:"agent,omitempty"`
	CreatedAt       string `json:"created_at,omitempty"`
	RemovedAt       string `json:"removed_at,omitempty"`
	Open            bool   `json:"open"`
	DurationSeconds *int64 `json:"duration_seconds,omitempty"`
	SetupFailed     bool   `json:"setup_failed,omitempty"`
	PRs             []int  `json:"prs,omitempty"`
}

// HistoryJSON converts records in the given order, never nil so zero records
// marshal to "[]".
func HistoryJSON(records []history.Record) []HistoryDTO {
	out := make([]HistoryDTO, 0, len(records))
	for _, r := range records {
		out = append(out, historyDTO(r))
	}
	return out
}

// historyDTO converts one record, omitting what an open record cannot know.
func historyDTO(r history.Record) HistoryDTO {
	dto := HistoryDTO{
		Kind: "history", Slug: r.Slug, Workspace: r.Workspace, Branch: r.Branch, Agent: r.Agent,
		Open: r.Removed.IsZero(), SetupFailed: r.SetupFailed, PRs: r.PRs,
	}
	if !r.Created.IsZero() {
		dto.CreatedAt = r.Created.UTC().Format(time.RFC3339)
	}
	if !r.Removed.IsZero() {
		dto.RemovedAt = r.Removed.UTC().Format(time.RFC3339)
	}
	if !r.Created.IsZero() && !r.Removed.IsZero() {
		secs := int64(r.Duration / time.Second)
		dto.DurationSeconds = &secs
	}
	return dto
}
