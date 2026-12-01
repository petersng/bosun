package tui

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/petersng/bosun/internal/command"
	"github.com/petersng/bosun/internal/config"
	"github.com/petersng/bosun/internal/preview"
	"github.com/petersng/bosun/internal/prstatus"
	"github.com/petersng/bosun/internal/render"
	"github.com/petersng/bosun/internal/task"
)

// Deps is everything the dashboard needs; Task carries Cfg and Paths, Launcher
// the tmux client.
type Deps struct {
	Task     task.Deps
	Launcher task.Launcher

	// Preview opens the streams the preview region and `bosun follow` render.
	// Its zero value shows nothing but never panics.
	Preview preview.Source

	// NoColor suppresses all dashboard styling. The caller decides it as `ls`
	// does, so this package reads no environment of its own.
	NoColor bool

	// TmuxVar is this process's $TMUX; enter refuses when it names bosun's own
	// server, as `bosun attach` does.
	TmuxVar string

	// Reconcile gathers full task state for the git-interval poller;
	// ReconcileStatus gathers only tmux state for the frequent poll-interval one.
	Reconcile       func(context.Context) ([]task.Task, error)
	ReconcileStatus func(context.Context) ([]task.Task, error)

	// PRStatus loads a task's PR bar, fetching when due or forced. Nil leaves
	// the bar with no PR data.
	PRStatus func(ctx context.Context, t task.Task, force bool) prstatus.Bar

	// PRRow loads a task's PR column cell at prstatus.RowInterval, or fetches
	// it from GitHub at once with force. Nil hides the column.
	PRRow func(ctx context.Context, t task.Task, force bool) prstatus.Bar

	// ConfigWarnings are repeated on the first poll's message line, since
	// stderr is hidden behind the full screen.
	ConfigWarnings []string

	// KeyConflicts are attached keys the live tmux server no longer binds to
	// bosun, marked in help.
	KeyConflicts []command.KeyConflict

	// Bell alerts the dashboard's terminal that the named tasks newly want
	// attention. Nil leaves the dashboard silent.
	Bell func(names []string)

	// TopicDue says a task's topic may be checked now; CheckTopic runs one
	// check into task.json. Either nil turns topic checks off.
	TopicDue   func(t task.Task) bool
	CheckTopic func(ctx context.Context, t task.Task) (task.TopicOutcome, error)
}

// screen selects which view Model.View renders.
type screen int

const (
	screenDashboard screen = iota
	screenHelp
	screenConfirm
	screenForm
	screenRename
	screenProgress
	screenSetupLog
	screenDiff
	screenPreviewMax
	screenSort
)

// tickStatusMsg drives the tmux-only poller at poll_interval; tickGitMsg drives
// the git poller at git_interval. Separate types keep separate schedules.
type tickStatusMsg time.Time
type tickGitMsg time.Time

// tasksMsg carries one reconcile's task list; err may accompany good tasks on a
// partial success. statusOnly tasks lack git state, which Update carries forward.
type tasksMsg struct {
	tasks      []task.Task
	err        error
	statusOnly bool
}

// discoveryMsg carries the empty state's rendered repo counts, gathered off the
// update loop since discovery walks scan_roots.
type discoveryMsg string

// rescanMsg is R's rescan landing: the new counts and the newly found repos.
type rescanMsg struct {
	counts string
	added  []string
}

// errMsg carries a reconcile failure with no task list, so the model keeps the
// tasks it had rather than blanking the screen.
type errMsg struct{ err error }

