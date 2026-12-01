package tui

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/petersng/bosun/internal/config"
	"github.com/petersng/bosun/internal/git"
	"github.com/petersng/bosun/internal/task"
	"github.com/petersng/bosun/internal/testutil"
	"github.com/petersng/bosun/internal/xexec"
)

// twoRepoModel is a read popup over bosun (committed, deleted) and shared
// (staged, untracked), in that display order.
func twoRepoModel(cfg *config.Config, runner xexec.Runner) filesModel {
	m := filesTestModel(cfg, runner)
	m.task.File.Repos = append(m.task.File.Repos, task.RepoRef{Name: "shared", Worktree: "/w/shared"})
	return deliverFiles(m,
		filesRepo{name: "bosun", files: git.WorktreeFiles{
			Committed: []git.FileChange{{Path: "a.go", Code: 'M'}},
			Unstaged:  []git.FileChange{{Path: "gone.go", Code: 'D'}},
		}},
		filesRepo{name: "shared", files: git.WorktreeFiles{
			Staged:   []git.FileChange{{Path: "s.ts", Code: 'A'}},
			Unstaged: []git.FileChange{{Path: "new.txt", Code: '?'}},
		}},
	)
}

// Enter reads the cursor file's diff, and nothing off a file.
func TestFilesEnterReadsTheCursorsDiff(t *testing.T) {
	runner := testutil.FakeRunner(map[testutil.Key]testutil.Result{
		{Dir: "/w/bosun", Line: "git --no-optional-locks diff --color=always --merge-base main HEAD -- a.go"}:   {Stdout: "committed a.go"},
		{Dir: "/w/shared", Line: "git --no-optional-locks diff --color=always --cached -- s.ts"}:                {Stdout: "staged s.ts"},
		{Dir: "/w/shared", Line: "git --no-optional-locks diff --color=always --no-index -- /dev/null new.txt"}: {Stdout: "untracked new.txt"},
	})
	m := twoRepoModel(filesTestConfig(), runner)

	for _, s := range []struct {
		moves []tea.KeyMsg
		want  string
	}{
		{nil, "committed a.go"},
		{[]tea.KeyMsg{runeMsg("j"), runeMsg("j")}, "staged s.ts"},
		{[]tea.KeyMsg{runeMsg("G")}, "untracked new.txt"},
	} {
		for _, k := range s.moves {
			m, _ = filesUpdate(m, k)
		}
		_, cmd := filesUpdate(m, enterMsg())
		if got, want := runCmd(cmd), []tea.Msg{filesDiffMsg{text: s.want}}; !reflect.DeepEqual(got, want) {
			t.Errorf("enter on %s read %#v, want %#v", m.cursor.path, got, want)
		}
	}

	if _, cmd := filesUpdate(filesTestModel(filesTestConfig(), runner), enterMsg()); cmd != nil {
		t.Errorf("enter before any file listed returned %#v, want nothing read", runCmd(cmd))
	}
}

// With no less on PATH, the diff goes to getenv's $PAGER.
func TestFilesDiffGoesToThePager(t *testing.T) {
	m := deliverFiles(filesTestModel(filesTestConfig(), nil), fourFiles())
	m.getenv = envOf(map[string]string{"PAGER": "cat"})
	m.deps.Task.LookPath = lookPathMissing
	before := m.View()

	m, cmd := filesUpdate(m, filesDiffMsg{text: "diff --git a/a.go b/a.go\n"})
	if cmd == nil {
		t.Fatal("a diff with a pager on PATH started nothing, want the pager")
	}
	if got := m.View(); got != before {
		t.Errorf("handing off to the pager changed the view:\n%s\nwant\n%s", got, before)
	}
}

