package tui

import (
	"strings"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/petersng/bosun/internal/task"
)

// renameModel is the one-field popup that sets a task's display name, shown
// in place of its slug in the list and status bar.
type renameModel struct {
	slug  string
	dir   string
	input textinput.Model

	err string

	// suggested means the field opened on a topic suggestion, which esc dismisses.
	suggested bool

	canceled  bool
	submitted bool
}

const renameFooter = "enter save   esc cancel"

const renameHint = "an empty name goes back to the automatic one"

const renameSuggestedHint = "enter takes the suggested name, esc keeps the current label"

// renameDoneMsg carries the result of writing a task's name.
type renameDoneMsg struct {
	slug string
	err  error
}

// newRenameModel builds the popup for t, prefilled with a topic suggestion,
// else its current name.
func newRenameModel(t task.Task) renameModel {
	in := textinput.New()
	in.Prompt = ""
	in.CharLimit = task.MaxNameLen
	s := suggestion(t)
	switch {
	case s != "":
		in.SetValue(s)
	case t.File != nil:
		in.SetValue(t.File.Name)
	}
	in.Focus()
	return renameModel{slug: t.Slug, dir: t.Dir, input: in, suggested: s != ""}
}

// Update handles one key press: esc cancels, enter validates with the CLI's
// own rule and submits, and anything else types into the field.
func (r renameModel) Update(msg tea.Msg) (renameModel, tea.Cmd) {
	key, ok := msg.(tea.KeyMsg)
	if !ok {
		return r, nil
	}
	switch key.Type {
	case tea.KeyEsc:
		r.canceled = true
		return r, nil
	case tea.KeyEnter:
		if _, err := task.CleanName(r.input.Value()); err != nil {
			r.err = err.Error()
			return r, nil
		}
		r.submitted = true
		return r, nil
	}
	var cmd tea.Cmd
	r.input, cmd = r.input.Update(msg)
	r.err = ""
	return r, cmd
}

const renameMaxWidth = boxMax

// View renders the field in a centered popup box.
func (r renameModel) View(height, cols int, color bool) string {
	return strings.Join(popupLines(r.title(), r.lines(popupBodyWidth(cols, renameMaxWidth)), height, cols, renameMaxWidth, color), "\n")
}

func (r renameModel) title() string { return "rename " + r.slug }

// lines are the popup's body. A refusal replaces the hint rather than adding
// a row, so the box keeps one height.
func (r renameModel) lines(width int) []string {
	out := []string{"name  " + r.input.View(), ""}
	switch {
	case r.err == "" && r.suggested:
		out = append(out, wrapPlain("", renameSuggestedHint, width)...)
	case r.err == "":
		out = append(out, wrapPlain("", renameHint, width)...)
	default:
		out = append(out, wrapPlain("x ", r.err, width)...)
	}
	return append(out, "", renameFooter)
}

// handleRename opens the popup for the selected task, if task.Allow permits.
func (m *Model) handleRename() tea.Cmd {
	t, ok := m.selectedTask()
	if !ok {
		return nil
	}
	if allow, reason := task.Allow(task.ActionRename, t); !allow {
		m.message = reason
		return nil
	}
	m.rename = newRenameModel(t)
	m.screen = screenRename
	m.message = ""
	return textinput.Blink
}

// handleRenameKey routes a key to the popup: esc closes it, dismissing any
// suggestion, and enter writes the name, both off the update loop.
func (m Model) handleRenameKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	var cmd tea.Cmd
	m.rename, cmd = m.rename.Update(msg)
	switch {
	case m.rename.canceled:
		var dismiss tea.Cmd
		if m.rename.suggested {
			dismiss = dismissCmd(m.rename.dir, m.rename.slug)
			m.actions++
		}
		m.screen, m.rename = screenDashboard, renameModel{}
		return m, dismiss
	case m.rename.submitted:
		write := renameCmd(m.rename.dir, m.rename.slug, m.rename.input.Value())
		m.screen, m.rename = screenDashboard, renameModel{}
		m.actions++
		return m, write
	}
	return m, cmd
}

// renameCmd writes the name off the update loop, since it locks the task dir.
func renameCmd(dir, slug, name string) tea.Cmd {
	return func() tea.Msg {
		_, err := task.Rename(dir, name)
		return renameDoneMsg{slug: slug, err: err}
	}
}

// dismissCmd dismisses dir's suggested name, reporting back like a rename so
// the next poll clears the row's marker.
func dismissCmd(dir, slug string) tea.Cmd {
	return func() tea.Msg {
		_, err := task.DismissSuggestion(dir)
		return renameDoneMsg{slug: slug, err: err}
	}
}