// Model is the dashboard's root Bubble Tea model.
type Model struct {
	deps Deps
	keys keyMap

	screen   screen
	tasks    []task.Task
	selected string // selected task's slug; Task.Key(), never an index
	message  string
	err      error

	// pendingSelect is the slug of a task this dashboard just created, which
	// restoreCursor selects once a refresh first lists it.
	pendingSelect string

	// notes holds each task's config check by Task.Key(), only for tasks with
	// something to report.
	notes map[string]rowNote

	// configCache keeps rowNotes' workspace and agent answers across polls.
	configCache *configCache

	// filter is the / search substring; filtering is true while keys type
	// into it instead of dispatching actions.
	filter    string
	filtering bool

	// sortBy is the list's order; sortCursor is the sort popup's row.
	sortBy     sortMode
	sortCursor int

	// Per-screen state, built on open and zeroed on close, except progress,
	// which esc only hides so reopening keeps the output.
	form     formModel
	rename   renameModel
	progress progressModel
	confirm  confirmModel
	setupLog setupLogModel
	diff     diffSummaryModel
	help     helpModel

	// creations holds every task.Create in flight by slug, each with its
	// progress channel and the cancel func ctrl-c aborts it with.
	creations map[string]creation

	// setupRuns holds the slug of every setup rerun in flight; a second would
	// truncate the same log and race the first's commands.
	setupRuns map[string]bool

	// now is the model's clock, injectable so rendered ages are deterministic.
	now func() time.Time

	// discovery is the empty state's "3 repos, 7 found"; discoveryAsked keeps
	// an empty list from re-walking scan_roots on every poll.
	discovery      string
	discoveryAsked bool

	// formLoading is true while the new task form builds off the update loop,
	// so a second n does not start a second build.
	formLoading bool

	// rescanning stops R stacking walks; newQueued holds an n pressed
	// meanwhile, which would otherwise read the scan being replaced.
	rescanning bool
	newQueued  bool

	layout        screenLayout
	termRows      int
	termCols      int
	previewHidden bool
	listOffset    int // index of the first task shown in a clipped list

	// preview owns the live preview's stream and cache.
	preview previewModel

	// expanded is tab's detail toggle; only the selected row can be expanded.
	expanded bool

	// color decides whether the dashboard styles its cells and chrome.
	color bool

	// loaded records that the first poll came back; until then the list spins
	// rather than reading as empty. spinnerTicking records that the one tick
	// chain runs.
	loaded         bool
	spinnerFrame   int
	spinnerTicking bool

	// removals holds the row key of every removal in flight, so the row reads
	// as going away after esc and x cannot repeat it. quitArmed records that q
	// already warned about cutting work short, so the next q quits.
	removals  map[string]bool
	quitArmed bool

	// actions counts restarts and renames in flight; hungUp records a SIGHUP.
	actions int
	hungUp  bool

	bells bellWatch

	// topics holds the row key of every topic check in flight; topicCtx ends
	// them on exit and topicRuns lets Run wait for their model calls to die.
	topics    map[string]bool
	topicCtx  context.Context
	topicRuns *sync.WaitGroup

	// inFlight stops ticks stacking reconciles behind a slow `git status`.
	// refreshQueued holds a forceRefresh that arrived meanwhile, since the poll
	// in flight may predate the change.
	inFlight      bool
	refreshQueued bool

	// restartArmed is the task whose restart awaits a second press, since that
	// restart discards its screen.
	restartArmed string

	// dismissedErr is the text of the error x dismissed, so a recurring failure
	// stays quiet; errDetail toggles the full text.
	dismissedErr string
	errDetail    bool

	// diffFallback is the diff text shown inline when no pager is available or
	// the diff was empty.
	diffFallback []string

	// recheckSeq numbers remove rechecks, so a stale one never acts for a
	// later press.
	recheckSeq int

	// diffSeq numbers diff gathers, so a summary for a task no longer showing
	// is dropped.
	diffSeq int

	// lineStats is the expanded row's per-repo line counts for lineStatsKey's
	// task; lines keeps a poll or held tab from stacking gathers.
	lineStats    []diffRepoSummary
	lineStatsKey string
	lines        gather

	// prBar is the last PR bar loaded, for prBarKey's task; prLoad tracks the
	// load in flight.
	prBar    prstatus.Bar
	prBarKey string
	prLoad   gather

	// prRows is the PR column's rendered cells by Task.Key(), nil until the
	// first load; prRowsLoad keeps its tick from stacking loads, and keys a
	// refresh PRs load prRefreshKey.
	prRows     map[string]prCells
	prRowsLoad gather

	// menu caches the key menu line, which View would otherwise rebuild on
	// every message.
	menu *menuLine
}

// New builds the dashboard's root model; Init starts its pollers.
func New(deps Deps) Model {
	return Model{
		deps: deps, keys: newKeyMap(bindingsFor(deps.Task.Cfg)), screen: screenDashboard, color: !deps.NoColor,
		preview:     newPreviewModel(previewOpenerFor(deps), deps.Task.Paths.Worktrees),
		creations:   map[string]creation{},
		setupRuns:   map[string]bool{},
		removals:    map[string]bool{},
		topics:      map[string]bool{},
		topicCtx:    context.Background(),
		topicRuns:   &sync.WaitGroup{},
		menu:        &menuLine{},
		configCache: newConfigCache(),
		now:         time.Now,
		// Init always starts the spinner's tick chain.
		spinnerTicking: true,
	}
}

