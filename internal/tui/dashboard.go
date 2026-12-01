package tui

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/charmbracelet/bubbles/key"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/petersng/bosun/internal/preview"
	"github.com/petersng/bosun/internal/render"
	"github.com/petersng/bosun/internal/task"
)

// listWidths sizes the dashboard's columns; AGENT, GIT and PROMPT live in the
// expanded row instead. Branch applies only before the first resize, after
// which columnWidths sizes BRANCH from what the others leave.
var listWidths = render.Widths{Marker: 1, Workspace: 14, Worktree: 32, Branch: 20, Status: 16}

// rowFixedWidth is the cursor plus every cell of w but BRANCH, the width
// columnWidths sizes BRANCH against.
func rowFixedWidth(w render.Widths) int {
	w.Branch = 0
	return colCursor + w.Fixed()
}

const (
	colCursor = 2

	// colRepo is a repo name's width in the expanded row, the remove
	// confirmation, and the diff screen.
	colRepo = 20

	// colBranchMin and colBranchMax bound BRANCH, the one flexible column: the
	// floor keeps it readable on 80 columns, the ceiling stops a gap opening
	// before STATUS on a wide terminal.
	colBranchMin = 10
	colBranchMax = 20

	// colPR fits a busy open PR's words, "#1234 💬 2 ✓ ◷ 3 ready"; PRCell
	// drops whole words past it.
	colPR = 22

	// colGitState fits "+99 ~99 ?99 !99 ^99", so line counts align across repos.
	colGitState = 20
)

// View renders the current screen.
func (m Model) View() string {
	switch m.screen {
	case screenHelp:
		return m.help.View(m.screenLines(m.help.from), m.termRows, m.termCols, m.color)
	case screenConfirm:
		return m.confirmView()
	case screenForm:
		return m.form.View(m.modalHeight(), m.termCols, m.color)
	case screenRename:
		return m.rename.View(m.modalHeight(), m.termCols, m.color)
	case screenProgress:
		return m.progress.View(m.keys.ProgressKeys, m.modalHeight())
	case screenSetupLog:
		return m.setupLog.View(m.keys, m.modalHeight())
	case screenDiff:
		visible := clipLines(m.diffScreenLines(), m.modalHeight(), m.diff.scroll)
		return strings.Join(visible, "\n")
	case screenPreviewMax:
		return m.previewMaxView()
	case screenSort:
		return m.sortView()
	default:
		return m.dashboardView()
	}
}

// screenLines renders s as the rows a popup is overlaid onto. The view is
// split rather than assembled, since the preview body is one multi-line block.
func (m *Model) screenLines(s screen) []string {
	if s == screenPreviewMax {
		return strings.Split(m.previewMaxView(), "\n")
	}
	return strings.Split(m.dashboardView(), "\n")
}

// boldStyle and faintStyle style the dashboard's chrome.
var (
	boldStyle  = render.NewStyle().Bold(true)
	faintStyle = render.NewStyle().Faint(true)
)

// faintPaint is faintStyle's escapes, cached for the per-row spinners.
var faintPaint = render.PaintOf(faintStyle)

// styled renders text in s while color is on. The pointer receiver avoids
// copying the whole Model several times per frame.
func (m *Model) styled(s lipgloss.Style, text string) string {
	return paint(m.color, s, text)
}

// paint styles text when color is on, for the dashboard and the files popup.
func paint(color bool, s lipgloss.Style, text string) string {
	if !color {
		return text
	}
	return s.Render(text)
}

// dashboardView renders the dashboard to fill the terminal exactly: preview,
// PR bar, list, then the status lines. Below dashboardChrome rows, where
// layoutFor returns a zero screenLayout, each region keeps its natural height.
func (m *Model) dashboardView() string {
	if m.termRows < dashboardChrome {
		return m.dashboardViewUnbounded()
	}
	var lines []string
	if m.layout.ShowPreview {
		lines = append(lines,
			titledRule(m.preview.headerLine(), m.termCols, m.color),
			m.preview.bodyView(m.layout.PreviewRows, m.termCols),
		)
	}
	lines = append(lines, m.listBarLines()...)
	lines = append(lines, padTo(m.listLines(), m.layout.ListRows)...)
	return strings.Join(append(lines, m.statusLines()...), "\n")
}

