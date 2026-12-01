package tui

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	"github.com/charmbracelet/bubbles/key"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/petersng/bosun/internal/task"
	"github.com/petersng/bosun/internal/tmux"
)

// progressBufferSize bounds the Progress callback's channel, which only decouples
// it from the Bubble Tea loop; Create never calls Progress concurrently.
const progressBufferSize = 64

// progressTailLines caps each repo's kept output so a long setup cannot grow the model.
const progressTailLines = 8

// progressEventMsg carries one task.ProgressEvent tagged with its creation's
// slug, so an event never lands on another in-flight creation's screen.
type progressEventMsg struct {
	slug string
	ev   task.ProgressEvent
}

// creationDoneMsg carries task.Create's return values once it finishes.
type creationDoneMsg struct {
	slug string
	file *task.File
	err  error

	// launched records a reported launch whose launchedMsg may still follow.
	launched bool
}

// launchedMsg carries the result of starting a creation's agent.
type launchedMsg struct {
	slug string
	err  error
}

// announceTimeout keeps a wedged tmux server from holding up the creation's result.
const announceTimeout = 5 * time.Second

// sendProgress delivers ev without blocking Create, dropping the oldest queued
// event when full, since task.json and the setup logs are the source of truth.
func sendProgress(ch chan task.ProgressEvent, ev task.ProgressEvent) {
	for {
		select {
		case ch <- ev:
			return
		default:
		}
		select {
		case <-ch:
		default:
		}
	}
}

// createCmd runs task.Create in the background and closes c's channels so their
// pumps stop. An agent started early hears the setup result from here, since
// the dashboard is suspended behind it.
func createCmd(ctx context.Context, deps task.Deps, client tmux.Client, req task.CreateRequest, c creation) tea.Cmd {
	return func() tea.Msg {
		defer close(c.ch)
		defer close(c.launched)
		file, err := task.Create(ctx, deps, req)
		if file != nil && c.earlyRequested() {
			announceSetup(client, deps.Paths.Worktrees, file)
		}
		return creationDoneMsg{slug: req.Slug, file: file, err: err, launched: c.launchSent.Load()}
	}
}

// waitForLaunch reports slug's agent launch, or nothing when the creation ended without one.
func waitForLaunch(slug string, launched <-chan error) tea.Cmd {
	return func() tea.Msg {
		err, ok := <-launched
		if !ok {
			return nil
		}
		return launchedMsg{slug: slug, err: err}
	}
}

// announceSetup shows f's setup result on every client attached to its agent.
func announceSetup(client tmux.Client, worktrees string, f *task.File) {
	ctx, cancel := context.WithTimeout(context.Background(), announceTimeout)
	defer cancel()
	_ = client.Announce(ctx, task.SessionName(f.Slug), "bosun: "+task.SetupResult(worktrees, f))
}

// waitForProgress reads one event off slug's channel; Update re-arms it on
// progressEventMsg. A closed channel yields no message, ending the pump.
func waitForProgress(slug string, ch chan task.ProgressEvent) tea.Cmd {
	return func() tea.Msg {
		ev, ok := <-ch
		if !ok {
			return nil
		}
		return progressEventMsg{slug: slug, ev: ev}
	}
}

// repoProgress accumulates one repo's creation progress. done counts finished
// commands, since on disk commands holds the whole planned list.
type repoProgress struct {
	name       string
	worktreeOK bool
	commands   []string
	done       int
	failed     bool
	exit       int
	tail       []string
}

func (r *repoProgress) pushTail(line string) {
	if line == "" {
		return
	}
	r.tail = append(r.tail, line)
	if len(r.tail) > progressTailLines {
		r.tail = r.tail[len(r.tail)-progressTailLines:]
	}
}

// summaryLine renders one repo's row: name, worktree state, then each command
// as ok, its failure or "..." at done, or queued.
func (r repoProgress) summaryLine(finished bool) string {
	parts := []string{r.name}
	if r.worktreeOK {
		parts = append(parts, "worktree ok")
	} else {
		parts = append(parts, "worktree ...")
	}
	for i, cmd := range r.commands {
		var status string
		switch {
		case i < r.done:
			status = "ok"
		case r.failed && i == r.done:
			status = fmt.Sprintf("exit %d", r.exit)
		case i == r.done && !finished:
			status = "..."
		default:
			status = "queued"
		}
		parts = append(parts, cmd+" "+status)
	}
	return strings.Join(parts, "   ")
}