// Run starts the dashboard as a full-screen Bubble Tea program.
func Run(deps Deps) error {
	m := New(deps)
	ctx, cancel := context.WithCancel(context.Background())
	m.topicCtx = ctx
	p := tea.NewProgram(m, tea.WithAltScreen())
	defer catchHangup(p.Send)()
	_, err := p.Run()
	cancel()
	waitAtMost(m.topicRuns, topicStopWait)
	return err
}

// Init starts the status, git, PR bar and PR column pollers. The git poll fires
// at once so the dashboard never sits a whole interval looking empty.
func (m Model) Init() tea.Cmd {
	return tea.Batch(
		func() tea.Msg { return tickGitMsg(m.now()) },
		spinnerTickCmd(),
		tickStatusCmd(m.pollInterval()), tickPRCmd(m.prTick()), tickPRRowsCmd(m.prRowsTick()),
	)
}

// Update handles one message, then quits if a hangup arrived and nothing is
// mid-mutation.
func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	return quitIfHungUp(m.update(msg))
}

// update is Update's body, without the hangup check.
func (m Model) update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.termRows, m.termCols = msg.Height, msg.Width
		m.layout = m.computeLayout()
		// A shrink can leave the cursor outside the window starting at
		// listOffset, and renderWindow does not follow the selection.
		m.scrollTo(m.selectedIndex())
		return m, nil

	case spinnerTickMsg:
		if !m.spinning() {
			m.spinnerTicking = false
			return m, nil
		}
		m.spinnerFrame++
		return m, spinnerTickCmd()

	case discoveryMsg:
		m.discovery = string(msg)
		return m, nil

	case rescanMsg:
		return m, m.applyRescan(msg)

	case tickStatusMsg:
		return m, m.onTick(tickStatusCmd(m.pollInterval()), false)

	case tickGitMsg:
		return m, m.onTick(tickGitCmd(m.gitInterval()), true)

	case tickPRMsg:
		return m, tea.Batch(tickPRCmd(m.prTick()), m.loadPRBar(true, false))

	case prBarMsg:
		m.applyPRBar(msg)
		return m, nil

	case tickPRRowsMsg:
		return m, tea.Batch(tickPRRowsCmd(m.prRowsTick()), m.loadPRRows())

	case prRowsMsg:
		return m, m.applyPRRows(msg)

	case tasksMsg:
		firstPoll := !m.loaded
		m.inFlight, m.loaded = false, true
		tasks := msg.tasks
		if msg.statusOnly {
			// A status-only poll never re-checked git, so its nil err must not
			// clear the last git poll's failure; a tmux failure still applies.
			tasks = m.mergeGitFromPrevious(tasks)
		}
		if !msg.statusOnly || msg.err != nil {
			m.setErr(msg.err)
		}
		ring := m.bells.poll(m.deps, tasks)
		topics := m.startTopicChecks(m.tasks, tasks)
		m.setTasks(tasks)
		m.refreshObservedProgress()
		if firstPoll && m.message == "" {
			m.message = configWarningNote(m.deps.ConfigWarnings)
		}
		return m, tea.Batch(m.syncSelection(), m.syncPRRows(), m.syncLineStats(msg.statusOnly),
			m.discoverOnceIfEmpty(), ring, topics, m.queuedRefresh())

	case previewDebounceMsg, previewOpenedMsg, previewFrameMsg:
		return m, m.preview.apply(msg)

	case errMsg:
		// Keep the tasks on screen; loading ends since the banner explains it.
		m.inFlight, m.loaded = false, true
		m.setErr(msg.err)
		return m, m.queuedRefresh()

	// Actions end by showing any failure and polling at once, so the row is
	// current when the user looks again.
	case attachDoneMsg:
		return m, tea.Batch(m.finishAction("", "", msg.err), m.loadPRBar(false, true))

	case restartDoneMsg:
		return m, m.handleRestartDone(msg)

	case renameDoneMsg:
		m.actions--
		return m, m.finishAction("rename", msg.slug, msg.err)

	case topicDoneMsg:
		return m, m.applyTopicDone(msg)

	case hangupMsg:
		m.hungUp = true
		return m, nil

	case diffSummaryMsg:
		m.applyDiffSummary(msg)
		return m, nil

	case lineStatsMsg:
		m.applyLineStats(msg)
		return m, nil

	case diffTextMsg:
		return m.handleDiffText(msg)

	case diffPagerDoneMsg:
		// The diff screen has no message line, so a pager failure shows inline.
		if msg.err != nil {
			m.diffFallback = []string{exitNote("pager", msg.err)}
		}
		return m, nil

	// Background work keeps running after esc, so these apply on any screen.
	case progressEventMsg:
		m.applyProgressEvent(msg)
		return m, m.waitForCreation(msg.slug)

	case formReadyMsg:
		return m.applyFormReady(msg)

	case baseBranchesMsg:
		m.applyBaseBranches(msg)
		return m, nil

	case confirmRegatheredMsg:
		return m.handleConfirmRegathered(msg)

	case creationDoneMsg:
		return m.handleCreationDone(msg)

	case launchedMsg:
		return m.handleLaunched(msg)

	case removalDoneMsg:
		return m.handleRemovalDone(msg)

	case setupRerunDoneMsg:
		return m.handleSetupRerunDone(msg)

	case tea.KeyMsg:
		return m.handleKey(msg)

	case tea.MouseMsg:
		// Mouse reporting is only enabled on the maximized preview.
		if m.screen == screenPreviewMax {
			return m.handlePreviewMaxMouse(tea.MouseEvent(msg))
		}
	}
	return m, nil
}