// With no pager the diff shows inline; esc and q leave it, while ctrl-c and the tool keys close.
func TestFilesDiffShowsInlineWithNoPager(t *testing.T) {
	m := deliverFiles(filesTestModel(filesTestConfig(), nil), fourFiles())
	m.getenv = envOf(nil)
	m.deps.Task.LookPath = lookPathMissing
	m, _ = filesUpdate(m, tea.WindowSizeMsg{Width: 60, Height: 6}) // three body rows
	long := "+\tnew " + strings.Repeat("x", 80)

	m, cmd := filesUpdate(m, filesDiffMsg{text: "@@ -1 +1 @@\n-\told\n" + long + "\n"})
	if cmd != nil {
		t.Errorf("a diff with no pager returned %#v, want it shown inline", runCmd(cmd))
	}
	top := []string{"no $PAGER and no less on PATH; showing the diff below", "", "@@ -1 +1 @@"}
	middle := []string{"", "@@ -1 +1 @@", "-    old"}
	bottom := []string{"@@ -1 +1 @@", "-    old", "+    new " + strings.Repeat("x", 51)}
	if got := filesBody(m); !slices.Equal(got, top) {
		t.Errorf("inline body = %q, want %q", got, top)
	}
	for i, s := range []struct {
		key  tea.KeyMsg
		want []string
	}{
		{runeMsg("j"), middle},
		{runeMsg("G"), bottom},
		{runeMsg("k"), middle},
		{tea.KeyMsg{Type: tea.KeyCtrlU}, top},
		{tea.KeyMsg{Type: tea.KeyCtrlD}, bottom},
		{runeMsg("g"), top},
	} {
		if m, _ = filesUpdate(m, s.key); !slices.Equal(filesBody(m), s.want) {
			t.Errorf("step %d (%s): body = %q, want %q", i, s.key, filesBody(m), s.want)
		}
	}
	if got, want := filesMenuRow(m), "↑↓ scroll   esc back"; got != want {
		t.Errorf("menu = %q, want %q", got, want)
	}

	_, cmd = filesUpdate(m, tea.KeyMsg{Type: tea.KeyCtrlC})
	assertQuits(t, cmd)
	for _, k := range []tea.KeyMsg{escMsg(), runeMsg("q")} {
		back, cmd := filesUpdate(m, k)
		if cmd != nil {
			t.Errorf("%s from the inline diff returned %#v, want it back on the list", k, runCmd(cmd))
		}
		if got, want := filesBody(back), []string{"Committed  1", "› M  a.go", "Staged  1"}; !slices.Equal(got, want) {
			t.Errorf("after %s, body = %q, want the list %q", k, got, want)
		}
		if got := filesMenuRow(back); got != filesMenu60 {
			t.Errorf("after %s, menu = %q, want %q", k, got, filesMenu60)
		}
	}
}

// An empty diff or a failed read is noted on the menu row until the next key.
func TestFilesDiffNotesAnEmptyDiffOrAFailure(t *testing.T) {
	m := deliverFiles(filesTestModel(filesTestConfig(), nil), fourFiles())
	for _, c := range []struct {
		name string
		msg  filesDiffMsg
		want string
	}{
		{"an empty diff", filesDiffMsg{}, "no changes"},
		{"a blank diff", filesDiffMsg{text: " \n"}, "no changes"},
		{"a failed read", filesDiffMsg{err: errors.New("exit status 128")}, "could not read diff: exit status 128"},
	} {
		got, cmd := filesUpdate(m, c.msg)
		if cmd != nil {
			t.Errorf("%s returned %#v, want nothing run", c.name, runCmd(cmd))
		}
		if row := filesMenuRow(got); row != c.want {
			t.Errorf("%s: menu row = %q, want %q", c.name, row, c.want)
		}
		got, _ = filesUpdate(got, runeMsg("j"))
		if row := filesMenuRow(got); row != filesMenu60 || got.cursor.path != "b.go" {
			t.Errorf("%s, then j: menu row = %q with the cursor on %q, want %q on b.go", c.name, row, got.cursor.path, filesMenu60)
		}
	}
}

// Edit refuses a file gone from disk but opens one removed with git rm --cached.
func TestFilesEditRefusesADeletedFile(t *testing.T) {
	m := deliverFiles(filesTestModel(filesTestConfig(), nil), filesRepo{name: "bosun", files: git.WorktreeFiles{
		Committed: []git.FileChange{{Path: "a.go", Code: 'M'}},
		Staged:    []git.FileChange{{Path: "kept.go", Code: 'D'}},
	}})
	m.stat = statMissing("/w/bosun/a.go")

	got, cmd := filesUpdate(m, runeMsg("e"))
	if cmd != nil {
		t.Errorf("e on a.go, gone from the worktree, returned %#v, want nothing run", runCmd(cmd))
	}
	if row, want := filesMenuRow(got), "a.go was deleted, nothing to edit"; row != want {
		t.Errorf("menu row = %q, want %q", row, want)
	}

	m, _ = filesUpdate(m, runeMsg("j"))
	if run, refusal := m.editorCommand(); run == nil {
		t.Errorf("e on kept.go, a staged deletion still on disk, refused with %q, want the editor", refusal)
	}
}