// progressModel renders the creation progress screen. Backgrounding only hides
// it; observing marks one rebuilt from disk.
type progressModel struct {
	slug     string
	repos    []repoProgress
	byName   map[string]int
	tailIdx  int
	finished bool
	scroll   int

	observing bool

	// attaching means esc asked for the agent ahead of setup, attached once it is up.
	attaching bool

	// setupStarted means setup is under way, so ctrl-c can only cancel the
	// remaining setup, not roll back worktrees.
	setupStarted bool
}

func newProgressModel(slug string) progressModel {
	return progressModel{slug: slug, byName: map[string]int{}}
}

// diskProgressModel rebuilds a progressModel from task.json and the setup logs
// for a creation this process did not start; each poll rebuilds it again.
func diskProgressModel(worktrees string, f *task.File) progressModel {
	slug := ""
	if f != nil {
		slug = f.Slug
	}
	m := newProgressModel(slug)
	m.observing = true
	if f == nil {
		return m
	}
	m.finished = f.Setup.State != task.SetupRunning
	m.setupStarted = f.Setup.State != task.SetupPending
	for _, ref := range f.Repos {
		i := m.repoIndex(ref.Name)
		r := &m.repos[i]
		r.worktreeOK = ref.Created
		if rs, ok := f.Setup.Repos[ref.Name]; ok {
			r.commands = append([]string(nil), rs.Commands...)
			r.done = rs.Done
			r.failed = rs.State == task.SetupFailed
			r.exit = rs.Exit
		}
		if log := readSetupLog(worktrees, f.Slug, ref.Name); log != "" {
			for _, line := range strings.Split(strings.TrimRight(log, "\n"), "\n") {
				r.pushTail(line)
			}
		}
	}
	return m
}

func (m *progressModel) repoIndex(name string) int {
	if i, ok := m.byName[name]; ok {
		return i
	}
	m.repos = append(m.repos, repoProgress{name: name})
	i := len(m.repos) - 1
	m.byName[name] = i
	return i
}

// apply folds one task.ProgressEvent into the accumulated per-repo state.
func (m *progressModel) apply(ev task.ProgressEvent) {
	if ev.Repo == "" {
		return
	}
	i := m.repoIndex(ev.Repo)
	r := &m.repos[i]
	switch ev.Phase {
	case task.PhaseWorktree:
		if ev.Done > 0 && ev.Done == ev.Total {
			r.worktreeOK = true
		}
	case task.PhaseCopy:
		if ev.Err != nil {
			r.pushTail(ev.Err.Error())
		}
	case task.PhaseSetupCommand:
		m.setupStarted = true
		if !m.finished {
			// A buffered event can arrive after applyFinal; never regress its counts.
			r.done = len(r.commands)
			r.commands = append(r.commands, ev.Command)
		}
	case task.PhaseSetup:
		m.setupStarted = true
		r.pushTail(ev.Line)
	}
}

// applyFinal reconciles the view against f once Create returns: worktreeOK and
// commands are only backfilled, while done, failed and exit always come from f.
func (m *progressModel) applyFinal(f *task.File) {
	m.finished = true
	if f == nil {
		return
	}
	for _, ref := range f.Repos {
		i := m.repoIndex(ref.Name)
		if r := &m.repos[i]; !r.worktreeOK {
			r.worktreeOK = ref.Created
		}
	}
	for name, rs := range f.Setup.Repos {
		i := m.repoIndex(name)
		r := &m.repos[i]
		if len(r.commands) == 0 {
			r.commands = append([]string(nil), rs.Commands...)
		}
		r.done = rs.Done
		if rs.State == task.SetupFailed {
			r.failed = true
			r.exit = rs.Exit
		}
	}
}

// moveTail switches which repo's output tail the up and down keys show.
func (m progressModel) moveTail(delta int) progressModel {
	if len(m.repos) == 0 {
		return m
	}
	m.tailIdx = clamp(m.tailIdx+delta, 0, len(m.repos)-1)
	return m
}

// footer names what esc and ctrl-c do, which depends on the phase, on whether
// this process owns the creation, and on whether esc already asked for the agent.
func (m progressModel) footer(keys progressKeys) string {
	cancel := "ctrl-c abort and roll back"
	if m.setupStarted {
		cancel = "ctrl-c cancels remaining setup, worktrees already created are kept"
	}
	switch {
	case m.observing:
		return "esc close"
	case m.attaching:
		return hints("starting the agent...", "esc dashboard", cancel)
	default:
		return hints("esc start agent", hint(keys.Background), cancel)
	}
}