// onTick always reschedules the ticker that fired, and starts a reconcile only
// when none is in flight.
func (m *Model) onTick(reschedule tea.Cmd, withGit bool) tea.Cmd {
	if m.inFlight {
		return reschedule
	}
	m.inFlight = true
	return tea.Batch(reschedule, m.reconcileCmd(withGit))
}

// A poll times out after 3x git_interval, never under reconcileTimeoutMin (a
// var so tests can lower it), so a short interval cannot fail every poll.
const reconcileTimeoutMultiplier = 3

var reconcileTimeoutMin = 30 * time.Second

// reconcileTimeout is one poll's timeout.
func (m Model) reconcileTimeout() time.Duration {
	return max(reconcileTimeoutMultiplier*m.gitInterval(), reconcileTimeoutMin)
}

// finishAction reports "<verb> <slug>: <reason>" or clears stale feedback, then
// forces a poll. An empty verb means the error already names the task.
func (m *Model) finishAction(verb, slug string, err error) tea.Cmd {
	switch {
	case err == nil:
		m.message = ""
	case verb == "":
		m.message = err.Error()
	default:
		m.message = fmt.Sprintf("%s %s: %v", verb, slug, err)
	}
	return m.forceRefresh()
}

// reconcileCmd runs one poll, bounded so a stuck Reconcile cannot latch
// inFlight. Only an error with no tasks becomes errMsg, so disk data is kept.
func (m Model) reconcileCmd(withGit bool) tea.Cmd {
	reconcile := m.deps.Reconcile
	if !withGit {
		reconcile = m.deps.ReconcileStatus
	}
	timeout := m.reconcileTimeout()
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		tasks, err := reconcile(ctx)
		if tasks == nil && err != nil {
			return errMsg{err: err}
		}
		if withGit && err == nil {
			err = repoGatherErr(tasks)
		}
		return tasksMsg{tasks: tasks, err: err, statusOnly: !withGit}
	}
}

// mergeGitFromPrevious carries each task's last known git state onto a
// status-only poll's tasks, which task.ReconcileStatus leaves zero.
func (m Model) mergeGitFromPrevious(tasks []task.Task) []task.Task {
	previous := make(map[string]task.Task, len(m.tasks))
	for _, t := range m.tasks {
		previous[t.Key()] = t
	}
	merged := make([]task.Task, len(tasks))
	for i, t := range tasks {
		if prev, ok := previous[t.Key()]; ok {
			t.Git, t.Repos, t.Prunable, t.BranchWarning = prev.Git, prev.Repos, prev.Prunable, prev.BranchWarning
		}
		merged[i] = t
	}
	return merged
}

// branchWarningErr marks a branch warning so the banner labels it apart from a
// repo read failure.
type branchWarningErr struct {
	slug, warning string
}

