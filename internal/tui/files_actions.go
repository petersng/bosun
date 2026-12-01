package tui

import (
	"context"
	"errors"
	"io/fs"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/charmbracelet/bubbles/key"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/petersng/bosun/internal/config"
	"github.com/petersng/bosun/internal/git"
	"github.com/petersng/bosun/internal/preview"
	"github.com/petersng/bosun/internal/task"
)

// inlineTab replaces tabs in inline diff rows: the crop counts a tab as no
// width, but the terminal jumps to the next tab stop.
const inlineTab = "    "

// filesDiffMsg carries the diff enter read for the file under the cursor.
// err means git could not read it, never an empty diff.
type filesDiffMsg struct {
	text string
	err  error
}

// filesExecDoneMsg says the pager or editor named what exited, with its error.
type filesExecDoneMsg struct {
	what string
	err  error
}

// execDone is the tea.ExecProcess callback for the program named what.
func execDone(what string) func(error) tea.Msg {
	return func(err error) tea.Msg { return filesExecDoneMsg{what: what, err: err} }
}

// cursorFile finds the file under the cursor and the repo holding it, false
// when the cursor is on no file.
func (m filesModel) cursorFile() (task.RepoRef, git.FileChange, bool) {
	c := m.cursor
	if c.repo >= len(m.repos) || c.repo >= len(m.task.File.Repos) {
		return task.RepoRef{}, git.FileChange{}, false
	}
	files := m.repos[c.repo].files.In(c.bucket)
	i := slices.IndexFunc(files, func(f git.FileChange) bool { return f.Path == c.path })
	if i < 0 {
		return task.RepoRef{}, git.FileChange{}, false
	}
	return m.task.File.Repos[c.repo], files[i], true
}

// diffCmd reads the cursor file's diff against the task's base off the update
// loop, nil when the cursor is on no file.
func (m filesModel) diffCmd() tea.Cmd {
	repo, f, ok := m.cursorFile()
	if !ok {
		return nil
	}
	runner, base, bucket := m.deps.Task.Runner, m.task.File.Base, m.cursor.bucket
	return func() tea.Msg {
		if runner == nil {
			return filesDiffMsg{err: errors.New(noGitRunner)}
		}
		out, err := git.FileDiff(context.Background(), runner, repo.Worktree, base, bucket, f)
		return filesDiffMsg{text: string(out), err: err}
	}
}

// showDiff hands a read diff to the pager, which takes the popup until it
// exits, or shows it inline when there is no pager. A failure or an empty
// diff only sets the message.
func (m filesModel) showDiff(msg filesDiffMsg) (tea.Model, tea.Cmd) {
	if m.message = diffNote(msg.text, msg.err); m.message != "" {
		return m, nil
	}
	cmd, lines := pagerCmd(msg.text, m.getenv, m.deps.Task.LookPath, execDone("pager"))
	m.inline, m.inlineScroll = lines, 0
	return m, cmd
}

// scrollInline moves the inline diff with the list's movement keys.
func (m *filesModel) scrollInline(msg tea.KeyMsg) {
	n, rows := len(m.inline), m.bodyRows()
	switch {
	case key.Matches(msg, m.keys.Up):
		adjustScroll(&m.inlineScroll, -1, n, rows)
	case key.Matches(msg, m.keys.Down):
		adjustScroll(&m.inlineScroll, 1, n, rows)
	case key.Matches(msg, m.keys.Top):
		m.inlineScroll = 0
	case key.Matches(msg, m.keys.Bottom):
		adjustScroll(&m.inlineScroll, n, n, rows)
	case key.Matches(msg, m.keys.PageUp):
		scrollPage(&m.inlineScroll, false, n, rows)
	case key.Matches(msg, m.keys.PageDown):
		scrollPage(&m.inlineScroll, true, n, rows)
	}
}

// inlineRows is the inline diff's rows in view, each cropped to the width.
func (m filesModel) inlineRows() []string {
	visible := clipLines(m.inline, m.bodyRows(), m.inlineScroll)
	rows := make([]string, len(visible))
	for i, line := range visible {
		rows[i] = preview.CropANSI(strings.ReplaceAll(line, "\t", inlineTab), m.cols)
	}
	return rows
}

// edit opens the file under the cursor in the editor, which takes the popup
// until it exits, or sets the message saying why it cannot.
func (m *filesModel) edit() tea.Cmd {
	run, refusal := m.editorCommand()
	m.message = refusal
	if run == nil {
		return nil
	}
	return tea.ExecProcess(run, execDone("editor"))
}

// editorCommand runs the editor via sh -c with the file's path as "$1", so an
// editor with arguments works like $PAGER. A file missing from the worktree is
// refused, since the editor would open an empty buffer.
func (m filesModel) editorCommand() (run *exec.Cmd, refusal string) {
	repo, f, ok := m.cursorFile()
	if !ok {
		return nil, ""
	}
	path := filepath.Join(repo.Worktree, f.Path)
	if _, err := m.stat(path); errors.Is(err, fs.ErrNotExist) {
		return nil, f.Path + " was deleted, nothing to edit"
	}
	script := editorFor(m.deps, m.getenv) + ` "$1"`
	return exec.Command("sh", "-c", script, "sh", path), ""
}

// editorFor is the editor config key, then $VISUAL, $EDITOR, then vi. A blank
// one is skipped, since sh would run the file itself.
func editorFor(deps Deps, getenv func(string) string) string {
	editor := configured(deps.Task.Cfg, func(c *config.Config) string { return c.Editor })
	for _, e := range []string{editor, getenv("VISUAL"), getenv("EDITOR")} {
		if e = strings.TrimSpace(e); e != "" {
			return e
		}
	}
	return "vi"
}
