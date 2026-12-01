package tui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/petersng/bosun/internal/config"
	"github.com/petersng/bosun/internal/events"
	"github.com/petersng/bosun/internal/paths"
	"github.com/petersng/bosun/internal/task"
	"github.com/petersng/bosun/internal/xexec"
)

// fakeGitRunner answers addWorktrees' show-ref and worktree add calls;
// failRepo fails worktree add for that repo.
func fakeGitRunner(failRepo string) xexec.Runner {
	return func(_ context.Context, dir, name string, args ...string) ([]byte, error) {
		if name != "git" {
			return nil, fmt.Errorf("unexpected command %q", name)
		}
		if len(args) > 0 && args[0] == "show-ref" {
			return nil, &xexec.ExitError{Cmd: "git show-ref", Code: 1} // branch does not exist yet
		}
		if failRepo != "" && strings.HasSuffix(dir, failRepo) {
			return nil, &xexec.ExitError{Cmd: "git worktree add", Code: 128, Stderr: "fatal: no such path"}
		}
		return nil, nil
	}
}

// fakeRunSetup simulates one setup command per repo, calling onStart as Shell does.
func fakeRunSetup() task.SetupRunner {
	return func(_ context.Context, _ string, cmds []string, log io.Writer, onStart func(string)) (string, int, error) {
		for _, c := range cmds {
			if onStart != nil {
				onStart(c)
			}
			fmt.Fprintf(log, "$ %s\n", c)
			fmt.Fprintf(log, "%s: done\n", c)
		}
		return "", 0, nil
	}
}

// progressFixture builds a Model wired to task.Create through the fakes: workspace
// "app" with repos "backend" and "shared", each with one configured setup command.
func progressFixture(t *testing.T, failWorktreeRepo string) Model {
	t.Helper()
	root := t.TempDir()
	cfg := &config.Config{
		BranchPrefix: "you/", DefaultBase: "main", DefaultAgent: "claude",
		Repos: []config.Repo{
			{Name: "backend", Path: "/repos/backend", Setup: []string{"pnpm install"}, SetupDeclared: true},
			{Name: "shared", Path: "/repos/shared", Setup: []string{"pnpm install"}, SetupDeclared: true},
		},
		Workspaces: []config.Workspace{{Name: "app", Repos: []string{"backend", "shared"}, Primary: "backend"}},
		Agents:     map[string]config.Agent{"claude": {Cmd: "true"}},
	}
	deps := task.Deps{
		Runner:   fakeGitRunner(failWorktreeRepo),
		Cfg:      cfg,
		Paths:    paths.Paths{Worktrees: filepath.Join(root, "worktrees")},
		Events:   events.New(filepath.Join(root, "events.jsonl"), 1<<20, time.Now),
		Now:      time.Now,
		LookPath: lookPathFound,
		RunSetup: fakeRunSetup(),
	}
	return New(Deps{Task: deps, Reconcile: nilReconcile, ReconcileStatus: nilReconcile})
}

// submitNewTaskForm submits the new task form under slug, returning the model
// and task.Create's background command.
func submitNewTaskForm(t *testing.T, m Model, slug string) (Model, tea.Cmd) {
	t.Helper()
	m = pressNewTaskFields(m)
	if m.screen != screenForm {
		t.Fatalf("screen = %v, want screenForm after n", m.screen)
	}
	m.form = focusField(m.form, fieldSlug)
	m.form.slug.SetValue("")
	m.form = formUpdate(m.form, runeMsg(slug))
	return update(m, enterMsg())
}

// markCreating registers slug as an in-flight creation without running one.
func markCreating(m Model, slug string) Model {
	m.creations[slug] = creation{
		cancel: func() {}, ch: make(chan task.ProgressEvent, progressBufferSize),
		early: make(chan struct{}), launched: make(chan error, 1),
	}
	return m
}

// A full buffer drops the oldest event.
func TestSendProgressNeverBlocksWhenFull(t *testing.T) {
	ch := make(chan task.ProgressEvent, 2)
	ch <- task.ProgressEvent{Line: "one"}
	ch <- task.ProgressEvent{Line: "two"}

	done := make(chan struct{})
	go func() {
		sendProgress(ch, task.ProgressEvent{Line: "three"})
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("sendProgress blocked on a full channel")
	}

	first, second := <-ch, <-ch
	if first.Line != "two" || second.Line != "three" {
		t.Errorf("drained %q, %q; want the oldest event dropped and the newest kept", first.Line, second.Line)
	}
}

