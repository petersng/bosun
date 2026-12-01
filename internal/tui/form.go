package tui

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/key"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/mattn/go-runewidth"

	"github.com/petersng/bosun/internal/agent"
	"github.com/petersng/bosun/internal/autoname"
	"github.com/petersng/bosun/internal/git"
	"github.com/petersng/bosun/internal/keymap"
	"github.com/petersng/bosun/internal/preview"
	"github.com/petersng/bosun/internal/render"
	"github.com/petersng/bosun/internal/repo"
	"github.com/petersng/bosun/internal/task"
)

// The new task popup's fixed keymap lines: fields and the picker's filter are
// text entry, so their keys stay fixed.
const (
	formFooter         = "tab field   space cycle   enter create   esc back"
	pickerFilterFooter = "type to filter   enter apply   esc clear"
)

// pickerKeys are the dashboard bindings the workspace picker answers.
type pickerKeys struct {
	Up, Down, Filter key.Binding
	move             string
}

// newPickerKeys reads the picker's keys from the dashboard table in b.
func newPickerKeys(b keymap.Bindings) pickerKeys {
	return pickerKeys{
		Up:     bindingFor(b, keymap.ScreenDashboard, keymap.Up),
		Down:   bindingFor(b, keymap.ScreenDashboard, keymap.Down),
		Filter: bindingFor(b, keymap.ScreenDashboard, keymap.Filter),
		move:   moveHint(b, keymap.ScreenDashboard, "j/k"),
	}
}

// pickerFooter is the picker's key line: the dashboard's up, down and filter
// keys, then the fixed enter and esc.
func pickerFooter(keys pickerKeys) string {
	move := ""
	if keys.move != "" {
		move = keys.move + " move"
	}
	return hints(move, hint(keys.Filter), "enter select", "esc cancel")
}

// formStep is which half of the popup is showing. The workspace decides what
// every field says, so it is chosen first and alone.
type formStep int

const (
	stepWorkspace formStep = iota
	stepFields
)

// formField indexes the six fields in display (and tab) order.
type formField int

const (
	fieldSlug formField = iota
	fieldBranch
	fieldBase
	fieldAgent
	fieldPrompt
	fieldSetup
	fieldCount
)

// fieldError names one field that failed validate() and why.
type fieldError struct {
	Field   formField
	Message string
}

// formModel is the new task popup opened by n: a workspace picker, then six
// fields. It never calls task.Create itself; request() only builds the value.
type formModel struct {
	// deps carries what task.Create resolves against, so the form validates
	// what creation will do.
	deps task.Deps

	step formStep

	// workspaces is resolved once at build time, since resolving per frame
	// would read the filesystem to draw a list.
	workspaces []task.WorkspaceEntry
	// cursor is the highlighted name; workspace is the one enter committed.
	cursor    string
	workspace string
	summary   workspaceSummary

	// filter narrows the picker and survives leaving filtering, so / then enter
	// hands a cut-down list back to j/k.
	filter    string
	filtering bool

	// discoveryErrs explains repos the picker cannot offer (name collisions).
	// Kept out of errs, which validate rebuilds.
	discoveryErrs []error

	slug textinput.Model
	// generateSlug and generated tell an untouched generated slug from a typed
	// one, so a workspace change re-prefixes only the first. nil for a blank Slug.
	generateSlug func(string) string
	generated    string

	branch textinput.Model
	// branchLocked is false while Branch tracks the slug, true once space unlocks it.
	branchLocked bool

	base textinput.Model

	agents   []string
	agentIdx int

	prompt textinput.Model

	setup bool // toggle; off maps to CreateRequest.SkipSetup

	focus formField
	errs  []fieldError

	canceled  bool // esc: caller discards this form with nothing created
	submitted bool // enter with no validation errors: caller may call request()

	// scroll keeps a step taller than the popup reachable instead of clipped.
	scroll int

	// keys supplies the picker's movement and filter keys.
	keys pickerKeys
}

