package tui

import (
	"fmt"
	"slices"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/petersng/bosun/internal/prstatus"
	"github.com/petersng/bosun/internal/render"
	"github.com/petersng/bosun/internal/task"
)

// prRefreshKey marks a PR column load as the refresh PRs key's.
const prRefreshKey = "refresh"

// prRefreshOff explains refusing the refresh PRs key with no PR status.
const prRefreshOff = "no PR refresh: " + prStatusOff

// refreshOpenPRs fetches from GitHub every task's pull requests except those
// already merged or closed, tasks with no PR yet included, since one may have
// been opened since the last check. A press while a refresh runs does nothing.
func (m *Model) refreshOpenPRs() tea.Cmd {
	if !m.prColumn() {
		m.message = prRefreshOff
		return nil
	}
	if m.prRowsLoad.busyFor(prRefreshKey) {
		return nil
	}
	tasks := slices.DeleteFunc(m.prTasks(), func(t task.Task) bool {
		cells, loaded := m.prRows[t.Key()]
		return loaded && cells.rank == render.PRRankSettled
	})
	if len(tasks) == 0 {
		m.message = "no open pull requests to refresh"
		return nil
	}
	m.message = "refreshing pull requests for " + taskCount(len(tasks))
	return m.loadBars(tasks, true)
}

// refreshed reports a landed refresh and reloads the selected task's bar from
// the fresh cache.
func (m *Model) refreshed(bars map[string]prstatus.Bar) tea.Cmd {
	failed := 0
	for _, bar := range bars {
		if _, ok := bar.FailedRepo(); ok {
			failed++
		}
	}
	m.message = "refreshed pull requests for " + taskCount(len(bars))
	if failed > 0 {
		m.message += fmt.Sprintf("; %d could not reach GitHub", failed)
	}
	return m.loadPRBar(false, false)
}

// taskCount is n tasks, in words.
func taskCount(n int) string {
	return fmt.Sprintf("%d task%s", n, render.Plural(n))
}
