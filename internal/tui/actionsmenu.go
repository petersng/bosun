package tui

import (
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/petersng/bosun/internal/command"
	"github.com/petersng/bosun/internal/preview"
	"github.com/petersng/bosun/internal/render"
)

// Actions runs the act key's popup and returns the confirmed pick, ok false
// when closed without one or when popup.Run ran it. Keys are fixed, since
// configurable ones could collide with the letters a PR's actions get. A
// fitted popup was sized by ActionsPopupSize, so the box fills it.
func Actions(popup command.ActionsPopup, color bool) (command.ActionItem, bool, error) {
	m := newActionsPopupModel(popup, color)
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
		if it.Kind == render.ActionOpen {
			width = max(width, actionsLinkWidth+boxChrome)
		}
	}
	return min(max(width, boxMin), boxMax), len(body) + boxRows
}

// The popup's fixed text.
const (
	actionsTitle     = "actions"
	actionsNothing   = "nothing to do for this PR"
	actionsFooter    = "↑↓/jk move   enter run   letter run   esc close"
	actionsBare      = "esc close"
	actionsConfirmed = "y yes   n/esc back"
	actionsDone      = "enter close"
	actionsWait      = "esc close when done"
	actionsMaxWidth  = boxMax
	// actionsLinkWidth holds the line bosun pr prints for a new PR, its repo
	// and link, so the link is not broken across rows.
	actionsLinkWidth = 64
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
	// run carries out a pick inside the box, nil when the caller runs it.
	run command.ActionRunner
	// running is a pick under way; closeAfter closes once it is done.
	running, closeAfter bool
	// done shows result, the pick's message or, when failed, its failure.
	done, failed bool
	result       string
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

// newActionsPopupModel is newActionsModel for popup: it opens on a warning,
// or, when it runs picks itself, runs a lone action that asks nothing at once.
func newActionsPopupModel(popup command.ActionsPopup, color bool) actionsModel {
	m := newActionsModel(popup.Menu, color)
	m.fitted, m.run = popup.Fitted, popup.Run
	if popup.Warning != "" {
		m.done, m.failed, m.result = true, true, popup.Warning
	} else if i, ok := popup.Menu.Sole(); ok && m.run != nil && popup.Menu.Items[i].Confirm == "" {
		m.cursor, m.running = i, true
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

// Init starts a lone action that needs no question.
func (m actionsModel) Init() tea.Cmd {
	if m.running {
		return m.runCmd()
	}
	return nil
}

// actionRanMsg is a pick's outcome, as the ActionRunner reported it.
type actionRanMsg struct {
	message string
	err     error
}

// runCmd runs the cursor's item off the update loop, since GitHub takes a moment.
func (m actionsModel) runCmd() tea.Cmd {
	run, item := m.run, m.menu.Items[m.cursor]
	return func() tea.Msg {
		message, err := run(item)
		return actionRanMsg{message: message, err: err}
	}
}

// Update handles a resize and one key press at a time.
func (m actionsModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.rows, m.cols = msg.Height, msg.Width
	case actionRanMsg:
		m.running = false
		if (msg.err == nil && msg.message == "") || m.closeAfter {
			return m, tea.Quit
		}
		m.done, m.result = true, msg.message
		if msg.err != nil {
			m.failed, m.result = true, msg.err.Error()
		}
	case tea.KeyMsg:
		switch {
		case m.running:
			if msg.Type == tea.KeyCtrlC || msg.Type == tea.KeyEsc || msg.String() == "q" {
				// Quitting now would kill the action part way, so close once it lands.
				m.closeAfter = true
			}
			return m, nil
		case m.done:
			if msg.Type == tea.KeyEnter || msg.Type == tea.KeyCtrlC || msg.Type == tea.KeyEsc || msg.String() == "q" {
				return m, tea.Quit
			}
			return m, nil
		case msg.Type == tea.KeyCtrlC:
			return m, tea.Quit
		case m.confirming:
			return m.confirmKey(msg)
		}
		return m.listKey(msg)
	}
	return m, nil
}

// start runs item i inside the box when the popup runs picks, else returns
// it as the pick.
func (m actionsModel) start(i int) (tea.Model, tea.Cmd) {
	m.cursor, m.confirming = i, false
	if m.run == nil {
		m.picked = true
		return m, tea.Quit
	}
	m.running = true
	return m, m.runCmd()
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
		switch letter {
		case 'q':
			return m, tea.Quit
		case 'k':
			m.cursor = m.nextRunnable(m.cursor, -1)
			return m, nil
		case 'j':
			m.cursor = m.nextRunnable(m.cursor, 1)
			return m, nil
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
	return m.start(i)
}

// confirmKey answers the confirmation: y runs, n and esc go back (or close
// when opened on the question).
func (m actionsModel) confirmKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch {
	case msg.String() == "y":
		return m.start(m.cursor)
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

// lines are the popup's body: PR bar, confirmation or list, footer. A pick
// run inside the box shows its progress, then its outcome without the bar,
// which it may have left stale.
func (m actionsModel) lines() []string {
	if m.done {
		out := wrapPlain("", m.result, m.bodyWidth())
		if m.failed {
			for i, line := range out {
				out[i] = paint(m.color, render.Palette.Red, line)
			}
		}
		return append(out, "", actionsDone)
	}
	out := []string{render.PRBar(m.menu.Bar, render.ANSIBar(m.color)), ""}
	switch {
	case m.running:
		progress := m.menu.Items[m.cursor].Progress
		if progress == "" {
			progress = m.menu.Items[m.cursor].Label + "..."
		}
		out = append(out, wrapPlain("", progress, m.bodyWidth())...)
		return append(out, "", actionsWait)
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
