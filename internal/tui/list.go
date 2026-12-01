package tui

import (
	"cmp"
	"slices"
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/petersng/bosun/internal/task"
)

// setTasks replaces the task slice in sortBy order. The cursor follows its
// task by key, since any order but repo's moves rows on a status change.
func (m *Model) setTasks(tasks []task.Task) {
	m.tasks = append([]task.Task(nil), tasks...)
	if m.configCache == nil {
		m.configCache = newConfigCache()
	}
	m.notes = rowNotes(m.deps, m.tasks, m.configCache)
	m.sortTasks() // after notes, which the attention order reads
	m.restoreCursor()
	m.syncSelectionToFilter()
	m.layout = m.computeLayout()
	m.scrollTo(m.selectedIndex())
}

// restoreCursor keeps the selection on the same task by key across a refresh,
// since an index drifts when a task above it comes or goes.
func (m *Model) restoreCursor() {
	if len(m.tasks) == 0 {
		m.setSelected("")
		return
	}
	if m.selectPending() {
		return
	}
	for _, t := range m.tasks {
		if t.Key() == m.selected {
			return
		}
	}
	m.setSelected(nearestKey(taskKeys(m.tasks), m.selected))
}

// selectPending moves the selection onto a just-created task once it is
// listed, keeping the message, which may already describe that task.
func (m *Model) selectPending() bool {
	if m.pendingSelect == "" || !slices.ContainsFunc(m.tasks, func(t task.Task) bool { return t.Key() == m.pendingSelect }) {
		return false
	}
	message := m.message
	m.setSelected(m.pendingSelect)
	m.message, m.pendingSelect = message, ""
	return true
}

// taskKeys lists each task's Key in order.
func taskKeys(tasks []task.Task) []string {
	keys := make([]string, len(tasks))
	for i, t := range tasks {
		keys[i] = t.Key()
	}
	return keys
}

// nearestKey is where a vanished selection lands: the smallest key at or after
// want, else the largest, or "" for no keys. keys may be in any order.
func nearestKey(keys []string, want string) string {
	var after, last string
	for _, k := range keys {
		if k >= want && (after == "" || k < after) {
			after = k
		}
		last = max(last, k)
	}
	return cmp.Or(after, last)
}

// setSelected changes the selection; moving to another task collapses the
// expanded row and clears the message, which described the row just left.
func (m *Model) setSelected(slug string) {
	if slug != m.selected {
		m.expanded = false
		m.message = ""
		m.restartArmed = ""
		m.dropLineStats()
	}
	m.selected = slug
}

// filteredTasks returns the tasks whose slug or display name matches the
// filter, in order; an empty filter returns m.tasks unchanged.
func (m *Model) filteredTasks() []task.Task {
	if m.filter == "" {
		return m.tasks
	}
	out := make([]task.Task, 0, len(m.tasks))
	for _, t := range m.tasks {
		if matchesFilter(t.Slug, m.filter) || matchesFilter(task.DisplayName(t.File, t.Slug), m.filter) {
			out = append(out, t)
		}
	}
	return out
}

// matchesFilter is every TUI filter's rule: a case-insensitive substring.
func matchesFilter(s, filter string) bool {
	return strings.Contains(strings.ToLower(s), strings.ToLower(filter))
}

// syncSelectionToFilter moves a hidden selection to the nearest visible row; a
// filter matching nothing leaves it, so clearing the filter restores it.
func (m *Model) syncSelectionToFilter() {
	visible := m.filteredTasks()
	for _, t := range visible {
		if t.Key() == m.selected {
			return
		}
	}
	if len(visible) > 0 {
		m.setSelected(nearestKey(taskKeys(visible), m.selected))
	}
}

// selectedIndex returns the current selection's position in the filtered
// task list, or -1 if nothing is selected or the filter hides it.
func (m *Model) selectedIndex() int {
	for i, t := range m.filteredTasks() {
		if t.Key() == m.selected {
			return i
		}
	}
	return -1
}

