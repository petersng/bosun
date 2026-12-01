package tui

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/google/go-cmp/cmp"

	"github.com/petersng/bosun/internal/agent"
	"github.com/petersng/bosun/internal/config"
	"github.com/petersng/bosun/internal/git"
	"github.com/petersng/bosun/internal/paths"
	"github.com/petersng/bosun/internal/render"
	"github.com/petersng/bosun/internal/task"
)

// formTestConfig has one declared workspace and no agent overrides.
func formTestConfig() *config.Config {
	return &config.Config{
		BranchPrefix: "you/",
		DefaultBase:  "main",
		DefaultAgent: "claude",
		Workspaces:   []config.Workspace{{Name: "app", Repos: []string{"backend"}, Primary: "backend"}},
		Repos:        []config.Repo{{Name: "backend", Path: "/repo/backend"}},
		Agents:       map[string]config.Agent{},
	}
}

// formTestDeps is the task.Deps a form opens against: cfg, a task directory,
// and an injected PATH lookup and clock.
func formTestDeps(cfg *config.Config, worktrees string, lookPath func(string) (string, error), now func() time.Time) task.Deps {
	return task.Deps{Cfg: cfg, Paths: paths.Paths{Worktrees: worktrees}, LookPath: lookPath, Now: now}
}

// simpleFormDeps is formTestDeps with an empty task directory, every binary on
// PATH, and the wall clock.
func simpleFormDeps(t *testing.T, cfg *config.Config) task.Deps {
	t.Helper()
	return formTestDeps(cfg, t.TempDir(), lookPathFound, fixedNow(time.Now()))
}

// generateNames hands out names in order and fails the test when they run out,
// so a test expecting a fresh name proves it got one.
func generateNames(t *testing.T, names ...string) func(string) string {
	t.Helper()
	next := 0
	return func(string) string {
		if next >= len(names) {
			t.Fatalf("generated slug %d requested, only %d supplied: %v", next+1, len(names), names)
		}
		next++
		return names[next-1]
	}
}

func lookPathFound(string) (string, error)   { return "/usr/bin/x", nil }
func lookPathMissing(string) (string, error) { return "", errors.New("not found") }

func fixedNow(t time.Time) func() time.Time { return func() time.Time { return t } }

func runeMsg(s string) tea.KeyMsg { return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s)} }

// altRuneMsg is runeMsg typed with Alt held, which a terminal sends as an
// Escape byte followed by the letter.
func altRuneMsg(s string) tea.KeyMsg {
	return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s), Alt: true}
}

// pressNewTask presses n and runs the returned command, since the form is built
// off the update loop and appears once formReadyMsg arrives.
func pressNewTask(m Model) Model {
	m, cmd := update(m, runeMsg("n"))
	return drainAll(m, cmd)
}

// pressNewTaskFields is pressNewTask then selecting the first workspace. The
// returned cursor-blink command is dropped, since it would sleep half a second.
func pressNewTaskFields(m Model) Model {
	m, _ = update(pressNewTask(m), enterMsg())
	return m
}

func spaceMsg() tea.KeyMsg { return tea.KeyMsg{Type: tea.KeySpace, Runes: []rune(" ")} }
func tabMsg() tea.KeyMsg   { return tea.KeyMsg{Type: tea.KeyTab} }
func enterMsg() tea.KeyMsg { return tea.KeyMsg{Type: tea.KeyEnter} }
func escMsg() tea.KeyMsg   { return tea.KeyMsg{Type: tea.KeyEsc} }

// formUpdate is formModel.Update with the tea.Cmd discarded.
func formUpdate(f formModel, msg tea.Msg) formModel {
	f, _ = f.Update(msg)
	return f
}

// fieldsForm is newFormModel past the workspace picker, on the first workspace.
func fieldsForm(d task.Deps, generate func(string) string) formModel {
	return formUpdate(newFormModel(d, generate), enterMsg())
}

// formView renders f unbounded and unboxed, so tests read only the form's text.
func formView(f formModel) string {
	return strings.Join(f.lines(0), "\n")
}

// filteredNames lists the picker's visible workspaces by name.
func filteredNames(f formModel) []string {
	var out []string
	for _, w := range f.filtered() {
		out = append(out, w.Name)
	}
	return out
}

// focusField tabs through Update until target is focused, bounded by the field
// count so a wiring bug cannot spin forever.
func focusField(f formModel, target formField) formModel {
	for i := 0; i < int(fieldCount) && f.focus != target; i++ {
		f = formUpdate(f, tabMsg())
	}
	return f
}

func containsFieldError(errs []fieldError, field formField, message string) bool {
	for _, e := range errs {
		if e.Field == field && e.Message == message {
			return true
		}
	}
	return false
}

// Typing a slug rewrites Branch live, before space unlocks it.
func TestFormDerivesBranchFromSlug(t *testing.T) {
	f := fieldsForm(simpleFormDeps(t, formTestConfig()), nil)
	f = focusField(f, fieldSlug)

	f = formUpdate(f, runeMsg("email-notifs"))

	if got, want := f.branch.Value(), "you/email-notifs"; got != want {
		t.Errorf("branch = %q, want %q", got, want)
	}
}

// Space unlocks Branch for free editing, after which it stops tracking Slug.
func TestFormBranchIsEditableAfterUnlock(t *testing.T) {
	f := fieldsForm(simpleFormDeps(t, formTestConfig()), nil)
	f = focusField(f, fieldSlug)
	f = formUpdate(f, runeMsg("email"))

	f = focusField(f, fieldBranch)
	if f.branchLocked {
		t.Fatal("branch starts locked before space is pressed")
	}
	f = formUpdate(f, spaceMsg())
	if !f.branchLocked {
		t.Fatal("space did not unlock the branch field")
	}

	f = formUpdate(f, runeMsg("-custom"))
	want := "you/email-custom"
	if got := f.branch.Value(); got != want {
		t.Fatalf("branch = %q, want %q", got, want)
	}

	f = focusField(f, fieldSlug)
	f = formUpdate(f, runeMsg("-more"))
	if got := f.branch.Value(); got != want {
		t.Errorf("branch = %q after further slug edits, want unchanged %q: unlocking must stop it tracking the slug", got, want)
	}
}

// Branch derives from the prefilled generated slug exactly as from a typed one.
func TestFormPrefillsGeneratedSlugAndBranchTracksIt(t *testing.T) {
	generate := func(workspace string) string { return workspace + "-sunny-robot-0912" }
	f := fieldsForm(simpleFormDeps(t, formTestConfig()), generate)

	const want = "app-sunny-robot-0912"
	if got := f.slug.Value(); got != want {
		t.Fatalf("Slug = %q, want the generated %q", got, want)
	}
	if got, want := f.branch.Value(), f.deps.Cfg.BranchPrefix+want; got != want {
		t.Fatalf("Branch = %q, want it to derive from the pre-filled slug: %q", got, want)
	}
}

// Clearing the generated slug and typing replaces it rather than appending.
func TestFormTypingOverThePrefilledSlugReplacesIt(t *testing.T) {
	generate := func(string) string { return "app-sunny-robot-0912" }
	f := fieldsForm(simpleFormDeps(t, formTestConfig()), generate)

	f = focusField(f, fieldSlug)
	f.slug.SetValue("")
	f = formUpdate(f, runeMsg("fix-timeout"))

	if got := f.slug.Value(); got != "fix-timeout" {
		t.Fatalf("Slug = %q, want the typed value to fully replace the generated one", got)
	}
	if got, want := f.branch.Value(), f.deps.Cfg.BranchPrefix+"fix-timeout"; got != want {
		t.Fatalf("Branch = %q, want %q", got, want)
	}
}

