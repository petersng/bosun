package tui

import (
	"time"

	"github.com/charmbracelet/bubbles/key"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/petersng/bosun/internal/task"
)

// Follow runs the maximized preview as its own program for `bosun follow
// <task>`, reusing the dashboard's previewModel so the two never drift.
func Follow(deps Deps, t task.Task) (attach bool, err error) {
	final, err := tea.NewProgram(newFollowModel(deps, t), tea.WithAltScreen(), tea.WithMouseCellMotion()).Run()
	fm, _ := final.(followModel)
	return fm.attach, err
}

// followModel is Follow's root model: one previewModel pointed at one task.
type followModel struct {
	deps    Deps
	keys    keyMap
	preview previewModel
	initCmd tea.Cmd
	retry   time.Duration // how often a stalled stream is offered a reopen

	// bells rings for any task wanting attention, not only the followed one,
	// since the tmux notify hook cannot reach a non-client terminal.
	bells bellWatch

	rows, cols int
	attach     bool
	color      bool // colors the rule above the preview, from Deps.NoColor
}

func newFollowModel(deps Deps, t task.Task) followModel {
	m := followModel{
		deps: deps,
		keys: newKeyMap(bindingsFor(deps.Task.Cfg)), preview: newPreviewModel(previewOpenerFor(deps), deps.Task.Paths.Worktrees),
		retry: pollIntervalFor(deps), color: !deps.NoColor,
	}
	m.initCmd = m.preview.setTarget(t)
	return m
}

// Init opens the stream setTarget asked for and starts the retry tick.
func (m followModel) Init() tea.Cmd { return tea.Batch(m.initCmd, tickStatusCmd(m.retry)) }

// Update handles resize, the retry tick, the preview lifecycle, keys and the
// wheel. enter also tells the caller to attach; every exit closes the stream
// first, or the fifo leaks.
func (m followModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.rows, m.cols = msg.Height, msg.Width
		return m, nil

	case tickStatusMsg:
		// The only poll here: it offers a stalled stream the reopen (paced by
		// previewRetryAfter) and drives the bell watch.
		return m, tea.Batch(m.preview.setTarget(m.preview.task), m.bells.poll(m.deps, nil), tickStatusCmd(m.retry))

	case previewDebounceMsg, previewOpenedMsg, previewFrameMsg:
		return m, m.preview.apply(msg)

	case tea.KeyMsg:
		switch {
		case msg.Type == tea.KeyEsc, msg.Type == tea.KeyCtrlC:
			return m, quitAfterClose(m.preview.close())
		case key.Matches(msg, m.keys.PreviewKeys.Attach):
			m.attach = true
			return m, quitAfterClose(m.preview.close())
		case key.Matches(msg, m.keys.PreviewKeys.ScrollUp):
			m.preview.scrollUp(m.bodyRows())
		case key.Matches(msg, m.keys.PreviewKeys.ScrollDown):
			m.preview.scrollDown(m.bodyRows())
		case key.Matches(msg, m.keys.PreviewKeys.Live):
			m.preview.liveTail()
		}

	case tea.MouseMsg:
		m.preview.scrollWheel(msg.Button, m.bodyRows())
	}
	return m, nil
}

// bodyRows is how many rows the preview renders into: everything but the footer.
func (m followModel) bodyRows() int { return max(m.rows-1, 0) }

// View renders exactly the terminal's height with the footer last.
func (m followModel) View() string {
	return m.preview.view(m.bodyRows(), m.cols, m.color) + "\n" + m.preview.footer(m.keys, "exit")
}
