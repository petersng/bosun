// Package rendertest holds task fixtures shared by the render and tui golden tests.
package rendertest

import (
	"time"

	"github.com/petersng/bosun/internal/git"
	"github.com/petersng/bosun/internal/task"
)

// GoldenTasks are the three mixed-status tasks both golden files render.
func GoldenTasks() []task.Task {
	return []task.Task{
		{
			Slug: "email-notifications",
			File: &task.File{
				Workspace: "acme", Branch: "you/email-notifications", Agent: "claude",
				Prompt: "read ACME-1421, plan the email notification flow, no code yet",
			},
			Status: task.StatusWaiting,
			Git:    git.Status{Staged: 6, Unstaged: 1, AheadBase: 2, AheadRemote: 2},
		},
		{
			Slug: "index-perf",
			File: &task.File{
				Workspace: "backend", Branch: "index-perf", Agent: "claude",
				Prompt: "profile the checkout path for slow queries",
			},
			Status: task.StatusRunning,
			Git:    git.Status{Staged: 2},
		},
		{
			Slug: "reconnect-bug",
			File: &task.File{
				Workspace: "acme", Branch: "you/reconnect-bug", Agent: "claude",
				Name: "socket reconnect",
			},
			Status: task.StatusIdle,
			Since:  11 * time.Minute,
		},
	}
}