// newFormModel builds the form from d.Cfg's defaults, Setup on and Slug
// pre-filled by generateSlug (nil for blank).
func newFormModel(d task.Deps, generateSlug func(string) string) formModel {
	// The picker offers exactly what ResolveWorkspace accepts.
	workspaces, discoveryErrs := task.Workspaces(d)
	f := formModel{
		deps:          d,
		workspaces:    workspaces,
		discoveryErrs: discoveryErrs,
		agents:        agent.Names(d.Cfg),
		setup:         true,
		focus:         fieldSlug,
		generateSlug:  generateSlug,
		keys:          newPickerKeys(bindingsFor(d.Cfg)),
	}
	// Discovery just ran, so later workspace resolves read the cache instead of
	// rescanning from inside the update loop.
	f.deps.Refresh = false
	if len(workspaces) > 0 {
		f.cursor, f.workspace = workspaces[0].Name, workspaces[0].Name
	}

	f.slug = textinput.New()
	f.branch = textinput.New()
	f.base = textinput.New()
	f.prompt = textinput.New()
	for _, ti := range []*textinput.Model{&f.slug, &f.branch, &f.base, &f.prompt} {
		ti.Prompt = ""
	}
	if generateSlug != nil && len(f.workspaces) > 0 {
		f.generated = generateSlug(f.workspaceValue())
	}
	f.setSlug(f.generated)
	f.base.SetValue(d.Cfg.DefaultBase)
	f.base.ShowSuggestions = true // populated once baseBranchesFor has listed them
	f.summary = f.summarize()

	if idx := slices.Index(f.agents, d.Cfg.DefaultAgent); idx >= 0 {
		f.agentIdx = idx
	}
	f.focusCurrent()
	return f
}

// workspaceSummary is the repos a task spans and the setup commands enter runs.
type workspaceSummary struct {
	repos    int
	commands int
}

// summarize counts setup work through repo.Resolve, as task.Create does, so the
// form reports what enter performs. Each repo's checkout stands in for its
// not-yet-created worktree.
func (f formModel) summarize() workspaceSummary {
	entry, ok := f.entry(f.workspace)
	if !ok {
		return workspaceSummary{}
	}
	summary := workspaceSummary{repos: len(entry.Repos)}
	for _, r := range entry.Repos {
		settings, err := repo.Resolve(r.Path, r)
		if err != nil {
			continue
		}
		summary.commands += len(settings.Setup)
	}
	return summary
}

// entry finds one workspace's resolved listing by name.
func (f formModel) entry(name string) (task.WorkspaceEntry, bool) {
	for _, w := range f.workspaces {
		if w.Name == name {
			return w, true
		}
	}
	return task.WorkspaceEntry{}, false
}

// Update handles one key press. A canceled or submitted form ignores further
// input, since its caller has moved on.
func (f formModel) Update(msg tea.Msg) (formModel, tea.Cmd) {
	if f.canceled || f.submitted {
		return f, nil
	}
	key, ok := msg.(tea.KeyMsg)
	if !ok {
		return f, nil
	}
	if f.step == stepWorkspace {
		return f.updateWorkspaceStep(key)
	}

	switch key.Type {
	case tea.KeyEsc:
		// One step back rather than out, so filled fields survive.
		f.step = stepWorkspace
		f.blurAll()
		f.scroll = 0
		return f, nil
	case tea.KeyTab:
		cmd := f.advanceFocus()
		return f, cmd
	case tea.KeyEnter:
		f.nameBlankSlug()
		f.errs = f.validate()
		f.submitted = len(f.errs) == 0
		return f, nil
	case tea.KeySpace:
		if f.handleSpace() {
			return f, nil
		}
	}
	return f.updateFocusedInput(key)
}

// handleSpace runs the focused field's cycle action and reports whether it did;
// false lets space type a character into Slug, Base or Prompt.
func (f *formModel) handleSpace() bool {
	switch f.focus {
	case fieldAgent:
		f.cycleAgent()
		return true
	case fieldSetup:
		f.setup = !f.setup
		return true
	case fieldBranch:
		if !f.branchLocked {
			f.branchLocked = true
			f.focusCurrent() // branch was inert while locked; focus it now that it is editable
			// SetValue only repositions the cursor from an empty value or one past the
			// new end, so silent syncs can strand it mid-string.
			f.branch.CursorEnd()
			return true
		}
	}
	return false
}