// progressDrainEvents is enough sends through a one-slot channel for the pump
// to empty it mid-drain at least once.
const progressDrainEvents = 20000

// The drain never blocks, since the pump can empty the channel between the failed send and the
// drain.
func TestSendProgressDrainNeverBlocksAConcurrentPump(t *testing.T) {
	// One slot keeps the channel full, so every send falls through to the drain.
	ch := make(chan task.ProgressEvent, 1)
	ch <- task.ProgressEvent{Repo: "backend", Line: "already queued"}

	sent := make(chan struct{})
	go func() {
		// Stands in for Create's Progress callback, closing the channel as createCmd does.
		defer close(sent)
		defer close(ch)
		for i := 0; i < progressDrainEvents; i++ {
			sendProgress(ch, task.ProgressEvent{Repo: "backend", Line: "resolved 812 packages"})
		}
	}()

	drained := make(chan struct{})
	go func() {
		defer close(drained)
		for {
			if waitForProgress("email", ch)() == nil {
				return
			}
		}
	}()

	select {
	case <-sent:
	case <-time.After(5 * time.Second):
		t.Fatal("sendProgress blocked while the pump was draining: task.Create's callback would hang here")
	}
	<-drained
}

// A form submitted through task.Create shows each repo's commands in its own row.
func TestProgressShowsPerRepoCommands(t *testing.T) {
	m := progressFixture(t, "")
	m, cmd := submitNewTaskForm(t, m, "email")
	if m.screen != screenProgress {
		t.Fatalf("screen = %v, want screenProgress once the form submits", m.screen)
	}
	if !m.creating("email") {
		t.Fatal("creating = false, want true once task.Create has started")
	}

	m = drainAll(m, cmd)

	if m.creating("email") {
		t.Error("creating stayed true after task.Create finished")
	}
	if m.screen != screenDashboard {
		t.Errorf("screen = %v, want screenDashboard once creation completes", m.screen)
	}
	if m.message != "" {
		t.Errorf("message = %q, want empty on a clean success", m.message)
	}

	view := m.progress.View(m.keys.ProgressKeys, 0)
	for _, want := range []string{"backend", "shared", "worktree ok", "pnpm install ok"} {
		if !strings.Contains(view, want) {
			t.Errorf("progress view missing %q:\n%s", want, view)
		}
	}
}

// The background key only hides the screen; the dashboard row still shows setup.
func TestProgressBackgroundKeyShowsSetupOnDashboard(t *testing.T) {
	m := newTestModel(nilReconcile)
	m = markCreating(m, "email")
	m.progress = newProgressModel("email")
	m.progress.apply(task.ProgressEvent{Repo: "backend", Phase: task.PhaseWorktree, Done: 1, Total: 1})
	m.screen = screenProgress

	m, _ = update(m, runeMsg("b"))
	if m.screen != screenDashboard {
		t.Fatalf("screen = %v, want screenDashboard after b", m.screen)
	}
	if !m.creating("email") {
		t.Error("creating = false, want b to leave the background goroutine's bookkeeping alone")
	}

	m, _ = update(m, tasksMsg{tasks: []task.Task{{Slug: "email", Status: task.StatusSetup}}})
	if !strings.Contains(m.View(), "setup") {
		t.Errorf("dashboard does not show the backgrounded task as setup:\n%s", m.View())
	}
}

// Enter on a live setup row keeps its accumulated state.
func TestProgressReachableAgainFromSetupRow(t *testing.T) {
	m := newTestModel(nilReconcile)
	m = markCreating(m, "email")
	m.progress = newProgressModel("email")
	m.progress.apply(task.ProgressEvent{Repo: "backend", Phase: task.PhaseSetupCommand, Command: "pnpm install"})
	m.progress.apply(task.ProgressEvent{Repo: "backend", Phase: task.PhaseSetup, Line: "resolved 812 packages"})
	m.screen = screenProgress

	m, _ = update(m, runeMsg("b"))
	m, _ = update(m, tasksMsg{tasks: []task.Task{{Slug: "email", Status: task.StatusSetup}}})
	if m.selected != "email" {
		t.Fatalf("selected = %q, want email", m.selected)
	}

	m, _ = update(m, enterMsg())
	if m.screen != screenProgress {
		t.Fatalf("screen = %v, want screenProgress: enter on a setup row must reopen it", m.screen)
	}
	view := m.progress.View(m.keys.ProgressKeys, 0)
	if !strings.Contains(view, "resolved 812 packages") {
		t.Errorf("progress state was reset rather than preserved across the round trip:\n%s", view)
	}
}