// workspacesConfig adds single-repo workspaces so a picker cursor can move.
func workspacesConfig(names ...string) *config.Config {
	cfg := formTestConfig()
	for _, name := range names {
		cfg.Workspaces = append(cfg.Workspaces, config.Workspace{Name: name, Repos: []string{"backend"}, Primary: "backend"})
	}
	return cfg
}

func twoWorkspaceConfig() *config.Config { return workspacesConfig("site") }

// Two presses of n must not pre-fill the same generated name.
func TestNewFormCmdGeneratesADifferentSlugEachTimeItIsBuilt(t *testing.T) {
	deps := Deps{Task: task.Deps{Cfg: formTestConfig(), LookPath: lookPathFound}}

	first, ok := newFormCmd(deps)().(formReadyMsg)
	if !ok || !first.sources {
		t.Fatalf("first build: got %#v, want a ready form", first)
	}
	second, ok := newFormCmd(deps)().(formReadyMsg)
	if !ok || !second.sources {
		t.Fatalf("second build: got %#v, want a ready form", second)
	}

	if first.form.slug.Value() == second.form.slug.Value() {
		t.Fatalf("two form builds pre-filled the same generated slug %q", first.form.slug.Value())
	}
}

// A dotted slug shows the pattern message live and blocks enter.
func TestFormRejectsInvalidSlugBeforeSubmit(t *testing.T) {
	f := fieldsForm(simpleFormDeps(t, formTestConfig()), nil)
	f = focusField(f, fieldSlug)
	f = formUpdate(f, runeMsg("not.valid"))

	want := task.SlugRule
	if !containsFieldError(f.errs, fieldSlug, want) {
		t.Fatalf("live errs = %+v, want the pattern message before enter is even pressed", f.errs)
	}
	if !strings.Contains(formView(f), "x "+want) {
		t.Errorf("view does not show the pattern message under Slug:\n%s", formView(f))
	}

	f = formUpdate(f, enterMsg())
	if f.submitted {
		t.Error("enter submitted an invalid slug")
	}
	if !containsFieldError(f.errs, fieldSlug, want) {
		t.Errorf("errs after enter = %+v, want the pattern message still present", f.errs)
	}
}

// The in-use message names the holding workspace and the task's age.
func TestFormRejectsSlugAlreadyInUse(t *testing.T) {
	worktrees := t.TempDir()
	dir := filepath.Join(worktrees, "email")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	existing := &task.File{
		Slug: "email", Workspace: "acme", Branch: "you/email", Base: "main",
		CreatedAt: now.Add(-2 * time.Hour),
	}
	if err := existing.Write(dir); err != nil {
		t.Fatal(err)
	}

	f := fieldsForm(formTestDeps(formTestConfig(), worktrees, lookPathFound, fixedNow(now)), nil)
	f = focusField(f, fieldSlug)
	f = formUpdate(f, runeMsg("email"))
	f = formUpdate(f, enterMsg())

	want := "slug in use by workspace acme, created 2h ago"
	if !containsFieldError(f.errs, fieldSlug, want) {
		t.Fatalf("errs = %+v, want %q", f.errs, want)
	}
	if f.submitted {
		t.Error("enter submitted over a slug already in use")
	}
}

// An unreadable task.json still reports the slug taken, without a workspace or age.
func TestFormRejectsSlugInUseWithUnreadableTaskJSON(t *testing.T) {
	worktrees := t.TempDir()
	dir := filepath.Join(worktrees, "email")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	// task.Read fails on a directory with no task.json, so the fallback applies.

	f := fieldsForm(formTestDeps(formTestConfig(), worktrees, lookPathFound, fixedNow(time.Now())), nil)
	f = focusField(f, fieldSlug)
	f = formUpdate(f, runeMsg("email"))
	f = formUpdate(f, enterMsg())

	want := "slug already in use"
	if !containsFieldError(f.errs, fieldSlug, want) {
		t.Fatalf("errs = %+v, want the fallback message %q with no invented detail", f.errs, want)
	}
}

// A missing agent binary is caught here, not by an agent that exits at once.
func TestFormRejectsAgentMissingFromPath(t *testing.T) {
	cfg := formTestConfig()
	f := fieldsForm(formTestDeps(cfg, t.TempDir(), lookPathMissing, fixedNow(time.Now())), nil)
	f = focusField(f, fieldSlug)
	f = formUpdate(f, runeMsg("valid-slug"))
	f = formUpdate(f, enterMsg())

	if f.submitted {
		t.Fatal("enter submitted with the agent's binary missing from PATH")
	}
	agentName := f.agents[f.agentIdx]
	def, err := agent.Resolve(agentName, cfg.Agents[agentName])
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range f.errs {
		if e.Field == fieldAgent && strings.Contains(e.Message, def.Cmd) {
			found = true
		}
	}
	if !found {
		t.Errorf("errs = %+v, want an Agent error naming the missing binary %q", f.errs, def.Cmd)
	}
}

// The form words a missing agent exactly as task.AgentAvailable does for `bosun new`.
func TestFormAgentErrorMatchesBosunNew(t *testing.T) {
	cfg := formTestConfig()
	f := fieldsForm(formTestDeps(cfg, t.TempDir(), lookPathMissing, fixedNow(time.Now())), nil)

	_, want := task.AgentAvailable(lookPathMissing, cfg, f.agents[f.agentIdx])
	if want == nil {
		t.Fatal("task.AgentAvailable accepted an agent with no binary on PATH")
	}
	got := f.agentError()
	if got == nil || got.Message != want.Error() {
		t.Fatalf("agentError() = %+v, want the message task.AgentAvailable gives: %q", got, want)
	}
}

// An agent missing from PATH stays in the cycle rather than silently vanishing.
func TestFormRejectsAgentMissingFromPathStaysSelectable(t *testing.T) {
	cfg := formTestConfig()
	f := fieldsForm(formTestDeps(cfg, t.TempDir(), lookPathMissing, fixedNow(time.Now())), nil)
	before := f.agentValue()

	f = focusField(f, fieldAgent)
	f = formUpdate(f, spaceMsg())

	if f.agentValue() == before && len(f.agents) > 1 {
		t.Fatal("space did not cycle to a different agent")
	}
	if f.agentIdx < 0 || f.agentIdx >= len(f.agents) {
		t.Fatalf("agentIdx = %d out of range, want the cycle to still include every agent", f.agentIdx)
	}
}

func TestPickerListsWorkspacesThenDiscoveredRepos(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "extra", ".git"), 0o700); err != nil {
		t.Fatal(err)
	}

	cfg := &config.Config{
		Workspaces: []config.Workspace{{Name: "app"}},
		ScanRoots:  []string{root},
		ScanDepth:  2,
		Agents:     map[string]config.Agent{},
	}
	f := newFormModel(simpleFormDeps(t, cfg), nil)

	want := []string{"app", "extra"}
	if diff := cmp.Diff(want, filteredNames(f)); diff != "" {
		t.Fatalf("picker list mismatch (-want +got):\n%s", diff)
	}

	f = pickWorkspace(t, f, "extra")
	if got := f.workspaceValue(); got != "extra" {
		t.Errorf("workspaceValue after selecting = %q, want extra", got)
	}
}