// updateWorkspaceStep handles one picker key: move, filter, enter selects, esc leaves.
func (f formModel) updateWorkspaceStep(msg tea.KeyMsg) (formModel, tea.Cmd) {
	if f.filtering {
		return f.updateFilter(msg), nil
	}
	switch {
	case msg.Type == tea.KeyEsc:
		f.canceled = true
	case msg.Type == tea.KeyEnter:
		return f, f.selectWorkspace()
	case key.Matches(msg, f.keys.Up):
		f.moveCursor(-1)
	case key.Matches(msg, f.keys.Down):
		f.moveCursor(1)
	case key.Matches(msg, f.keys.Filter):
		f.filtering = true
	}
	return f, nil
}

// updateFilter edits the picker's filter. esc clears it, and enter hands the
// narrowed list back to j/k rather than selecting.
func (f formModel) updateFilter(msg tea.KeyMsg) formModel {
	switch msg.Type {
	case tea.KeyEsc:
		f.filtering, f.filter = false, ""
	case tea.KeyEnter:
		f.filtering = false
	case tea.KeySpace:
		f.filter += " "
	default:
		f.filter = filterEdit(f.filter, msg)
	}
	f.moveCursor(0) // the filter may have moved out from under the cursor
	return f
}

// filtered is the workspaces the picker shows; an empty filter returns all.
func (f formModel) filtered() []task.WorkspaceEntry {
	if f.filter == "" {
		return f.workspaces
	}
	out := make([]task.WorkspaceEntry, 0, len(f.workspaces))
	for _, w := range f.workspaces {
		if matchesFilter(w.Name, f.filter) {
			out = append(out, w)
		}
	}
	return out
}

// moveCursor walks delta entries, stopping at each end so a held key cannot lap
// the list. A hidden cursor lands on the first visible entry, so enter never
// commits an unshown workspace; delta 0 does only that.
func (f *formModel) moveCursor(delta int) {
	visible := f.filtered()
	if len(visible) == 0 {
		f.cursor = ""
		return
	}
	idx := slices.IndexFunc(visible, func(w task.WorkspaceEntry) bool { return w.Name == f.cursor })
	if idx < 0 {
		f.cursor = visible[0].Name
		return
	}
	f.cursor = visible[clamp(idx+delta, 0, len(visible)-1)].Name
}

// selectWorkspace commits the highlighted workspace and moves to the fields,
// re-prefixing a form-minted slug.
func (f *formModel) selectWorkspace() tea.Cmd {
	if f.cursor == "" {
		return nil
	}
	// Reselecting the opening workspace must not reroll the name on screen.
	if f.workspace != f.cursor {
		f.workspace = f.cursor
		f.summary = f.summarize()
		f.regenerateSlug()
	}
	f.step = stepFields
	f.scroll = 0
	f.focus = fieldSlug
	return f.focusCurrent()
}

// slugIsGenerated reports whether Slug still holds a form-made name. Blank
// counts, meaning "name it for me" as on the command line.
func (f formModel) slugIsGenerated() bool {
	if f.generateSlug == nil {
		return false
	}
	return f.slug.Value() == f.generated || f.slug.Value() == ""
}

// slugMayBeReplaced narrows slugIsGenerated to names creation may retry
// under another: an unlocked Branch names a branch a fresh slug would discard.
func (f formModel) slugMayBeReplaced() bool {
	return f.slugIsGenerated() && !f.branchLocked
}

// regenerateSlug replaces a form-minted name with a fresh one, leaving a typed one alone.
func (f *formModel) regenerateSlug() {
	if !f.slugIsGenerated() {
		return
	}
	f.generated = f.generateSlug(f.workspaceValue())
	f.setSlug(f.generated)
}

// nameBlankSlug fills a cleared Slug at submit. A name on screen is never
// rerolled: enter must create the task the form showed.
func (f *formModel) nameBlankSlug() {
	if f.slug.Value() == "" {
		f.regenerateSlug()
	}
}

// setSlug replaces Slug's text with the cursor at the end, which a silent
// SetValue would not do.
func (f *formModel) setSlug(value string) {
	f.slug.SetValue(value)
	f.slug.CursorEnd()
	f.syncBranchFromSlug()
}