// A launch-only failure, where Create still returns a File, surfaces in the footer.
func TestProgressFailureSurfacesInFooterNotSilence(t *testing.T) {
	m := newTestModel(nilReconcile)
	m = markCreating(m, "email")
	m.progress = newProgressModel("email")
	m.screen = screenProgress

	launchErr := errors.New("task email created but the agent failed to start: boom")
	m, cmd := update(m, creationDoneMsg{slug: "email", file: &task.File{Slug: "email"}, err: launchErr})
	m = drainAll(m, cmd)

	if m.screen != screenDashboard {
		t.Errorf("screen = %v, want screenDashboard", m.screen)
	}
	if !strings.Contains(m.message, "boom") {
		t.Errorf("message = %q, want it to surface the launch failure rather than staying silent", m.message)
	}
}

func TestProgressWorktreeFailureExplainsTheVanishedRow(t *testing.T) {
	m := progressFixture(t, "shared")
	m, cmd := submitNewTaskForm(t, m, "email")
	if m.screen != screenProgress {
		t.Fatalf("screen = %v, want screenProgress", m.screen)
	}

	m = drainAll(m, cmd)

	if m.screen != screenDashboard {
		t.Errorf("screen = %v, want screenDashboard once the rollback finishes", m.screen)
	}
	if !strings.Contains(m.message, "email") || !strings.Contains(m.message, "rolled back") {
		t.Errorf("message = %q, want it to name the task and explain the rollback", m.message)
	}
}

// A progress view can be rebuilt from task.json and the setup log alone.
func TestProgressReconstructsFromDiskForAnotherProcess(t *testing.T) {
	worktrees := t.TempDir()
	dir := filepath.Join(worktrees, "alpha")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "setup-backend.log"),
		[]byte("$ pnpm install\nresolved 812 packages\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	started := time.Now()
	f := &task.File{
		Slug:  "alpha",
		Repos: []task.RepoRef{{Name: "backend", Worktree: filepath.Join(dir, "backend"), Created: true}},
		Setup: task.Setup{
			State: task.SetupRunning, OwnerPID: os.Getpid(), StartedAt: &started,
			Repos: map[string]task.RepoSetup{
				"backend": {State: task.SetupRunning, Commands: []string{"pnpm install"}, Done: 0},
			},
		},
	}
	if err := f.Write(dir); err != nil {
		t.Fatal(err)
	}

	m := New(Deps{Task: task.Deps{Cfg: testConfig(), Paths: paths.Paths{Worktrees: worktrees}}, Reconcile: nilReconcile, ReconcileStatus: nilReconcile})
	// No task.Create and no channel: everything shown comes from f and the log file.
	m, _ = update(m, tasksMsg{tasks: []task.Task{{Slug: "alpha", Status: task.StatusSetup, File: f}}})

	m, _ = update(m, enterMsg())

	if m.screen != screenProgress {
		t.Fatalf("screen = %v, want screenProgress reconstructed from disk", m.screen)
	}
	if m.creating("alpha") {
		t.Error("creating = true, want false: this process started no goroutine of its own")
	}
	if !m.progress.observing {
		t.Error("progress.observing = false, want true: this is a disk reconstruction, not a live channel")
	}
	view := m.progress.View(m.keys.ProgressKeys, 0)
	for _, want := range []string{"backend", "pnpm install", "resolved 812 packages", "esc close"} {
		if !strings.Contains(view, want) {
			t.Errorf("reconstructed progress view missing %q:\n%s", want, view)
		}
	}
}