func (e *branchWarningErr) Error() string {
	return fmt.Sprintf("%s: %s", e.slug, e.warning)
}

// repoGatherErr names the first unreadable repo across tasks, else the first
// branch warning, else nil.
func repoGatherErr(tasks []task.Task) error {
	for _, t := range tasks {
		if e := render.RepoError(t.Repos); e != "" {
			return fmt.Errorf("%s/%s", t.Slug, e)
		}
	}
	for _, t := range tasks {
		if t.BranchWarning != "" {
			return &branchWarningErr{slug: t.Slug, warning: t.BranchWarning}
		}
	}
	return nil
}

// setErr records a poll's error. Clearing it also clears the dismissal, so a
// later failure never inherits it.
func (m *Model) setErr(err error) {
	if err == nil {
		m.dismissedErr = ""
		m.errDetail = false
	}
	m.err = err
}

// errVisible reports a pending error that x has not dismissed.
func (m *Model) errVisible() bool {
	return m.err != nil && m.err.Error() != m.dismissedErr
}

func tickStatusCmd(d time.Duration) tea.Cmd {
	return tea.Tick(d, func(t time.Time) tea.Msg { return tickStatusMsg(t) })
}

func tickGitCmd(d time.Duration) tea.Cmd {
	return tea.Tick(d, func(t time.Time) tea.Msg { return tickGitMsg(t) })
}

// forceRefresh starts an immediate full poll, or queues one behind a poll in
// flight.
func (m *Model) forceRefresh() tea.Cmd {
	if m.inFlight {
		m.refreshQueued = true
		return nil
	}
	m.inFlight = true
	return m.reconcileCmd(true)
}

// queuedRefresh starts the poll forceRefresh held back while another ran.
func (m *Model) queuedRefresh() tea.Cmd {
	if !m.refreshQueued {
		return nil
	}
	m.refreshQueued = false
	return m.forceRefresh()
}

// configWarningNote summarizes the config warnings: the first, and how many more.
func configWarningNote(warnings []string) string {
	switch len(warnings) {
	case 0:
		return ""
	case 1:
		return warnings[0]
	}
	return fmt.Sprintf("%s (+%d more; run bosun doctor to see them)", warnings[0], len(warnings)-1)
}

// taskSlug is t's bare slug: an orphan records its session name in Slug, which
// task.SessionName would prefix twice.
func taskSlug(t task.Task) string { return task.SlugFromSession(t.Slug) }

// taskSession is t's live tmux session, else the name its slug gives.
func taskSession(t task.Task) string {
	if t.Session != "" {
		return t.Session
	}
	return task.SessionName(taskSlug(t))
}

// taskShellPlan is t's shell session and the argv `bosun shell` would run, for
// the help screen.
func taskShellPlan(socket string, t task.Task) (session string, argv []string, err error) {
	if t.File == nil {
		return "", nil, fmt.Errorf("task %s has no task file", t.Slug)
	}
	dir, err := t.File.ShellDir()
	if err != nil {
		return "", nil, err
	}
	session = task.ShellSessionName(taskSlug(t))
	return session, command.ShellPlan(socket, session, dir), nil
}

// taskBySlug finds a current task by slug, for screens that store only a slug
// so their task never goes stale.
func (m Model) taskBySlug(slug string) (task.Task, bool) {
	for _, t := range m.tasks {
		if t.Slug == slug {
			return t, true
		}
	}
	return task.Task{}, false
}

// configDefaults supplies every setting a Model has no Cfg for, or whose field is left zero.
var configDefaults = config.Defaults()

// configured is pick's setting from cfg, or its default when unset.
func configured[T comparable](cfg *config.Config, pick func(*config.Config) T) T {
	var zero T
	if cfg != nil {
		if v := pick(cfg); v != zero {
			return v
		}
	}
	return pick(&configDefaults)
}

func (m Model) pollInterval() time.Duration { return pollIntervalFor(m.deps) }

// pollIntervalFor is deps' poll_interval; `bosun follow` shares it.
func pollIntervalFor(deps Deps) time.Duration {
	return time.Duration(configured(deps.Task.Cfg, func(c *config.Config) config.Duration { return c.PollInterval }))
}

func (m Model) gitInterval() time.Duration { return gitIntervalFor(m.deps) }