// cycleAgent advances the Agent cycle and drops its now stale validation error.
func (f *formModel) cycleAgent() {
	if len(f.agents) == 0 {
		return
	}
	f.agentIdx = (f.agentIdx + 1) % len(f.agents)
	f.errs = withoutField(f.errs, fieldAgent)
}

// updateFocusedInput forwards a key to the focused text input. A locked Branch
// ignores keys until space unlocks it.
func (f formModel) updateFocusedInput(key tea.KeyMsg) (formModel, tea.Cmd) {
	if typesAltRune(key) {
		return f, nil
	}
	var cmd tea.Cmd
	switch f.focus {
	case fieldSlug:
		// Typing over an untouched generated name starts a new name; edit keys
		// still correct it in place.
		if key.Type == tea.KeyRunes && f.generated != "" && f.slug.Value() == f.generated {
			f.slug.SetValue("")
		}
		f.slug, cmd = f.slug.Update(key)
		f.syncBranchFromSlug()
		f.updateLiveSlugError()
	case fieldBranch:
		if !f.branchLocked {
			return f, nil
		}
		f.branch, cmd = f.branch.Update(key)
	case fieldBase:
		f.base, cmd = f.base.Update(key)
	case fieldPrompt:
		f.prompt, cmd = f.prompt.Update(key)
	}
	return f, cmd
}

// typesAltRune reports whether msg is an Alt chord a text input would insert as
// its bare letter. Alt word motions (alt+b, alt+f, alt+d) still get through.
func typesAltRune(msg tea.KeyMsg) bool {
	km := textinput.DefaultKeyMap
	return msg.Type == tea.KeyRunes && msg.Alt &&
		!key.Matches(msg, km.WordForward, km.WordBackward, km.DeleteWordForward)
}

// syncBranchFromSlug rewrites Branch from branch_prefix plus Slug until space unlocks it.
func (f *formModel) syncBranchFromSlug() {
	if f.branchLocked {
		return
	}
	f.branch.SetValue(f.deps.Cfg.BranchPrefix + f.slug.Value())
}

// updateLiveSlugError refreshes only Slug's pattern check while typing; the
// in-use check reads the filesystem, so it waits for submit.
func (f *formModel) updateLiveSlugError() {
	f.errs = withoutField(f.errs, fieldSlug)
	slug := f.slug.Value()
	if slug == "" {
		return // nothing typed yet is not yet a mistake
	}
	if fe := slugPatternError(slug); fe != nil {
		f.errs = append(f.errs, *fe)
	}
}

// slugPatternError checks through task.ValidateSlug and states task.SlugRule,
// so the form and CLI agree.
func slugPatternError(slug string) *fieldError {
	if task.ValidateSlug(slug) != nil {
		return &fieldError{fieldSlug, task.SlugRule}
	}
	return nil
}

// advanceFocus moves focus to the next field, wrapping after Setup to Slug.
func (f *formModel) advanceFocus() tea.Cmd {
	f.blurAll()
	f.focus = (f.focus + 1) % fieldCount
	return f.focusCurrent()
}

func (f *formModel) blurAll() {
	f.slug.Blur()
	f.branch.Blur()
	f.base.Blur()
	f.prompt.Blur()
}

// focusCurrent focuses the current field's text input, if any. A locked Branch
// has none.
func (f *formModel) focusCurrent() tea.Cmd {
	switch f.focus {
	case fieldSlug:
		return f.slug.Focus()
	case fieldBranch:
		if f.branchLocked {
			return f.branch.Focus()
		}
	case fieldBase:
		return f.base.Focus()
	case fieldPrompt:
		return f.prompt.Focus()
	}
	return nil
}

// validate checks every field at once. It is advisory: task.Create's os.Mkdir is
// the only real claim on a slug, since two processes can race for one.
func (f formModel) validate() []fieldError {
	var errs []fieldError

	slug := f.slug.Value()
	if fe := slugPatternError(slug); fe != nil {
		errs = append(errs, *fe)
	} else if fe := f.slugConflict(slug); fe != nil {
		errs = append(errs, *fe)
	}

	if fe := branchRefError(f.branch.Value()); fe != nil {
		errs = append(errs, *fe)
	}

	if fe := baseRefError(f.base.Value()); fe != nil {
		errs = append(errs, *fe)
	}

	if fe := f.agentError(); fe != nil {
		errs = append(errs, *fe)
	}

	if fe := f.promptError(); fe != nil {
		errs = append(errs, *fe)
	}

	return errs
}