// The ctrl-c message fits each phase: rollback, kept worktrees, and no ctrl-c when observing.
func TestProgressCtrlCMessageIsTruthfulPerPhase(t *testing.T) {
	live := newProgressModel("alpha")
	live.apply(task.ProgressEvent{Repo: "backend", Phase: task.PhaseWorktree, Done: 1, Total: 1})
	beforeSetup := live.View(progressKeys{}, 0)
	if !strings.Contains(beforeSetup, "abort and roll back") {
		t.Errorf("worktree-phase view = %q, want it to say abort and roll back", beforeSetup)
	}
	if strings.Contains(beforeSetup, "worktrees already created are kept") {
		t.Errorf("worktree-phase view already claims setup-phase wording:\n%s", beforeSetup)
	}

	live.apply(task.ProgressEvent{Repo: "backend", Phase: task.PhaseSetupCommand, Command: "pnpm install"})
	afterSetup := live.View(progressKeys{}, 0)
	if !strings.Contains(afterSetup, "worktrees already created are kept") {
		t.Errorf("setup-phase view = %q, want it to say the worktrees are kept, not that ctrl-c rolls them back", afterSetup)
	}
	if strings.Contains(afterSetup, "abort and roll back") {
		t.Errorf("setup-phase view still claims a full rollback:\n%s", afterSetup)
	}

	observed := diskProgressModel("", &task.File{
		Slug: "alpha", Setup: task.Setup{State: task.SetupRunning},
	})
	observedView := observed.View(progressKeys{}, 0)
	if strings.Contains(observedView, "ctrl-c") {
		t.Errorf("observed view = %q, want no ctrl-c claim: this process has no context to cancel", observedView)
	}
	if !strings.Contains(observedView, "esc close") {
		t.Errorf("observed view missing esc close:\n%s", observedView)
	}
}

// progressStall bounds a fake's wait for cancellation and progressWait a test's
// wait for the creation; neither is reached while ctrl-c works.
const (
	progressStall = 5 * time.Second
	progressWait  = 15 * time.Second
)

// awaitCancel waits for ctx, giving up after progressStall so a fake never holds the repo lock for good.
func awaitCancel(ctx context.Context) {
	select {
	case <-ctx.Done():
	case <-time.After(progressStall):
	}
}

// awaitCreation collects one creation's messages, failing rather than hanging.
func awaitCreation(t *testing.T, created <-chan []tea.Msg) []tea.Msg {
	t.Helper()
	select {
	case msgs := <-created:
		return msgs
	case <-time.After(progressWait):
		t.Fatal("task.Create never returned: nothing cancelled it")
		return nil
	}
}

func TestProgressCtrlCAbortsTheCreationAndRollsItBack(t *testing.T) {
	m := progressFixture(t, "")
	plainGit := fakeGitRunner("")
	var (
		adding  = make(chan struct{})
		once    sync.Once
		aborted atomic.Bool
	)
	// Hold worktree add until cancelled, then let the rollback's git calls through.
	m.deps.Task.Runner = func(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
		if aborted.Load() || len(args) == 0 || args[0] != "worktree" {
			return plainGit(ctx, dir, name, args...)
		}
		once.Do(func() { close(adding) })
		awaitCancel(ctx)
		aborted.Store(true)
		return nil, ctx.Err()
	}

	m, cmd := submitNewTaskForm(t, m, "email")
	if m.screen != screenProgress {
		t.Fatalf("screen = %v, want screenProgress", m.screen)
	}

	created := make(chan []tea.Msg, 1)
	go func() { created <- runCmd(cmd) }()
	<-adding // task.Create is inside git worktree add now, waiting on its context

	m, _ = update(m, tea.KeyMsg{Type: tea.KeyCtrlC})

	for _, msg := range awaitCreation(t, created) {
		m, _ = update(m, msg)
	}

	if m.creating("email") {
		t.Error("creating = true after ctrl-c aborted the creation")
	}
	if !strings.Contains(m.message, "rolled back") {
		t.Errorf("message = %q, want it to report the abort and rollback", m.message)
	}
	dir := filepath.Join(m.deps.Task.Paths.Worktrees, "email")
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("the aborted task's directory was not rolled back: stat = %v", err)
	}
}

func TestProgressCtrlCDuringSetupKeepsWhatWasCreated(t *testing.T) {
	m := progressFixture(t, "")
	running := make(chan struct{})
	var once sync.Once
	m.deps.Task.RunSetup = func(ctx context.Context, _ string, cmds []string, _ io.Writer, onStart func(string)) (string, int, error) {
		onStart(cmds[0])
		once.Do(func() { close(running) })
		awaitCancel(ctx)
		return cmds[0], 1, ctx.Err()
	}

	m, cmd := submitNewTaskForm(t, m, "email")
	created := make(chan []tea.Msg, 1)
	go func() { created <- runCmd(cmd) }()
	<-running // the worktrees are done and setup is under way

	m, _ = update(m, tea.KeyMsg{Type: tea.KeyCtrlC})

	for _, msg := range awaitCreation(t, created) {
		m, _ = update(m, msg)
	}

	dir := filepath.Join(m.deps.Task.Paths.Worktrees, "email")
	f, err := task.Read(dir)
	if err != nil {
		t.Fatalf("the task was rolled back by a ctrl-c during setup: %v", err)
	}
	if f.Setup.State != task.SetupFailed {
		t.Errorf("setup state = %v, want the cancelled setup recorded as failed", f.Setup.State)
	}
	for _, ref := range f.Repos {
		if !ref.Created {
			t.Errorf("%s's worktree is no longer recorded as created", ref.Name)
		}
	}
	if strings.Contains(m.message, "rolled back") {
		t.Errorf("message = %q, must not claim a rollback: the worktrees were kept", m.message)
	}
}

