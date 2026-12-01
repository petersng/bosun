package tui

import (
	"context"
	"errors"
	"io/fs"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/petersng/bosun/internal/config"
	"github.com/petersng/bosun/internal/git"
	"github.com/petersng/bosun/internal/keymap"
	"github.com/petersng/bosun/internal/task"
	"github.com/petersng/bosun/internal/xexec"
)

// filesTestTask is the task the files popup tests list: amber on you/x, one repo.
func filesTestTask() task.Task {
	return task.Task{Slug: "amber", File: &task.File{
		Slug: "amber", Branch: "you/x", Base: "main",
		Repos: []task.RepoRef{{Name: "bosun", Worktree: "/w/bosun"}},
	}}
}

// filesTestConfig adds a C-t terminal key and a git interval short enough never to stall a test.
func filesTestConfig() *config.Config {
	cfg := config.Defaults()
	cfg.TerminalKey = config.TmuxKeys{"C-t"}
	cfg.GitInterval = config.Duration(time.Millisecond)
	return &cfg
}

// filesKeysConfig is filesTestConfig with table resolved as [keys.files].
func filesKeysConfig(t *testing.T, table map[keymap.ActionName][]string) *config.Config {
	t.Helper()
	cfg := filesTestConfig()
	cfg.Bindings = reboundKeys(t, keymap.Tables{keymap.ScreenFiles: table})
	return cfg
}

// filesTestModel builds the popup for filesTestTask at 60x20, color off, every file present.
func filesTestModel(cfg *config.Config, runner xexec.Runner) filesModel {
	m := newFilesModel(Deps{Task: task.Deps{Cfg: cfg, Runner: runner}}, filesTestTask())
	m.color = false
	m.rows, m.cols = 20, 60
	m.stat = statMissing()
	return m
}

// statMissing is a stat seam finding every path present but the missing ones.
func statMissing(missing ...string) func(string) (fs.FileInfo, error) {
	return func(path string) (fs.FileInfo, error) {
		if slices.Contains(missing, path) {
			return nil, fs.ErrNotExist
		}
		return nil, nil
	}
}

// filesUpdate is filesModel.Update with the tea.Model return asserted back.
func filesUpdate(m filesModel, msg tea.Msg) (filesModel, tea.Cmd) {
	next, cmd := m.Update(msg)
	return next.(filesModel), cmd
}

// deliverFiles lands a read of repos at the model's current seq.
func deliverFiles(m filesModel, repos ...filesRepo) filesModel {
	m, _ = filesUpdate(m, filesReadMsg{seq: m.reads.seq, repos: repos})
	return m
}

// fourFiles is one repo with a file in every bucket and a second unstaged one.
func fourFiles() filesRepo {
	return filesRepo{name: "bosun", files: git.WorktreeFiles{
		Committed: []git.FileChange{{Path: "a.go", Code: 'M'}},
		Staged:    []git.FileChange{{Path: "b.go", Code: 'A'}},
		Unstaged:  []git.FileChange{{Path: "c.go", Code: 'M'}, {Path: "d.txt", Code: '?'}},
	}}
}

// filesMenu60 is the list's key menu fitted to the tests' 60 columns.
const filesMenu60 = "enter diff   e edit   ↑↓ move   tab bucket   esc close"

// filesBody is the view's rows between the title rule and the thin rule.
func filesBody(m filesModel) []string {
	lines := strings.Split(m.View(), "\n")
	return lines[1 : len(lines)-2]
}

// filesMenuRow is the view's last row, where the key menu or a message shows.
func filesMenuRow(m filesModel) string {
	lines := strings.Split(m.View(), "\n")
	return lines[len(lines)-1]
}

// assertBodyStarts fails unless the view's body opens with want.
func assertBodyStarts(t *testing.T, m filesModel, want ...string) {
	t.Helper()
	body := filesBody(m)
	if len(body) < len(want) || !slices.Equal(body[:len(want)], want) {
		t.Errorf("body =\n%s\nwant it to open with\n%s", strings.Join(body, "\n"), strings.Join(want, "\n"))
	}
}