// dashboardViewUnbounded renders dashboardView's content with no region
// padded or clipped.
func (m *Model) dashboardViewUnbounded() string {
	lines := append(m.listBarLines(), m.listLines()...)
	return strings.Join(append(lines, m.statusLines()...), "\n")
}

// listBarLines are the listBarRows above the list: a heavy rule, which also
// closes the preview, then the PR bar.
func (m *Model) listBarLines() []string {
	return []string{titledRule("", m.termCols, m.color), m.prBarLine()}
}

// statusLines are the chrome rows under the list.
func (m *Model) statusLines() []string {
	return []string{m.messageLine(), titledRule("", m.termCols, m.color), m.headerView(), m.menuView()}
}

// listLines builds the list region's unpadded content: the filter box, then
// the task rows or the loading, empty or no-match state.
func (m *Model) listLines() []string {
	var lines []string
	if m.filtering || m.filter != "" {
		lines = append(lines, fmt.Sprintf("/%s", m.filter))
	}

	if !m.loaded {
		return append(lines, m.clip(m.loadingLine()))
	}

	visible, offset, detail, more := m.renderWindow()
	switch {
	case len(m.tasks) == 0:
		lines = append(lines, strings.Split(strings.TrimRight(m.emptyView(), "\n"), "\n")...)
	case len(visible) == 0:
		lines = append(lines, fmt.Sprintf("no tasks match %q", m.filter))
	default:
		lines = append(lines, thinRule(m.termCols, m.color), m.columnHeaderLine())
		selIdx := m.selectedIndex()
		for i, t := range visible {
			lines = append(lines, m.rowView(t))
			if m.expanded && offset+i == selIdx {
				lines = append(lines, detail...)
				if more > 0 {
					lines = append(lines, fmt.Sprintf("    +%d more", more))
				}
			}
		}
	}
	return lines
}

// listPrefixMax is the most lines listLines renders before a task row. screenLayout
// reserves all of them, so opening the filter cannot push a row off screen.
const listPrefixMax = 3

// listPrefixLines is how many of those lines render right now, which
// renderWindow and scrollTo size against.
func (m *Model) listPrefixLines() int {
	n := 0
	if m.filtering || m.filter != "" {
		n++
	}
	if len(m.tasks) > 0 && len(m.filteredTasks()) > 0 {
		n += 2
	}
	return n
}

// taskRowBudget is how many of screenLayout.ListRows are left for task rows after
// the prefix lines, never negative.
func (m *Model) taskRowBudget() int {
	return max(m.layout.ListRows-m.listPrefixLines(), 0)
}

// columnHeaderLine names the columns through rowLine, so it cannot drift from
// the cells under it.
func (m *Model) columnHeaderLine() string {
	return m.rowLine("  ", render.HeaderRow, render.Paint{})
}

// rowLine lays r out exactly as wide as the terminal, so a row never wraps and
// a filled row reaches the right edge. p colors STATUS while color is on.
func (m *Model) rowLine(cursor string, r render.Row, p render.Paint) string {
	line := cursor + r.Line(m.columnWidths(), p, m.color)
	if m.termCols <= 0 {
		return line
	}
	return preview.FitCells(line, m.termCols)
}

// columnWidths is listWidths plus PR while pr_status is on, with BRANCH taking
// what the terminal leaves, clamped to [colBranchMin, colBranchMax].
func (m *Model) columnWidths() render.Widths {
	w := listWidths
	if m.prColumn() {
		w.PR = colPR
	}
	if m.termCols > 0 {
		w.Branch = clamp(m.termCols-rowFixedWidth(w), colBranchMin, colBranchMax)
	}
	return w
}

