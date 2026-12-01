package tui

import (
	"slices"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/petersng/bosun/internal/notify"
	"github.com/petersng/bosun/internal/task"
)

// Bell notification for the dashboard and `bosun follow`, which are not tmux
// clients, so the tmux hook cannot reach them; they read markers on their poll.

// bellWatch remembers which markers have sounded, since a marker stays on
// disk until its task is seen and would otherwise ring every poll.
type bellWatch struct {
	sounded map[string]notify.Marker
	seeded  bool
}

// poll records this poll's markers and rings once for any new bell, named by
// bellName. The first poll only seeds, so markers written while nothing
// watched never sound, and a flag the user set never does.
func (w *bellWatch) poll(deps Deps, tasks []task.Task) tea.Cmd {
	pending, ok := pendingBells(deps)
	if !ok {
		// Keep the sounded set, or the next good poll rings every marker again.
		return nil
	}
	var fresh []string
	for slug, marker := range pending {
		if !marker.Flagged && marker.At.After(w.sounded[slug].At) {
			fresh = append(fresh, slug)
		}
	}
	w.sounded = pending
	seeded := w.seeded
	w.seeded = true
	if len(fresh) == 0 || !seeded || deps.Bell == nil {
		return nil
	}
	return func() tea.Msg {
		slices.Sort(fresh)
		names := make([]string, len(fresh))
		for i, slug := range fresh {
			names[i] = bellName(deps, tasks, slug)
		}
		deps.Bell(names)
		return nil
	}
}

// bellName is slug's display name from its row in tasks, else from task.json.
func bellName(deps Deps, tasks []task.Task, slug string) string {
	for _, t := range tasks {
		if t.File != nil && taskSlug(t) == slug {
			return task.DisplayName(t.File, slug)
		}
	}
	return task.NameOf(deps.Task.Paths.Worktrees, slug)
}

// marker is slug's marker, zero when it has none.
func (w bellWatch) marker(slug string) notify.Marker { return w.sounded[slug] }

// pendingBells is every task's marker, by slug; ok is false only when the
// bells directory exists and could not be read.
func pendingBells(deps Deps) (map[string]notify.Marker, bool) {
	if deps.Task.Paths.Bells == "" {
		return nil, true
	}
	pending, err := notify.Pending(deps.Task.Paths.Bells)
	if err != nil {
		return nil, false
	}
	return pending, true
}

// belled reports whether t still has a bell or flag marker, cleared once the
// user attaches, opens its shell or restarts it.
func (m *Model) belled(t task.Task) bool {
	return !m.bells.marker(taskSlug(t)).At.IsZero()
}