// gitIntervalFor is deps' git_interval; the files popup shares it.
func gitIntervalFor(deps Deps) time.Duration {
	return time.Duration(configured(deps.Task.Cfg, func(c *config.Config) config.Duration { return c.GitInterval }))
}

func (m Model) previewRatio() float64 {
	return configured(m.deps.Task.Cfg, func(c *config.Config) float64 { return c.PreviewRatio })
}

func (m Model) previewMinRows() int {
	return configured(m.deps.Task.Cfg, func(c *config.Config) int { return c.PreviewMinRows })
}

func (m Model) listMinRows() int {
	return configured(m.deps.Task.Cfg, func(c *config.Config) int { return c.ListMinRows })
}

func (m *Model) selectedRowColor() string {
	return configured(m.deps.Task.Cfg, func(c *config.Config) string { return c.SelectedRowColor })
}

// rowFilled reports whether the selected row takes its highlight color.
func (m *Model) rowFilled() bool {
	return m.color && m.selectedRowColor() != config.ColorNone
}

func (m Model) computeLayout() screenLayout {
	return layoutFor(layoutInput{
		TermRows:      m.termRows,
		ListLines:     listLinesFor(len(m.tasks)),
		Ratio:         m.previewRatio(),
		PreviewMin:    m.previewMinRows(),
		ListMin:       m.listMinRows(),
		PreviewHidden: m.previewHidden,
	})
}

// listLinesFor is the list region's lines for n tasks, always counting the
// header and filter box so opening the filter never resizes a region.
func listLinesFor(n int) int {
	if n == 0 {
		return 0 // the empty state sizes itself against ListMin instead
	}
	return n + listPrefixMax
}

// discoverOnceIfEmpty asks once for the empty state's repo counts, since
// discovery walks every scan root.
func (m *Model) discoverOnceIfEmpty() tea.Cmd {
	if len(m.tasks) > 0 || m.discoveryAsked {
		return nil
	}
	m.discoveryAsked = true
	return discoveryCmd(m.deps.Task)
}

// rescanRepos rewalks scan_roots for R, bypassing the discovery cache, and
// counts added repos against the cached scan.
func (m *Model) rescanRepos() tea.Cmd {
	d := m.deps.Task
	if d.Cfg == nil || m.rescanning {
		return nil
	}
	m.rescanning = true
	return func() tea.Msg {
		before, _ := task.Discovered(d)
		d.Refresh = true
		after, _ := task.Discovered(d)
		return rescanMsg{counts: repoCounts(d.Cfg, after), added: addedRepos(before, after)}
	}
}

// applyRescan reports a finished rescan and opens any form n queued during it.
func (m *Model) applyRescan(msg rescanMsg) tea.Cmd {
	m.rescanning = false
	m.discovery = msg.counts
	if m.configCache != nil {
		m.configCache.workspaceOK = map[string]bool{}
	}
	m.message = rescanNote(msg.added)
	if !m.newQueued {
		return nil
	}
	m.newQueued = false
	if m.screen != screenDashboard {
		return nil
	}
	return m.handleNew()
}

// addedRepos names the repos in after that before did not have.
func addedRepos(before, after []config.Repo) []string {
	known := make(map[string]bool, len(before))
	for _, r := range before {
		known[r.Name] = true
	}
	var added []string
	for _, r := range after {
		if !known[r.Name] {
			added = append(added, r.Name)
		}
	}
	return added
}

// rescanNote is the message line's report of a rescan.
func rescanNote(added []string) string {
	if len(added) == 0 {
		return "repos rescanned, nothing new"
	}
	return fmt.Sprintf("repos rescanned, %d new: %s", len(added), strings.Join(added, ", "))
}

// discoveryCmd gathers the empty state's repo counts off the update loop.
func discoveryCmd(d task.Deps) tea.Cmd {
	if d.Cfg == nil {
		return nil
	}
	return func() tea.Msg {
		// A collision only shortens the count; the new task form reports it.
		found, _ := task.Discovered(d)
		return discoveryMsg(repoCounts(d.Cfg, found))
	}
}

// repoCounts renders the empty state's declared and discovered repo counts.
func repoCounts(cfg *config.Config, found []config.Repo) string {
	return fmt.Sprintf("%d repo%s, %d found", len(cfg.Repos), render.Plural(len(cfg.Repos)), len(found))
}