// selectedTask returns the task under the cursor within the filtered list,
// or false if there is none to act on.
func (m *Model) selectedTask() (task.Task, bool) {
	tasks := m.filteredTasks()
	idx := m.selectedIndex()
	if idx < 0 || idx >= len(tasks) {
		return task.Task{}, false
	}
	return tasks[idx], true
}

func (m *Model) moveCursor(delta int) {
	tasks := m.filteredTasks()
	if len(tasks) == 0 {
		return
	}
	idx := clamp(max(m.selectedIndex(), 0)+delta, 0, len(tasks)-1)
	m.setSelected(tasks[idx].Key())
	m.scrollTo(idx)
}

// moveToTop jumps to the first visible row; moving by the unfiltered length
// always clamps to an end.
func (m *Model) moveToTop() { m.moveCursor(-len(m.tasks)) }

func (m *Model) moveToBottom() { m.moveCursor(len(m.tasks)) }

// jumpToNext moves to the next task matching, wrapping around, and names kind
// in a message when there is no other match.
func (m *Model) jumpToNext(kind string, matches func(task.Task) bool) {
	tasks := m.filteredTasks()
	n := len(tasks)
	if n == 0 {
		return
	}
	idx := max(m.selectedIndex(), 0)
	for i := 1; i <= n; i++ {
		j := (idx + i) % n
		if matches(tasks[j]) {
			if j == idx {
				m.message = "already on the only " + kind + " task"
				return
			}
			m.setSelected(tasks[j].Key()) // clears the stale message too
			m.scrollTo(j)
			return
		}
	}
	m.message = "no " + kind + " tasks"
}

// scrollTo moves listOffset the minimum needed to keep idx within
// taskRowBudget rows.
func (m *Model) scrollTo(idx int) {
	rows := m.taskRowBudget()
	if rows <= 0 || idx < 0 {
		return
	}
	if idx < m.listOffset {
		m.listOffset = idx
	} else if idx >= m.listOffset+rows {
		m.listOffset = idx - rows + 1
	}
}

// renderWindow is the visible window of the filtered list, plus the expanded
// row's detail lines that fit and how many were cut. The cursor's row stays.
func (m *Model) renderWindow() (visible []task.Task, offset int, detail []string, more int) {
	tasks := m.filteredTasks()
	rows := m.taskRowBudget()
	if rows <= 0 || rows >= len(tasks) {
		visible, offset = tasks, 0
	} else {
		offset = clampOffset(m.listOffset, len(tasks), rows)
		visible = tasks[offset : offset+rows]
	}

	if !m.expanded {
		return visible, offset, nil, 0
	}
	selIdx := m.selectedIndex()
	if selIdx < offset || selIdx >= offset+len(visible) {
		return visible, offset, nil, 0 // selection not in this window; scrollTo should prevent this
	}
	all := m.detailLines(tasks[selIdx])
	total := len(all)
	if total == 0 {
		return visible, offset, nil, 0
	}
	if rows <= 0 {
		return visible, offset, all, 0 // no budget to enforce: show everything
	}

	selPos := selIdx - offset
	avail := rows - len(visible)
	before, after := selPos, len(visible)-selPos-1

	if total <= avail+before+after {
		// Everything fits once enough other rows are pushed out.
		if need := total - avail; need > 0 {
			dropAfter := min(need, after)
			need -= dropAfter
			dropBefore := min(need, before)
			visible = visible[dropBefore : len(visible)-dropAfter]
			offset += dropBefore
		}
		return visible, offset, all, 0
	}

	// Even dropping every other row is not enough: keep only the cursor's row
	// and spend one freed row on the "more" marker.
	visible = visible[before : len(visible)-after]
	offset += before
	maxAvail := rows - 1 // len(visible) is now 1: just the cursor's own row
	if maxAvail <= 0 {
		return visible, offset, nil, 0 // no room even for the marker
	}
	shown := maxAvail - 1
	return visible, offset, all[:shown], total - shown
}

// toggleExpand shows or hides the selected row's detail, gathering its line
// counts on open.
func (m *Model) toggleExpand() tea.Cmd {
	if m.selectedIndex() < 0 {
		return nil
	}
	m.expanded = !m.expanded
	if !m.expanded {
		m.dropLineStats()
		return nil
	}
	return m.loadLineStats()
}