// slugConflict reports whether slug names a task directory, with its workspace
// and age when task.json reads. A name creation may replace is exempt, since the
// CLI would retry it rather than refuse.
func (f formModel) slugConflict(slug string) *fieldError {
	if f.slugMayBeReplaced() {
		return nil
	}
	dir, err := task.TaskDir(f.deps.Paths.Worktrees, slug)
	if err != nil {
		return nil
	}
	if _, err := os.Stat(dir); err != nil {
		return nil
	}
	msg := "slug already in use"
	if existing, err := task.Read(dir); err == nil {
		age := f.deps.Now().Sub(existing.CreatedAt)
		msg = fmt.Sprintf("slug in use by workspace %s, created %s ago", existing.Workspace, render.FormatDuration(age))
	}
	return &fieldError{fieldSlug, msg}
}

// agentError runs the check every launch path runs, in `bosun new`'s words. An
// agent whose binary is missing stays selectable, so naming it says what to install.
func (f formModel) agentError() *fieldError {
	if len(f.agents) == 0 {
		return &fieldError{fieldAgent, "no agent is configured"}
	}
	if _, err := task.AgentAvailable(f.deps.LookPath, f.deps.Cfg, f.agents[f.agentIdx]); err != nil {
		return &fieldError{fieldAgent, err.Error()}
	}
	return nil
}

// promptError checks the agent accepts the prompt through agent.Argv, as
// task.Create does, catching here what would error at creation.
func (f formModel) promptError() *fieldError {
	if len(f.agents) == 0 {
		return nil
	}
	name := f.agents[f.agentIdx]
	def, err := agent.Resolve(name, f.deps.Cfg.Agents[name])
	if err != nil {
		return nil
	}
	if _, _, err := agent.Argv(def, f.prompt.Value()); err != nil {
		return &fieldError{fieldPrompt, err.Error()}
	}
	return nil
}

// branchRefError checks Branch through git.ValidateBranch, as task.Create does,
// dropping its "branch: " prefix since the field already names the branch.
func branchRefError(branch string) *fieldError {
	if err := git.ValidateBranch(branch); err != nil {
		return &fieldError{fieldBranch, strings.TrimPrefix(err.Error(), "branch: ")}
	}
	return nil
}

// baseRefError refuses a Base git would read as an option, through internal/git's
// check. Empty is fine: Create fills in default_base.
func baseRefError(base string) *fieldError {
	if base == "" {
		return nil
	}
	if err := git.ValidateRef(base); err != nil {
		return &fieldError{fieldBase, err.Error()}
	}
	return nil
}

// withoutField returns errs without field's entries, so a stale message goes with the edit.
func withoutField(errs []fieldError, field formField) []fieldError {
	out := make([]fieldError, 0, len(errs))
	for _, e := range errs {
		if e.Field != field {
			out = append(out, e)
		}
	}
	return out
}

// request builds the task.CreateRequest this form describes. Call it only after
// validate() returns no errors.
func (f formModel) request() task.CreateRequest {
	var agentName string
	if len(f.agents) > 0 {
		agentName = f.agents[f.agentIdx]
	}
	req := task.CreateRequest{
		Workspace: f.workspace,
		Slug:      f.slug.Value(),
		Base:      f.base.Value(),
		Agent:     agentName,
		Prompt:    f.prompt.Value(),
		Branch:    f.branch.Value(),
		SkipSetup: !f.setup,
	}
	if f.slugMayBeReplaced() {
		// Leave the branch for Create to derive, so a retry under a fresh slug gets its
		// own branch, and refuse one that already exists.
		req.Branch, req.NewBranch = "", true
	}
	return req
}