// A repo dropped for colliding with a workspace name is explained on the form.
func TestFormReportsADiscoveredRepoShadowedByAWorkspace(t *testing.T) {
	root := t.TempDir()
	// The repo's directory name matches the declared workspace, so one is dropped.
	shadowed := filepath.Join(root, "app")
	if err := os.MkdirAll(filepath.Join(shadowed, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		Workspaces: []config.Workspace{{Name: "app"}},
		ScanRoots:  []string{root},
		ScanDepth:  2,
		Agents:     map[string]config.Agent{},
	}
	f := newFormModel(simpleFormDeps(t, cfg), nil)

	reason := workspaceReasonLine(t, f)
	for _, want := range []string{shadowed, "workspace name"} {
		if !strings.Contains(reason, want) {
			t.Errorf("reason line = %q, want it to name %q", reason, want)
		}
	}

	// The reason must survive selecting a workspace and coming back.
	f = pickWorkspace(t, f, "app")
	f = formUpdate(f, escMsg())
	if got := workspaceReasonLine(t, f); got != reason {
		t.Errorf("line under the picker after a round trip = %q, want %q", got, reason)
	}
}

// workspaceReasonLine is the picker line for a dropped repo's reason.
func workspaceReasonLine(t *testing.T, f formModel) string {
	t.Helper()
	return lineMatching(t, f, "reason line", func(l string) bool { return strings.HasPrefix(l, formErrorPrefix) })
}

// A declared repo with no workspace entry is listed before discovered repos.
func TestPickerIncludesADeclaredRepoWithoutAWorkspace(t *testing.T) {
	cfg := &config.Config{
		Workspaces: []config.Workspace{{Name: "app"}},
		Repos:      []config.Repo{{Name: "solo", Path: "/repo/solo"}},
		Agents:     map[string]config.Agent{},
	}
	f := newFormModel(simpleFormDeps(t, cfg), nil)

	want := []string{"app", "solo"}
	if diff := cmp.Diff(want, filteredNames(f)); diff != "" {
		t.Fatalf("picker list mismatch (-want +got):\n%s", diff)
	}

	f = pickWorkspace(t, f, "solo")
	if got := f.workspaceValue(); got != "solo" {
		t.Errorf("workspaceValue after selecting = %q, want the declared repo solo", got)
	}
}

// Setup off maps to --no-setup; on leaves it unset.
func TestFormSetupToggleMapsToSkipSetup(t *testing.T) {
	f := fieldsForm(simpleFormDeps(t, formTestConfig()), nil)
	if !f.setup {
		t.Fatal("setup does not default on")
	}
	if got := f.request().SkipSetup; got {
		t.Errorf("SkipSetup = %v, want false while setup is on", got)
	}

	f = focusField(f, fieldSetup)
	f = formUpdate(f, spaceMsg())
	if f.setup {
		t.Fatal("space did not toggle setup off")
	}
	if got := f.request().SkipSetup; !got {
		t.Errorf("SkipSetup = %v, want true once setup is toggled off", got)
	}
}

// Esc from both steps cancels with nothing submitted and ignores later input.
func TestFormEscCancelsWithoutCreating(t *testing.T) {
	f := fieldsForm(simpleFormDeps(t, formTestConfig()), nil)
	f = focusField(f, fieldSlug)
	f = formUpdate(f, runeMsg("would-be-task"))

	f = formUpdate(f, escMsg()) // back to the picker
	f = formUpdate(f, escMsg()) // out of the form
	if !f.canceled {
		t.Fatal("esc did not cancel the form")
	}
	if f.submitted {
		t.Error("esc also marked the form submitted")
	}

	f = formUpdate(f, runeMsg("more"))
	if got := f.slug.Value(); got != "would-be-task" {
		t.Errorf("slug = %q after input following esc, want unchanged: a canceled form must ignore further input", got)
	}
}

// The request carries every form field into the CreateRequest.
func TestFormRequestMapsEveryField(t *testing.T) {
	f := fieldsForm(simpleFormDeps(t, formTestConfig()), nil)
	f = focusField(f, fieldSlug)
	f = formUpdate(f, runeMsg("email"))
	f = focusField(f, fieldPrompt)
	f = formUpdate(f, runeMsg("do the thing"))

	req := f.request()
	want := task.CreateRequest{
		Workspace: "app", Slug: "email", Base: "main", Branch: "you/email",
		Agent: f.agents[f.agentIdx], Prompt: "do the thing", SkipSetup: false,
	}
	if diff := cmp.Diff(want, req); diff != "" {
		t.Errorf("request mismatch (-want +got):\n%s", diff)
	}
}

// Only the untouched generated slug leaves Branch to Create; typed values go as shown.
func TestFormRequestAsksForANewBranchOnlyForTheGeneratedSlug(t *testing.T) {
	generate := func(workspace string) string { return workspace + "-sunny-robot-0912" }
	newForm := func() formModel {
		return fieldsForm(simpleFormDeps(t, formTestConfig()), generate)
	}

	generated := newForm()
	if req := generated.request(); !req.NewBranch || req.Branch != "" {
		t.Errorf("generated slug: NewBranch = %v, Branch = %q, want true and empty", req.NewBranch, req.Branch)
	}
	if regenerate := generated.regenerator(); regenerate == nil || regenerate() != "app-sunny-robot-0912" {
		t.Error("generated slug: regenerator must name a fresh slug for the selected workspace")
	}

	typed := formUpdate(focusField(newForm(), fieldSlug), runeMsg("x"))
	unlocked := unlockAndSetBranch(newForm(), "existing-feature")
	for name, f := range map[string]formModel{"typed slug": typed, "unlocked branch": unlocked} {
		if req := f.request(); req.NewBranch || req.Branch != f.branch.Value() {
			t.Errorf("%s: NewBranch = %v, Branch = %q, want false and %q", name, req.NewBranch, req.Branch, f.branch.Value())
		}
		if f.regenerator() != nil {
			t.Errorf("%s: regenerator is set, want nil so a chosen name is never replaced", name)
		}
	}
}

// unlockAndSetBranch unlocks Branch with space and replaces its derived value.
func unlockAndSetBranch(f formModel, text string) formModel {
	f = focusField(f, fieldBranch)
	f = formUpdate(f, spaceMsg())
	f.branch.SetValue(text)
	return f
}

// A bad branch is refused on the Branch field in git.ValidateBranch's own words.
// Tested directly, since control characters never survive textinput's paste sanitizer.
func TestBranchRefErrorUsesTheGitRule(t *testing.T) {
	for _, branch := range []string{"", "feature..branch", "feature\x01x"} {
		fe := branchRefError(branch)
		if fe == nil {
			t.Fatalf("branchRefError(%q) = nil, want a rejection", branch)
		}
		if fe.Field != fieldBranch {
			t.Errorf("Field = %v, want fieldBranch", fe.Field)
		}
		if want := strings.TrimPrefix(git.ValidateBranch(branch).Error(), "branch: "); fe.Message != want {
			t.Errorf("message = %q, want %q", fe.Message, want)
		}
	}
	if fe := branchRefError("-flag"); fe == nil || strings.HasPrefix(fe.Message, "branch:") {
		t.Errorf("a ValidateRef failure kept the field's own name: %+v", fe)
	}
	if fe := branchRefError("you/email-notifs"); fe != nil {
		t.Errorf("a well-formed branch was rejected: %+v", fe)
	}
}

// An invalid branch ref is refused through the real Update path.
func TestFormRejectsInvalidBranchRef(t *testing.T) {
	f := fieldsForm(simpleFormDeps(t, formTestConfig()), nil)
	f = unlockAndSetBranch(f, "feature branch")

	f = formUpdate(f, enterMsg())
	if f.submitted {
		t.Fatal("enter submitted with a space in the branch name")
	}
	found := false
	for _, e := range f.errs {
		if e.Field == fieldBranch && strings.Contains(e.Message, "space") {
			found = true
		}
	}
	if !found {
		t.Errorf("errs = %+v, want a Branch error naming the space", f.errs)
	}
	if !strings.Contains(formView(f), "x branch cannot contain a space") {
		t.Errorf("view does not show the branch error under the field:\n%s", formView(f))
	}
}

// The form shows task.Create's flag-like prompt refusal before submit.
func TestFormRejectsAPromptThatWouldBecomeAFlag(t *testing.T) {
	cfg := formTestConfig()
	cfg.Agents["claude"] = config.Agent{Cmd: "true", PromptMode: "argv", PromptArgs: []string{"{prompt}"}}

	f := fieldsForm(simpleFormDeps(t, cfg), nil)
	f = focusField(f, fieldSlug)
	f = formUpdate(f, runeMsg("valid-slug"))
	f = focusField(f, fieldPrompt)
	f = formUpdate(f, runeMsg("--dangerously-skip-permissions"))
	f = formUpdate(f, enterMsg())

	if f.submitted {
		t.Fatal("enter submitted a prompt that would reach the agent as a flag")
	}
	if !strings.Contains(formView(f), "command-line option") {
		t.Errorf("view does not explain the refusal under the field:\n%s", formView(f))
	}
}

// An argv agent with no {prompt} placeholder rejects any prompt in the form.
func TestFormRejectsPromptTheAgentCannotAccept(t *testing.T) {
	cfg := formTestConfig()
	cfg.Agents["claude"] = config.Agent{Cmd: "true", PromptMode: "argv", PromptArgs: []string{"--no-placeholder"}}

	f := fieldsForm(simpleFormDeps(t, cfg), nil)
	f = focusField(f, fieldSlug)
	f = formUpdate(f, runeMsg("valid-slug"))
	f = focusField(f, fieldPrompt)
	f = formUpdate(f, runeMsg("do the thing"))
	f = formUpdate(f, enterMsg())

	if f.submitted {
		t.Fatal("enter submitted a prompt the agent's prompt_args cannot deliver")
	}
	found := false
	for _, e := range f.errs {
		if e.Field == fieldPrompt {
			found = true
		}
	}
	if !found {
		t.Errorf("errs = %+v, want a Prompt error", f.errs)
	}
	if !strings.Contains(formView(f), "x agent \"claude\"") {
		t.Errorf("view does not show the prompt error under the field:\n%s", formView(f))
	}
}

// Invalid slug, branch and prompt errors all come back at once.
func TestFormRejectsThreeFieldsAtOnce(t *testing.T) {
	cfg := formTestConfig()
	cfg.Agents["claude"] = config.Agent{Cmd: "true", PromptMode: "argv", PromptArgs: []string{"--no-placeholder"}}

	f := fieldsForm(simpleFormDeps(t, cfg), nil)
	f = focusField(f, fieldSlug)
	f = formUpdate(f, runeMsg("bad.slug"))
	f = unlockAndSetBranch(f, "bad branch")
	f = focusField(f, fieldPrompt)
	f = formUpdate(f, runeMsg("do the thing"))

	f = formUpdate(f, enterMsg())
	if f.submitted {
		t.Fatal("enter submitted with three invalid fields")
	}

	seen := map[formField]bool{}
	for _, e := range f.errs {
		seen[e.Field] = true
	}
	for _, field := range []formField{fieldSlug, fieldBranch, fieldPrompt} {
		if !seen[field] {
			t.Errorf("errs = %+v, missing a %v error", f.errs, field)
		}
	}
}

// A short terminal scrolls via pgdown, since textinput claims ctrl-d.
func TestFormScrollsRatherThanClippingOnAShortTerminal(t *testing.T) {
	m := New(Deps{Task: task.Deps{Cfg: formTestConfig(), Paths: testPaths()}, Reconcile: nilReconcile, ReconcileStatus: nilReconcile})
	m = pressNewTaskFields(m)
	if m.screen != screenForm {
		t.Fatalf("screen = %v, want screenForm", m.screen)
	}
	m, _ = update(m, tea.WindowSizeMsg{Width: 80, Height: 6})

	first := m.View()
	if strings.Contains(first, formFooter) {
		t.Fatalf("footer already visible on a terminal too short for the whole form:\n%s", first)
	}
	if !strings.Contains(first, "Slug") {
		t.Fatalf("top of the form is not visible initially:\n%s", first)
	}

	for i := 0; i < 5; i++ {
		m, _ = update(m, tea.KeyMsg{Type: tea.KeyPgDown})
	}
	scrolled := m.View()
	if !strings.Contains(scrolled, formFooter) {
		t.Errorf("scrolling down with pgdown never reached the form's footer:\n%s", scrolled)
	}

	for i := 0; i < 5; i++ {
		m, _ = update(m, tea.KeyMsg{Type: tea.KeyPgUp})
	}
	back := m.View()
	if !strings.Contains(back, "Slug") {
		t.Errorf("pgup did not scroll back to the top of the form:\n%s", back)
	}
}

// Page up and page down scroll, while ctrl-u and ctrl-d stay textinput's delete keys.
func TestFormScrollDoesNotEatTextInputEditingKeys(t *testing.T) {
	f := fieldsForm(simpleFormDeps(t, formTestConfig()), nil)
	f = focusField(f, fieldSlug)
	f = formUpdate(f, runeMsg("email"))

	f = formUpdate(f, tea.KeyMsg{Type: tea.KeyCtrlU})
	if f.slug.Value() != "" {
		t.Errorf("slug = %q after ctrl-u, want textinput's own delete-before-cursor to still apply", f.slug.Value())
	}
}

// Tab scrolls the newly focused field into view.
func TestFormTabScrollsEachFieldIntoView(t *testing.T) {
	m := New(Deps{Task: task.Deps{Cfg: formTestConfig(), Paths: testPaths()}, Reconcile: nilReconcile, ReconcileStatus: nilReconcile})
	m = pressNewTaskFields(m)
	if m.screen != screenForm {
		t.Fatalf("screen = %v, want screenForm", m.screen)
	}
	m, _ = update(m, tea.WindowSizeMsg{Width: 80, Height: 6})

	labels := []string{"Slug", "Branch", "Base", "Agent", "Prompt", "Setup"}
	for _, label := range labels {
		view := m.View()
		if !strings.Contains(view, label) {
			t.Errorf("field %s not visible while focused:\n%s", label, view)
		}
		m, _ = update(m, tabMsg())
	}
}

// Tab scrolls a focused field's validation error into view, not just its label.
func TestFormTabScrollsFieldErrorIntoView(t *testing.T) {
	m := New(Deps{Task: task.Deps{Cfg: formTestConfig(), Paths: testPaths()}, Reconcile: nilReconcile, ReconcileStatus: nilReconcile})
	m = pressNewTaskFields(m)
	if m.screen != screenForm {
		t.Fatalf("screen = %v, want screenForm", m.screen)
	}
	m, _ = update(m, tea.WindowSizeMsg{Width: 80, Height: 9}) // four body rows

	for m.form.focus != fieldSlug {
		m, _ = update(m, tabMsg())
	}
	m, _ = update(m, runeMsg("bad.slug"))

	view := m.View()
	if !strings.Contains(view, "Slug") {
		t.Fatalf("Slug's own field is not visible:\n%s", view)
	}
	// The rule wraps, so both ends on screen prove the whole message scrolled in.
	for _, want := range []string{"x a slug may contain", "characters"} {
		if !strings.Contains(view, want) {
			t.Errorf("Slug's field is visible but its own validation error is not:\n%s", view)
		}
	}
}

// A refused Base renders its error under the field, so enter never looks inert.
func TestFormShowsWhyABaseWasRejected(t *testing.T) {
	f := fieldsForm(simpleFormDeps(t, formTestConfig()), nil)
	f = focusField(f, fieldSlug)
	f = formUpdate(f, runeMsg("email"))
	f = focusField(f, fieldBase)
	f.base.SetValue("--upload-pack=touch /tmp/pwn;false")

	f = formUpdate(f, enterMsg())
	if f.submitted {
		t.Fatal("the form submitted a base it refuses")
	}
	if len(f.errs) == 0 || f.errs[0].Field != fieldBase {
		t.Fatalf("errs = %+v, want a Base error", f.errs)
	}
	view := formView(f)
	if !strings.Contains(view, "x "+f.errs[0].Message) {
		t.Errorf("view does not show the Base error under its field:\n%s", view)
	}
	if !strings.Contains(view, "begins with a dash") {
		t.Errorf("view does not say why the base was refused:\n%s", view)
	}
}

// The age text uses the same formatter as `ls`, so one task never reads two ages.
func TestFormSlugConflictAgeReadsLikeTheRestOfBosun(t *testing.T) {
	worktrees := t.TempDir()
	dir := filepath.Join(worktrees, "email")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	existing := &task.File{Slug: "email", Workspace: "acme", CreatedAt: now.Add(-(2*time.Hour + 30*time.Minute))}
	if err := existing.Write(dir); err != nil {
		t.Fatal(err)
	}

	f := fieldsForm(formTestDeps(formTestConfig(), worktrees, lookPathFound, fixedNow(now)), nil)
	f = focusField(f, fieldSlug)
	f = formUpdate(f, runeMsg("email"))
	f = formUpdate(f, enterMsg())

	want := "created " + render.FormatDuration(2*time.Hour+30*time.Minute) + " ago"
	if !containsFieldError(f.errs, fieldSlug, "slug in use by workspace acme, "+want) {
		t.Fatalf("errs = %+v, want the age to read %q", f.errs, want)
	}
	if containsFieldError(f.errs, fieldSlug, "created 2h ago") {
		t.Error("the form still rounds the age down to whole hours")
	}
}

// A regenerated name leaves the cursor at its end, not where the old one ended.
func TestSelectingAWorkspaceLeavesTheSlugCursorAtItsEnd(t *testing.T) {
	generate := func(workspace string) string { return workspace + "-sunny-robot-0912" }
	f := newFormModel(simpleFormDeps(t, twoWorkspaceConfig()), generate)

	f = pickWorkspace(t, f, "site")

	if got, want := f.slug.Position(), len([]rune(f.slug.Value())); got != want {
		t.Fatalf("slug cursor at %d of %d in %q, want it at the end", got, want, f.slug.Value())
	}
	f = focusField(f, fieldSlug)
	f = formUpdate(f, tea.KeyMsg{Type: tea.KeyBackspace})
	if got, want := f.slug.Value(), "site-sunny-robot-091"; got != want {
		t.Errorf("slug = %q after one backspace, want %q: the cursor sat inside the name", got, want)
	}
}

// The first keystroke replaces the pre-filled name; later ones edit what was typed.
func TestFormTypingOverTheGeneratedSlugReplacesIt(t *testing.T) {
	generate := func(string) string { return "app-sunny-robot-0912" }
	f := fieldsForm(simpleFormDeps(t, formTestConfig()), generate)

	f = focusField(f, fieldSlug)
	f = formUpdate(f, runeMsg("fix-timeout"))

	if got := f.slug.Value(); got != "fix-timeout" {
		t.Fatalf("slug = %q, want the typed name to replace the generated one", got)
	}
	f = formUpdate(f, runeMsg("-2"))
	if got := f.slug.Value(); got != "fix-timeout-2" {
		t.Fatalf("slug = %q, want later keystrokes to extend the typed name", got)
	}
	if got, want := f.branch.Value(), "you/fix-timeout-2"; got != want {
		t.Errorf("branch = %q, want %q", got, want)
	}
}

// An edit key corrects the pre-filled name; only a typed character discards it.
func TestFormEditingTheGeneratedSlugKeepsIt(t *testing.T) {
	generate := func(string) string { return "app-sunny-robot-0912" }
	f := fieldsForm(simpleFormDeps(t, formTestConfig()), generate)

	f = focusField(f, fieldSlug)
	f = formUpdate(f, tea.KeyMsg{Type: tea.KeyBackspace})

	if got, want := f.slug.Value(), "app-sunny-robot-091"; got != want {
		t.Errorf("slug = %q, want %q", got, want)
	}
}

// Enter creates the task under the name the form displayed.
func TestFormSubmitsTheNameItShowed(t *testing.T) {
	generate := generateNames(t, "app-brave-rabbit-0914", "app-clever-zebra-0914")
	f := fieldsForm(simpleFormDeps(t, formTestConfig()), generate)

	shown := f.slug.Value()
	f = formUpdate(f, enterMsg())

	if !f.submitted {
		t.Fatalf("enter did not submit: errs = %+v", f.errs)
	}
	if got := f.request().Slug; got != shown {
		t.Fatalf("submitted slug = %q, want the displayed %q", got, shown)
	}
	if got, want := f.branch.Value(), "you/"+shown; got != want {
		t.Errorf("branch = %q, want %q", got, want)
	}
	// A generated slug leaves its branch to Create via NewBranch.
	if req := f.request(); req.Branch != "" || !req.NewBranch {
		t.Errorf("submitted Branch = %q, NewBranch = %v, want empty and true", req.Branch, req.NewBranch)
	}
}

// A blocked submit does not reroll the generated name.
func TestFormRefusedSubmitLeavesTheGeneratedSlugAlone(t *testing.T) {
	generate := generateNames(t, "app-brave-rabbit-0914", "app-clever-zebra-0914")
	f := fieldsForm(formTestDeps(formTestConfig(), t.TempDir(), lookPathMissing, fixedNow(time.Now())), generate)

	shown := f.slug.Value()
	f = formUpdate(f, enterMsg())
	f = formUpdate(f, enterMsg())

	if f.submitted {
		t.Fatal("enter submitted with an agent binary missing from PATH")
	}
	if got := f.slug.Value(); got != shown {
		t.Fatalf("slug = %q after a refused submit, want the displayed %q", got, shown)
	}
}

// The in-use precheck guards only chosen names; generated ones rely on creation's retry.
func TestFormLeavesAGeneratedSlugInUseToTheRetry(t *testing.T) {
	worktrees := t.TempDir()
	for _, slug := range []string{"app-sunny-robot-0912", "email"} {
		if err := os.MkdirAll(filepath.Join(worktrees, slug), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	deps := formTestDeps(formTestConfig(), worktrees, lookPathFound, fixedNow(time.Now()))
	generate := func(string) string { return "app-sunny-robot-0912" }

	generated := formUpdate(fieldsForm(deps, generate), enterMsg())
	if !generated.submitted {
		t.Fatalf("enter did not submit a generated slug already on disk: errs = %+v", generated.errs)
	}

	typed := focusField(fieldsForm(deps, generate), fieldSlug)
	typed = formUpdate(formUpdate(typed, runeMsg("email")), enterMsg())
	if typed.submitted {
		t.Error("enter submitted over a name the user typed that is already in use")
	}
}

// An emptied Slug generates a name, as an omitted slug does on the command line.
func TestFormEmptySlugAtSubmitGeneratesAName(t *testing.T) {
	generate := func(workspace string) string { return workspace + "-sunny-robot-0912" }
	f := fieldsForm(simpleFormDeps(t, formTestConfig()), generate)

	f = focusField(f, fieldSlug)
	f.slug.SetValue("")
	f = formUpdate(f, enterMsg())

	if !f.submitted {
		t.Fatalf("enter over an empty Slug did not submit: errs = %+v", f.errs)
	}
	want := "app-sunny-robot-0912"
	if got := f.request().Slug; got != want {
		t.Fatalf("submitted slug = %q, want the generated %q", got, want)
	}
	if got, wantBranch := f.branch.Value(), "you/"+want; got != wantBranch {
		t.Errorf("branch = %q, want %q", got, wantBranch)
	}
	// A generated slug leaves its branch to Create via NewBranch.
	if req := f.request(); req.Branch != "" || !req.NewBranch {
		t.Errorf("submitted Branch = %q, NewBranch = %v, want empty and true", req.Branch, req.NewBranch)
	}
}

// annotatedConfig declares setup commands in config so the notes have counts
// without a repo on disk.
func annotatedConfig() *config.Config {
	cfg := formTestConfig()
	cfg.Repos = []config.Repo{
		{Name: "backend", Path: "/repo/backend", Setup: []string{"pnpm install", "pnpm build"}, SetupDeclared: true},
		{Name: "web", Path: "/repo/web", Setup: []string{"pnpm install"}, SetupDeclared: true},
	}
	cfg.Workspaces = []config.Workspace{{Name: "acme", Repos: []string{"backend", "web"}, Primary: "backend"}}
	return cfg
}

// lineMatching returns the popup's first rendered line satisfying match.
func lineMatching(t *testing.T, f formModel, what string, match func(string) bool) string {
	t.Helper()
	for _, line := range f.lines(0) {
		if match(line) {
			return line
		}
	}
	t.Fatalf("no %s in:\n%s", what, formView(f))
	return ""
}

// fieldLineFor returns the rendered row carrying label.
func fieldLineFor(t *testing.T, f formModel, label string) string {
	t.Helper()
	return lineMatching(t, f, label+" row", func(l string) bool { return strings.Contains(l, label) })
}

// The right-hand notes show Branch derived, Prompt optional, and the setup count.
func TestFormShowsSpecAnnotations(t *testing.T) {
	f := fieldsForm(simpleFormDeps(t, annotatedConfig()), nil)

	cases := []struct{ label, want string }{
		{"Branch", "derived"},
		{"Prompt", "optional"},
		{"Setup", "2 repos - 3 commands"},
	}
	for _, tc := range cases {
		if line := fieldLineFor(t, f, tc.label); !strings.Contains(line, tc.want) {
			t.Errorf("%s row = %q, want it to note %q", tc.label, line, tc.want)
		}
	}
}

// The Setup row says whether enter will run or skip the counted commands.
func TestFormSetupValueReadsRunOrSkip(t *testing.T) {
	f := fieldsForm(simpleFormDeps(t, annotatedConfig()), nil)

	if got := fieldLineFor(t, f, "Setup"); !strings.Contains(got, "run") {
		t.Errorf("Setup row = %q, want it to read run while setup is on", got)
	}

	f = focusField(f, fieldSetup)
	f = formUpdate(f, spaceMsg())
	if got := fieldLineFor(t, f, "Setup"); !strings.Contains(got, "skip") {
		t.Errorf("Setup row = %q, want it to read skip once setup is toggled off", got)
	}
}

// The setup count follows the selected workspace, not the one opened on.
func TestFormSetupNoteFollowsTheWorkspace(t *testing.T) {
	cfg := annotatedConfig()
	cfg.Workspaces = append(cfg.Workspaces, config.Workspace{Name: "solo", Repos: []string{"web"}, Primary: "web"})
	f := newFormModel(simpleFormDeps(t, cfg), nil)

	f = pickWorkspace(t, f, "solo")

	if got, want := fieldLineFor(t, f, "Setup"), "1 repo - 1 command"; !strings.Contains(got, want) {
		t.Errorf("Setup row = %q, want it to note %q", got, want)
	}
}

// Picker rows note the repos a workspace spans and which is primary.
func TestPickerNotesWhatAWorkspaceSpans(t *testing.T) {
	f := newFormModel(simpleFormDeps(t, annotatedConfig()), nil)

	if got, want := pickerRowFor(t, f, "acme"), "2 repos - primary backend"; !strings.Contains(got, want) {
		t.Errorf("picker row = %q, want it to note %q", got, want)
	}
}

// pickerRowFor returns the picker row naming workspace.
func pickerRowFor(t *testing.T, f formModel, workspace string) string {
	t.Helper()
	return lineMatching(t, f, workspace+" row", func(l string) bool { return strings.Contains(l, workspace) })
}

// The no-sources message names the config path actually read, including --config.
func TestFormNoTaskSourcesNamesTheResolvedConfigPath(t *testing.T) {
	cfg := &config.Config{Agents: map[string]config.Agent{}, ScanRoots: []string{t.TempDir()}}
	configPath := filepath.Join(t.TempDir(), "elsewhere", "bosun.toml")
	deps := Deps{
		Task:            task.Deps{Cfg: cfg, Paths: paths.Paths{Config: configPath}},
		Reconcile:       nilReconcile,
		ReconcileStatus: nilReconcile,
	}

	m := pressNewTask(New(deps))

	if !strings.Contains(m.message, configPath) {
		t.Fatalf("message = %q, want it to name the resolved config file %q", m.message, configPath)
	}
	if strings.Contains(m.message, "in config.toml") {
		t.Errorf("message = %q, still sends the user to a bare filename", m.message)
	}
}

// A slug refused for its first character says so, not just the legal set.
func TestFormSlugErrorNamesTheRuleItBroke(t *testing.T) {
	f := fieldsForm(simpleFormDeps(t, formTestConfig()), nil)
	f = focusField(f, fieldSlug)
	f = formUpdate(f, runeMsg("-fix-timeout"))

	if !containsFieldError(f.errs, fieldSlug, task.SlugRule) {
		t.Fatalf("errs = %+v, want the rule task.ValidateSlug itself states", f.errs)
	}
	if !strings.Contains(task.SlugRule, "start with a letter or digit") {
		t.Error("the shared rule no longer explains the constraint this slug breaks")
	}
}

// A branch starting with a dash keeps enter from submitting.
func TestFormRefusesABranchGitWouldReadAsAnOption(t *testing.T) {
	f := fieldsForm(simpleFormDeps(t, formTestConfig()), nil)
	f = focusField(f, fieldSlug)
	f = formUpdate(f, runeMsg("email"))
	f = focusField(f, fieldBranch)
	f = formUpdate(f, spaceMsg()) // unlock Branch for an existing name
	f.branch.SetValue("-x")

	f = formUpdate(f, enterMsg())
	if f.submitted {
		t.Fatal("enter submitted a branch git.ValidateBranch refuses")
	}
	if !hasFieldError(f.errs, fieldBranch) {
		t.Fatalf("errs = %+v, want Branch refused for its leading dash", f.errs)
	}
}

// hasFieldError reports whether any error was recorded for field.
func hasFieldError(errs []fieldError, field formField) bool {
	for _, e := range errs {
		if e.Field == field {
			return true
		}
	}
	return false
}

// Alt chords type nothing, but textinput's Alt word motions still move the cursor.
func TestAltRunesDoNotTypeIntoTheForm(t *testing.T) {
	f := fieldsForm(simpleFormDeps(t, formTestConfig()), nil)
	f = focusField(f, fieldSlug)
	f = formUpdate(f, runeMsg("email"))

	f = formUpdate(f, altRuneMsg("t"))
	if got := f.slug.Value(); got != "email" {
		t.Errorf("slug = %q after alt+t, want %q", got, "email")
	}
	f = formUpdate(f, runeMsg("s"))
	if got := f.slug.Value(); got != "emails" {
		t.Errorf("slug = %q after a plain s, want %q", got, "emails")
	}

	f = focusField(f, fieldPrompt)
	f = formUpdate(f, runeMsg("fix the bug"))
	f = formUpdate(f, altRuneMsg("b"))
	if got, want := f.prompt.Position(), len("fix the "); got != want {
		t.Errorf("prompt cursor = %d after alt+b, want %d: word motion must still work", got, want)
	}
}

// threeWorkspaceConfig has enough workspaces to move, clamp and filter a cursor.
func threeWorkspaceConfig() *config.Config { return workspacesConfig("site", "store") }

// pickWorkspace moves the picker's cursor onto name and selects it.
func pickWorkspace(t *testing.T, f formModel, name string) formModel {
	t.Helper()
	for i := 0; i <= len(f.workspaces) && f.cursor != name; i++ {
		f = formUpdate(f, runeMsg("j"))
	}
	if f.cursor != name {
		t.Fatalf("workspace %q is not offered by the picker: %v", name, f.workspaces)
	}
	return formUpdate(f, enterMsg())
}

// Pressing n opens the workspace picker first, since the workspace decides every field.
func TestFormOpensOnTheWorkspacePicker(t *testing.T) {
	f := newFormModel(simpleFormDeps(t, twoWorkspaceConfig()), nil)

	if f.step != stepWorkspace {
		t.Fatalf("step = %v, want the workspace picker", f.step)
	}
	view := formView(f)
	for _, want := range []string{"app", "site"} {
		if !strings.Contains(view, want) {
			t.Errorf("picker does not list %q:\n%s", want, view)
		}
	}
	if strings.Contains(view, "Branch") {
		t.Errorf("picker shows a field row, want the workspaces alone:\n%s", view)
	}
}

// Moving with j and k clamps at each end rather than wrapping.
func TestFormPickerMovesWithJK(t *testing.T) {
	f := newFormModel(simpleFormDeps(t, threeWorkspaceConfig()), nil)

	f = formUpdate(f, runeMsg("j"))
	if got, want := f.cursor, "site"; got != want {
		t.Fatalf("cursor after j = %q, want %q", got, want)
	}
	// More presses than rows, so only a clamped cursor is still at the end.
	for i := 0; i < 2*len(f.workspaces); i++ {
		f = formUpdate(f, runeMsg("j"))
	}
	if got, want := f.cursor, "backend"; got != want {
		t.Errorf("cursor after running past the end = %q, want it clamped at %q", got, want)
	}
	f = formUpdate(f, runeMsg("k"))
	if got, want := f.cursor, "store"; got != want {
		t.Fatalf("cursor after k = %q, want %q", got, want)
	}
	for i := 0; i < 2*len(f.workspaces); i++ {
		f = formUpdate(f, runeMsg("k"))
	}
	if got, want := f.cursor, "app"; got != want {
		t.Errorf("cursor after running past the start = %q, want it clamped at %q", got, want)
	}
}

// Enter commits the highlighted workspace and focuses the first field.
func TestFormEnterSelectsTheWorkspaceAndShowsTheFields(t *testing.T) {
	f := newFormModel(simpleFormDeps(t, twoWorkspaceConfig()), nil)

	f = formUpdate(f, runeMsg("j"))
	f = formUpdate(f, enterMsg())

	if f.step != stepFields {
		t.Fatalf("step = %v, want the fields", f.step)
	}
	if f.submitted {
		t.Fatal("selecting a workspace submitted the form")
	}
	if got, want := f.workspaceValue(), "site"; got != want {
		t.Errorf("workspace = %q, want the highlighted %q", got, want)
	}
	if f.focus != fieldSlug {
		t.Errorf("focus = %v, want the first field", f.focus)
	}
}

// Selecting a workspace re-prefixes the generated slug with its name.
func TestFormSelectingAWorkspaceRePrefixesTheGeneratedSlug(t *testing.T) {
	generate := func(workspace string) string { return workspace + "-sunny-robot-0912" }
	f := newFormModel(simpleFormDeps(t, twoWorkspaceConfig()), generate)

	f = pickWorkspace(t, f, "site")

	const want = "site-sunny-robot-0912"
	if got := f.slug.Value(); got != want {
		t.Fatalf("Slug = %q, want it prefixed for the selected workspace: %q", got, want)
	}
	if got, want := f.branch.Value(), f.deps.Cfg.BranchPrefix+want; got != want {
		t.Errorf("Branch = %q, want %q", got, want)
	}
}

// Esc backs out one step, and typed text survives reselecting the workspace.
func TestFormEscFromTheFieldsReturnsToThePicker(t *testing.T) {
	generate := func(workspace string) string { return workspace + "-sunny-robot-0912" }
	f := newFormModel(simpleFormDeps(t, twoWorkspaceConfig()), generate)
	f = pickWorkspace(t, f, "app")
	f.slug.SetValue("")
	f = formUpdate(f, runeMsg("fix-timeout"))

	f = formUpdate(f, escMsg())
	if f.canceled {
		t.Fatal("esc from the fields canceled the whole form, want it back on the picker")
	}
	if f.step != stepWorkspace {
		t.Fatalf("step = %v, want the picker", f.step)
	}

	f = formUpdate(f, enterMsg())
	if got := f.slug.Value(); got != "fix-timeout" {
		t.Errorf("Slug = %q, want the typed name to survive a trip back to the picker", got)
	}
}

// Re-prefixing never touches a slug the user typed.
func TestFormSelectingAnotherWorkspaceLeavesATypedSlugAlone(t *testing.T) {
	generate := func(workspace string) string { return workspace + "-sunny-robot-0912" }
	f := newFormModel(simpleFormDeps(t, twoWorkspaceConfig()), generate)
	f = pickWorkspace(t, f, "app")
	f.slug.SetValue("")
	f = formUpdate(f, runeMsg("fix-timeout"))

	f = formUpdate(f, escMsg())
	f = pickWorkspace(t, f, "site")

	if got := f.slug.Value(); got != "fix-timeout" {
		t.Fatalf("Slug = %q, want the typed name left alone by another workspace", got)
	}
	if got, want := f.branch.Value(), f.deps.Cfg.BranchPrefix+"fix-timeout"; got != want {
		t.Errorf("Branch = %q, want %q", got, want)
	}
}

func TestFormEscFromThePickerCancels(t *testing.T) {
	f := newFormModel(simpleFormDeps(t, twoWorkspaceConfig()), nil)

	f = formUpdate(f, escMsg())

	if !f.canceled {
		t.Error("esc on the picker did not cancel the form")
	}
}

// A slash narrows the list, and enter applies the filter rather than selecting.
func TestFormSlashFiltersThePicker(t *testing.T) {
	f := newFormModel(simpleFormDeps(t, threeWorkspaceConfig()), nil)

	f = formUpdate(f, runeMsg("/"))
	if !f.filtering {
		t.Fatal("/ did not start filtering")
	}
	f = formUpdate(f, runeMsg("st"))
	if got, want := filteredNames(f), []string{"store"}; !cmp.Equal(got, want) {
		t.Fatalf("filtered = %v, want %v", got, want)
	}

	f = formUpdate(f, enterMsg())
	if f.filtering {
		t.Error("enter did not leave filtering")
	}
	if f.step != stepWorkspace {
		t.Fatalf("step = %v, want enter to apply the filter rather than select", f.step)
	}
	if got, want := filteredNames(f), []string{"store"}; !cmp.Equal(got, want) {
		t.Errorf("filtered = %v after enter, want the filter kept: %v", got, want)
	}

	f = formUpdate(f, enterMsg())
	if f.step != stepFields {
		t.Fatalf("step = %v, want a second enter to select", f.step)
	}
	if got, want := f.workspaceValue(), "store"; got != want {
		t.Errorf("workspace = %q, want the only match %q", got, want)
	}
}

func TestFormFilterEscClearsRatherThanCancels(t *testing.T) {
	f := newFormModel(simpleFormDeps(t, threeWorkspaceConfig()), nil)
	f = formUpdate(f, runeMsg("/"))
	f = formUpdate(f, runeMsg("st"))

	f = formUpdate(f, escMsg())

	if f.canceled {
		t.Fatal("esc while filtering canceled the form")
	}
	if f.filtering || f.filter != "" {
		t.Fatalf("filtering = %v, filter = %q, want both cleared", f.filtering, f.filter)
	}
	if got, want := filteredNames(f), []string{"app", "site", "store", "backend"}; !cmp.Equal(got, want) {
		t.Errorf("filtered = %v, want the whole list back: %v", got, want)
	}
}

func TestFormFilterBackspaceWidensTheList(t *testing.T) {
	f := newFormModel(simpleFormDeps(t, threeWorkspaceConfig()), nil)
	f = formUpdate(f, runeMsg("/"))
	f = formUpdate(f, runeMsg("st"))

	f = formUpdate(f, tea.KeyMsg{Type: tea.KeyBackspace})

	if got, want := filteredNames(f), []string{"site", "store"}; !cmp.Equal(got, want) {
		t.Errorf("filtered = %v after backspace, want %v", got, want)
	}
}

// The cursor follows the filter so enter never commits a hidden workspace.
func TestFormFilterMovesTheCursorOntoAMatch(t *testing.T) {
	f := newFormModel(simpleFormDeps(t, threeWorkspaceConfig()), nil)
	if got, want := f.cursor, "app"; got != want {
		t.Fatalf("cursor = %q, want the picker to open on %q", got, want)
	}

	f = formUpdate(f, runeMsg("/"))
	f = formUpdate(f, runeMsg("st"))

	if got, want := f.cursor, "store"; got != want {
		t.Errorf("cursor = %q, want it moved onto the only match %q", got, want)
	}
}

func TestFormEnterWithNoMatchStaysOnThePicker(t *testing.T) {
	f := newFormModel(simpleFormDeps(t, threeWorkspaceConfig()), nil)
	f = formUpdate(f, runeMsg("/"))
	f = formUpdate(f, runeMsg("zzz"))
	f = formUpdate(f, enterMsg())

	f = formUpdate(f, enterMsg())

	if f.step != stepWorkspace {
		t.Errorf("step = %v, want the picker with nothing to select", f.step)
	}
	if f.submitted {
		t.Error("an empty picker submitted the form")
	}
}

// The form renders inside bosun's heavy border, not edge to edge.
func TestFormViewDrawsAPopupBox(t *testing.T) {
	f := newFormModel(simpleFormDeps(t, twoWorkspaceConfig()), nil)

	view := f.View(24, 100, false)

	for _, want := range []string{"┏", "┃", "┗", "new task"} {
		if !strings.Contains(view, want) {
			t.Errorf("view is missing %q:\n%s", want, view)
		}
	}
	if !strings.Contains(view, " ┏") {
		t.Errorf("box is not centered, its border starts at column 0:\n%s", view)
	}
}

func TestFormViewGoesFlatOnANarrowTerminal(t *testing.T) {
	f := newFormModel(simpleFormDeps(t, twoWorkspaceConfig()), nil)

	view := f.View(24, boxEdgeMin-1, false)

	if strings.Contains(view, "┃") {
		t.Errorf("narrow terminal still drew a box:\n%s", view)
	}
	if !strings.Contains(view, "new task") {
		t.Errorf("flat view lost the form's title:\n%s", view)
	}
}

// The form caps at boxMax rather than growing with the terminal like help.
func TestFormStopsAtItsMaximumWidth(t *testing.T) {
	f := newFormModel(simpleFormDeps(t, twoWorkspaceConfig()), nil)

	if got := boxSpan(t, f.View(24, 200, false)); got != boxMax {
		t.Errorf("form box is %d cells wide on a 200 column terminal, want boxMax (%d)", got, boxMax)
	}
}

// The form box reaches both edges at phone width.
func TestFormFillsANarrowTerminalEdgeToEdge(t *testing.T) {
	f := newFormModel(simpleFormDeps(t, twoWorkspaceConfig()), nil)

	view := f.View(20, 44, false)

	if !strings.Contains(view, "┃") {
		t.Fatalf("no box was drawn at 44 columns:\n%s", view)
	}
	if strings.Contains(view, " ┏") {
		t.Errorf("box keeps a margin at 44 columns, want it edge to edge:\n%s", view)
	}
}

// The fields step names its workspace, since the picker is gone.
func TestFormPickerTitlesTheFieldsWithTheWorkspace(t *testing.T) {
	f := newFormModel(simpleFormDeps(t, twoWorkspaceConfig()), nil)
	f = pickWorkspace(t, f, "site")

	if got := f.title(); !strings.Contains(got, "site") {
		t.Errorf("title = %q, want it to name the selected workspace", got)
	}
}

// Reselecting the opened workspace keeps the name, since nothing changed.
func TestFormReselectingTheSameWorkspaceKeepsTheName(t *testing.T) {
	f := newFormModel(simpleFormDeps(t, twoWorkspaceConfig()), generateNames(t, "app-sunny-robot-0912"))

	f = formUpdate(f, enterMsg())

	if got, want := f.slug.Value(), "app-sunny-robot-0912"; got != want {
		t.Errorf("Slug = %q, want the name the form opened with: %q", got, want)
	}
}

func TestFormPickerScrollsTheCursorIntoView(t *testing.T) {
	cfg := formTestConfig()
	for i := 0; i < 20; i++ {
		cfg.Workspaces = append(cfg.Workspaces, config.Workspace{
			Name: fmt.Sprintf("ws%02d", i), Repos: []string{"backend"}, Primary: "backend",
		})
	}
	m := New(Deps{Task: task.Deps{Cfg: cfg, Paths: testPaths()}, Reconcile: nilReconcile, ReconcileStatus: nilReconcile})
	m = pressNewTask(m)
	m, _ = update(m, tea.WindowSizeMsg{Width: 80, Height: 10})

	for i := 0; i < 20; i++ {
		m, _ = update(m, runeMsg("j"))
	}

	if got := m.form.cursor; !strings.Contains(m.View(), "> "+got) {
		t.Errorf("cursor is on %q but the row is off screen:\n%s", got, m.View())
	}
}