// lines builds the unclipped content: repo summaries, the tailed repo's output, the footer.
func (m progressModel) lines(keys progressKeys) []string {
	var lines []string
	lines = append(lines, "Creating "+m.slug)
	for _, r := range m.repos {
		lines = append(lines, "  "+r.summaryLine(m.finished))
	}
	lines = append(lines, modalRule)
	if len(m.repos) > 0 {
		tail := m.repos[m.tailIdx]
		lines = append(lines, tail.name)
		lines = append(lines, tail.tail...)
	}
	lines = append(lines, modalRule)
	lines = append(lines, m.footer(keys))
	return lines
}

// View renders lines(), clipped to height.
func (m progressModel) View(keys progressKeys, height int) string {
	return modalView(m.lines(keys), height, m.scroll)
}

// modalRule separates a full-screen modal's sections.
var modalRule = strings.Repeat("-", 40)

// modalView renders a full-screen modal's lines scrolled and clipped to height.
func modalView(lines []string, height, scroll int) string {
	visible := clipLines(lines, height, scroll)
	return strings.Join(visible, "\n")
}

// creation is one in-flight task.Create, kept per slug so a second creation
// cannot orphan the first's cancel func.
type creation struct {
	cancel context.CancelFunc
	ch     chan task.ProgressEvent

	// early, closed by esc, starts the agent ahead of setup; launched carries any launch's result.
	early      chan struct{}
	launched   chan error
	launchSent *atomic.Bool

	// regenerate retries a taken generated slug under a fresh name; nil for a typed slug.
	req        task.CreateRequest
	regenerate func() string
	attempts   int
}

// startCreate starts the submitted form's creation on the progress screen,
// keeping the existing screen for a slug already being created.
func (m Model) startCreate() (tea.Model, tea.Cmd) {
	req, regenerate := m.form.request(), m.form.regenerator()
	m.form = formModel{}
	m.screen = screenProgress
	m.pendingSelect = req.Slug
	if !m.creating(req.Slug) {
		m.progress = newProgressModel(req.Slug)
	}
	return m.beginCreate(req, regenerate, 1)
}

// beginCreate starts task.Create in the background without touching the
// screen, so a retry never pulls the user back to it.
func (m Model) beginCreate(req task.CreateRequest, regenerate func() string, attempts int) (tea.Model, tea.Cmd) {
	if m.creations == nil {
		m.creations = map[string]creation{}
	}
	if m.creating(req.Slug) {
		m.message = fmt.Sprintf("%s is already being created", req.Slug)
		return m, nil
	}

	ctx, cancel := context.WithCancel(context.Background())
	c := creation{
		cancel: cancel, ch: make(chan task.ProgressEvent, progressBufferSize),
		early: make(chan struct{}), launched: make(chan error, 1), launchSent: &atomic.Bool{},
		req: req, regenerate: regenerate, attempts: attempts,
	}
	ch, launched, sent := c.ch, c.launched, c.launchSent
	req.Progress = func(ev task.ProgressEvent) { sendProgress(ch, ev) }
	req.LaunchEarly = c.early
	req.Launched = func(err error) {
		sent.Store(true)
		launched <- err
	}
	m.creations[req.Slug] = c
	m.quitArmed = false

	return m, tea.Batch(createCmd(ctx, m.deps.Task, m.deps.Launcher.Tmux, req, c), waitForProgress(req.Slug, ch), waitForLaunch(req.Slug, launched))
}

// handleLaunched attaches to an agent esc asked for, once it is up.
func (m Model) handleLaunched(msg launchedMsg) (tea.Model, tea.Cmd) {
	if msg.slug != m.progress.slug || !m.progress.attaching || m.screen != screenProgress {
		return m, nil
	}
	m.progress.attaching = false
	m.screen = screenDashboard
	if msg.err != nil {
		m.message = msg.err.Error()
		return m, nil
	}
	return m, attachCmd(m.deps, task.Task{Slug: msg.slug})
}

// startAgentEarly starts the agent ahead of setup and attaches once it is up;
// a second esc only returns to the dashboard.
func (m Model) startAgentEarly() Model {
	c, ok := m.creations[m.progress.slug]
	if !ok || m.progress.observing || m.progress.attaching {
		m.screen = screenDashboard
		m.progress.attaching = false
		return m
	}
	if !c.earlyRequested() {
		close(c.early)
	}
	m.progress.attaching = true
	return m
}

// earlyRequested reports whether esc already asked for the agent ahead of setup.
func (c creation) earlyRequested() bool {
	select {
	case <-c.early:
		return true
	default:
		return false
	}
}

// creating reports whether this process is creating slug, so the progress
// screen can show its live stream rather than reading disk.
func (m Model) creating(slug string) bool {
	_, ok := m.creations[slug]
	return ok
}