// regenerator returns a fresh-slug func for the selected workspace while Slug is
// the form's own, or nil for a user's name.
func (f formModel) regenerator() func() string {
	if !f.slugMayBeReplaced() {
		return nil
	}
	generate, workspace := f.generateSlug, f.workspaceValue()
	return func() string { return generate(workspace) }
}

// lines builds the current step's body unclipped, wrapping messages at width
// (zero leaves them unwrapped). The title lives in the box border.
func (f formModel) lines(width int) []string {
	if f.step == stepWorkspace {
		return f.pickerLines(width)
	}
	return f.fieldLines(width)
}

// title names the popup, plus the workspace on the fields step.
func (f formModel) title() string {
	if f.step == stepFields && len(f.workspaces) > 0 {
		return "new task · " + f.workspaceValue()
	}
	return "new task"
}

// pickerLines is one row per visible workspace, cursor-marked, over the filter
// and any discovery refusals.
func (f formModel) pickerLines(width int) []string {
	var out []string
	if f.filtering || f.filter != "" {
		out = append(out, "filter: "+f.filter)
	}
	out = append(out, "")

	visible := f.filtered()
	if len(visible) == 0 {
		out = append(out, "  no workspace matches")
	}
	nameCol := 0
	for _, w := range visible {
		nameCol = min(max(nameCol, runewidth.StringWidth(w.Name)), pickerNameMax)
	}
	for _, w := range visible {
		cursor := "  "
		if w.Name == f.cursor {
			cursor = "> "
		}
		out = append(out, strings.TrimRight(cursor+render.Cell(w.Name, nameCol)+"  "+pickerNote(w), " "))
	}

	out = append(out, "")
	out = append(out, f.discoveryLines(width)...)
	if f.filtering {
		return append(out, pickerFilterFooter)
	}
	return append(out, pickerFooter(f.keys))
}

// fieldLines is one line per field with its validation errors beneath, then the footer.
func (f formModel) fieldLines(width int) []string {
	rows := []struct {
		field              formField
		label, value, note string
	}{
		{fieldSlug, "Slug", f.slug.View(), ""},
		{fieldBranch, "Branch", f.branch.View(), f.branchNote()},
		{fieldBase, "Base", f.base.View(), ""},
		{fieldAgent, "Agent", f.agentValue(), ""},
		{fieldPrompt, "Prompt", f.prompt.View(), "optional"},
		{fieldSetup, "Setup", f.setupValue(), f.setupNote()},
	}
	out := []string{""}
	for _, r := range rows {
		out = append(out, f.fieldLine(r.field, r.label, r.value, r.note))
		out = append(out, f.errorLines(r.field, width)...)
	}
	return append(out, "", formFooter)
}

// focusExtent returns [start, end) of the focused field's row and its error lines,
// scanning lines() rather than duplicating its sequence.
func (f formModel) focusExtent(lines []string) (start, end int) {
	for i, line := range lines {
		if strings.HasPrefix(line, "> ") {
			start = i
			end = i + 1
			for end < len(lines) && strings.HasPrefix(lines[end], formErrorPrefix) {
				end++
			}
			return start, end
		}
	}
	return 0, 1
}

// formMaxWidth caps the form's popup, since its fields align on formNoteColumn.
const formMaxWidth = boxMax

// View renders the current step in a centered popup box, flat on a terminal too
// narrow for one; either way the body scrolls rather than clips.
func (f formModel) View(height, cols int, color bool) string {
	body := clipLines(f.lines(popupBodyWidth(cols, formMaxWidth)), popupBodyHeight(height), f.scroll)
	return strings.Join(popupLines(f.title(), body, height, cols, formMaxWidth, color), "\n")
}

// formNoteColumn is where field annotations begin; a wider value pushes its note right.
const formNoteColumn = 46

// fieldLine renders one field row: cursor, label, value and annotation.
// preview.PadCells skips the escapes a focused input's cursor emits.
func (f formModel) fieldLine(field formField, label, value, note string) string {
	cursor := "  "
	if f.focus == field {
		cursor = "> "
	}
	line := fmt.Sprintf("%s%-9s %s", cursor, label, value)
	if note == "" {
		return line
	}
	return preview.PadCells(line, formNoteColumn) + " " + note
}