func TestFilesEditorLookupOrder(t *testing.T) {
	for _, c := range []struct {
		name, configured, visual, editor, want string
	}{
		{"the config key first", "code --wait", "nvim", "nano", "code --wait"},
		{"then VISUAL", "", "nvim", "nano", "nvim"},
		{"then EDITOR", "", "", "nano", "nano"},
		{"a blank one skipped", "", "  ", "nano", "nano"},
		{"then vi", "", "", "", "vi"},
	} {
		t.Run(c.name, func(t *testing.T) {
			cfg := filesTestConfig()
			cfg.Editor = c.configured
			m := deliverFiles(filesTestModel(cfg, nil), fourFiles())
			m.getenv = envOf(map[string]string{"VISUAL": c.visual, "EDITOR": c.editor})

			run, refusal := m.editorCommand()
			if run == nil {
				t.Fatalf("no editor command, refusal %q", refusal)
			}
			if got, want := run.Args[2], c.want+` "$1"`; got != want {
				t.Errorf("editor script = %q, want %q", got, want)
			}
		})
	}
}

func TestFilesEditorArgv(t *testing.T) {
	cfg := filesTestConfig()
	cfg.Editor = "code --wait"
	m := twoRepoModel(cfg, nil)
	m, _ = filesUpdate(m, runeMsg("G"))

	run, refusal := m.editorCommand()
	if run == nil {
		t.Fatalf("no editor command, refusal %q", refusal)
	}
	if want := []string{"sh", "-c", `code --wait "$1"`, "sh", "/w/shared/new.txt"}; !slices.Equal(run.Args, want) {
		t.Errorf("argv = %q, want %q", run.Args, want)
	}
	m, cmd := filesUpdate(m, runeMsg("e"))
	if cmd == nil {
		t.Error("e on a file ran nothing, want the editor")
	}
	if got := filesMenuRow(m); got != filesMenu60 {
		t.Errorf("menu row = %q, want the menu %q", got, filesMenu60)
	}
}

// Leaving the pager or editor rereads the list and names a program that failed.
func TestFilesPagerOrEditorExitRereads(t *testing.T) {
	m := deliverFiles(filesTestModel(filesTestConfig(), nil), fourFiles())
	for _, c := range []struct {
		name string
		msg  tea.Msg
		want string
	}{
		{"the pager exiting", execDone("pager")(nil), filesMenu60},
		{"the editor failing", execDone("editor")(errors.New("exit status 1")), "editor exited with an error: exit status 1"},
	} {
		seq := m.reads.seq
		got, cmd := filesUpdate(m, c.msg)
		if got.reads.seq != seq+1 || !got.reads.inFlight {
			t.Errorf("%s: seq %d reading %v, want a read at seq %d", c.name, got.reads.seq, got.reads.inFlight, seq+1)
		}
		if reads, _ := readsAndTicks(t, cmd); !slices.Equal(reads, []int{seq + 1}) {
			t.Errorf("%s started reads %v, want one at seq %d", c.name, reads, seq+1)
		}
		if row := filesMenuRow(got); row != c.want {
			t.Errorf("%s: menu row = %q, want %q", c.name, row, c.want)
		}
	}
}

// The key menu leads with enter and e.
func TestFilesMenuLeadsWithDiffAndEdit(t *testing.T) {
	m := filesTestModel(filesTestConfig(), nil)
	m.cols = 120

	if got, want := filesMenuRow(m), "enter diff   e edit   ↑↓ move   tab bucket   r refresh   C-t shell   M-l lazygit   esc close"; got != want {
		t.Errorf("menu = %q, want %q", got, want)
	}
}
