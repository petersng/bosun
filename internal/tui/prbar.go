package tui

import (
	"context"
	"slices"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"golang.org/x/sync/errgroup"

	"github.com/petersng/bosun/internal/config"
	"github.com/petersng/bosun/internal/keymap"
	"github.com/petersng/bosun/internal/preview"
	"github.com/petersng/bosun/internal/prstatus"
	"github.com/petersng/bosun/internal/render"
	"github.com/petersng/bosun/internal/task"
)

// tickPRMsg drives the selected task's PR bar reload.
type tickPRMsg time.Time

// tickPRRowsMsg drives the PR column's reload of every row.
type tickPRRowsMsg time.Time

// prRowsMsg carries one PR column load: each task's bar by Task.Key(). A
// refresh covers only some tasks, so it merges where a full load replaces.
type prRowsMsg struct {
	seq     int
	bars    map[string]prstatus.Bar
	refresh bool
}

// prBarMsg carries one PR bar load; seq drops a load the selection has since
// moved past.
type prBarMsg struct {
	key string
	seq int
	bar prstatus.Bar
}

// prLoadTimeout bounds one load: gh's own 30s plus the git calls around it.
const prLoadTimeout = 45 * time.Second

func tickPRCmd(d time.Duration) tea.Cmd {
	return tea.Tick(d, func(t time.Time) tea.Msg { return tickPRMsg(t) })
}

func tickPRRowsCmd(d time.Duration) tea.Cmd {
	return tea.Tick(d, func(t time.Time) tea.Msg { return tickPRRowsMsg(t) })
}

// prInterval is pr_interval, or its default when unset.
func (m Model) prInterval() time.Duration {
	return time.Duration(configured(m.deps.Task.Cfg, func(c *config.Config) config.Duration { return c.PRInterval }))
}

// prTick is the selected bar's reload rate: the fast rate, since a load with
// nothing due costs only local git calls.
func (m Model) prTick() time.Duration {
	return prstatus.FastInterval(m.prInterval())
}

// prRowsTick is how often the PR column reloads: the fast rate of its own
// slower interval, since it loads every task.
func (m Model) prRowsTick() time.Duration {
	return prstatus.FastInterval(prstatus.RowInterval(m.prInterval()))
}

// prColumn reports whether the list shows the PR column; pr_status off or no
// gh on PATH leaves its loader nil.
func (m *Model) prColumn() bool {
	return m.deps.PRRow != nil
}

// loadPRBar loads the selected task's bar off the update loop. A tick skips
// while a load runs; anything else starts one at once and drops the older
// load's result.
func (m *Model) loadPRBar(fromTick, force bool) tea.Cmd {
	t, ok := m.selectedTask()
	if m.deps.PRStatus == nil || !ok || t.File == nil || (fromTick && m.prLoad.busy()) {
		return nil
	}
	load, seq := m.deps.PRStatus, m.prLoad.start(t.Key())
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), prLoadTimeout)
		defer cancel()
		return prBarMsg{key: t.Key(), seq: seq, bar: load(ctx, t, force)}
	}
}

// syncPRBar loads the bar when the selection is on a task no load was started
// for, so a poll that leaves the selection alone loads nothing.
func (m *Model) syncPRBar() tea.Cmd {
	if t, ok := m.selectedTask(); ok && t.Key() != m.prLoad.key {
		return m.loadPRBar(false, false)
	}
	return nil
}

// syncSelection points the preview and the PR bar at the selection.
func (m *Model) syncSelection() tea.Cmd {
	return tea.Batch(m.syncPreviewTarget(), m.syncPRBar())
}

// applyPRBar keeps only the latest load's bar, and copies it into the PR
// column once that column has loaded, as the freshest data for its task.
func (m *Model) applyPRBar(msg prBarMsg) {
	if !m.prLoad.accept(msg.seq) {
		return
	}
	m.prBar, m.prBarKey = msg.bar, msg.key
	if m.prRows != nil {
		m.prRows[msg.key] = newPRCells(msg.bar)
		m.resortForPR()
	}
}

const prRowConcurrency = 4

// prTasks is every task with a task.json, the ones the PR column loads.
func (m *Model) prTasks() []task.Task {
	return slices.DeleteFunc(slices.Clone(m.tasks), func(t task.Task) bool { return t.File == nil })
}

// loadPRRows loads the PR column for every task off the update loop, unless
// a load or a refresh already runs.
func (m *Model) loadPRRows() tea.Cmd {
	tasks := m.prTasks()
	if !m.prColumn() || m.prRowsLoad.busy() || len(tasks) == 0 {
		return nil
	}
	return m.loadBars(tasks, false)
}

