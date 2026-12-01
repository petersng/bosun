package tui

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/key"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/petersng/bosun/internal/command"
	"github.com/petersng/bosun/internal/preview"
	"github.com/petersng/bosun/internal/render"
	"github.com/petersng/bosun/internal/task"
	"github.com/petersng/bosun/internal/xexec"
)

// noGitRunner is the reason a repo shows when there is no git runner to read it.
const noGitRunner = "no git runner configured"

// diffTextMsg carries the diff text fetched for enter. err means the repo
// could not be read, never "no changes".
type diffTextMsg struct {
	text string
	err  error
}

// diffSummaryMsg carries one gather of every repo's diff summary. seq drops
// a gather whose screen has since closed or moved to another task.
type diffSummaryMsg struct {
	seq   int
	repos []diffRepoSummary
}

// diffPagerDoneMsg carries the result of handing the terminal to $PAGER.
type diffPagerDoneMsg struct{ err error }

// diffRepoSummary is one repo's file and line counts against the task's
// base. A repo with Err set must never render its zeroes as "clean".
type diffRepoSummary struct {
	Name                  string
	Files                 int
	Insertions, Deletions int
	Err                   string
}

// diffSummaryModel is the per-repo diff summary shown before anything opens
// in $PAGER. loading holds until the gather returns off the update loop.
type diffSummaryModel struct {
	slug     string
	seq      int
	loading  bool
	repos    []diffRepoSummary
	cycle    int
	statOnly bool
	scroll   int
}

// openDiff points the diff screen at t and starts its gather, for d on the
// dashboard and on the blocked remove confirmation alike.
func (m *Model) openDiff(t task.Task) tea.Cmd {
	if m.screen == screenDiff && m.diff.loading && m.diff.slug == t.Slug {
		return nil // a gather for this task is already in flight
	}
	m.diffSeq++
	m.diff = diffSummaryModel{slug: t.Slug, seq: m.diffSeq, loading: true}
	m.diffFallback = nil
	m.screen = screenDiff
	m.message = ""
	return diffSummaryCmd(m.deps.Task.Runner, m.diffSeq, t)
}

// diffGatherTimeout bounds one gather, so a git that never returns cannot
// hold the tab expansion's in-flight guard forever.
const diffGatherTimeout = 30 * time.Second

// diffSummaryCmd gathers every repo's summary off the update loop.
func diffSummaryCmd(runner xexec.Runner, seq int, t task.Task) tea.Cmd {
	return func() tea.Msg { return diffSummaryMsg{seq: seq, repos: diffSummaries(runner, t)} }
}

// diffSummaries summarizes each of t's repos against its base through the
// same command.DiffStats the pager and `bosun diff` use, so the counts always
// match the diff offered. The diff screen and the tab expansion both read it.
func diffSummaries(runner xexec.Runner, t task.Task) []diffRepoSummary {
	if t.File == nil {
		return nil
	}
	out := make([]diffRepoSummary, len(t.File.Repos))
	for i, r := range t.File.Repos {
		out[i].Name = r.Name
	}
	if runner == nil {
		for i := range out {
			out[i].Err = noGitRunner
		}
		return out
	}
	ctx, cancel := context.WithTimeout(context.Background(), diffGatherTimeout)
	defer cancel()
	for i, c := range command.DiffStats(ctx, runner, t.File.Repos, t.File.Base) {
		if c.Err != nil {
			out[i].Err = c.Err.Error()
			continue
		}
		out[i].Files, out[i].Insertions, out[i].Deletions = c.Files, c.Insertions, c.Deletions
	}
	return out
}

// lineCounts is how every summary spells lines added and deleted.
func lineCounts(insertions, deletions int) string {
	return fmt.Sprintf("+%d -%d", insertions, deletions)
}

// applyDiffSummary installs a gather's result, unless the screen has since
// moved on to another task's summary.
func (m *Model) applyDiffSummary(msg diffSummaryMsg) {
	if msg.seq != m.diff.seq {
		return
	}
	m.diff.repos = msg.repos
	m.diff.loading = false
}

// lines builds the diff screen's unclipped content: a totals header, one
// line per repo, then the key footer.
func (d diffSummaryModel) lines(keys keyMap) []string {
	var totalFiles, totalIns, totalDel, unreadable int
	for _, r := range d.repos {
		if r.Err != "" {
			unreadable++
			continue
		}
		totalFiles += r.Files
		totalIns += r.Insertions
		totalDel += r.Deletions
	}

	unreadableNote := fmt.Sprintf("? %d repo%s could not be read", unreadable, render.Plural(unreadable))
	var lines []string
	switch {
	case d.loading:
		lines = append(lines, d.slug+" -- reading diffs")
	case unreadable > 0 && totalFiles == 0:
		// Never "no changes" when no repo could be read.
		lines = append(lines, d.slug+" -- "+unreadableNote)
	case totalFiles == 0:
		lines = append(lines, d.slug+" -- no changes")
	default:
		header := fmt.Sprintf("%s -- %d file%s - %s", d.slug, totalFiles, render.Plural(totalFiles), lineCounts(totalIns, totalDel))
		if unreadable > 0 {
			header += "   " + unreadableNote
		}
		lines = append(lines, header)
	}

	for i, r := range d.repos {
		cursor := "  "
		if i == d.cycle {
			cursor = "> "
		}
		switch {
		case r.Err != "":
			lines = append(lines, cursor+render.Cell(r.Name, colRepo)+"   ? "+r.Err)
		case r.Files == 0:
			lines = append(lines, cursor+render.Cell(r.Name, colRepo)+"   clean")
		default:
			lines = append(lines, fmt.Sprintf("%s%s   %d file%s   %s",
				cursor, render.Cell(r.Name, colRepo), r.Files, render.Plural(r.Files), lineCounts(r.Insertions, r.Deletions)))
		}
	}
	lines = append(lines, modalRule)
	lines = append(lines, hints(hint(keys.DiffKeys.Open), hint(keys.DiffKeys.NextRepo),
		hint(keys.DiffKeys.StatOnly), hintAs(keys.Esc, "close")))
	return lines
}

