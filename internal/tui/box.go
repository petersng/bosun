package tui

import (
	"math"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/mattn/go-runewidth"

	"github.com/petersng/bosun/internal/preview"
)

// Popup boxes use the dashboard rules' heavy runes and blue, so they read as
// bosun's chrome. Their width follows the terminal between these bounds.
const (
	// boxMin is the narrowest box that keeps its margin; narrower runs edge to edge.
	boxMin = 40
	// boxEdgeMin is the narrowest terminal that holds a box; below it popups render flat.
	boxEdgeMin = 24
	// boxMax is the widest a column-layout popup grows.
	boxMax = 100
	// boxUncapped lets a popup (help) grow with the terminal, keeping its margin.
	boxUncapped = math.MaxInt

	// boxChrome is the cells a row spends on borders and their inner spaces.
	boxChrome = 4
	// boxMargin and boxRowMargin are the columns and rows left around a box.
	boxMargin    = 8
	boxRowMargin = 2
	// boxRows is the borders' two rows, which the flat fallback spends on its
	// title and a blank line, so the body's budget is the same either way.
	boxRows = 2
	// boxTitleChrome is what the top border spends around a title.
	boxTitleChrome = 6
)

// popupLines renders title and body as a centered box no wider than
// maxWidth, or flat when too narrow. cols <= 0 means an unsized terminal.
func popupLines(title string, body []string, rows, cols, maxWidth int, color bool) []string {
	width, ok := boxFits(cols, maxWidth)
	if !ok {
		return flatLines(title, body)
	}
	return centerLines(boxLines(title, body, width, color), rows, cols, width)
}

// overlayLines paints a title and body box over backdrop, clear of row keep
// when there is room (-1 for none), or falls back to flat lines.
func overlayLines(backdrop []string, title string, body []string, rows, cols, maxWidth, keep int, color bool) []string {
	width, ok := overlayFits(rows, cols, maxWidth)
	if !ok {
		return flatLines(title, body)
	}
	return overlayBox(backdrop, boxLines(title, body, width, color), rows, cols, width, keep)
}

// fittedLines renders title and body as a box filling a popup sized to it by
// the command that opened it, cropped to rows, or flat when too narrow.
func fittedLines(title string, body []string, rows, cols int, color bool) []string {
	if cols < boxEdgeMin {
		return flatLines(title, body)
	}
	lines := boxLines(title, body, cols, color)
	if rows > 0 && len(lines) > rows {
		lines = lines[:rows]
	}
	return lines
}

// fittedBodyWidth is the cells a body line of fittedLines may use.
func fittedBodyWidth(cols int) int {
	if cols < boxEdgeMin {
		return max(cols, 0)
	}
	return cols - boxChrome
}

// flatLines is a popup with no box: its title plainly above its body.
func flatLines(title string, body []string) []string {
	return append([]string{title, ""}, body...)
}

// popupBodyHeight is how many of a modal's rows a popup's body may use.
func popupBodyHeight(height int) int {
	if height <= 0 {
		return 0
	}
	return max(height-boxRows, 1)
}

// popupBodyWidth is a popup body's width: inside the box, or the whole
// terminal when too narrow for one.
func popupBodyWidth(cols, maxWidth int) int {
	if width, ok := boxFits(cols, maxWidth); ok {
		return width - boxChrome
	}
	return max(cols, 0)
}

// boxFits reports a box's width in a cols-wide terminal and whether one fits.
// Width ignores content, or the border would shift on every filter keystroke.
func boxFits(cols, maxWidth int) (int, bool) {
	if cols <= 0 {
		return min(boxMax, maxWidth), true
	}
	if width := min(cols-boxMargin, maxWidth); width >= boxMin {
		return width, true
	}
	return cols, cols >= boxEdgeMin
}

// overlayFits is boxFits for an overlay, which also needs a sized terminal.
func overlayFits(rows, cols, maxWidth int) (int, bool) {
	width, ok := boxFits(cols, maxWidth)
	return width, ok && rows > 0 && cols > 0
}

// overlayBodyWidth is what an overlaid popup's body wraps to.
func overlayBodyWidth(rows, cols, maxWidth int) int {
	if _, boxed := overlayFits(rows, cols, maxWidth); boxed {
		return popupBodyWidth(cols, maxWidth)
	}
	return max(cols, 0)
}

// overlayLayout is an overlaid popup measured once, so its view and scroll keys
// agree: width is the body's wrap width, rows its scroll height.
type overlayLayout struct{ width, rows int }