func TestProgressJAndKSwitchTheTailedRepo(t *testing.T) {
	m := newTestModel(nilReconcile)
	m = markCreating(m, "email")
	m.progress = newProgressModel("email")
	m.progress.apply(task.ProgressEvent{Repo: "backend", Phase: task.PhaseSetup, Line: "backend resolved 812 packages"})
	m.progress.apply(task.ProgressEvent{Repo: "shared", Phase: task.PhaseSetup, Line: "shared linked the workspace"})
	m.screen = screenProgress

	const backend, shared = "backend resolved 812 packages", "shared linked the workspace"
	if view := m.progress.View(m.keys.ProgressKeys, 0); !strings.Contains(view, backend) || strings.Contains(view, shared) {
		t.Fatalf("the screen does not open tailing the first repo alone:\n%s", view)
	}

	m, _ = update(m, runeMsg("j"))
	view := m.progress.View(m.keys.ProgressKeys, 0)
	if !strings.Contains(view, shared) {
		t.Errorf("j did not switch the tail to the second repo:\n%s", view)
	}
	if strings.Contains(view, backend) {
		t.Errorf("j left the first repo's log tailed as well:\n%s", view)
	}

	m, _ = update(m, runeMsg("k"))
	if view = m.progress.View(m.keys.ProgressKeys, 0); !strings.Contains(view, backend) || strings.Contains(view, shared) {
		t.Errorf("k did not switch the tail back to the first repo:\n%s", view)
	}

	// k past the first repo stays on it rather than tailing nothing.
	m, _ = update(m, runeMsg("k"))
	if view = m.progress.View(m.keys.ProgressKeys, 0); !strings.Contains(view, backend) {
		t.Errorf("k past the first repo lost the tail entirely:\n%s", view)
	}
}

// Done, not the planned list, decides "ok".
func TestDiskProgressMidRunDoesNotMarkQueuedCommandsOk(t *testing.T) {
	f := &task.File{
		Slug:  "alpha",
		Repos: []task.RepoRef{{Name: "backend", Created: true}},
		Setup: task.Setup{State: task.SetupRunning, Repos: map[string]task.RepoSetup{
			"backend": {
				State:    task.SetupRunning,
				Commands: []string{"pnpm install", "pnpm build", "pnpm test"},
				Done:     1,
			},
		}},
	}
	view := diskProgressModel("", f).View(progressKeys{}, 0)
	want := "backend   worktree ok   pnpm install ok   pnpm build ...   pnpm test queued"
	if !strings.Contains(view, want) {
		t.Errorf("view = %q\nwant it to contain %q", view, want)
	}
	if strings.Contains(view, "pnpm build ok") {
		t.Error("pnpm build was marked ok despite Done=1 saying only the first command finished")
	}
	if strings.Contains(view, "pnpm test ok") || strings.Contains(view, "pnpm test ...") {
		t.Error("pnpm test (never started) was marked as done or in progress instead of queued")
	}
}

// A never-run command after a failure stays queued.
func TestDiskProgressFailureDoesNotMarkLaterQueuedCommandsOk(t *testing.T) {
	f := &task.File{
		Slug:  "alpha",
		Repos: []task.RepoRef{{Name: "backend", Created: true}},
		Setup: task.Setup{State: task.SetupFailed, Repos: map[string]task.RepoSetup{
			"backend": {
				State:    task.SetupFailed,
				Commands: []string{"pnpm install", "pnpm build", "pnpm test"},
				Done:     1, FailedCmd: "pnpm build", Exit: 1,
			},
		}},
	}
	view := diskProgressModel("", f).View(progressKeys{}, 0)
	want := "backend   worktree ok   pnpm install ok   pnpm build exit 1   pnpm test queued"
	if !strings.Contains(view, want) {
		t.Errorf("view = %q\nwant it to contain %q", view, want)
	}
	if strings.Contains(view, "pnpm test ok") {
		t.Error("pnpm test was marked ok despite never having run: the failure on pnpm build stopped the sequence before it")
	}
}

