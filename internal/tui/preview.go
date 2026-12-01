package tui

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/key"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/mattn/go-runewidth"

	"github.com/petersng/bosun/internal/preview"
	"github.com/petersng/bosun/internal/render"
	"github.com/petersng/bosun/internal/task"
)

// previewDebounce delays a target switch so holding j down a list does not
// thrash pipe-pane.
const previewDebounce = 80 * time.Millisecond

// previewOpenTimeout bounds one stream open, so a wedged tmux socket surfaces
// as an explained failure instead of hanging.
const previewOpenTimeout = 10 * time.Second

// previewRetryAfter spaces reopens of one target: long enough not to hammer a
// wedged tmux or let two viewers trade a pane's pipe every poll, short enough
// that one hiccup clears on its own.
const previewRetryAfter = 5 * time.Second

// previewStream is the subset of *preview.Stream the preview uses, so tests
// can fake one without tmux or a VT emulator.
type previewStream interface {
	Frames() <-chan preview.Frame
	State() preview.State
	Err() error
	Close() error
	Scrollback(offset, height int) []string
	ScrollbackLen() int
}

// previewOpener opens the right kind of stream for t; tests substitute their own.
type previewOpener func(ctx context.Context, t task.Task) (previewStream, error)

// previewKind mirrors preview.TargetKind plus kindNone, deciding whether a
// retarget needs a new stream.
type previewKind int

const (
	kindLive previewKind = iota
	kindDead
	kindLog
	kindExplain
	kindNone // nothing selected
)

// kindFor maps preview.KindForStatus onto previewKind.
func kindFor(t task.Task) previewKind {
	switch preview.KindForStatus(t.Status) {
	case preview.TargetDead:
		return kindDead
	case preview.TargetLog:
		return kindLog
	case preview.TargetExplain:
		return kindExplain
	default:
		return kindLive
	}
}

// newPreviewOpener wraps preview.Source.OpenForTask as a previewOpener. The nil
// check matters: a boxed nil *preview.Stream is not a nil interface.
func newPreviewOpener(src preview.Source, worktrees string) previewOpener {
	return func(ctx context.Context, t task.Task) (previewStream, error) {
		s, err := src.OpenForTask(ctx, t, worktrees)
		if s == nil {
			return nil, err
		}
		return s, err
	}
}

// explanationFor is preview.ExplainTask prefixed with the task's slug.
func explanationFor(t task.Task) string {
	reason, ok := preview.ExplainTask(t)
	if !ok {
		return ""
	}
	return t.Slug + ": " + reason
}

// previewDebounceMsg fires previewDebounce after setTarget; a stale seq is ignored.
type previewDebounceMsg struct{ seq int }

// previewOpenedMsg carries a previewOpener's result. A stream whose seq is
// stale arrived after the selection moved on and is closed, not shown.
type previewOpenedMsg struct {
	seq    int
	stream previewStream
	err    error
}

// previewFrameMsg carries one frame from the current stream; ok is false once
// its channel closed.
type previewFrameMsg struct {
	seq   int
	frame preview.Frame
	ok    bool
}

// previewModel owns one stream at a time plus a per-task cache of the last
// frame, so revisiting a task paints instantly while a new stream connects.
type previewModel struct {
	open      previewOpener
	worktrees string
	now       func() time.Time // injectable clock, for "stale Ns" in tests

	task       task.Task
	targetSlug string
	targetKind previewKind
	seq        int

	stream       previewStream
	paneW, paneH int // pane geometry the current stream was opened at

	cache map[string]preview.Frame

	frame       preview.Frame
	state       preview.State
	err         error
	staleSince  time.Time
	explanation string

	openFailedAt time.Time // last failed open, so a later sync can retry it
	reopenedAt   time.Time // last reopen of this target, rate limiting the next

	scrollOffset int // lines back from live; 0 is live
}

// noSelection is the header when nothing is selected, as opposed to a filter
// matching nothing.
const noSelection = "no task selected"

// newPreviewModel builds an idle previewModel with no target.
func newPreviewModel(open previewOpener, worktrees string) previewModel {
	return previewModel{
		open: open, worktrees: worktrees, now: time.Now,
		cache: map[string]preview.Frame{}, explanation: noSelection,
	}
}

