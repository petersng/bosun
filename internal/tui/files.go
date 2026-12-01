package tui

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/key"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/petersng/bosun/internal/config"
	"github.com/petersng/bosun/internal/git"
	"github.com/petersng/bosun/internal/keymap"
	"github.com/petersng/bosun/internal/render"
	"github.com/petersng/bosun/internal/task"
	"github.com/petersng/bosun/internal/xexec"
)

// Files runs the files popup for t as a program of its own, for `bosun files`.
func Files(deps Deps, t task.Task) error {
	_, err := tea.NewProgram(newFilesModel(deps, t), tea.WithAltScreen()).Run()
	return err
}

// filesChromeRows is every row but the body: the title rule, the thin rule,
// and the key menu.
const filesChromeRows = 3

// codeStyles colors each of git's status letters, painted only on the
// letter; a letter missing here shows plain.
var codeStyles = map[byte]lipgloss.Style{
	'A': render.Palette.Green, '?': render.Palette.Green,
	'D': render.Palette.Red,
	'M': render.Palette.Yellow, 'T': render.Palette.Yellow,
	'R': render.Palette.Cyan, 'C': render.Palette.Cyan,
	'U': render.Palette.Red.Bold(true),
}

// filesRepo is one repo's read: its files, or why git could not read them.
type filesRepo struct {
	name  string
	files git.WorktreeFiles
	err   string
}

// filesReadMsg carries one read of every repo. seq drops a read that a newer
// one has overtaken.
type filesReadMsg struct {
	seq   int
	repos []filesRepo
}

// filesTickMsg rereads on the git interval, since the agent keeps changing files.
type filesTickMsg struct{}

// fileRef is one selectable row's identity, stable across rereads.
type fileRef struct {
	repo   int
	bucket git.Bucket
	path   string
}

// key sorts refs in display order for nearestKey.
func (r fileRef) key() string { return fmt.Sprintf("%04d\x00%d\x00%s", r.repo, r.bucket, r.path) }

// filesKeyMap is the popup's keybindings from the files key table. Back is
// close plus esc, leaving an inline diff the way it leaves a pager. tmux answers
// the tool keys first, so tools only names them for the menu.
type filesKeyMap struct {
	Up, Down               key.Binding
	Top, Bottom            key.Binding
	PageUp, PageDown       key.Binding
	NextBucket, PrevBucket key.Binding
	Diff, Edit             key.Binding
	Refresh                key.Binding
	Back, Close            key.Binding
	move                   string
	tools                  []key.Help
}

// newFilesKeyMap builds the popup's keys from cfg's files key table, naming the
// terminal and lazygit keys in the menu when set.
func newFilesKeyMap(cfg *config.Config) filesKeyMap {
	b := cfg.Bindings
	var tools []key.Help
	for _, tool := range []key.Help{
		{Key: cfg.TerminalKey.Join("/"), Desc: "shell"},
		{Key: cfg.LazygitKey.Join("/"), Desc: "lazygit"},
	} {
		if tool.Key != "" {
			tools = append(tools, tool)
		}
	}
	closeKeys := b.Keys(keymap.ScreenFiles, keymap.Close)
	return filesKeyMap{
		Up:         bindingFor(b, keymap.ScreenFiles, keymap.Up),
		Down:       bindingFor(b, keymap.ScreenFiles, keymap.Down),
		Top:        bindingFor(b, keymap.ScreenFiles, keymap.Top),
		Bottom:     bindingFor(b, keymap.ScreenFiles, keymap.Bottom),
		PageUp:     bindingFor(b, keymap.ScreenFiles, keymap.PageUp),
		PageDown:   bindingFor(b, keymap.ScreenFiles, keymap.PageDown),
		NextBucket: bindingFor(b, keymap.ScreenFiles, keymap.NextBucket),
		PrevBucket: bindingFor(b, keymap.ScreenFiles, keymap.PrevBucket),
		Diff:       bindingFor(b, keymap.ScreenFiles, keymap.Diff),
		Edit:       bindingFor(b, keymap.ScreenFiles, keymap.Edit),
		Refresh:    bindingFor(b, keymap.ScreenFiles, keymap.Refresh),
		Back:       key.NewBinding(key.WithKeys(slices.Concat(closeKeys, []string{esc})...), key.WithHelp(esc, "back")),
		Close:      key.NewBinding(key.WithKeys(slices.Concat(closeKeys, []string{esc, ctrlC})...), key.WithHelp(esc, "close")),
		move:       moveHint(b, keymap.ScreenFiles, "↑↓"),
		tools:      tools,
	}
}

