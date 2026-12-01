package tui

import (
	"cmp"
	"slices"
	"strings"

	"github.com/charmbracelet/bubbles/key"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/petersng/bosun/internal/render"
	"github.com/petersng/bosun/internal/task"
)

// sortMode is the task list's order. Every mode breaks ties by Task.Key(),
// which is the repo order sortRepo shows on its own.
type sortMode int

const (
	sortRepo sortMode = iota
	sortStatus
	sortAttention
	sortPR
)

// sortOption is one row of the sort popup, picked by letter or cursor.
type sortOption struct {
	mode   sortMode
	letter rune
	name   string // the header's "sorted by <name>"
	label  string
}

var sortOptions = []sortOption{
	{sortRepo, 'r', "repo", "repo"},
	{sortStatus, 's', "status", "status: running first, idle last"},
	{sortAttention, 'a', "attention", "attention: rows marked ! first"},
	{sortPR, 'p', "PR", "PR: ready first, then conflicts, no PR last"},
}

// activityOrder ranks statuses for sortStatus: working agents first, then
// those that want input, then the quiet and dead ones.
var activityOrder = []task.Status{
	task.StatusRunning, task.StatusSetup, task.StatusWaiting, task.StatusInterrupted,
	task.StatusIdle, task.StatusStopped, task.StatusExited, task.StatusBroken, task.StatusOrphan,
}

// The popup's fixed text.
const (
	sortTitle    = "sort tasks"
	sortFooter   = "↑/↓ move   enter sort   letter sort   esc close"
	sortMaxWidth = boxMax
)

// handleSort opens the sort popup with the cursor on the current order.
func (m *Model) handleSort() {
	m.sortCursor = slices.IndexFunc(sortOptions, func(o sortOption) bool { return o.mode == m.sortBy })
	m.screen = screenSort
	m.message = ""
}

// handleSortKey moves the popup's cursor, sorts by a pick, or closes on esc,
// q or the sort key again.
func (m Model) handleSortKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch {
	case key.Matches(msg, m.keys.Esc, m.keys.Sort), msg.String() == "q":
		m.screen = screenDashboard
	case key.Matches(msg, m.keys.Up):
		m.sortCursor = max(m.sortCursor-1, 0)
	case key.Matches(msg, m.keys.Down):
		m.sortCursor = min(m.sortCursor+1, len(sortOptions)-1)
	case msg.Type == tea.KeyEnter:
		m.applySort(sortOptions[m.sortCursor].mode)
	default:
		letter, _ := pickerLetter(msg)
		if i := slices.IndexFunc(sortOptions, func(o sortOption) bool { return o.letter == letter }); i >= 0 {
			m.applySort(sortOptions[i].mode)
		}
	}
	return m, nil
}

// prStatusOff is why the PR column, its sort and its refresh are missing.
const prStatusOff = "PR status is off (pr_status = false, or gh is missing)"

// sortPROff explains refusing the PR order with no PR data to rank by.
const sortPROff = "no PR sort: " + prStatusOff

// applySort closes the popup and reorders the list, keeping the cursor's task
// selected and in view. The PR order needs the PR column's loads.
func (m *Model) applySort(mode sortMode) {
	m.screen = screenDashboard
	if mode == sortPR && !m.prColumn() {
		m.message = sortPROff
		return
	}
	m.sortBy = mode
	m.resort()
}

// resort reorders the list after a rank changed, keeping the cursor in view.
func (m *Model) resort() {
	m.sortTasks()
	m.scrollTo(m.selectedIndex())
}

// resortForPR resorts after a PR load, which only the PR order ranks by.
func (m *Model) resortForPR() {
	if m.sortBy == sortPR {
		m.resort()
	}
}

// sortTasks orders m.tasks by sortBy, then by key.
func (m *Model) sortTasks() {
	ranks := make(map[string]int, len(m.tasks))
	for _, t := range m.tasks {
		ranks[t.Key()] = m.sortRank(t)
	}
	slices.SortFunc(m.tasks, func(a, b task.Task) int {
		return cmp.Or(cmp.Compare(ranks[a.Key()], ranks[b.Key()]), strings.Compare(a.Key(), b.Key()))
	})
}

// sortRank is t's place under sortBy, lowest first.
func (m *Model) sortRank(t task.Task) int {
	switch m.sortBy {
	case sortStatus:
		if i := slices.Index(activityOrder, t.Status); i >= 0 {
			return i
		}
		return len(activityOrder)
	case sortAttention:
		if m.flagged(t) {
			return 0
		}
		return 1
	case sortPR:
		if cells, ok := m.prRows[t.Key()]; ok {
			return cells.rank
		}
		return render.PRRankNone
	}
	return 0
}

// sortNote is the header's note of a non-default order, "" for repo order.
func (m *Model) sortNote() string {
	if m.sortBy == sortRepo {
		return ""
	}
	return "sorted by " + optionFor(m.sortBy).name
}

// optionFor is mode's row in sortOptions.
func optionFor(mode sortMode) sortOption {
	return sortOptions[slices.IndexFunc(sortOptions, func(o sortOption) bool { return o.mode == mode })]
}

// sortView paints the popup over the dashboard, so the list it reorders shows behind it.
func (m *Model) sortView() string {
	body := make([]string, 0, len(sortOptions)+2)
	for i, o := range sortOptions {
		body = append(body, m.sortLine(i, o))
	}
	body = append(body, "", sortFooter)
	return strings.Join(overlayLines(m.screenLines(screenDashboard), sortTitle, body, m.termRows, m.termCols, sortMaxWidth, -1, m.color), "\n")
}

// sortLine is one option row, the current order checked.
func (m *Model) sortLine(i int, o sortOption) string {
	label := o.label
	if o.mode == m.sortBy {
		label += " ✓"
	}
	return pickerLine(m.color, i == m.sortCursor, o.letter, label)
}