// setTarget points the preview at t, reopening only when the target changed or
// its stream needs replacing, and debouncing a switch. A cached frame paints at
// once, labeled stale until the new stream proves otherwise.
func (p *previewModel) setTarget(t task.Task) tea.Cmd {
	key := t.Key()
	kind := kindFor(t)
	same := key != "" && key == p.targetSlug && kind == p.targetKind
	p.task = t

	if same && !p.reopenDue() {
		return nil
	}

	p.targetSlug = key
	p.targetKind = kind

	old := p.stream
	p.stream = nil
	var closeOld tea.Cmd
	if old != nil {
		closeOld = closeStreamCmd(old)
	}

	if kind == kindExplain {
		p.armOpen() // nothing to open, but a stream still in flight must not paint
		p.explanation = explanationFor(t)
		p.frame = preview.Frame{}
		p.state, p.err = "", nil
		return closeOld
	}

	if same {
		// Keep the current explanation: an open can take previewOpenTimeout, and
		// blanking it would hide an outage the user is watching.
		p.reopenedAt = p.now()
		if p.state != preview.Stale {
			p.staleSince = p.now() // a resized live pane was not stale until now
		}
	} else {
		p.reopenedAt = time.Time{}
		p.explanation = ""
		p.err = nil
		p.staleSince = p.now()
		p.frame = p.cache[key] // the zero Frame for a task with none cached yet
	}
	p.state = preview.Stale // no reason yet; not a lie, just not proven live

	seq := p.armOpen()
	switch {
	case p.open == nil:
		return closeOld
	case same:
		return p.startOpen(seq, old) // no debounce: the cursor is not moving
	}
	return tea.Batch(closeOld, previewDebounceCmd(seq))
}

// armOpen starts a fresh open attempt and returns the seq an arriving stream
// must match; a superseded stream closes on arrival.
func (p *previewModel) armOpen() int {
	p.seq++
	p.openFailedAt = time.Time{}
	return p.seq
}

// reopenDue reports whether the target needs a new stream: it went Stale (another
// viewer took the pipe), its pane resized, or its last open failed. An open
// still in flight is none of these, so a poll never restarts one.
func (p previewModel) reopenDue() bool {
	if p.open == nil || !p.waitedSince(p.reopenedAt) {
		return false
	}
	if p.stream == nil {
		return !p.openFailedAt.IsZero() && p.waitedSince(p.openFailedAt)
	}
	return p.stream.State() == preview.Stale || p.resized()
}

// waitedSince reports whether previewRetryAfter has passed since at, treating
// zero as long ago, so a first reclaim is immediate and later ones are spaced.
func (p previewModel) waitedSince(at time.Time) bool {
	return at.IsZero() || p.now().Sub(at) >= previewRetryAfter
}

// clear points the preview at nothing, with reason as its header.
func (p *previewModel) clear(reason string) tea.Cmd {
	if p.targetSlug == "" && p.targetKind == kindNone {
		p.explanation = reason
		return nil
	}
	cmd := p.close()
	p.task = task.Task{}
	p.targetSlug, p.targetKind = "", kindNone
	p.openFailedAt = time.Time{}
	p.explanation = reason
	p.frame = preview.Frame{}
	p.state, p.err = "", nil
	return cmd
}

// resized reports whether a live pane's geometry changed since its stream
// opened. The emulator cannot reflow, so only a fresh capture repairs it.
func (p previewModel) resized() bool {
	return p.targetKind == kindLive && (p.task.Pane.Width != p.paneW || p.task.Pane.Height != p.paneH)
}

// apply routes the preview's async messages, shared by the dashboard and
// `bosun follow`.
func (p *previewModel) apply(msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case previewDebounceMsg:
		return p.applyDebounce(msg.seq)
	case previewOpenedMsg:
		return p.applyOpened(msg)
	case previewFrameMsg:
		return p.applyFrame(msg)
	}
	return nil
}

// applyDebounce opens the stream for seq unless a later setTarget superseded
// it, so one stream opens however many rows the cursor crossed.
func (p *previewModel) applyDebounce(seq int) tea.Cmd {
	if seq != p.seq || p.open == nil {
		return nil
	}
	return p.startOpen(seq, nil)
}

// startOpen opens the task's stream for seq, closing old first since a live
// stream's Close stops the pane's pipe and would kill a new one beside it.
func (p *previewModel) startOpen(seq int, old previewStream) tea.Cmd {
	p.paneW, p.paneH = p.task.Pane.Width, p.task.Pane.Height
	open, t := p.open, p.task
	return func() tea.Msg {
		if old != nil {
			_ = old.Close()
		}
		ctx, cancel := context.WithTimeout(context.Background(), previewOpenTimeout)
		defer cancel()
		s, err := open(ctx, t)
		return previewOpenedMsg{seq: seq, stream: s, err: err}
	}
}

// applyOpened installs an opener's result, or closes a stale one. A fresh
// stream reports Live before its first frame, so only applyFrame leaves Stale.
func (p *previewModel) applyOpened(msg previewOpenedMsg) tea.Cmd {
	if msg.seq != p.seq {
		if msg.stream != nil {
			return closeStreamCmd(msg.stream)
		}
		return nil
	}
	if msg.err != nil {
		// Recording the failure lets a later sync retry it.
		p.openFailedAt = p.now()
		p.explanation = fmt.Sprintf("%s: %v", p.taskName(), msg.err)
		return nil
	}
	p.openFailedAt = time.Time{}
	p.explanation = ""
	p.stream = msg.stream
	return waitPreviewFrameCmd(msg.seq, p.stream)
}

