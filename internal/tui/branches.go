package tui

import (
	"os"
	"slices"
	"strings"

	"github.com/charmbracelet/bubbles/key"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/petersng/bosun/internal/command"
	"github.com/petersng/bosun/internal/keymap"
	"github.com/petersng/bosun/internal/preview"
	"github.com/petersng/bosun/internal/render"
)

// Branches runs the pr key's popup until closed: it refreshes the PRs,
// then switches on each pick, showing any failure in the box. Keys come from
// b's branches table. A fitted popup was sized by BranchesPopupSize, so the
// box fills it.
func Branches(popup command.BranchesPopup, b keymap.Bindings, color bool) error {
	m := newBranchesModel(popup.Menu, b, color)
	m.refresh, m.switchTo, m.fitted = popup.Refresh, popup.Switch, popup.Fitted
	m.loading = popup.Refresh != nil
	m.home, _ = os.UserHomeDir()
	_, err := tea.NewProgram(m, tea.WithAltScreen()).Run()
	return err
}

// BranchesPopupSize is the popup a fitted box needs for menu: its widest row
// within branchesMinWidth and boxMax, and room for a warning the PR refresh
// or a switch may add.
func BranchesPopupSize(menu command.BranchesMenu, b keymap.Bindings) (width, height int) {
	m := newBranchesModel(menu, b, false)
	m.fitted, m.cols = true, boxMax
	body := m.lines()
	width = preview.CellWidth(branchesTitle+menu.Name) + branchesTitleChrome
	for _, line := range body {
		width = max(width, preview.CellWidth(line)+boxChrome)
	}
	height = len(body) + boxRows + branchesWarningRows - len(m.warningLines())
	return min(max(width, branchesMinWidth), boxMax), height
}

// branchesMinWidth is wide enough that a refusal naming a worktree path
// usually fits its two warning rows.
const branchesMinWidth = 64

// branchesWarningRows is the most rows a warning wraps to.
const branchesWarningRows = 2

// branchesTitleChrome is what the top border spends around the title.
const branchesTitleChrome = 6

// The popup's fixed text.
const (
	branchesTitle  = "Branches · "
	branchesNoPR   = "no PR"
	branchesNone   = "no branches recorded yet"
	branchesGap    = "  "
	branchesBusy   = "switching..."
	branchesLoad   = "loading pull requests..."
	branchesIndent = "    "
)

// branchesKeys are the popup's keys. Close also answers esc and ctrl+c.
type branchesKeys struct {
	Up, Down, Switch, Close key.Binding
}

func newBranchesKeys(b keymap.Bindings) branchesKeys {
	closeKeys := b.Keys(keymap.ScreenBranches, keymap.Close)
	return branchesKeys{
		Up:     bindingFor(b, keymap.ScreenBranches, keymap.Up),
		Down:   bindingFor(b, keymap.ScreenBranches, keymap.Down),
		Switch: bindingFor(b, keymap.ScreenBranches, keymap.Switch),
		Close:  key.NewBinding(key.WithKeys(slices.Concat(closeKeys, []string{esc, ctrlC})...), key.WithHelp(esc, "close")),
	}
}

// branchesModel is the pr key's popup: the task's branches and their PRs,
// with a cursor to pick one to switch to.
type branchesModel struct {
	menu       command.BranchesMenu
	keys       branchesKeys
	color      bool
	cursor     int
	refresh    func() command.BranchesMenu
	switchTo   command.BranchSwitcher
	loading    bool
	switching  bool
	closeAfter bool // closed while switching
	switchErr  string
	home       string // shortened to ~ in warnings
	rows, cols int
	// fitted draws the box edge to edge, from the top, in a popup sized to it.
	fitted bool
}

// newBranchesModel starts on the first branch other than the current one.
func newBranchesModel(menu command.BranchesMenu, b keymap.Bindings, color bool) branchesModel {
	cursor := max(slices.IndexFunc(menu.Rows, func(r command.BranchRow) bool { return !r.Current }), 0)
	return branchesModel{menu: menu, keys: newBranchesKeys(b), color: color, cursor: cursor}
}

// Init starts the PR refresh, if any.
func (m branchesModel) Init() tea.Cmd {
	if m.refresh == nil {
		return nil
	}
	refresh := m.refresh
	return func() tea.Msg { return branchesRefreshedMsg(refresh()) }
}

// branchesRefreshedMsg is the menu again once its PRs are refreshed.
type branchesRefreshedMsg command.BranchesMenu