// menu lists the key menu's entries in priority order, ahead of Close, which
// fitMenu always keeps last. An action with no key is left out.
func (k filesKeyMap) menu() []key.Help {
	var helps []key.Help
	for _, b := range []key.Binding{k.Diff, k.Edit} {
		if b.Enabled() {
			helps = append(helps, b.Help())
		}
	}
	helps = append(helps, k.moveHelp("move")...)
	for _, b := range []key.Binding{k.NextBucket, k.Refresh} {
		if b.Enabled() {
			helps = append(helps, b.Help())
		}
	}
	return append(helps, k.tools...)
}

// moveHelp is the menu entry for the movement keys under desc, or none when
// neither up nor down has a key.
func (k filesKeyMap) moveHelp(desc string) []key.Help {
	if k.move == "" {
		return nil
	}
	return []key.Help{{Key: k.move, Desc: desc}}
}

// filesModel is the files popup: every changed file of a task's repos by bucket.
// reads keeps the tick from overtaking a slow read, message takes the menu row
// until the next key, and inline is a diff shown in the list's place with no pager.
type filesModel struct {
	deps         Deps
	task         task.Task
	keys         filesKeyMap
	getenv       func(string) string
	stat         func(string) (fs.FileInfo, error)
	reads        gather
	loaded       bool
	repos        []filesRepo
	cursor       fileRef
	scroll       int
	message      string
	inline       []string
	inlineScroll int
	rows, cols   int
	color        bool
	spinnerFrame int
}

// newFilesModel builds the popup for t, with keys from deps' config or the
// defaults and the process's environment and filesystem for pager and editor.
func newFilesModel(deps Deps, t task.Task) filesModel {
	cfg := deps.Task.Cfg
	if cfg == nil {
		cfg = &configDefaults
	}
	return filesModel{deps: deps, task: t, keys: newFilesKeyMap(cfg), getenv: os.Getenv, stat: os.Stat, reads: gather{inFlight: true}, color: !deps.NoColor}
}

// filesReadCmd reads every repo of t off the update loop, one git.Files each.
func filesReadCmd(runner xexec.Runner, seq int, t task.Task) tea.Cmd {
	return func() tea.Msg {
		repos := make([]filesRepo, len(t.File.Repos))
		for i, r := range t.File.Repos {
			repos[i] = readRepoFiles(runner, r, t.File.Base)
		}
		return filesReadMsg{seq: seq, repos: repos}
	}
}

// readRepoFiles reads one repo's files against base, or why it could not.
// Each bucket is sorted by path, since porcelain lists untracked files after
// tracked ones and fileRef.key needs display order to be path order.
func readRepoFiles(runner xexec.Runner, r task.RepoRef, base string) filesRepo {
	if runner == nil {
		return filesRepo{name: r.Name, err: noGitRunner}
	}
	files, err := git.Files(context.Background(), runner, r.Worktree, base)
	if err != nil {
		return filesRepo{name: r.Name, err: err.Error()}
	}
	for _, b := range git.Buckets {
		slices.SortFunc(files.In(b), func(x, y git.FileChange) int { return strings.Compare(x.Path, y.Path) })
	}
	return filesRepo{name: r.Name, files: files}
}

// filesTickCmd schedules the next reread after d.
func filesTickCmd(d time.Duration) tea.Cmd {
	return tea.Tick(d, func(time.Time) tea.Msg { return filesTickMsg{} })
}

// Init starts the first read, the reread tick, and the loading spinner.
func (m filesModel) Init() tea.Cmd {
	return tea.Batch(filesReadCmd(m.deps.Task.Runner, m.reads.seq, m.task), filesTickCmd(gitIntervalFor(m.deps)), spinnerTickCmd())
}

// read starts a read under a new seq, so any read still in flight is dropped.
func (m *filesModel) read() tea.Cmd {
	return filesReadCmd(m.deps.Task.Runner, m.reads.start(""), m.task)
}

