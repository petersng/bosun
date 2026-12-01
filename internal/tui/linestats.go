package tui

import (
	tea "github.com/charmbracelet/bubbletea"

	"github.com/petersng/bosun/internal/task"
)

// lineStatsMsg carries one gather of the expanded row's line counts.
type lineStatsMsg struct {
	key   string
	seq   int
	repos []diffRepoSummary
}

// loadLineStats gathers the expanded row's line counts through diffSummaries,
// as d does. It skips while one runs for this task, so a slow diff or a held
// tab cannot stack git processes.
func (m *Model) loadLineStats() tea.Cmd {
	t, ok := m.selectedTask()
	if !m.expanded || !ok || m.lines.busyFor(t.Key()) {
		return nil
	}
	runner, seq := m.deps.Task.Runner, m.lines.start(t.Key())
	return func() tea.Msg {
		return lineStatsMsg{key: t.Key(), seq: seq, repos: diffSummaries(runner, t)}
	}
}

// syncLineStats refreshes the expanded row's counts after a git poll, only
// while the dashboard (the one screen drawing them) shows.
func (m *Model) syncLineStats(statusOnly bool) tea.Cmd {
	if statusOnly || m.screen != screenDashboard {
		return nil
	}
	return m.loadLineStats()
}

// dropLineStats forgets the counts when a row closes or the cursor leaves it,
// so the next expansion never opens on stale numbers.
func (m *Model) dropLineStats() {
	m.lineStats, m.lineStatsKey = nil, ""
}

// applyLineStats keeps a gather only when it is the latest one started.
func (m *Model) applyLineStats(msg lineStatsMsg) {
	if m.lines.accept(msg.seq) {
		m.lineStats, m.lineStatsKey = msg.repos, msg.key
	}
}

// lineCountsFor is repo's line counts in t's expansion: "?" when the diff was
// unreadable, "" when nothing changed or no gather for t has landed.
func (m *Model) lineCountsFor(t task.Task, repo string) string {
	if m.lineStatsKey != t.Key() {
		return ""
	}
	for _, s := range m.lineStats {
		if s.Name != repo {
			continue
		}
		if s.Err != "" {
			return "?"
		}
		if s.Files > 0 {
			return lineCounts(s.Insertions, s.Deletions)
		}
		return ""
	}
	return ""
}
