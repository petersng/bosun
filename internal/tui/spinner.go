package tui

import (
	"time"

	"github.com/charmbracelet/bubbles/spinner"
	tea "github.com/charmbracelet/bubbletea"
)

// loadingSpinner is MiniDot, one cell wide per frame. Only its frames are used,
// since spinner.Model's styling escapes would land inside headerView's clip.
var loadingSpinner = spinner.MiniDot

// loadingText is shared by the list and header while the first poll runs.
const loadingText = "loading tasks"

// spinnerTickMsg advances the spinner one frame.
type spinnerTickMsg time.Time

func spinnerTickCmd() tea.Cmd {
	return tea.Tick(loadingSpinner.FPS, func(t time.Time) tea.Msg { return spinnerTickMsg(t) })
}

// spinning reports whether the first poll, a removal or recheck, or a setup
// rerun is still running.
func (m *Model) spinning() bool {
	return !m.loaded || m.confirm.busy() || len(m.removals) > 0 || len(m.setupRuns) > 0
}

// startSpinner starts the tick chain unless one is already running, since a
// second chain would double the spinner's pace.
func (m *Model) startSpinner() tea.Cmd {
	if m.spinnerTicking {
		return nil
	}
	m.spinnerTicking = true
	return spinnerTickCmd()
}

// spinnerGlyph is the current frame, shared so every surface spins together.
func (m *Model) spinnerGlyph() string { return glyphAt(m.spinnerFrame) }

// glyphAt is the spinner's glyph at frame, for screens counting their own.
func glyphAt(frame int) string {
	return loadingSpinner.Frames[frame%len(loadingSpinner.Frames)]
}

// loadingLine stands in for the task count until the first poll lands;
// unstyled, so each caller clips it.
func (m *Model) loadingLine() string {
	return m.spinnerGlyph() + " " + loadingText
}