// readsAndTicks runs cmd and returns each started read's seq and the tick count.
// It fails after a second, so a tick on the wrong interval fails fast.
func readsAndTicks(t *testing.T, cmd tea.Cmd) (reads []int, ticks int) {
	t.Helper()
	done := make(chan []tea.Msg, 1)
	go func() { done <- runCmd(cmd) }()
	var msgs []tea.Msg
	select {
	case msgs = <-done:
	case <-time.After(time.Second):
		t.Fatal("command still running after a second")
	}
	for _, msg := range msgs {
		switch msg := msg.(type) {
		case filesReadMsg:
			reads = append(reads, msg.seq)
		case filesTickMsg:
			ticks++
		}
	}
	return reads, ticks
}

// The popup groups each file under its bucket heading.
func TestFilesViewGroupsByBucket(t *testing.T) {
	m := deliverFiles(filesTestModel(filesTestConfig(), nil), fourFiles())

	want := padTo([]string{
		titledRule("amber · you/x", 60, false),
		"Committed  1",
		"› M  a.go",
		"Staged  1",
		"  A  b.go",
		"Unstaged  2",
		"  M  c.go",
		"  ?  d.txt",
	}, 18)
	want = append(want, thinRule(60, false), filesMenu60)
	if got := strings.Split(m.View(), "\n"); !slices.Equal(got, want) {
		t.Errorf("view =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// An empty bucket shows 0 and a rename its source.
func TestFilesViewShowsEmptyBucketsAndARename(t *testing.T) {
	m := deliverFiles(filesTestModel(filesTestConfig(), nil), filesRepo{name: "bosun", files: git.WorktreeFiles{
		Committed: []git.FileChange{{Path: "new.go", OldPath: "old.go", Code: 'R'}},
	}})

	assertBodyStarts(t, m, "Committed  1", "› R  old.go → new.go", "Staged  0", "Unstaged  0")
}

// Every heading shows 0 with no cursor, and enter and e do nothing.
func TestFilesViewOfATaskWithNoChanges(t *testing.T) {
	m := deliverFiles(filesTestModel(filesTestConfig(), nil), filesRepo{name: "bosun"})

	assertBodyStarts(t, m, "Committed  0", "Staged  0", "Unstaged  0")
	for _, row := range filesBody(m) {
		if strings.HasPrefix(row, "›") {
			t.Errorf("body row %q carries the cursor, want no cursor row", row)
		}
	}
	for _, k := range []tea.KeyMsg{enterMsg(), runeMsg("e")} {
		got, cmd := filesUpdate(m, k)
		if cmd != nil {
			t.Errorf("%s with no files returned %#v, want nothing run", k, runCmd(cmd))
		}
		if row := filesMenuRow(got); row != filesMenu60 {
			t.Errorf("%s with no files: menu row = %q, want the menu %q", k, row, filesMenu60)
		}
	}
}

// An overlong path loses its front, not its file name.
func TestFilesViewCutsALongPathFromTheFront(t *testing.T) {
	long := strings.Repeat("deep/", 12) + "name.go"
	rename := "old.go → new/" + long
	m := deliverFiles(filesTestModel(filesTestConfig(), nil), filesRepo{name: "bosun", files: git.WorktreeFiles{
		Committed: []git.FileChange{{Path: long, Code: 'M'}},
		Staged:    []git.FileChange{{Path: "new/" + long, OldPath: "old.go", Code: 'R'}},
	}})

	assertBodyStarts(t, m,
		"Committed  1",
		"› M  ..."+long[len(long)-52:],
		"Staged  1",
		"  R  ..."+rename[len(rename)-52:],
	)
}

func TestFilesViewHeadsEachRepoOfAMultiRepoTask(t *testing.T) {
	m := deliverFiles(filesTestModel(filesTestConfig(), nil),
		filesRepo{name: "bosun", files: git.WorktreeFiles{Committed: []git.FileChange{{Path: "a.go", Code: 'M'}}}},
		filesRepo{name: "shared", files: git.WorktreeFiles{Unstaged: []git.FileChange{{Path: "x.ts", Code: 'M'}}}},
	)

	assertBodyStarts(t, m,
		"bosun",
		"  Committed  1",
		"  › M  a.go",
		"  Staged  0",
		"  Unstaged  0",
		"shared",
		"  Committed  0",
		"  Staged  0",
		"  Unstaged  1",
		"    M  x.ts",
	)
}

// An unreadable repo shows why, and an unresolvable base marks only the committed bucket unknown.
func TestFilesViewNamesAnUnreadableRepoAndAnUnknownBase(t *testing.T) {
	m := deliverFiles(filesTestModel(filesTestConfig(), nil),
		filesRepo{name: "bosun", err: "not a git repository"},
		filesRepo{name: "shared", files: git.WorktreeFiles{
			CommittedUnknown: "base main not found",
			Staged:           []git.FileChange{{Path: "s.go", Code: 'M'}},
		}},
	)

	assertBodyStarts(t, m,
		"bosun",
		"  ? not a git repository",
		"shared",
		"  Committed  ?  base main not found",
		"  Staged  1",
		"  › M  s.go",
		"  Unstaged  0",
	)
}

func TestFilesViewShowsTheSpinnerUntilTheFirstRead(t *testing.T) {
	m := filesTestModel(filesTestConfig(), nil)
	assertBodyStarts(t, m, loadingSpinner.Frames[0]+" reading files")

	m, cmd := filesUpdate(m, spinnerTickMsg{})
	assertBodyStarts(t, m, loadingSpinner.Frames[1]+" reading files")
	if cmd == nil {
		t.Error("the spinner stopped ticking before the first read")
	}

	m = deliverFiles(m, fourFiles())
	if _, cmd := filesUpdate(m, spinnerTickMsg{}); cmd != nil {
		t.Error("the spinner kept ticking after the first read")
	}
}

// Moves land only on files, and tab jumps between buckets.
func TestFilesCursorSkipsHeadingsAndTabJumpsBuckets(t *testing.T) {
	m := deliverFiles(filesTestModel(filesTestConfig(), nil), fourFiles())
	steps := []struct {
		key  tea.KeyMsg
		want string
	}{
		{runeMsg("j"), "b.go"},
		{runeMsg("j"), "c.go"},
		{tea.KeyMsg{Type: tea.KeyShiftTab}, "b.go"},
		{runeMsg("g"), "a.go"},
		{tabMsg(), "b.go"},
		{runeMsg("G"), "d.txt"},
		{runeMsg("g"), "a.go"},
		{runeMsg("k"), "a.go"},
	}
	for i, s := range steps {
		m, _ = filesUpdate(m, s.key)
		if m.cursor.path != s.want {
			t.Fatalf("step %d (%s): cursor on %q, want %q", i, s.key, m.cursor.path, s.want)
		}
	}

	m = deliverFiles(m, filesRepo{name: "bosun", files: git.WorktreeFiles{
		Committed: []git.FileChange{{Path: "a.go", Code: 'M'}, {Path: "b.go", Code: 'M'}},
		Unstaged:  []git.FileChange{{Path: "c.go", Code: 'M'}, {Path: "d.txt", Code: '?'}},
	}})
	if m, _ = filesUpdate(m, tabMsg()); m.cursor.path != "c.go" {
		t.Errorf("tab over an empty bucket: cursor on %q, want c.go", m.cursor.path)
	}
	m, _ = filesUpdate(m, runeMsg("j"))
	if m, _ = filesUpdate(m, tea.KeyMsg{Type: tea.KeyShiftTab}); m.cursor.path != "a.go" {
		t.Errorf("shift-tab over an empty bucket: cursor on %q, want a.go", m.cursor.path)
	}
}

// A page moves the cursor one less than the body's rows.
func TestFilesPageMovesTheCursorAPageOfFiles(t *testing.T) {
	m := deliverFiles(filesTestModel(filesTestConfig(), nil), fourFiles())
	m, _ = filesUpdate(m, tea.WindowSizeMsg{Width: 60, Height: 6}) // three body rows

	for i, s := range []struct {
		key  tea.KeyMsg
		want string
	}{
		{tea.KeyMsg{Type: tea.KeyCtrlD}, "c.go"},
		{tea.KeyMsg{Type: tea.KeyCtrlD}, "d.txt"},
		{tea.KeyMsg{Type: tea.KeyCtrlU}, "b.go"},
		{tea.KeyMsg{Type: tea.KeyCtrlU}, "a.go"},
	} {
		if m, _ = filesUpdate(m, s.key); m.cursor.path != s.want {
			t.Fatalf("step %d (%s): cursor on %q, want %q", i, s.key, m.cursor.path, s.want)
		}
	}
}

func TestFilesScrollKeepsTheCursorInView(t *testing.T) {
	m := deliverFiles(filesTestModel(filesTestConfig(), nil), fourFiles())
	m, _ = filesUpdate(m, tea.WindowSizeMsg{Width: 60, Height: 6}) // three body rows

	m, _ = filesUpdate(m, runeMsg("G"))
	if got, want := filesBody(m), []string{"Unstaged  2", "  M  c.go", "› ?  d.txt"}; !slices.Equal(got, want) {
		t.Errorf("after G, body = %q, want %q", got, want)
	}
	m, _ = filesUpdate(m, runeMsg("g"))
	if body := filesBody(m); !slices.Contains(body, "› M  a.go") {
		t.Errorf("after g, body = %q, want it to show the cursor on a.go", body)
	}
}

// Moving up brings bucket and repo headings into view, unless the body is too short, when the
// cursor wins.
func TestFilesScrollKeepsTheHeadingAboveTheCursor(t *testing.T) {
	m := deliverFiles(filesTestModel(filesTestConfig(), nil), fourFiles())
	m, _ = filesUpdate(m, tea.WindowSizeMsg{Width: 60, Height: 6}) // three body rows
	m, _ = filesUpdate(m, runeMsg("G"))
	m, _ = filesUpdate(m, runeMsg("k"))
	m, _ = filesUpdate(m, runeMsg("k"))
	assertBodyStarts(t, m, "Staged  1", "› A  b.go")

	m = deliverFiles(m,
		filesRepo{name: "bosun", files: git.WorktreeFiles{Committed: []git.FileChange{{Path: "a.go", Code: 'M'}}}},
		filesRepo{name: "shared", files: git.WorktreeFiles{Committed: []git.FileChange{{Path: "x.ts", Code: 'M'}, {Path: "y.ts", Code: 'M'}}}},
	)
	m, _ = filesUpdate(m, runeMsg("G"))
	m, _ = filesUpdate(m, runeMsg("k"))
	assertBodyStarts(t, m, "shared", "  Committed  2", "  › M  x.ts")

	m, _ = filesUpdate(m, tea.WindowSizeMsg{Width: 60, Height: 4}) // one body row
	m, _ = filesUpdate(m, runeMsg("G"))
	m, _ = filesUpdate(m, runeMsg("k"))
	assertBodyStarts(t, m, "  › M  x.ts")
}

// A reread keeps the cursor's file, or the nearest one left.
func TestFilesRefreshKeepsTheCursorOnItsFile(t *testing.T) {
	m := deliverFiles(filesTestModel(filesTestConfig(), nil), fourFiles())
	m, _ = filesUpdate(m, runeMsg("j"))
	m, _ = filesUpdate(m, runeMsg("j"))

	m = deliverFiles(m, filesRepo{name: "bosun", files: git.WorktreeFiles{
		Committed: []git.FileChange{{Path: "a.go", Code: 'M'}},
		Unstaged:  []git.FileChange{{Path: "c.go", Code: 'M'}, {Path: "d.txt", Code: '?'}},
	}})
	if want := (fileRef{bucket: git.Unstaged, path: "c.go"}); m.cursor != want {
		t.Errorf("after b.go went away, cursor = %+v, want %+v", m.cursor, want)
	}

	m = deliverFiles(m, filesRepo{name: "bosun", files: git.WorktreeFiles{
		Committed: []git.FileChange{{Path: "a.go", Code: 'M'}},
		Unstaged:  []git.FileChange{{Path: "e.go", Code: 'M'}, {Path: "f.go", Code: 'M'}},
	}})
	if want := (fileRef{bucket: git.Unstaged, path: "e.go"}); m.cursor != want {
		t.Errorf("after c.go went away, cursor = %+v, want %+v", m.cursor, want)
	}
}

// A read overtaken by r changes nothing when it lands.
func TestFilesDropsAStaleRead(t *testing.T) {
	m := deliverFiles(filesTestModel(filesTestConfig(), nil), fourFiles())
	stale := m.reads.seq

	m, cmd := filesUpdate(m, runeMsg("r"))
	if m.reads.seq != stale+1 {
		t.Fatalf("seq = %d after r, want %d", m.reads.seq, stale+1)
	}
	msgs := runCmd(cmd)
	if len(msgs) != 1 {
		t.Fatalf("r returned %#v, want one read", msgs)
	}
	if read, ok := msgs[0].(filesReadMsg); !ok || read.seq != m.reads.seq {
		t.Fatalf("r returned %#v, want a read at seq %d", msgs[0], m.reads.seq)
	}

	before := m.View()
	m, _ = filesUpdate(m, filesReadMsg{seq: stale, repos: []filesRepo{{name: "bosun"}}})
	if got := m.View(); got != before {
		t.Errorf("a stale read changed the view:\n%s\nwant\n%s", got, before)
	}
}

// Every close key quits; tmux answers the tool keys first.
func TestFilesCloseKeys(t *testing.T) {
	for _, k := range []tea.KeyMsg{escMsg(), runeMsg("q"), {Type: tea.KeyCtrlC}} {
		_, cmd := filesUpdate(filesTestModel(filesTestConfig(), nil), k)
		assertQuits(t, cmd)
	}
}

// The menu names the shell and lazygit keys, leaving out an unset one.
func TestFilesMenuNamesOnlyTheSetToolKeys(t *testing.T) {
	cfg := filesTestConfig()
	cfg.TerminalKey = nil
	m := filesTestModel(cfg, nil)
	m.cols = 120

	menu := filesMenuRow(m)
	if strings.Contains(menu, "shell") {
		t.Errorf("menu = %q, want no shell entry", menu)
	}
	if !strings.Contains(menu, "M-l lazygit") {
		t.Errorf("menu = %q, want the lazygit key", menu)
	}
}

// The list reads at once, then rereads on every git_interval tick.
func TestFilesTicksOnTheGitInterval(t *testing.T) {
	cfg := filesTestConfig()
	cfg.PollInterval = config.Duration(time.Hour)
	m := filesTestModel(cfg, nil)

	if reads, ticks := readsAndTicks(t, m.Init()); !slices.Equal(reads, []int{m.reads.seq}) || ticks != 1 {
		t.Errorf("Init started reads %v and %d ticks, want one read at seq %d and one tick", reads, ticks, m.reads.seq)
	}

	m = deliverFiles(m, fourFiles())
	m, cmd := filesUpdate(m, filesTickMsg{})
	if reads, ticks := readsAndTicks(t, cmd); !slices.Equal(reads, []int{1}) || m.reads.seq != 1 || ticks != 1 {
		t.Errorf("an idle tick started reads %v at model seq %d and %d ticks, want one read at seq 1 and one tick", reads, m.reads.seq, ticks)
	}
}

// A tick never overtakes a read in flight, while r always rereads.
func TestFilesTickWaitsForAReadInFlight(t *testing.T) {
	m := filesTestModel(filesTestConfig(), nil)
	assertTickWaits := func(what string) {
		t.Helper()
		seq := m.reads.seq
		var cmd tea.Cmd
		m, cmd = filesUpdate(m, filesTickMsg{})
		if reads, ticks := readsAndTicks(t, cmd); len(reads) != 0 || m.reads.seq != seq || ticks != 1 {
			t.Errorf("%s: tick started reads %v, moved seq %d to %d, and scheduled %d ticks, want only the next tick", what, reads, seq, m.reads.seq, ticks)
		}
	}

	assertTickWaits("before the first read lands")
	m = deliverFiles(m, fourFiles())

	m, _ = filesUpdate(m, filesTickMsg{})
	slow := m.reads.seq
	assertTickWaits("while the tick's read is in flight")

	m, _ = filesUpdate(m, runeMsg("r"))
	if m.reads.seq != slow+1 {
		t.Fatalf("seq = %d after r, want r to start a read at %d", m.reads.seq, slow+1)
	}
	m, _ = filesUpdate(m, filesReadMsg{seq: slow, repos: []filesRepo{{name: "bosun"}}})
	assertTickWaits("after the read r overtook lands")

	m = deliverFiles(m, filesRepo{name: "bosun", files: git.WorktreeFiles{Unstaged: []git.FileChange{{Path: "e.go", Code: 'M'}}}})
	assertBodyStarts(t, m, "Committed  0", "Staged  0", "Unstaged  1", "› M  e.go")
	landed := m.reads.seq
	if m, _ = filesUpdate(m, filesTickMsg{}); m.reads.seq != landed+1 {
		t.Errorf("seq = %d after a tick once the read landed, want a read at %d", m.reads.seq, landed+1)
	}
}

// Each bucket is path ordered, and an unreadable repo carries its reason.
func TestFilesReadCarriesEachRepoOrItsError(t *testing.T) {
	tk := filesTestTask()
	tk.File.Repos = append(tk.File.Repos, task.RepoRef{Name: "shared", Worktree: "/w/shared"})
	runner := func(_ context.Context, dir, _ string, args ...string) ([]byte, error) {
		switch {
		case dir == "/w/shared":
			return nil, errors.New("not a git repository")
		case args[1] == "diff": // args[0] is the --no-optional-locks every diff opens with
			return []byte("M\x00a.go\x00"), nil
		}
		return []byte(" M c.go\x00?? a.txt\x00"), nil
	}

	got := filesReadCmd(runner, 3, tk)()
	want := filesReadMsg{seq: 3, repos: []filesRepo{
		{name: "bosun", files: git.WorktreeFiles{
			Committed: []git.FileChange{{Path: "a.go", Code: 'M'}},
			Unstaged:  []git.FileChange{{Path: "a.txt", Code: '?'}, {Path: "c.go", Code: 'M'}},
		}},
		{name: "shared", err: "not a git repository"},
	}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("read = %+v, want %+v", got, want)
	}

	for _, r := range filesReadCmd(nil, 3, tk)().(filesReadMsg).repos {
		if r.err != noGitRunner {
			t.Errorf("repo %s err = %q with no runner, want it named", r.name, r.err)
		}
	}
}

// Binding edit to o edits on o, not e, and the menu shows o.
func TestFilesRebindsEdit(t *testing.T) {
	m := deliverFiles(filesTestModel(filesKeysConfig(t, map[keymap.ActionName][]string{keymap.Edit: {"o"}}), nil), fourFiles())
	m.cols = 120

	if _, cmd := filesUpdate(m, runeMsg("o")); cmd == nil {
		t.Error("o ran nothing, want the editor")
	}
	if got, cmd := filesUpdate(m, runeMsg("e")); cmd != nil || got.cursor != m.cursor || got.message != "" {
		t.Errorf("e did something: cmd %v, cursor %+v, message %q", cmd != nil, got.cursor, got.message)
	}
	if menu := filesMenuRow(m); !strings.Contains(menu, "o edit") {
		t.Errorf("menu = %q, want it to show o edit", menu)
	}
}

// Binding close to x closes on x, not q, while esc and ctrl+c stay fixed.
func TestFilesRebindsClose(t *testing.T) {
	m := filesTestModel(filesKeysConfig(t, map[keymap.ActionName][]string{keymap.Close: {"x"}}), nil)

	for _, k := range []tea.KeyMsg{runeMsg("x"), escMsg(), {Type: tea.KeyCtrlC}} {
		if _, cmd := filesUpdate(m, k); !quits(cmd) {
			t.Errorf("%s did not close", k)
		}
	}
	if _, cmd := filesUpdate(m, runeMsg("q")); quits(cmd) {
		t.Error("q closed though close is bound to x")
	}

	m.inline = []string{"diff"}
	if got, _ := filesUpdate(m, runeMsg("q")); got.inline == nil {
		t.Error("q left the inline diff though close is bound to x")
	}
	if got, _ := filesUpdate(m, runeMsg("x")); got.inline != nil {
		t.Error("x did not leave the inline diff")
	}
}

// Unbinding refresh makes r inert and drops it from the menu.
func TestFilesUnboundActionDoesNothing(t *testing.T) {
	m := deliverFiles(filesTestModel(filesKeysConfig(t, map[keymap.ActionName][]string{keymap.Refresh: {}}), nil), fourFiles())
	m.cols = 120

	if got, cmd := filesUpdate(m, runeMsg("r")); got.reads.seq != m.reads.seq || cmd != nil {
		t.Errorf("r started a read at seq %d, want none", got.reads.seq)
	}
	if menu := filesMenuRow(m); strings.Contains(menu, "refresh") {
		t.Errorf("menu = %q, want no refresh entry", menu)
	}
}

// The move entry names rebound up and down keys.
func TestFilesMenuNamesReboundMoveKeys(t *testing.T) {
	m := filesTestModel(filesKeysConfig(t, map[keymap.ActionName][]string{keymap.Up: {"i"}}), nil)
	m.cols = 120

	if menu := filesMenuRow(m); !strings.Contains(menu, "i/j move") {
		t.Errorf("menu = %q, want i/j move", menu)
	}
}