// Update handles a resize and one key press at a time.
func (m branchesModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.rows, m.cols = msg.Height, msg.Width
	case tea.KeyMsg:
		switch {
		case key.Matches(msg, m.keys.Close):
			if m.switching {
				// Quitting now would kill the switch part way, so close once it lands.
				m.closeAfter = true
				return m, nil
			}
			return m, tea.Quit
		case key.Matches(msg, m.keys.Up):
			m.cursor = max(m.cursor-1, 0)
		case key.Matches(msg, m.keys.Down):
			m.cursor = max(min(m.cursor+1, len(m.menu.Rows)-1), 0)
		case key.Matches(msg, m.keys.Switch):
			if m.canSwitch() && !m.menu.Rows[m.cursor].Current {
				m.switching, m.switchErr = true, ""
				return m, m.switchCmd(m.menu.Rows[m.cursor].Branch)
			}
		}
	case branchesRefreshedMsg:
		m.loading = false
		m.setMenu(command.BranchesMenu(msg))
	case branchSwitchedMsg:
		m.switching = false
		m.markCurrent(msg.current)
		if msg.err == nil || m.closeAfter {
			return m, tea.Quit
		}
		m.switchErr = command.WarningLine(msg.err)
	}
	return m, nil
}

// canSwitch reports whether a pick may start a switch now: one is wired, no
// refresh or switch is running, and the cursor is on a row.
func (m branchesModel) canSwitch() bool {
	return m.switchTo != nil && !m.loading && !m.switching && m.cursor < len(m.menu.Rows)
}

// setMenu shows the refreshed menu, the cursor kept on its branch.
func (m *branchesModel) setMenu(menu command.BranchesMenu) {
	branch := ""
	if m.cursor < len(m.menu.Rows) {
		branch = m.menu.Rows[m.cursor].Branch
	}
	m.menu = menu
	if i := slices.IndexFunc(menu.Rows, func(r command.BranchRow) bool { return r.Branch == branch }); i >= 0 {
		m.cursor = i
	}
	m.cursor = max(min(m.cursor, len(menu.Rows)-1), 0)
}

// branchSwitchedMsg is a switch's outcome, as the BranchSwitcher reported it.
type branchSwitchedMsg struct {
	current string
	err     error
}

// switchCmd switches to branch off the update loop, since git takes a moment.
func (m branchesModel) switchCmd(branch string) tea.Cmd {
	return func() tea.Msg {
		current, err := m.switchTo(branch)
		return branchSwitchedMsg{current: current, err: err}
	}
}

// markCurrent makes branch the current row, none for "", and moves a cursor
// left on it to the first other row, as the popup opens.
func (m *branchesModel) markCurrent(branch string) {
	for i := range m.menu.Rows {
		m.menu.Rows[i].Current = m.menu.Rows[i].Branch == branch
	}
	if m.cursor < len(m.menu.Rows) && m.menu.Rows[m.cursor].Current {
		m.cursor = max(slices.IndexFunc(m.menu.Rows, func(r command.BranchRow) bool { return !r.Current }), 0)
	}
}

// View renders the popup box, flat when the terminal is too narrow for one.
func (m branchesModel) View() string {
	title := branchesTitle + m.menu.Name
	if !m.fitted {
		return strings.Join(popupLines(title, m.lines(), m.rows, m.cols, boxMax, m.color), "\n")
	}
	if m.cols < boxEdgeMin {
		return strings.Join(flatLines(title, m.lines()), "\n")
	}
	lines := boxLines(title, m.lines(), m.cols, m.color)
	if m.rows > 0 && len(lines) > m.rows {
		lines = lines[:m.rows]
	}
	return strings.Join(lines, "\n")
}

// bodyWidth is the cells a body line may use.
func (m branchesModel) bodyWidth() int {
	if !m.fitted {
		return popupBodyWidth(m.cols, boxMax)
	}
	if m.cols < boxEdgeMin {
		return max(m.cols, 0)
	}
	return m.cols - boxChrome
}

// lines are the popup's body: one row per branch with its PR URLs under it,
// any warning, and the footer. A narrow popup crops branch names, titles and
// URLs, never the PR words.
func (m branchesModel) lines() []string {
	style := render.ANSIBar(m.color)
	prs, titles := make([]string, len(m.menu.Rows)), make([]string, len(m.menu.Rows))
	branchW, prW, titleW := 0, 0, 0
	for i, r := range m.menu.Rows {
		prs[i], titles[i] = branchPRWords(r, style), branchPRTitle(r)
		branchW = max(branchW, preview.CellWidth(r.Branch))
		prW = max(prW, preview.CellWidth(prs[i]))
		titleW = max(titleW, preview.CellWidth(titles[i]))
	}
	room := m.bodyWidth() - preview.CellWidth("● ") - len(branchesGap) - prW
	branchCol := max(min(branchW, max(room/2, room-len(branchesGap)-titleW)), 0)
	titleCol := room - branchCol - len(branchesGap)

	var rows [][]string
	for i, r := range m.menu.Rows {
		marker, branch := "  ", padCells(render.Truncate(r.Branch, branchCol), branchCol)
		switch {
		case r.Current:
			marker = "● "
		case i == m.cursor:
			marker, branch = "▸ ", paint(m.color, boldStyle, branch)
		}
		line := marker + branch + branchesGap + prs[i]
		if titles[i] != "" && titleCol > 0 {
			line = marker + branch + branchesGap + padCells(prs[i], prW) + branchesGap + render.Truncate(titles[i], titleCol)
		}
		rows = append(rows, append([]string{line}, branchURLLines(r, m.color, m.bodyWidth())...))
	}
	if len(rows) == 0 && m.menu.Warning == "" {
		rows = append(rows, []string{branchesNone})
	}
	tail := []string{""}
	for _, line := range m.warningLines() {
		tail = append(tail, paint(m.color, render.Palette.Red, line))
	}
	tail = append(tail, m.footer())
	return append(m.visibleRows(rows, len(tail)), tail...)
}