// pickerNameMax caps the name column so a long path cannot push notes out of the box.
const pickerNameMax = 28

// pickerNote names the repos a workspace spans and its primary. It skips the
// setup count, which would read every repo's config to draw a row.
func pickerNote(w task.WorkspaceEntry) string {
	if len(w.Repos) == 0 {
		return ""
	}
	note := fmt.Sprintf("%d repo%s", len(w.Repos), render.Plural(len(w.Repos)))
	if w.Primary != "" {
		note += " - primary " + w.Primary
	}
	return note
}

// branchNote marks a derived Branch and, when focused, how to take it over.
func (f formModel) branchNote() string {
	if f.branchLocked {
		return ""
	}
	if f.focus == fieldBranch {
		return "derived   space to use an existing branch"
	}
	return "derived"
}

// setupNote counts the shell commands enter is about to run.
func (f formModel) setupNote() string {
	if f.summary.repos == 0 {
		return ""
	}
	return fmt.Sprintf("%d repo%s - %d command%s",
		f.summary.repos, render.Plural(f.summary.repos), f.summary.commands, render.Plural(f.summary.commands))
}

// formErrorPrefix marks a reason under its field, and is how focusExtent finds one.
const formErrorPrefix = "    x "

// errorLines is field's validation errors, each wrapped under formErrorPrefix.
func (f formModel) errorLines(field formField, width int) []string {
	var msgs []string
	for _, e := range f.errs {
		if e.Field == field {
			msgs = append(msgs, e.Message)
		}
	}
	return reasonLines(msgs, width)
}

// reasonLines wraps each message under formErrorPrefix at width cells.
func reasonLines(msgs []string, width int) []string {
	var out []string
	for _, msg := range msgs {
		out = append(out, wrapPlain(formErrorPrefix, msg, width)...)
	}
	return out
}

// discoveryLines explains, like a validation error, why the picker lacks a repo.
func (f formModel) discoveryLines(width int) []string {
	msgs := make([]string, len(f.discoveryErrs))
	for i, err := range f.discoveryErrs {
		msgs[i] = err.Error()
	}
	return reasonLines(msgs, width)
}

// workspaceValue is the committed workspace, or a dash when config offers none.
func (f formModel) workspaceValue() string {
	if f.workspace == "" {
		return "-"
	}
	return f.workspace
}

func (f formModel) agentValue() string {
	if len(f.agents) == 0 {
		return "-"
	}
	return f.agents[f.agentIdx]
}

// setupValue says whether enter runs or skips the setup commands setupNote counted.
func (f formModel) setupValue() string {
	if f.setup {
		return "run"
	}
	return "skip"
}

// noTaskSourcesMessageFmt explains why n opened nothing. Its verbs take the
// resolved config file and the binding's key text.
const noTaskSourcesMessageFmt = "no repos declared and none discovered; add a [[repo]] entry or set scan_roots in %s, then press %s again"

// formReadyMsg carries the new task form, built off the update loop since
// discovery and branch listing touch the filesystem. sources is false when
// there is nothing to build a task from.
type formReadyMsg struct {
	form     formModel
	branches []string
	sources  bool
}

// baseBranchesMsg carries one workspace's local branches for Base completion;
// a listing for a workspace no longer picked is dropped.
type baseBranchesMsg struct {
	workspace string
	branches  []string
}

// handleNew starts building the new task form in the background, so a slow scan
// delays only the form. A second n mid-build is ignored; an n during R's rescan waits.
func (m *Model) handleNew() tea.Cmd {
	if m.rescanning {
		m.newQueued = true
		m.message = "rescanning repos, the new task form opens when it finishes"
		return nil
	}
	if m.formLoading {
		return nil
	}
	m.formLoading = true
	m.message = ""
	return newFormCmd(m.deps)
}

// newFormCmd builds the form and Base completion off the update loop, with a
// fresh rng so consecutive presses never pre-fill the same slug.
func newFormCmd(deps Deps) tea.Cmd {
	return func() tea.Msg {
		if !hasTaskSources(deps.Task) {
			return formReadyMsg{}
		}
		d := formDeps(deps)
		f := newFormModel(d, autoname.NewGenerator(d.Now))
		return formReadyMsg{form: f, branches: baseBranchesFor(deps, f.workspaceValue()), sources: true}
	}
}