// overlayLayoutFor measures a popup after borders, footer and margin. An
// unsized terminal gets zero rows, which clipLines reads as unbounded.
func overlayLayoutFor(rows, cols, maxWidth, footerRows int) overlayLayout {
	l := overlayLayout{width: overlayBodyWidth(rows, cols, maxWidth)}
	if rows <= 0 {
		return l
	}
	chrome := boxRows + footerRows
	if _, boxed := overlayFits(rows, cols, maxWidth); boxed {
		chrome += boxRowMargin
	}
	l.rows = max(rows-chrome, 1)
	return l
}

// wrapPlain wraps plain prefix + s to width cells, hanging later lines under
// the text and breaking overlong words. Each line of a multi-line s wraps on
// its own; width zero leaves lines unwrapped.
func wrapPlain(prefix, s string, width int) []string {
	indent := runewidth.StringWidth(prefix)
	pad := strings.Repeat(" ", indent)
	var out []string
	for i, line := range strings.Split(s, "\n") {
		if i > 0 {
			prefix = pad
		}
		if width <= indent || runewidth.StringWidth(prefix+line) <= width {
			out = append(out, prefix+line)
			continue
		}
		for j, part := range strings.Split(ansi.Wrap(line, width-indent, ""), "\n") {
			if j == 0 {
				out = append(out, prefix+part)
				continue
			}
			out = append(out, pad+part)
		}
	}
	return out
}

// boxLines draws body in a box exactly width cells wide, titled in its top border.
func boxLines(title string, body []string, width int, color bool) []string {
	inner, content := max(width-2, 0), width-boxChrome
	lead, trail := paintRule(color, "┃")+" ", " "+paintRule(color, "┃")

	out := make([]string, 0, len(body)+boxRows)
	out = append(out, paintRule(color, "┏")+titledRule(title, inner, color)+paintRule(color, "┓"))
	for _, line := range body {
		out = append(out, lead+preview.FitCells(line, content)+trail)
	}
	return append(out, paintRule(color, "┗")+titledRule("", inner, color)+paintRule(color, "┛"))
}

// centerOffset is where a centered inner span starts, never negative.
func centerOffset(outer, inner int) int { return max((outer-inner)/2, 0) }

// overlayBox paints box into a copy of backdrop, centered and clear of row
// keep when possible. An unsized terminal returns box alone.
func overlayBox(backdrop, box []string, rows, cols, width, keep int) []string {
	if rows <= 0 || cols <= 0 {
		return box
	}
	top, left := boxTop(rows, len(box), keep), centerOffset(cols, width)
	out := make([]string, rows)
	copy(out, backdrop)
	for i, line := range box {
		if row := top + i; row < rows {
			out[row] = spliceCells(out[row], line, left, width, cols)
		}
	}
	return out
}

// spliceCells writes s over width cells of row from left, keeping both sides.
// Cuts measure display cells, since rows carry escapes.
func spliceCells(row, s string, left, width, cols int) string {
	return preview.FitCells(preview.FitCells(row, left)+s+preview.DropCells(row, left+width), cols)
}

// boxTop is a box's first row: centered, or just above or below row keep
// when centering covers it.
func boxTop(rows, height, keep int) int {
	top := centerOffset(rows, height)
	switch {
	case keep < top || keep >= top+height:
		return top
	case keep >= height:
		return keep - height
	case keep+1+height <= rows:
		return keep + 1
	}
	return top
}

// centerLines centers a width-wide box in the terminal. A box taller than
// the terminal keeps its top; a zero dimension means unbounded.
func centerLines(lines []string, rows, cols, width int) []string {
	if pad := centerOffset(cols, width); pad > 0 {
		indent := strings.Repeat(" ", pad)
		indented := make([]string, len(lines))
		for i, line := range lines {
			indented[i] = indent + line
		}
		lines = indented
	}
	if rows <= 0 {
		return lines
	}
	if len(lines) >= rows {
		return lines[:rows]
	}
	return padTo(append(make([]string, centerOffset(rows, len(lines))), lines...), rows)
}

// pickerLine is one lettered row of a popup picker, marked and bold on the
// cursor's row.
func pickerLine(color, cursor bool, letter rune, label string) string {
	if !cursor {
		return "  " + string(letter) + "  " + label
	}
	return paint(color, boldStyle, "▸ "+string(letter)+"  "+label)
}

// pickerLetter is the letter a picker key press picks, false for any other key
// or an alt chord.
func pickerLetter(msg tea.KeyMsg) (rune, bool) {
	if msg.Type != tea.KeyRunes || len(msg.Runes) != 1 || msg.Alt {
		return 0, false
	}
	return msg.Runes[0], true
}