// handleDiff opens the diff summary for the selected task.
func (m *Model) handleDiff() tea.Cmd {
	t, ok := m.selectedTask()
	if !ok {
		return nil
	}
	if allow, reason := task.Allow(task.ActionDiff, t); !allow {
		m.message = reason
		return nil
	}
	return m.openDiff(t)
}

// handleDiffKey handles a key on the diff summary screen. enter fetches the
// cycled repo's diff for $PAGER, or the inline fallback.
func (m Model) handleDiffKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch {
	case msg.Type == tea.KeyEsc:
		m.screen = screenDashboard
		m.diff = diffSummaryModel{}
		m.diffFallback = nil
	case key.Matches(msg, m.keys.PreviewKeys.ScrollUp, m.keys.PreviewKeys.ScrollDown):
		scrollPage(&m.diff.scroll, key.Matches(msg, m.keys.PreviewKeys.ScrollDown), len(m.diffScreenLines()), m.modalHeight())
	case key.Matches(msg, m.keys.DiffKeys.StatOnly):
		m.diff.statOnly = !m.diff.statOnly
		m.diffFallback = nil
	case key.Matches(msg, m.keys.DiffKeys.NextRepo):
		if n := len(m.diff.repos); n > 0 {
			m.diff.cycle = (m.diff.cycle + 1) % n
		}
	case key.Matches(msg, m.keys.DiffKeys.Open):
		t, ok := m.taskBySlug(m.diff.slug)
		if !ok || t.File == nil || m.diff.cycle < 0 || m.diff.cycle >= len(t.File.Repos) {
			return m, nil
		}
		m.diffFallback = nil
		return m, m.fetchDiffTextCmd(t.File.Repos[m.diff.cycle], t.File.Base, m.diff.statOnly)
	}
	return m, nil
}

// fetchDiffTextCmd reads the cycled repo's full diff, or its stat with
// statOnly, carrying a failure as diffTextMsg.err rather than an empty diff.
func (m Model) fetchDiffTextCmd(repo task.RepoRef, base string, statOnly bool) tea.Cmd {
	runner := m.deps.Task.Runner
	return func() tea.Msg {
		if runner == nil {
			return diffTextMsg{}
		}
		text, err := command.RepoDiffText(context.Background(), runner, repo, base, statOnly)
		if err != nil {
			return diffTextMsg{err: fmt.Errorf("%s: %w", repo.Name, err)}
		}
		return diffTextMsg{text: text}
	}
}

// handleDiffText shows diffNote inline for a failed or empty diff, and
// otherwise hands the text to pagerCmd.
func (m Model) handleDiffText(msg diffTextMsg) (tea.Model, tea.Cmd) {
	if note := diffNote(msg.text, msg.err); note != "" {
		m.diffFallback = []string{note}
		return m, nil
	}
	cmd, fallback := pagerCmd(msg.text, os.Getenv, m.deps.Task.LookPath, func(err error) tea.Msg { return diffPagerDoneMsg{err: err} })
	m.diffFallback = fallback
	return m, cmd
}

// diffNote says why a fetched diff has nothing to page (a failed read or an
// empty diff), or "" when text is worth paging.
func diffNote(text string, err error) string {
	switch {
	case err != nil:
		return fmt.Sprintf("could not read diff: %v", err)
	case strings.TrimSpace(text) == "":
		return "no changes"
	}
	return ""
}

// exitNote reports a pager or editor that exited with err.
func exitNote(what string, err error) string {
	return fmt.Sprintf("%s exited with an error: %v", what, err)
}

// pagerCmd returns the command that pages text, or with no pager found, a nil
// command and inline fallback lines. Fallback lines keep only SGR, since raw
// file content would otherwise reach the screen as control bytes. A nil
// lookPath means exec.LookPath.
func pagerCmd(text string, getenv func(string) string, lookPath func(string) (string, error), done func(error) tea.Msg) (tea.Cmd, []string) {
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	pager := command.ChoosePager(getenv, lookPath)
	if len(pager.Argv) == 0 {
		lines := []string{"no $PAGER and no less on PATH; showing the diff below", ""}
		for _, line := range strings.Split(strings.TrimRight(text, "\n"), "\n") {
			lines = append(lines, preview.KeepSGR(line))
		}
		return nil, lines
	}
	header := fmt.Sprintf("bosun: viewing diff in %s\n\n", pager.Display)
	return tea.ExecProcess(command.PagerCommand(context.Background(), pager, header+text, getenv), done), nil
}

// diffScreenLines is the summary plus any inline fallback diff below a rule,
// so scrolling and the view agree on the total.
func (m Model) diffScreenLines() []string {
	lines := m.diff.lines(m.keys)
	if len(m.diffFallback) > 0 {
		lines = append(lines, "", modalRule)
		lines = append(lines, m.diffFallback...)
	}
	return lines
}