// waitForCreation re-arms slug's progress pump, or stops once that creation is gone.
func (m Model) waitForCreation(slug string) tea.Cmd {
	c, ok := m.creations[slug]
	if !ok {
		return nil
	}
	return waitForProgress(slug, c.ch)
}

// applyProgressEvent folds an event in only when the screen shows its creation.
func (m *Model) applyProgressEvent(msg progressEventMsg) {
	if msg.slug == m.progress.slug {
		m.progress.apply(msg.ev)
	}
}

// handleCreationDone applies task.Create's result on any screen, and explains a
// rollback since the row is gone. Only the finished creation is forgotten.
func (m Model) handleCreationDone(msg creationDoneMsg) (tea.Model, tea.Cmd) {
	c, ok := m.creations[msg.slug]
	if ok {
		c.cancel()
		delete(m.creations, msg.slug)
	}
	if ok && c.regenerate != nil && msg.file == nil && task.NameTaken(msg.err) && c.attempts < task.MaxAutoSlugAttempts {
		return m.retryCreate(msg.slug, c)
	}
	if msg.file == nil && m.pendingSelect == msg.slug {
		m.pendingSelect = ""
	}
	if m.progress.slug == msg.slug {
		m.progress.applyFinal(msg.file)
		if !msg.launched {
			m.progress.attaching = false
		}
		// An awaited launch may still be on its way; handleLaunched leaves then.
		if m.screen == screenProgress && !m.progress.attaching {
			m.screen = screenDashboard
		}
	}

	switch {
	case msg.file == nil && task.Refused(msg.err):
		// Refused before claiming anything, so there was nothing to roll back.
		m.message = fmt.Sprintf("%s: nothing was created: %v", msg.slug, msg.err)
	case msg.file == nil:
		m.message = fmt.Sprintf("%s: creation failed and was rolled back: %v", msg.slug, msg.err)
	case msg.err != nil:
		// Only the agent launch failed; the task itself exists.
		m.message = msg.err.Error()
	default:
		m.message = ""
	}
	// The refresh selects a new row through pendingSelect, keeping this message.
	return m, m.forceRefresh()
}

// retryCreate starts a refused creation again under a fresh generated slug,
// moving the progress screen along only when it was showing the taken slug.
func (m Model) retryCreate(taken string, c creation) (tea.Model, tea.Cmd) {
	req := c.req
	req.Slug = c.regenerate()
	if m.pendingSelect == taken {
		m.pendingSelect = req.Slug
	}
	if m.progress.slug == taken {
		attaching := m.progress.attaching
		m.progress = newProgressModel(req.Slug)
		m.progress.attaching = attaching
	}
	next, cmd := m.beginCreate(req, c.regenerate, c.attempts+1)
	if fresh, ok := next.(Model).creations[req.Slug]; ok && c.earlyRequested() {
		close(fresh.early)
	}
	return next, cmd
}

// handleProgressKey handles the progress screen: esc starts the agent early,
// background hides the screen, ctrl-c aborts the shown creation.
func (m Model) handleProgressKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch {
	case msg.Type == tea.KeyEsc:
		m = m.startAgentEarly()
	case key.Matches(msg, m.keys.ProgressKeys.Background):
		m.screen = screenDashboard
		m.progress.attaching = false
	case msg.Type == tea.KeyCtrlC:
		m.progress.attaching = false
		if c, ok := m.creations[m.progress.slug]; ok {
			c.cancel()
			c.regenerate = nil // an aborted creation must not come back under a fresh name
			m.creations[m.progress.slug] = c
		}
	case key.Matches(msg, m.keys.Down):
		m.progress = m.progress.moveTail(1)
	case key.Matches(msg, m.keys.Up):
		m.progress = m.progress.moveTail(-1)
	case key.Matches(msg, m.keys.PreviewKeys.ScrollUp, m.keys.PreviewKeys.ScrollDown):
		scrollPage(&m.progress.scroll, key.Matches(msg, m.keys.PreviewKeys.ScrollDown), len(m.progress.lines(m.keys.ProgressKeys)), m.modalHeight())
	}
	return m, nil
}

// refreshObservedProgress rebuilds an observed progress screen from each poll,
// which would otherwise freeze at what it showed when opened.
func (m *Model) refreshObservedProgress() {
	if m.screen != screenProgress || !m.progress.observing {
		return
	}
	for _, t := range m.tasks {
		if t.Slug == m.progress.slug {
			m.progress = diskProgressModel(m.deps.Task.Paths.Worktrees, t.File)
			return
		}
	}
}