// messageLine is the line under the list: transient feedback first, then a
// standing note about the selected row.
func (m *Model) messageLine() string {
	line := m.message
	if line == "" {
		line = m.selectedRowNote()
	}
	return m.clip(line)
}

// clip trims one line of plain text to the terminal width, if known.
func (m *Model) clip(s string) string {
	if m.termCols <= 0 {
		return s
	}
	return render.Truncate(s, m.termCols)
}

// padTo pads or truncates lines to exactly n; n <= 0 renders nothing.
func padTo(lines []string, n int) []string {
	if n <= 0 {
		return nil
	}
	if len(lines) >= n {
		return lines[:n]
	}
	out := make([]string, n)
	copy(out, lines)
	return out
}

// errLine is the error banner: the reason inline plus the keys that act on
// it, or the reason alone once details are shown. A branch warning is
// labeled, since it is not a poll failure.
func (m *Model) errLine() string {
	if !m.errVisible() {
		return ""
	}
	text := m.err.Error()
	var bw *branchWarningErr
	if errors.As(m.err, &bw) {
		text = "branch warning: " + text
	}
	if m.errDetail {
		return "! " + text
	}
	return "! " + hints(text, hintAs(m.keys.ErrorDetail, "details"), hintAs(m.keys.Remove, "dismiss"))
}

// selectedRowNote is a standing note on the selected row's state: a failed
// setup, a config warning, a missing agent binary, or a suggested name.
func (m *Model) selectedRowNote() string {
	t, ok := m.selectedTask()
	if !ok {
		return ""
	}
	if repo := render.SetupFailedRepo(t); repo != "" {
		return fmt.Sprintf("%s: setup failed in %s", t.Slug, repo) + m.setupLogHint()
	}
	note := m.notes[t.Key()]
	if note.warning != "" {
		return fmt.Sprintf("%s: %s", t.Slug, note.warning)
	}
	if note.binaryMissing {
		return fmt.Sprintf("%s: agent %q not found on PATH; fix config, then %s", t.Slug, t.File.Agent, m.restartHint(t.Slug))
	}
	if s := suggestion(t); s != "" {
		return m.suggestionNote(t.Slug, s)
	}
	return ""
}

// headerView shows the title, task count, per-status counts, filter matches
// and any non-default sort. Before the first poll it spins rather than claim a count.
func (m *Model) headerView() string {
	const title = "bosun"
	line := title + "  " + m.loadingLine()
	if m.loaded {
		line = fmt.Sprintf("%s  %d task%s", title, len(m.tasks), render.Plural(len(m.tasks)))
		if counts := countsLine(m.tasks); counts != "" {
			line += "  ·  " + counts
		}
		if len(m.tasks) == 0 && m.discovery != "" {
			line += "  ·  " + m.discovery
		}
		if m.filter != "" {
			line += fmt.Sprintf("  ·  %d matching %q", len(m.filteredTasks()), m.filter)
		}
		if note := m.sortNote(); note != "" {
			line += "  ·  " + note
		}
	}
	// Styling after the clip keeps the title's escapes out of the width it measures.
	line = m.clip(line)
	if rest, ok := strings.CutPrefix(line, title); ok {
		return m.styled(boldStyle, title) + rest
	}
	return line
}

// countsLine renders per-status counts in render.StatusOrder, then how many
// setups failed.
func countsLine(tasks []task.Task) string {
	counts := make(map[task.Status]int, len(render.StatusOrder))
	failed := 0
	for _, t := range tasks {
		counts[t.Status]++
		if render.SetupFailedRepo(t) != "" {
			failed++
		}
	}
	var parts []string
	for _, s := range render.StatusOrder {
		if n := counts[s]; n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", n, string(s)))
		}
	}
	if failed > 0 {
		parts = append(parts, fmt.Sprintf("%d setup failed", failed))
	}
	return strings.Join(parts, ", ")
}

// markedRow is t's row with the dashboard's own "!" reasons added, including
// an unreadable repo, which no column shows.
func (m *Model) markedRow(t task.Task) render.Row {
	r := render.RowFor(t)
	r.Attention = m.notes[t.Key()].warning != "" || m.belled(t) || t.HasRepoError() || suggestion(t) != ""
	return r
}