// applyFrame installs a frame from the current stream and waits for the next.
func (p *previewModel) applyFrame(msg previewFrameMsg) tea.Cmd {
	if msg.seq != p.seq || p.stream == nil || !msg.ok {
		return nil
	}
	p.frame = msg.frame
	p.cache[p.targetSlug] = msg.frame
	p.applyStreamState()
	return waitPreviewFrameCmd(msg.seq, p.stream)
}

// applyStreamState refreshes state and err from the stream, noting when it
// first went Stale for the header's "stale Ns".
func (p *previewModel) applyStreamState() {
	if p.stream == nil {
		return
	}
	state := p.stream.State()
	if state == preview.Stale && p.state != preview.Stale {
		p.staleSince = p.now()
	}
	p.state, p.err = state, p.stream.Err()
}

// close tears down the open stream on quit, or pipe-pane and its relay keep
// writing to a fifo nothing reads.
func (p *previewModel) close() tea.Cmd {
	if p.stream == nil {
		return nil
	}
	cmd := closeStreamCmd(p.stream)
	p.stream = nil
	return cmd
}

// scrollUp pages back through the emulator's scrollback.
func (p *previewModel) scrollUp(rows int) {
	if p.stream == nil {
		return
	}
	p.scrollOffset = clamp(p.scrollOffset+pageSize(rows), 0, p.stream.ScrollbackLen())
}

// scrollDown pages toward the live tail.
func (p *previewModel) scrollDown(rows int) {
	if p.scrollOffset == 0 {
		return
	}
	p.scrollOffset = max(p.scrollOffset-pageSize(rows), 0)
}

func (p *previewModel) liveTail() { p.scrollOffset = 0 }

// scrollWheel pages the scrollback for a mouse wheel event.
func (p *previewModel) scrollWheel(button tea.MouseButton, rows int) {
	switch button {
	case tea.MouseButtonWheelUp:
		p.scrollUp(rows)
	case tea.MouseButtonWheelDown:
		p.scrollDown(rows)
	}
}

// stateLabel is live, stale Ns (plus any error), final screen, or setup <repo>.
func (p previewModel) stateLabel() string {
	switch p.state {
	case preview.Live:
		return "live"
	case preview.Final:
		return "final screen"
	case preview.Setup:
		_, repo := preview.SetupTailTarget(p.worktrees, p.task)
		return "setup " + repo
	default: // preview.Stale, or "" before any stream has reported in yet
		secs := max(int(p.now().Sub(p.staleSince).Seconds()), 0)
		label := fmt.Sprintf("stale %ds", secs)
		if p.err != nil {
			label += ": " + p.err.Error()
		}
		return label
	}
}

// headerLine is the preview's title: the explanation, or the task and stream state.
func (p previewModel) headerLine() string {
	if p.explanation != "" {
		return p.explanation
	}
	return fmt.Sprintf("%s  ·  %s  ·  %s", p.taskName(), p.task.Status, p.stateLabel())
}

// taskName is the task's display name, falling back to its slug.
func (p previewModel) taskName() string {
	return task.DisplayName(p.task.File, p.task.Slug)
}

// bodyLines is the content below the header: nothing under an explanation,
// the live screen ending at the cursor, or a scrollback window when scrolled.
func (p previewModel) bodyLines(rows int) []string {
	if p.explanation != "" {
		return nil
	}
	if p.scrollOffset == 0 || p.stream == nil {
		return preview.WindowEndingAtCursor(p.frame, rows)
	}
	return p.stream.Scrollback(p.scrollOffset, rows)
}

// ruleStyle colors bosun's rules so they never read as one an agent drew.
var ruleStyle = render.Palette.Blue

// rulePaint is ruleStyle's escapes, cached so rules skip lipgloss.
var rulePaint = render.PaintOf(ruleStyle)

// paintRule is ruleStyle.Render(s) while color is on.
func paintRule(color bool, s string) string {
	if !color {
		return s
	}
	return rulePaint.Render(s)
}

// titledRule is a heavy rule cols wide with title set into it, or bare when the
// title is empty or does not fit. Only the rule glyphs are colored.
func titledRule(title string, cols int, color bool) string {
	const lead = "━━ "
	room := cols - runewidth.StringWidth(lead) - 1 // space after the title
	if title = render.Truncate(title, room); title == "" {
		return paintRule(color, strings.Repeat("━", cols))
	}
	return paintRule(color, lead) + title + paintRule(color, " "+strings.Repeat("━", room-runewidth.StringWidth(title)))
}