// A late event after finish lets output through but not commands.
func TestProgressLateEventAfterFinishDoesNotCorruptDoneOrCommands(t *testing.T) {
	m := newProgressModel("alpha")
	m.apply(task.ProgressEvent{Repo: "backend", Phase: task.PhaseSetupCommand, Command: "pnpm install"})
	m.applyFinal(&task.File{
		Slug: "alpha",
		Setup: task.Setup{State: task.SetupDone, Repos: map[string]task.RepoSetup{
			"backend": {State: task.SetupDone, Commands: []string{"pnpm install"}, Done: 1},
		}},
	})

	// Two stale events: one leaves done right by coincidence, a second exposes drift.
	m.apply(task.ProgressEvent{Repo: "backend", Phase: task.PhaseSetupCommand, Command: "pnpm install"})
	m.apply(task.ProgressEvent{Repo: "backend", Phase: task.PhaseSetupCommand, Command: "pnpm install"})

	r := m.repos[m.byName["backend"]]
	if r.done != 1 {
		t.Errorf("done = %d after stale events, want it to stay at the authoritative 1", r.done)
	}
	if len(r.commands) != 1 {
		t.Errorf("commands = %v, want no duplicate entries from the stale events", r.commands)
	}

	m.apply(task.ProgressEvent{Repo: "backend", Phase: task.PhaseSetup, Line: "late but real output"})
	r = m.repos[m.byName["backend"]]
	found := false
	for _, line := range r.tail {
		if line == "late but real output" {
			found = true
		}
	}
	if !found {
		t.Errorf("tail = %v, want a stale event's own output line still appended", r.tail)
	}
}

func TestSecondCreationDoesNotCancelTheFirst(t *testing.T) {
	m := progressFixture(t, "")

	started := make(chan struct{})
	release := make(chan struct{})
	var (
		once         sync.Once
		betaCanceled atomic.Bool
	)
	m.deps.Task.RunSetup = func(ctx context.Context, wt string, _ []string, _ io.Writer, _ func(string)) (string, int, error) {
		if !strings.Contains(wt, "beta") {
			return "", 0, nil
		}
		once.Do(func() { close(started) })
		select {
		case <-release:
		case <-ctx.Done():
			betaCanceled.Store(true)
		case <-time.After(5 * time.Second):
		}
		return "", 0, nil
	}

	m, alpha := submitNewTaskForm(t, m, "alpha")
	m, _ = update(m, runeMsg("b")) // background it, exactly as a user would
	m, beta := submitNewTaskForm(t, m, "beta")

	betaDone := make(chan struct{})
	go func() { defer close(betaDone); runCmd(beta) }()
	<-started

	// alpha finishes while beta is still installing.
	for _, msg := range runCmd(alpha) {
		m, _ = update(m, msg)
	}

	select {
	case <-betaDone:
		if betaCanceled.Load() {
			t.Fatal("finishing the first creation cancelled the second")
		}
	case <-time.After(500 * time.Millisecond):
	}
	if betaCanceled.Load() {
		t.Fatal("finishing the first creation cancelled the second")
	}
	if !m.creating("beta") {
		t.Error("beta is no longer tracked as creating, so nothing can cancel or tail it any more")
	}
	if m.creating("alpha") {
		t.Error("alpha is still tracked as creating after it finished")
	}

	// Let beta finish writing task.json before t.TempDir's cleanup races it.
	close(release)
	<-betaDone
}

// A refusal claims no rollback, unlike a worktree failure.
func TestCreationRefusedSaysNothingWasCreated(t *testing.T) {
	refused := fmt.Errorf("%w: %q already exists", task.ErrSlugInUse, "email")
	for _, c := range []struct {
		name        string
		err         error
		wantPhrase  string
		avoidPhrase string
	}{
		{"precondition refusal", refused, "nothing was created", "rolled back"},
		{"typed slug whose branch exists", fmt.Errorf("%w: %q", task.ErrBranchExists, "you/email"), "nothing was created", "rolled back"},
		{"worktree failure", errors.New("fatal: no such path"), "rolled back", "nothing was created"},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := newTestModel(nilReconcile)
			m = markCreating(m, "email")
			m.progress = newProgressModel("email")
			m.screen = screenProgress

			m, cmd := update(m, creationDoneMsg{slug: "email", err: c.err})
			m = drainAll(m, cmd)

			if !strings.Contains(m.message, c.wantPhrase) {
				t.Errorf("message = %q, want it to say %q", m.message, c.wantPhrase)
			}
			if strings.Contains(m.message, c.avoidPhrase) {
				t.Errorf("message = %q, must not say %q", m.message, c.avoidPhrase)
			}
			if len(m.creations) != 0 {
				t.Errorf("creations = %v, want no retry for a slug the user typed", m.creations)
			}
		})
	}
}