// loadBars starts a PR column load of tasks, a few at a time; force fetches
// each from GitHub, as the refresh PRs key does. It overtakes any load still
// running, which read the cache before this one and so lands older data.
func (m *Model) loadBars(tasks []task.Task, force bool) tea.Cmd {
	load, key := m.deps.PRRow, ""
	if force {
		key = prRefreshKey
	}
	seq := m.prRowsLoad.start(key)
	return func() tea.Msg {
		bars := make([]prstatus.Bar, len(tasks))
		var g errgroup.Group
		g.SetLimit(prRowConcurrency)
		for i, t := range tasks {
			g.Go(func() error {
				ctx, cancel := context.WithTimeout(context.Background(), prLoadTimeout)
				defer cancel()
				bars[i] = load(ctx, t, force)
				return nil
			})
		}
		_ = g.Wait() // a load's failures land in its bar
		msg := prRowsMsg{seq: seq, bars: make(map[string]prstatus.Bar, len(tasks)), refresh: force}
		for i, t := range tasks {
			msg.bars[t.Key()] = bars[i]
		}
		return msg
	}
}

// syncPRRows starts the PR column's first load once a poll has found tasks;
// its tick keeps it current after that.
func (m *Model) syncPRRows() tea.Cmd {
	if m.prRows == nil {
		return m.loadPRRows()
	}
	return nil
}

// applyPRRows keeps the latest PR column load. A full load replaces the last
// one whole, so a removed task's entry goes with it; a refresh merges in.
func (m *Model) applyPRRows(msg prRowsMsg) tea.Cmd {
	if !m.prRowsLoad.accept(msg.seq) {
		return nil
	}
	if !msg.refresh || m.prRows == nil {
		m.prRows = make(map[string]prCells, len(msg.bars))
	}
	for key, bar := range msg.bars {
		m.prRows[key] = newPRCells(bar)
	}
	m.resortForPR()
	if msg.refresh {
		return m.refreshed(msg.bars)
	}
	return nil
}

// prCells is one row's PR cell, rendered once per load in both color
// settings rather than on every frame, and its render.PRRank for sorting.
type prCells struct {
	plain, colored string
	rank           int
}

func newPRCells(bar prstatus.Bar) prCells {
	return prCells{
		plain:   render.PRCell(bar, colPR, render.ANSIBar(false)),
		colored: render.PRCell(bar, colPR, render.ANSIBar(true)),
		rank:    render.PRRank(bar),
	}
}

// prCell is t's PR column cell, blank until a load for it lands.
func (m *Model) prCell(t task.Task) string {
	cells, ok := m.prRows[t.Key()]
	switch {
	case !ok:
		return ""
	case m.color:
		return cells.colored
	default:
		return cells.plain
	}
}

// prBarLine is the selected task's bar (its own names until a load lands),
// cropped to the width.
func (m *Model) prBarLine() string {
	bar, _, ok := m.selectedBar()
	if !ok {
		return ""
	}
	line := render.PRBar(bar, render.ANSIBar(m.color))
	if m.termCols > 0 && preview.CellWidth(line) > m.termCols {
		return preview.CropANSI(line, m.termCols)
	}
	return line
}

// handlePRLink shows every repo's pull request URL as copyable text, the
// keyboard's way to what the bar's hyperlink opens.
func (m *Model) handlePRLink() {
	bar, loaded, ok := m.selectedBar()
	switch {
	case !ok:
		return
	case !loaded:
		// The placeholder bar has no repos, so PRLinkLine would claim no PR.
		m.message = "loading pull request status"
	default:
		m.message = render.PRLinkLine(bar)
	}
}

// selectedBar is the selected task's PR bar and whether it is loaded. Until
// it is, the bar holds only the task's names, so no row shows another's PR.
func (m *Model) selectedBar() (bar prstatus.Bar, loaded, ok bool) {
	t, ok := m.selectedTask()
	if !ok {
		return prstatus.Bar{}, false, false
	}
	loaded = m.prBarKey == t.Key()
	if loaded {
		bar = m.prBar
		// Polled faster than the bar reloads.
		bar.Setup, bar.Suggested = t.Provisioning, suggestion(t)
	} else {
		bar = prstatus.ForTask(t)
	}
	bar.RenameKey = bindingsFor(m.deps.Task.Cfg).ShortLabel(keymap.ScreenDashboard, keymap.Rename)
	return bar, loaded, true
}