// Update handles resizes, reads, ticks, the spinner, diffs and keys, then scrolls
// the cursor into view. The tick rereads only when no read is in flight, while r
// and a returning pager or editor always reread.
func (m filesModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.rows, m.cols = msg.Height, msg.Width
	case filesReadMsg:
		if !m.reads.accept(msg.seq) {
			return m, nil
		}
		m.repos, m.loaded = msg.repos, true
		m.restoreCursor()
	case filesTickMsg:
		next := filesTickCmd(gitIntervalFor(m.deps))
		if m.reads.busy() {
			return m, next
		}
		cmd := m.read()
		return m, tea.Batch(cmd, next)
	case spinnerTickMsg:
		if m.loaded {
			return m, nil
		}
		m.spinnerFrame++
		return m, spinnerTickCmd()
	case filesDiffMsg:
		return m.showDiff(msg)
	case filesExecDoneMsg:
		if msg.err != nil {
			m.message = exitNote(msg.what, msg.err)
		}
		cmd := m.read()
		return m, cmd
	case tea.KeyMsg:
		return m.handleKey(msg)
	}
	m.follow()
	return m, nil
}

// handleKey clears the message, then closes, works the inline diff while one
// shows, or opens a diff or editor, rereads, or moves the cursor.
func (m filesModel) handleKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	m.message = ""
	switch {
	case m.inline != nil && key.Matches(msg, m.keys.Back):
		m.inline, m.inlineScroll = nil, 0
		return m, nil
	case key.Matches(msg, m.keys.Close):
		return m, tea.Quit
	case m.inline != nil:
		m.scrollInline(msg)
		return m, nil
	case key.Matches(msg, m.keys.Diff):
		return m, m.diffCmd()
	case key.Matches(msg, m.keys.Edit):
		cmd := m.edit()
		return m, cmd
	case key.Matches(msg, m.keys.Refresh):
		cmd := m.read()
		return m, cmd
	}
	refs := m.refs()
	i := slices.Index(refs, m.cursor)
	switch {
	case key.Matches(msg, m.keys.Up):
		m.moveTo(refs, i-1)
	case key.Matches(msg, m.keys.Down):
		m.moveTo(refs, i+1)
	case key.Matches(msg, m.keys.Top):
		m.moveTo(refs, 0)
	case key.Matches(msg, m.keys.Bottom):
		m.moveTo(refs, len(refs)-1)
	case key.Matches(msg, m.keys.PageUp):
		m.moveTo(refs, i-pageSize(m.bodyRows()))
	case key.Matches(msg, m.keys.PageDown):
		m.moveTo(refs, i+pageSize(m.bodyRows()))
	case key.Matches(msg, m.keys.NextBucket):
		m.jumpBucket(refs, i, 1)
	case key.Matches(msg, m.keys.PrevBucket):
		m.jumpBucket(refs, i, -1)
	}
	m.follow()
	return m, nil
}

// refs lists every file row in display order: repos in task order, buckets
// in git.Buckets order, files in path order.
func (m filesModel) refs() []fileRef {
	var refs []fileRef
	for i, r := range m.repos {
		for _, b := range git.Buckets {
			for _, f := range r.files.In(b) {
				refs = append(refs, fileRef{repo: i, bucket: b, path: f.Path})
			}
		}
	}
	return refs
}

// moveTo puts the cursor on refs[i], clamped to the list.
func (m *filesModel) moveTo(refs []fileRef, i int) {
	if len(refs) > 0 {
		m.cursor = refs[clamp(i, 0, len(refs)-1)]
	}
}

// jumpBucket moves the cursor from refs[i] to the first file of the next
// (dir 1) or previous (dir -1) bucket holding any, staying at either end.
func (m *filesModel) jumpBucket(refs []fileRef, i, dir int) {
	var starts []int // where each bucket's files begin in refs
	current := -1
	for j, r := range refs {
		if j == 0 || r.repo != refs[j-1].repo || r.bucket != refs[j-1].bucket {
			starts = append(starts, j)
		}
		if j == i {
			current = len(starts) - 1
		}
	}
	if next := current + dir; next >= 0 && next < len(starts) {
		m.cursor = refs[starts[next]]
	}
}

// restoreCursor keeps the cursor on its file across a reread. When the file
// left its bucket, the cursor moves to the nearest file remaining.
func (m *filesModel) restoreCursor() {
	refs := m.refs()
	keys := make([]string, len(refs))
	for i, r := range refs {
		if r == m.cursor {
			return
		}
		keys[i] = r.key()
	}
	want := nearestKey(keys, m.cursor.key())
	m.cursor = fileRef{}
	if i := slices.Index(keys, want); i >= 0 {
		m.cursor = refs[i]
	}
}

// follow scrolls the least needed to keep the cursor's row in view, along
// with the headings above it that lines reports, when they fit. The second
// call wins when they do not, so a heading never scrolls the cursor out.
func (m *filesModel) follow() {
	lines, top, cursorLine := m.lines()
	ensureRangeVisible(&m.scroll, top, cursorLine+1, len(lines), m.bodyRows())
	ensureRangeVisible(&m.scroll, cursorLine, cursorLine+1, len(lines), m.bodyRows())
}

