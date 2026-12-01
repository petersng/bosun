// Package render turns task state into text and JSON. It imports lipgloss but
// never Bubble Tea, so the CLI never pulls in the TUI runtime.
package render

import (
	"fmt"
	"io"
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"

	"github.com/petersng/bosun/internal/git"
	"github.com/petersng/bosun/internal/task"
)

// colorRenderer is pinned via SetColorProfile (not WithProfile), since
// autodetection strips color for a pipe. ANSI256 keeps user colors, and codes
// 0-8 still render as basic escapes.
var colorRenderer = newColorRenderer()

func newColorRenderer() *lipgloss.Renderer {
	r := lipgloss.NewRenderer(io.Discard)
	r.SetColorProfile(termenv.ANSI256)
	return r
}

// NewStyle starts a style on the pinned renderer, for non-status text.
func NewStyle() lipgloss.Style {
	return colorRenderer.NewStyle()
}

// ansiReset is the reset every styled cell ends with.
const ansiReset = termenv.CSI + termenv.ResetSeq + "m"

// FillRow paints row on a background color, reopening it after every reset
// inside row so a styled cell does not end the fill.
func FillRow(row, color string) string {
	fill := PaintOf(NewStyle().Background(lipgloss.Color(color)))
	var b strings.Builder
	for s := range strings.SplitSeq(row, ansiReset) {
		b.WriteString(fill.Render(s))
	}
	return b.String()
}

// Palette is bosun's foreground colors, as ANSI codes so they degrade on a
// basic-color terminal.
var Palette = struct {
	Red, Green, Yellow, Blue, Magenta, Cyan, Grey lipgloss.Style
}{
	Red:     NewStyle().Foreground(lipgloss.Color("1")),
	Green:   NewStyle().Foreground(lipgloss.Color("2")),
	Yellow:  NewStyle().Foreground(lipgloss.Color("3")),
	Blue:    NewStyle().Foreground(lipgloss.Color("4")),
	Magenta: NewStyle().Foreground(lipgloss.Color("5")),
	Cyan:    NewStyle().Foreground(lipgloss.Color("6")),
	Grey:    NewStyle().Foreground(lipgloss.Color("8")),
}

// Styles, one per status: waiting bold yellow, running green, setup cyan,
// idle faint, stopped/exited grey, interrupted yellow, broken/orphan red.
var (
	styleWaiting  = Palette.Yellow.Bold(true)
	styleRunning  = Palette.Green
	styleSetup    = Palette.Cyan
	styleIdle     = colorRenderer.NewStyle().Faint(true)
	styleGrey     = Palette.Grey
	styleWarn     = Palette.Yellow
	styleAlarming = Palette.Red
	styleDefault  = colorRenderer.NewStyle()
)

// styleMarker is the attention marker's style: alarming red, bold.
var styleMarker = styleAlarming.Bold(true)

// markerPaint is styleMarker's escapes, cached for the per-row marker.
var markerPaint = PaintOf(styleMarker)

// Paint is a style's opening and closing escapes, taken once so a hot path can
// wrap text without lipgloss. It matches the style's Render only for one line
// of tab-free text and a style with no width, padding or space styling.
type Paint struct {
	open, close string
}

// PaintOf takes style's escapes by rendering a sentinel and splitting on it.
func PaintOf(style lipgloss.Style) Paint {
	open, close, _ := strings.Cut(style.Render("x"), "x")
	return Paint{open: open, close: close}
}

// Render wraps s in p's escapes.
func (p Paint) Render(s string) string {
	return p.open + s + p.close
}

// statusPaints caches statusStyle's escapes for every status in StatusOrder.
var statusPaints = func() map[task.Status]Paint {
	m := make(map[task.Status]Paint, len(StatusOrder))
	for _, s := range StatusOrder {
		m[s] = PaintOf(statusStyle(s))
	}
	return m
}()

// StatusPaint is statusStyle(s)'s escapes, cached; an unlisted status gets the
// default style's, which are none.
func StatusPaint(s task.Status) Paint {
	return statusPaints[s]
}

// statusStyle returns the lipgloss style for a status.
func statusStyle(s task.Status) lipgloss.Style {
	switch s {
	case task.StatusWaiting:
		return styleWaiting
	case task.StatusRunning:
		return styleRunning
	case task.StatusSetup:
		return styleSetup
	case task.StatusIdle:
		return styleIdle
	case task.StatusStopped, task.StatusExited:
		return styleGrey
	case task.StatusInterrupted:
		return styleWarn
	case task.StatusBroken, task.StatusOrphan:
		return styleAlarming
	default:
		return styleDefault
	}
}

// GitSummary renders non-zero staged, unstaged, untracked, conflicted and
// ahead counts, "clean" when all zero, or "?" when Unknown.
func GitSummary(s git.Status) string {
	if s.Unknown {
		return "?"
	}
	var parts []string
	add := func(mark string, n int) {
		if n > 0 {
			parts = append(parts, fmt.Sprintf("%s%d", mark, n))
		}
	}
	add("+", s.Staged)
	add("~", s.Unstaged)
	add("?", s.Untracked)
	add("!", s.Conflicted)
	add("^", s.AheadBase)
	if len(parts) == 0 {
		return "clean"
	}
	return strings.Join(parts, " ")
}
