package tui

import (
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/petersng/bosun/internal/command"
	"github.com/petersng/bosun/internal/preview"
	"github.com/petersng/bosun/internal/render"
)

// Actions runs the act key's popup and returns the confirmed pick, ok false
// when closed without one. Keys are fixed, since configurable ones could
// collide with the letters a PR's actions get. A fitted popup was sized by
// ActionsPopupSize, so the box fills it.
func Actions(menu command.ActionsMenu, color, fitted bool) (command.ActionItem, bool, error) {
	m := newActionsModel(menu, color)
	m.fitted = fitted
	final, err := tea.NewProgram(m, tea.WithAltScreen()).Run()
	if err != nil {
		return command.ActionItem{}, false, err
	}
	m = final.(actionsModel)
	if !m.picked {
		return command.ActionItem{}, false, nil
	}
	return m.menu.Items[m.cursor], true, nil
}

// ActionsPopupSize is the popup a fitted box needs for menu: its widest row or
// confirmation, so a question never wraps past the rows sized here, and its
// rows. A lone action that asks first opens on its question, which lines shows.
func ActionsPopupSize(menu command.ActionsMenu) (width, height int) {
	m := newActionsModel(menu, false)
	m.fitted, m.cols = true, boxMax
	body := m.lines()
	width = preview.CellWidth(actionsTitle) + boxTitleChrome
	for _, line := range body {
		width = max(width, preview.CellWidth(line)+boxChrome)
	}
	for _, it := range menu.Items {
		width = max(width, preview.CellWidth(it.Confirm)+boxChrome)
	}
	return min(max(width, boxMin), boxMax), len(body) + boxRows
}

// The popup's fixed text.
const (
	actionsTitle     = "actions"
	actionsNothing   = "nothing to do for this PR"
	actionsFooter    = "↑/↓ move   enter run   letter run   esc close"
	actionsBare      = "esc close"
	actionsConfirmed = "y yes   n/esc back"
	actionsMaxWidth  = boxMax
)

// actionsModel is the act key's popup: a list of the PR's actions, picked by
// letter or by cursor and enter, with a y/n step for any that confirms.
type actionsModel struct {
	menu       command.ActionsMenu
	color      bool
	cursor     int
	confirming bool
	// sole means the popup opened on its only action's question, so backing out
	// closes it.
	sole       bool
	picked     bool
	rows, cols int
	// fitted draws the box edge to edge, from the top, in a popup sized to it.
	fitted bool
}

// newActionsModel starts on the first runnable item (-1 when none), or on a
// lone action's question.
func newActionsModel(menu command.ActionsMenu, color bool) actionsModel {
	m := actionsModel{menu: menu, color: color, cursor: -1}
	m.cursor = m.nextRunnable(-1, 1)
	if i, ok := menu.Sole(); ok && menu.Items[i].Confirm != "" {
		m.cursor, m.confirming, m.sole = i, true, true
	}
	return m
}

// nextRunnable is the first runnable item past from in direction step, or
// from itself when there is none.
func (m actionsModel) nextRunnable(from, step int) int {
	for i := from + step; i >= 0 && i < len(m.menu.Items); i += step {
		if m.menu.Items[i].Runnable() {
			return i
		}
	}
	return from
}

// Init starts nothing.
func (m actionsModel) Init() tea.Cmd { return nil }

// Update handles a resize and one key press at a time.
func (m actionsModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.rows, m.cols = msg.Height, msg.Width
	case tea.KeyMsg:
		if msg.Type == tea.KeyCtrlC {
			return m, tea.Quit
		}
		if m.confirming {
			return m.confirmKey(msg)
		}
		return m.listKey(msg)
	}
	return m, nil
}

// listKey moves the cursor, runs an item by enter or letter, or closes.
func (m actionsModel) listKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.Type {
	case tea.KeyEsc:
		return m, tea.Quit
	case tea.KeyUp:
		m.cursor = m.nextRunnable(m.cursor, -1)
	case tea.KeyDown:
		m.cursor = m.nextRunnable(m.cursor, 1)
	case tea.KeyEnter:
		if m.cursor >= 0 {
			return m.choose(m.cursor)
		}
	case tea.KeyRunes:
		letter, ok := pickerLetter(msg)
		if !ok {
			break
		}
		if letter == 'q' {
			return m, tea.Quit
		}
		for i, it := range m.menu.Items {
			if it.Runnable() && it.Letter == letter {
				return m.choose(i)
			}
		}
	}
	return m, nil
}

// choose picks item i, asking first when it confirms.
func (m actionsModel) choose(i int) (tea.Model, tea.Cmd) {
	m.cursor = i
	if m.menu.Items[i].Confirm != "" {
		m.confirming = true
		return m, nil
	}
	m.picked = true
	return m, tea.Quit
}

// confirmKey answers the confirmation: y runs, n and esc go back (or close
// when opened on the question).
func (m actionsModel) confirmKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch {
	case msg.String() == "y":
		m.picked = true
		return m, tea.Quit
	case msg.String() == "n" || msg.Type == tea.KeyEsc:
		if m.sole {
			return m, tea.Quit
		}
		m.confirming = false
	}
	return m, nil
}

// View renders the popup box, flat when the terminal is too narrow for one.
func (m actionsModel) View() string {
	if m.fitted {
		return strings.Join(fittedLines(actionsTitle, m.lines(), m.rows, m.cols, m.color), "\n")
	}
	return strings.Join(popupLines(actionsTitle, m.lines(), m.rows, m.cols, actionsMaxWidth, m.color), "\n")
}

// bodyWidth is the cells a body line may use.
func (m actionsModel) bodyWidth() int {
	if m.fitted {
		return fittedBodyWidth(m.cols)
	}
	return popupBodyWidth(m.cols, actionsMaxWidth)
}

// lines are the popup's body: PR bar, confirmation or list, footer.
func (m actionsModel) lines() []string {
	out := []string{render.PRBar(m.menu.Bar, render.ANSIBar(m.color)), ""}
	switch {
	case m.confirming:
		out = append(out, wrapPlain("", m.menu.Items[m.cursor].Confirm, m.bodyWidth())...)
		return append(out, "", actionsConfirmed)
	case len(m.menu.Items) == 0:
		return append(out, actionsNothing, "", actionsBare)
	}
	for i, it := range m.menu.Items {
		out = append(out, m.itemLine(i, it))
	}
	footer := actionsFooter
	if m.cursor < 0 {
		footer = actionsBare
	}
	return append(out, "", footer)
}

// itemLine is one action row, dimmed for a hint that cannot be picked.
func (m actionsModel) itemLine(i int, it command.ActionItem) string {
	if !it.Runnable() {
		return "     " + paint(m.color, render.Palette.Grey, it.Label)
	}
	return pickerLine(m.color, i == m.cursor, it.Letter, it.Label)
}