// flagged reports whether t's row shows the "!" marker.
func (m *Model) flagged(t task.Task) bool {
	return m.markedRow(t).Flagged()
}

// rowView renders one task row from render.RowFor, plus the dashboard's PR
// cell. The selected row is filled with selected_row_color, and a removal or
// setup rerun in flight spins in STATUS.
func (m *Model) rowView(t task.Task) string {
	selected := t.Key() == m.selected
	cursor := "  "
	switch {
	case selected && m.expanded:
		cursor = "v "
	case selected:
		cursor = "> "
	}

	r := m.markedRow(t)
	r.PR = m.prCell(t)
	p := render.StatusPaint(t.Status)
	if m.removals[t.Key()] {
		r.Label, p = m.spinnerGlyph()+" removing", faintPaint
	} else if m.setupRuns[taskSlug(t)] {
		r.Label, p = m.spinnerGlyph()+" setup", faintPaint
	}
	if selected && m.rowFilled() {
		return render.FillRow(m.rowLine(cursor, r, render.Paint{}), m.selectedRowColor())
	}
	return m.rowLine(cursor, r, p)
}

// detailLines renders the tab expansion: each repo's state, then task facts.
func (m *Model) detailLines(t task.Task) []string {
	lines := make([]string, 0, len(t.Repos)+1)
	for _, r := range t.Repos {
		// Clipped, since a repo error is git's stderr and could wrap.
		lines = append(lines, m.clip(repoDetailLine(r, m.lineCountsFor(t, r.Name))))
	}
	if summary := m.taskDetailLine(t); summary != "" {
		lines = append(lines, summary)
	}
	if t.File != nil && t.File.PreviousTitle != "" {
		lines = append(lines, m.clip("    was: "+t.File.PreviousTitle))
	}
	if s := suggestion(t); s != "" {
		lines = append(lines, m.clip("    suggested: "+s))
	}
	if t.File != nil && t.File.Prompt != "" {
		// Clipped, since a prompt may hold newlines and wrap off screen.
		lines = append(lines, m.clip("    prompt "+t.File.Prompt))
	}
	return lines
}

// repoDetailLine renders one expansion repo: its read error (never a made-up
// "clean"), or its git state then line counts.
func repoDetailLine(r task.RepoState, counts string) string {
	line := "    " + render.Cell(r.Name, colRepo) + " "
	if r.Err != nil {
		return line + "? " + r.Err.Error()
	}
	state := render.GitSummary(r.Status)
	if counts == "" {
		return line + state
	}
	return line + render.Cell(state, colGitState) + " " + counts
}

// taskDetailLine closes the expansion with the task directory, agent, age and
// setup result. Empty for a row with no task directory.
func (m *Model) taskDetailLine(t task.Task) string {
	if t.Dir == "" {
		return ""
	}
	parts := []string{t.Dir}
	if t.File != nil {
		if t.File.Name != "" {
			// The name took the list's WORKTREE cell, so the slug shows here.
			parts = append(parts, "slug "+t.Slug)
		}
		if t.File.Agent != "" {
			parts = append(parts, "agent "+t.File.Agent)
		}
		if !t.File.CreatedAt.IsZero() {
			parts = append(parts, "created "+render.FormatDuration(m.now().Sub(t.File.CreatedAt))+" ago")
		}
		parts = append(parts, "setup "+setupWord(t))
	}
	if marker := m.bells.marker(taskSlug(t)); !marker.At.IsZero() {
		word := "bell"
		if marker.Flagged {
			word = "flagged"
		}
		parts = append(parts, word+" "+render.FormatDuration(m.now().Sub(marker.At))+" ago")
	}
	return "    " + strings.Join(parts, " - ")
}

// setupWord says how a task's setup ended.
func setupWord(t task.Task) string {
	if repo := render.SetupFailedRepo(t); repo != "" {
		return "failed in " + repo
	}
	if t.File.Setup.State == task.SetupDone {
		return "ok"
	}
	if t.File.Setup.State.InProgress() && !t.Provisioning {
		return "interrupted"
	}
	return string(t.File.Setup.State)
}