// takenBranchRunner reports branch as existing in backend, counting checks in hits.
func takenBranchRunner(branch string, hits *atomic.Int32) xexec.Runner {
	fake := fakeGitRunner("")
	return func(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
		if len(args) > 0 && args[0] == "show-ref" && args[len(args)-1] == "refs/heads/"+branch && strings.HasSuffix(dir, "backend") {
			hits.Add(1)
			return nil, nil
		}
		return fake(ctx, dir, name, args...)
	}
}

// submitGeneratedForm submits the form's pre-filled slug, generated from names in order.
func submitGeneratedForm(t *testing.T, m Model, names ...string) (Model, tea.Cmd) {
	t.Helper()
	deps := m.deps.Task
	m.form = fieldsForm(formTestDeps(deps.Cfg, deps.Paths.Worktrees, lookPathFound, time.Now), generateNames(t, names...))
	m.screen = screenForm
	return update(m, enterMsg())
}

// A taken generated slug is retried, and the progress screen follows the next name.
func TestCreationRetriesATakenGeneratedSlug(t *testing.T) {
	m := progressFixture(t, "")
	var hits atomic.Int32
	m.deps.Task.Runner = takenBranchRunner("you/app-sunny-robot-0912", &hits)

	m, cmd := submitGeneratedForm(t, m, "app-sunny-robot-0912", "app-calm-otter-0912")
	m = drainAll(m, cmd)

	worktrees := m.deps.Task.Paths.Worktrees
	if _, err := task.Read(filepath.Join(worktrees, "app-calm-otter-0912")); err != nil {
		t.Fatalf("task for the fresh name unreadable: %v", err)
	}
	if _, err := os.Stat(filepath.Join(worktrees, "app-sunny-robot-0912")); !os.IsNotExist(err) {
		t.Error("task directory exists for the taken name, want it never claimed")
	}
	if hits.Load() != 1 {
		t.Errorf("taken branch checked %d times, want once", hits.Load())
	}
	if m.progress.slug != "app-calm-otter-0912" {
		t.Errorf("progress slug = %q, want it to follow the fresh name", m.progress.slug)
	}
	if strings.Contains(m.message, "nothing was created") || len(m.creations) != 0 {
		t.Errorf("message = %q, creations = %v, want a finished creation with no refusal", m.message, m.creations)
	}
}

// A generated slug whose directory exists is retried, relying on task.Create's own mkdir refusal.
func TestCreationRetriesAGeneratedSlugWhoseDirectoryExists(t *testing.T) {
	m := progressFixture(t, "")
	worktrees := m.deps.Task.Paths.Worktrees
	if err := os.MkdirAll(filepath.Join(worktrees, "app-sunny-robot-0912"), 0o700); err != nil {
		t.Fatal(err)
	}

	m, cmd := submitGeneratedForm(t, m, "app-sunny-robot-0912", "app-calm-otter-0912")
	m = drainAll(m, cmd)

	if _, err := task.Read(filepath.Join(worktrees, "app-calm-otter-0912")); err != nil {
		t.Fatalf("task for the fresh name unreadable: %v", err)
	}
	if _, err := task.Read(filepath.Join(worktrees, "app-sunny-robot-0912")); err == nil {
		t.Error("the directory that was already there now holds a task, want it left untouched")
	}
	if m.progress.slug != "app-calm-otter-0912" {
		t.Errorf("progress slug = %q, want it to follow the fresh name", m.progress.slug)
	}
	if strings.Contains(m.message, "nothing was created") || len(m.creations) != 0 {
		t.Errorf("message = %q, creations = %v, want a finished creation with no refusal", m.message, m.creations)
	}
}