// visibleRows is the window of lines of rows, each a branch's lines, a fitted
// popup clamped to its client has room for beside tail lines, scrolled to
// keep the cursor's branch in view.
func (m branchesModel) visibleRows(rows [][]string, tail int) []string {
	lines := slices.Concat(rows...)
	room := m.rows - boxRows - tail
	if !m.fitted || m.rows <= 0 || len(lines) <= room {
		return lines
	}
	room = max(room, 1)
	first := len(slices.Concat(rows[:min(m.cursor, len(rows))]...))
	last := first + len(rows[min(m.cursor, len(rows)-1)])
	start := min(max(min(last-room, len(lines)-room), 0), first)
	return lines[start : start+room]
}

// warningText is the switch's failure then the refresh's, home as ~.
func (m branchesModel) warningText() string {
	var parts []string
	for _, w := range []string{m.switchErr, m.menu.Warning} {
		if w != "" {
			parts = append(parts, w)
		}
	}
	text := strings.Join(parts, " · ")
	if m.home != "" {
		text = strings.ReplaceAll(text, m.home+"/", "~/")
	}
	return text
}

// warningLines are the warnings wrapped to the body, cropped to
// branchesWarningRows so a fitted popup still holds the box. The last row
// crops the text that is left, not the wrapped pieces, so no space appears
// where a word was broken.
func (m branchesModel) warningLines() []string {
	text := m.warningText()
	if text == "" {
		return nil
	}
	width := m.bodyWidth()
	lines := wrapPlain("", text, width)
	if len(lines) <= branchesWarningRows {
		return lines
	}
	kept := lines[:branchesWarningRows-1]
	rest := text
	for _, line := range kept {
		rest = rest[strings.Index(rest, line)+len(line):]
	}
	return append(kept, render.Truncate(strings.TrimLeft(rest, " "), width))
}

// footer names the switch key while some branch can be switched to.
func (m branchesModel) footer() string {
	switch {
	case m.switching:
		return branchesBusy
	case m.loading:
		return branchesLoad + " · " + esc + " close"
	}
	parts := []string{esc + " close"}
	canSwitch := slices.ContainsFunc(m.menu.Rows, func(r command.BranchRow) bool { return !r.Current })
	if h := hintAs(m.keys.Switch, "switch"); h != "" && canSwitch {
		parts = append([]string{h}, parts...)
	}
	return strings.Join(parts, " · ")
}

// branchPRWords are a row's PRs as the bar spells them, each led by its repo
// when the row spans several, or "no PR".
func branchPRWords(r command.BranchRow, style render.BarStyle) string {
	if len(r.PRs) == 0 {
		return branchesNoPR
	}
	words := make([]string, len(r.PRs))
	for i, pr := range r.PRs {
		words[i] = render.RecordedPRWords(pr, style)
		if len(r.PRs) > 1 && pr.Repo != "" {
			words[i] = pr.Repo + " " + words[i]
		}
	}
	return strings.Join(words, ", ")
}

// branchURLLines are a row's PR URLs, one line each under it, each led by its
// repo when the row spans several, and linked where color is on.
func branchURLLines(r command.BranchRow, color bool, width int) []string {
	var out []string
	for _, pr := range r.PRs {
		if pr.URL == "" {
			continue
		}
		text := pr.URL
		if len(r.PRs) > 1 && pr.Repo != "" {
			text = pr.Repo + " " + text
		}
		text = paint(color, faintStyle, render.Truncate(text, max(width-len(branchesIndent), 0)))
		if color {
			text = render.Hyperlink(pr.URL, text)
		}
		out = append(out, branchesIndent+text)
	}
	return out
}

// branchPRTitle is the title of a row's first PR that has one.
func branchPRTitle(r command.BranchRow) string {
	for _, pr := range r.PRs {
		if pr.Title != "" {
			return pr.Title
		}
	}
	return ""
}

// padCells pads s with spaces to width display cells.
func padCells(s string, width int) string {
	return s + strings.Repeat(" ", max(width-preview.CellWidth(s), 0))
}