// formDeps fills in a clock for a Model built without one.
func formDeps(deps Deps) task.Deps {
	d := deps.Task
	if d.Now == nil {
		d.Now = time.Now
	}
	return d
}

// applyFormReady opens the built form, or explains why n did nothing. A screen
// the user has since moved to keeps the screen.
func (m Model) applyFormReady(msg formReadyMsg) (tea.Model, tea.Cmd) {
	m.formLoading = false
	if !msg.sources {
		m.message = fmt.Sprintf(noTaskSourcesMessageFmt,
			m.deps.Task.Paths.Config, m.keys.New.Help().Key)
		return m, nil
	}
	if m.screen != screenDashboard {
		return m, nil
	}
	m.form = msg.form
	m.form.base.SetSuggestions(msg.branches)
	m.screen = screenForm
	return m, nil
}

// baseBranchesCmd lists Base's completion branches off the update loop.
func baseBranchesCmd(deps Deps, workspace string) tea.Cmd {
	return func() tea.Msg {
		return baseBranchesMsg{workspace: workspace, branches: baseBranchesFor(deps, workspace)}
	}
}

// baseBranchesFor lists the workspace's primary repo's local branches, or nothing
// on failure: completion is only a convenience.
func baseBranchesFor(deps Deps, workspace string) []string {
	path, ok := primaryRepoPath(deps.Task, workspace)
	if !ok || deps.Task.Runner == nil {
		return nil
	}
	branches, err := git.LocalBranches(context.Background(), deps.Task.Runner, path)
	if err != nil {
		return nil
	}
	return branches
}

// applyBaseBranches installs a listing unless another workspace was picked since.
func (m *Model) applyBaseBranches(msg baseBranchesMsg) {
	if m.screen == screenForm && m.form.workspaceValue() == msg.workspace {
		m.form.base.SetSuggestions(msg.branches)
	}
}

// primaryRepoPath resolves a Workspace value to the repo Base completion reads,
// through task.ResolveWorkspace.
func primaryRepoPath(d task.Deps, workspace string) (string, bool) {
	if d.Cfg == nil {
		return "", false
	}
	repos, primary, err := task.ResolveWorkspace(d, workspace)
	if err != nil {
		return "", false
	}
	for _, r := range repos {
		if r.Name == primary {
			return r.Path, true
		}
	}
	return "", false
}

// handleFormKey forwards a key to the form, refreshing Base completion on a
// workspace change. Scrolling is pgup/pgdown since textinput binds ctrl-u/ctrl-d.
func (m Model) handleFormKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	height := popupBodyHeight(m.modalHeight())
	width := popupBodyWidth(m.termCols, formMaxWidth)
	switch msg.Type {
	case tea.KeyPgDown, tea.KeyPgUp:
		scrollPage(&m.form.scroll, msg.Type == tea.KeyPgDown, len(m.form.lines(width)), height)
		return m, nil
	}

	beforeWorkspace := m.form.workspaceValue()
	var cmd tea.Cmd
	m.form, cmd = m.form.Update(msg)
	var branches tea.Cmd
	if m.form.workspaceValue() != beforeWorkspace {
		branches = baseBranchesCmd(m.deps, m.form.workspaceValue())
	}
	// Keep the focused field (or picker cursor) and its errors in view after any
	// edit that shifts them.
	formLines := m.form.lines(width)
	start, end := m.form.focusExtent(formLines)
	ensureRangeVisible(&m.form.scroll, start, end, len(formLines), height)
	if m.form.canceled {
		m.screen = screenDashboard
		m.form = formModel{}
		return m, nil
	}
	if m.form.submitted {
		return m.startCreate()
	}
	return m, tea.Batch(cmd, branches)
}

// hasTaskSources reports whether any repo is configured or discoverable.
// Discovery errors are ignored: a collision still proves a source exists.
func hasTaskSources(d task.Deps) bool {
	if d.Cfg == nil {
		return false
	}
	if len(d.Cfg.Repos) > 0 {
		return true
	}
	found, _ := task.Discovered(d)
	return len(found) > 0
}