func TestCreationGivesUpOnAGeneratedSlugAfterMaxAttempts(t *testing.T) {
	m := progressFixture(t, "")
	var hits atomic.Int32
	m.deps.Task.Runner = takenBranchRunner("you/app-sunny-robot-0912", &hits)

	// The same name every attempt stands in for a generator that keeps drawing a taken one.
	names := slices.Repeat([]string{"app-sunny-robot-0912"}, task.MaxAutoSlugAttempts)
	m, cmd := submitGeneratedForm(t, m, names...)
	m = drainAll(m, cmd)

	if got := int(hits.Load()); got != task.MaxAutoSlugAttempts {
		t.Errorf("attempts = %d, want %d", got, task.MaxAutoSlugAttempts)
	}
	if !strings.Contains(m.message, "nothing was created") {
		t.Errorf("message = %q, want the final refusal reported", m.message)
	}
	if len(m.creations) != 0 {
		t.Errorf("creations = %v, want none left running", m.creations)
	}
}

func TestCreationRetryAfterBackgroundKeepsTheDashboard(t *testing.T) {
	m := progressFixture(t, "")
	m, _ = submitGeneratedForm(t, m, "app-sunny-robot-0912", "app-calm-otter-0912")

	m, _ = update(m, runeMsg("b"))
	m, _ = update(m, creationDoneMsg{
		slug: "app-sunny-robot-0912",
		err:  fmt.Errorf("%w: %q", task.ErrBranchExists, "you/app-sunny-robot-0912"),
	})

	if m.screen != screenDashboard {
		t.Errorf("screen = %v, want the dashboard the user went back to", m.screen)
	}
	if _, ok := m.creations["app-calm-otter-0912"]; !ok || len(m.creations) != 1 {
		t.Errorf("creations = %v, want only the fresh slug running", m.creations)
	}
}

// Ctrl-c wins over a taken-name refusal right after it.
func TestCreationAbortedWithCtrlCIsNotRetried(t *testing.T) {
	m := progressFixture(t, "")
	m, _ = submitGeneratedForm(t, m, "app-sunny-robot-0912", "app-calm-otter-0912")

	m, _ = update(m, tea.KeyMsg{Type: tea.KeyCtrlC})
	m, _ = update(m, creationDoneMsg{
		slug: "app-sunny-robot-0912",
		err:  fmt.Errorf("%w: %q", task.ErrBranchExists, "you/app-sunny-robot-0912"),
	})

	if len(m.creations) != 0 {
		t.Errorf("creations = %v, want no retry after ctrl-c", m.creations)
	}
	if !strings.Contains(m.message, "nothing was created") {
		t.Errorf("message = %q, want the refusal reported", m.message)
	}
}

// A created task's row is selected once a refresh lists it, so enter goes
// straight into it, and later refreshes leave the cursor where the user puts it.
func TestCreatedTaskIsSelectedOnceListed(t *testing.T) {
	m := progressFixture(t, "")
	m, _ = update(m, tasksMsg{tasks: []task.Task{{Slug: "alpha"}, {Slug: "zulu"}}})
	m, _ = submitNewTaskForm(t, m, "email")
	m, _ = update(m, runeMsg("b"))

	m, _ = update(m, tasksMsg{tasks: []task.Task{{Slug: "alpha"}, {Slug: "zulu"}}})
	if m.selected != "alpha" {
		t.Fatalf("selected = %q before the new row is listed, want alpha", m.selected)
	}
	m, _ = update(m, tasksMsg{tasks: []task.Task{{Slug: "alpha"}, {Slug: "email", Status: task.StatusSetup}, {Slug: "zulu"}}})
	if m.selected != "email" {
		t.Fatalf("selected = %q, want the new task email", m.selected)
	}

	m.moveCursor(1)
	m, _ = update(m, tasksMsg{tasks: []task.Task{{Slug: "alpha"}, {Slug: "email"}, {Slug: "zulu"}}})
	if m.selected != "zulu" {
		t.Errorf("selected = %q, want zulu: the new row must be selected only once", m.selected)
	}
}

// A message about the new task survives the refresh that selects its row.
func TestCreatedTaskSelectionKeepsMessage(t *testing.T) {
	m := newTestModel(nilReconcile)
	m, _ = update(m, tasksMsg{tasks: []task.Task{{Slug: "alpha"}}})
	m.pendingSelect = "email"
	m.message = "task email created but the agent failed to start: boom"

	m, _ = update(m, tasksMsg{tasks: []task.Task{{Slug: "alpha"}, {Slug: "email"}}})
	if m.selected != "email" || !strings.Contains(m.message, "boom") {
		t.Errorf("selected = %q, message = %q; want email selected with the launch failure kept", m.selected, m.message)
	}
}