// thinRule is a blue "─" rule cols wide between the PR bar and column header,
// thin so heavy rules alone mark bosun's chrome apart from an agent's.
func thinRule(cols int, color bool) string {
	return paintRule(color, strings.Repeat("─", cols))
}

// view renders rows lines, titled rule then body, for the maximized preview
// and `bosun follow`.
func (p previewModel) view(rows, cols int, color bool) string {
	rule := titledRule(p.headerLine(), cols, color)
	return fitLines(append([]string{rule}, p.bodyLines(max(rows-1, 0))...), rows, cols)
}

// bodyView renders rows lines of body for the dashboard, leaving previewBodyPad
// blank so the output never sits flush against the bar below.
func (p previewModel) bodyView(rows, cols int) string {
	return fitLines(p.bodyLines(max(rows-previewBodyPad, 0)), rows, cols)
}

// fitLines pads lines to rows and fits each to cols cells. It writes a new
// slice since bodyLines can return the cached frame's own lines.
func fitLines(lines []string, rows, cols int) string {
	if rows > 0 {
		lines = padTo(lines, rows)
	}
	out := make([]string, len(lines))
	for i, l := range lines {
		out[i] = preview.FitCells(l, cols)
	}
	return strings.Join(out, "\n")
}

// footer is the maximized preview's key legend; leave names what esc does.
func (p previewModel) footer(keys keyMap, leave string) string {
	return hints(hint(keys.PreviewKeys.ScrollUp), hint(keys.PreviewKeys.ScrollDown), hint(keys.PreviewKeys.Live),
		hint(keys.PreviewKeys.Attach), hintAs(keys.Esc, leave))
}

func previewDebounceCmd(seq int) tea.Cmd {
	return tea.Tick(previewDebounce, func(time.Time) tea.Msg { return previewDebounceMsg{seq: seq} })
}

func waitPreviewFrameCmd(seq int, s previewStream) tea.Cmd {
	return func() tea.Msg {
		f, ok := <-s.Frames()
		return previewFrameMsg{seq: seq, frame: f, ok: ok}
	}
}

// closeStreamCmd runs Close off the update loop, since it waits on tmux.
func closeStreamCmd(s previewStream) tea.Cmd {
	return func() tea.Msg {
		_ = s.Close()
		return nil
	}
}

// previewOpenerFor builds the preview's opener from deps. A task with no live
// pane never reaches deps.Preview.Tmux, so test models can skip a tmux client.
func previewOpenerFor(deps Deps) previewOpener {
	return newPreviewOpener(deps.Preview, deps.Task.Paths.Worktrees)
}

// syncPreviewTarget points the preview at the selection, or says why there is
// none. It runs after every selection move or refresh, so the preview needs no poller.
func (m *Model) syncPreviewTarget() tea.Cmd {
	t, ok := m.selectedTask()
	if !ok {
		if m.filter != "" && len(m.tasks) > 0 {
			return m.preview.clear(fmt.Sprintf("no tasks match %q", m.filter))
		}
		return m.preview.clear(noSelection)
	}
	return m.preview.setTarget(t)
}

// handlePreviewMaxKey handles keys on the maximized preview, turning mouse
// reporting off on every way out.
func (m Model) handlePreviewMaxKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	leave := func() { m.screen = screenDashboard; m.preview.scrollOffset = 0 }
	switch {
	case msg.Type == tea.KeyEsc:
		leave()
		return m, tea.DisableMouse
	case key.Matches(msg, m.keys.PreviewKeys.Attach):
		leave()
		return m, tea.Batch(tea.DisableMouse, m.handleAttach())
	case key.Matches(msg, m.keys.Help):
		m.help = m.newHelpModel() // reads m.screen, so build it before moving
		m.screen = screenHelp
	case key.Matches(msg, m.keys.PreviewKeys.ScrollUp):
		m.preview.scrollUp(m.previewMaxRows())
	case key.Matches(msg, m.keys.PreviewKeys.ScrollDown):
		m.preview.scrollDown(m.previewMaxRows())
	case key.Matches(msg, m.keys.PreviewKeys.Live):
		m.preview.liveTail()
	}
	return m, nil
}

// handlePreviewMaxMouse scrolls the maximized preview on the mouse wheel.
func (m Model) handlePreviewMaxMouse(ev tea.MouseEvent) (tea.Model, tea.Cmd) {
	m.preview.scrollWheel(ev.Button, m.previewMaxRows())
	return m, nil
}

// previewMaxRows is the maximized preview's height, reserving the footer.
func (m Model) previewMaxRows() int { return m.modalHeight() }

// previewMaxView renders the preview over the whole terminal plus its footer.
func (m Model) previewMaxView() string {
	return m.preview.view(m.previewMaxRows(), m.termCols, m.color) + "\n" + m.preview.footer(m.keys, "back")
}