// emptyView names the keys to get started and the config path.
func (m *Model) emptyView() string {
	press := joinPresent(", ", hintAs(m.keys.New, "to create one"), hintAs(m.keys.Help, "for help"))
	return fmt.Sprintf("no tasks yet\npress %s\nconfig: %s\n", press, m.deps.Task.Paths.Config)
}

// menuView is the error banner while one is pending, else the key menu.
func (m *Model) menuView() string {
	if text := m.errLine(); text != "" {
		return m.clip(text)
	}
	return m.keyMenu()
}

// menuSeparator is the gap between the key menu's entries.
const menuSeparator = "   "

// keyMenu fits the selected row's keys onto one line, closing with help. The
// fitted line is cached until one of its inputs changes.
func (m *Model) keyMenu() string {
	in := menuInput{helps: m.menuHelps(), last: m.keys.Help.Help(), cols: m.termCols, color: m.color}
	if m.menu == nil {
		return in.fit()
	}
	if m.menu.line == "" || !m.menu.in.equal(in) { // a fitted line is never empty
		*m.menu = menuLine{in: in, line: in.fit()}
	}
	return m.menu.line
}

// menuInput is everything the key menu line is fitted from.
type menuInput struct {
	helps []key.Help
	last  key.Help
	cols  int
	color bool
}

// menuLine caches the last fitted menu. Model copies share it by pointer,
// which is safe since the line depends on its input alone.
type menuLine struct {
	in   menuInput
	line string
}

// equal reports whether in and o fit the same menu line.
func (in menuInput) equal(o menuInput) bool {
	return in.last == o.last && in.cols == o.cols && in.color == o.color && slices.Equal(in.helps, o.helps)
}

// fit renders the menu line in describes.
func (in menuInput) fit() string {
	return fitMenu(in.helps, in.last, in.cols, "more", func(s lipgloss.Style, text string) string {
		return paint(in.color, s, text)
	})
}

// fitMenu fits helps onto one line, closing with last. Entries past cols drop
// whole from the end, and last's description becomes overflow when set.
func fitMenu(helps []key.Help, last key.Help, cols int, overflow string, style func(lipgloss.Style, string) string) string {
	entriesWidth := 0
	for _, h := range helps {
		entriesWidth += helpWidth(h) + len(menuSeparator)
	}
	fits := func() bool { return cols <= 0 || entriesWidth+helpWidth(last) <= cols }
	for len(helps) > 0 && !fits() {
		entriesWidth -= helpWidth(helps[len(helps)-1]) + len(menuSeparator)
		helps = helps[:len(helps)-1]
		if overflow != "" {
			last.Desc = overflow
		}
	}

	item := func(h key.Help) string { return style(boldStyle, h.Key) + " " + style(faintStyle, h.Desc) }
	items := make([]string, 0, len(helps)+1)
	for _, h := range helps {
		items = append(items, item(h))
	}
	line := strings.Join(append(items, item(last)), menuSeparator)
	if !fits() {
		return preview.CropANSI(line, cols)
	}
	return line
}

// menuHelps is every binding the key menu may show, dropping actions
// task.Allow refuses on the selected row.
func (m *Model) menuHelps() []key.Help {
	t, hasSelection := m.selectedTask()
	entries := m.keys.entries()
	helps := make([]key.Help, 0, len(entries))
	for _, e := range entries {
		if e.helpOnly || !e.binding.Enabled() {
			continue
		}
		if e.action != "" && hasSelection {
			if allow, _ := task.Allow(e.action, t); !allow {
				continue
			}
		}
		helps = append(helps, e.binding.Help())
	}
	return helps
}

// helpWidth is one key menu entry's width: its key, a space, and its description.
func helpWidth(h key.Help) int {
	return ansi.StringWidth(h.Key) + 1 + ansi.StringWidth(h.Desc)
}
