package render

import (
	"strings"

	"github.com/petersng/bosun/internal/autoname"
	"github.com/petersng/bosun/internal/git"
	"github.com/petersng/bosun/internal/preview"
	"github.com/petersng/bosun/internal/task"
)

// unknownGit is the GIT cell for a task whose git state is not known.
const unknownGit = "?"

// Row is every cell of one task row plus its flags. Both `ls` and the
// dashboard render from it, so they cannot disagree on a cell.
type Row struct {
	Workspace string
	Worktree  string
	Branch    string
	Label     string
	Agent     string
	Prompt    string
	Stale     bool

	// Git is the GIT cell when preset ("?" for unread git, or a header);
	// otherwise gitCell formats gitStatus, only for a surface that shows GIT.
	Git       string
	gitStatus git.Status

	// PR is the dashboard-only PR cell from PRCell. It may carry color and a
	// link, so Line pads it by shown cells rather than through Cell.
	PR string

	// SetupFailed names the repo whose setup failed, or "". In `ls` the "!"
	// marker is the only place it shows.
	SetupFailed string

	// Attention is the dashboard's own reason to mark the row: unresolved
	// config or an unanswered bell.
	Attention bool
}

// HeaderRow names every column, laid out through the same Line as the rows.
var HeaderRow = Row{
	Workspace: "WORKSPACE", Worktree: "WORKTREE", Branch: "BRANCH",
	Agent: "AGENT", Label: "STATUS", Git: "GIT", PR: "PR", Prompt: "PROMPT",
}

// RowFor maps t to its row. STATUS precedence: broken/orphan, then stale,
// then the ordinary status. WORKTREE is the name, else the slug minus its
// workspace prefix. A shell orphan's BRANCH says "shell" to tell it apart.
func RowFor(t task.Task) Row {
	f := t.File
	if f == nil {
		f = &task.File{} // broken and orphan rows have no task.json to read
	}
	r := Row{
		Workspace:   orDash(f.Workspace),
		Worktree:    task.DisplayName(f, autoname.TrimWorkspace(t.Slug, f.Workspace)),
		Branch:      orDash(f.Branch),
		Agent:       orDash(f.Agent),
		Prompt:      orDash(f.Prompt),
		SetupFailed: SetupFailedRepo(t),
		gitStatus:   t.Git,
	}
	if gitUnread(t) {
		r.Git = unknownGit
	}
	switch {
	case t.Status == task.StatusBroken, t.Status == task.StatusOrphan:
		r.Label, r.Git = string(t.Status), unknownGit
		if t.Status == task.StatusOrphan {
			if _, ok := task.ShellSlug(t.Session); ok {
				r.Branch = "shell"
			}
		}
	case t.Prunable:
		r.Label, r.Stale = "stale", true
	default:
		r.Label = statusText(t)
	}
	return r
}

// Flagged reports whether the row opens with the "!" marker.
func (r Row) Flagged() bool {
	return r.SetupFailed != "" || r.Attention
}

// Widths sizes one surface's columns; a zero width leaves a column out.
type Widths struct {
	Marker, Workspace, Worktree, Branch, Agent, Status, Git, PR, Prompt int
}

// Fixed is the width of every shown column left of PROMPT, each followed by a space.
func (w Widths) Fixed() int {
	fixed := 0
	for _, n := range []int{w.Marker, w.Workspace, w.Worktree, w.Branch, w.Agent, w.Status, w.Git, w.PR} {
		if n > 0 {
			fixed += n + 1
		}
	}
	return fixed
}

// Line lays r out in w's columns, building only the cells w shows. The marker
// and STATUS (in p) are painted after padding, with color on only, so escapes
// never count toward a width.
func (r Row) Line(w Widths, p Paint, color bool) string {
	columns := [...]struct {
		width int
		cell  func(width int) string
	}{
		{w.Marker, func(n int) string { return r.marker(n, color) }},
		{w.Workspace, func(n int) string { return Cell(r.Workspace, n) }},
		{w.Worktree, func(n int) string { return Cell(r.Worktree, n) }},
		{w.Branch, func(n int) string { return Cell(r.Branch, n) }},
		{w.Agent, func(n int) string { return Cell(r.Agent, n) }},
		{w.Status, func(n int) string { return r.status(n, p, color) }},
		{w.Git, func(n int) string { return Cell(r.gitCell(), n) }},
		{w.PR, func(n int) string { return preview.PadCells(r.PR, n) }},
		{w.Prompt, func(n int) string { return Truncate(r.Prompt, n) }},
	}
	cells := make([]string, 0, len(columns))
	for _, c := range columns {
		if c.width > 0 {
			cells = append(cells, c.cell(c.width))
		}
	}
	return strings.Join(cells, " ")
}

// gitCell is the GIT cell: Git when preset, else gitStatus's summary.
func (r Row) gitCell() string {
	if r.Git != "" {
		return r.Git
	}
	return GitSummary(r.gitStatus)
}

// status is the STATUS cell width wide, painted with p when color is on.
func (r Row) status(width int, p Paint, color bool) string {
	status := Cell(r.Label, width)
	if color {
		status = p.Render(status)
	}
	return status
}

// marker is the marker cell width wide: "!" when r is flagged, red with color on.
func (r Row) marker(width int, color bool) string {
	if !r.Flagged() {
		return Cell("", width)
	}
	marker := Cell("!", width)
	if color {
		marker = markerPaint.Render(marker)
	}
	return marker
}

// SetupFailedRepo names the repo whose setup failed for t, or "".
func SetupFailedRepo(t task.Task) string {
	if t.File == nil {
		return ""
	}
	return t.File.SetupFailedRepo()
}

// gitUnread reports whether t has no file or a repo Gather could not read.
func gitUnread(t task.Task) bool {
	return t.File == nil || t.HasRepoError()
}

// RepoError is "<repo>: <reason>" for the first unread repo, or "".
func RepoError(states []task.RepoState) string {
	for _, s := range states {
		if s.Err != nil {
			return s.Name + ": " + s.Err.Error()
		}
	}
	return ""
}

// StatusOrder lists every status from most to least in need of attention, for
// the dashboard's header counts and `ls --sort status`.
var StatusOrder = []task.Status{
	task.StatusWaiting, task.StatusSetup, task.StatusInterrupted,
	task.StatusRunning, task.StatusIdle, task.StatusStopped,
	task.StatusExited, task.StatusBroken, task.StatusOrphan,
}

var statusRank = func() map[task.Status]int {
	m := make(map[task.Status]int, len(StatusOrder))
	for i, s := range StatusOrder {
		m[s] = i
	}
	return m
}()

// StatusRank is s's position in StatusOrder; an unlisted status sorts last.
func StatusRank(s task.Status) int {
	if i, ok := statusRank[s]; ok {
		return i
	}
	return len(StatusOrder)
}