// bodyRows is how many rows the file list gets between the chrome.
func (m filesModel) bodyRows() int { return m.rows - filesChromeRows }

// styled renders text in s while color is on. The pointer receiver keeps it
// from copying the model, Deps and all, for every row of every frame.
func (m *filesModel) styled(s lipgloss.Style, text string) string { return paint(m.color, s, text) }

// lines builds the unclipped body and the cursor's row, -1 if none. top is the
// first row to keep in view with it: the repo or bucket heading when the cursor is
// on its first file. Repo headings show only for multi-repo tasks.
func (m filesModel) lines() (lines []string, top, cursorLine int) {
	if !m.loaded {
		return []string{glyphAt(m.spinnerFrame) + " reading files"}, -1, -1
	}
	top, cursorLine = -1, -1
	indent := ""
	if len(m.repos) > 1 {
		indent = "  "
	}
	for i, r := range m.repos {
		repoTop, firstInRepo := len(lines), true
		if indent != "" {
			lines = append(lines, m.styled(boldStyle, render.Truncate(r.name, m.cols)))
		}
		if r.err != "" {
			lines = append(lines, indent+"? "+render.Truncate(r.err, m.cols-len(indent)-2))
			continue
		}
		for _, b := range git.Buckets {
			bucketTop := len(lines)
			lines = append(lines, indent+m.heading(b, r.files, m.cols-len(indent)))
			for j, f := range r.files.In(b) {
				selected := fileRef{repo: i, bucket: b, path: f.Path} == m.cursor
				if selected {
					cursorLine = len(lines)
					switch {
					case firstInRepo:
						top = repoTop
					case j == 0:
						top = bucketTop
					default:
						top = cursorLine
					}
				}
				firstInRepo = false
				lines = append(lines, m.fileRow(indent, f, selected))
			}
		}
	}
	return lines, top, cursorLine
}

// heading is a bucket's name and count, bold, or faint when the bucket is
// empty. A committed bucket git could not read shows ? and the reason.
func (m filesModel) heading(b git.Bucket, w git.WorktreeFiles, room int) string {
	n := len(w.In(b))
	text, style := fmt.Sprintf("%s  %d", b, n), boldStyle
	switch {
	case b == git.Committed && w.CommittedUnknown != "":
		text = b.String() + "  ?  " + w.CommittedUnknown
	case n == 0:
		style = faintStyle
	}
	return m.styled(style, render.Truncate(text, room))
}

// fileRow is one file: the cursor mark, git's status letter, then the path,
// or old → new for a rename or copy, cut from the front to the columns left
// so the file name stays in view.
func (m filesModel) fileRow(indent string, f git.FileChange, selected bool) string {
	lead := indent + "  "
	if selected {
		lead = indent + "› "
	}
	path := f.Path
	if f.OldPath != "" {
		path = f.OldPath + " → " + f.Path
	}
	room := m.cols - ansi.StringWidth(lead) - 3 // the letter and two spaces
	return lead + m.styled(codeStyles[f.Code], string(f.Code)) + "  " + render.TruncateLeft(path, room)
}

// View renders exactly the popup's height: the titled rule naming the task
// and branch, the scrolled body, the thin rule, then the menu row.
func (m filesModel) View() string {
	title := task.DisplayName(m.task.File, m.task.Slug) + " · " + m.task.File.Branch
	out := append([]string{titledRule(title, m.cols, m.color)}, padTo(m.body(), m.bodyRows())...)
	out = append(out, thinRule(m.cols, m.color), m.menuRow())
	return strings.Join(out, "\n")
}

// body is the rows in view between the rules: the inline diff while one
// shows, otherwise the file list.
func (m filesModel) body() []string {
	if m.inline != nil {
		return m.inlineRows()
	}
	lines, _, _ := m.lines()
	body := clipLines(lines, m.bodyRows(), m.scroll)
	return body
}

// menuRow is the message while one is set, else the key menu: the inline
// diff's own while it shows, the list's otherwise.
func (m filesModel) menuRow() string {
	switch {
	case m.message != "":
		return render.Truncate(m.message, m.cols)
	case m.inline != nil:
		return fitMenu(m.keys.moveHelp("scroll"), m.keys.Back.Help(), m.cols, "", m.styled)
	}
	return fitMenu(m.keys.menu(), m.keys.Close.Help(), m.cols, "", m.styled)
}
