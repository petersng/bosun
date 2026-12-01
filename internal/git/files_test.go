package git

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/petersng/bosun/internal/testutil"
	"github.com/petersng/bosun/internal/xexec"
)

// Every change sorts into its bucket: committed (modify, add, delete, rename), staged,
// unstaged, untracked and re-edited.
func TestFilesSortsEveryChangeIntoItsBucket(t *testing.T) {
	dir := t.TempDir()
	testutil.NewGitRepo(t, dir, map[string]string{
		"keep.go":   "package main\n",
		"gone.go":   "package gone\n\nfunc Gone() int { return 1 }\n",
		"old.go":    "package old\n\nfunc Old() int { return 2 }\n",
		"stable.go": "package stable\n\nfunc Stable() int { return 4 }\n",
	})
	r := realRunner(t)

	run(t, dir, "git", "checkout", "-q", "-b", "task")
	writeFile(t, dir, "keep.go", "package main\n\nfunc keep() {}\n")
	writeFile(t, dir, "added.go", "package added\n\nfunc Added() int { return 3 }\n")
	if err := os.Remove(filepath.Join(dir, "gone.go")); err != nil {
		t.Fatal(err)
	}
	run(t, dir, "git", "mv", "old.go", "moved.go")
	commitAll(t, dir, "task changes")

	writeFile(t, dir, "staged.go", "package main\n")
	run(t, dir, "git", "add", "staged.go")

	// A rename staged but not yet committed carries its OldPath from the
	// porcelain read alone, on the staged side only.
	run(t, dir, "git", "mv", "stable.go", "stable2.go")

	writeFile(t, dir, "keep.go", "package main\n\nfunc keep() { /* more */ }\n")

	writeFile(t, dir, "scratch.txt", "temp")

	writeFile(t, dir, "both.go", "package main\n")
	run(t, dir, "git", "add", "both.go")
	writeFile(t, dir, "both.go", "package main\n\n// changed\n")

	got, err := Files(ctx(t), r, dir, "main")
	if err != nil {
		t.Fatal(err)
	}
	if got.CommittedUnknown != "" {
		t.Errorf("CommittedUnknown = %q, want empty: main resolves fine", got.CommittedUnknown)
	}

	wantCommitted := map[string]FileChange{
		"keep.go":  {Path: "keep.go", Code: 'M'},
		"added.go": {Path: "added.go", Code: 'A'},
		"gone.go":  {Path: "gone.go", Code: 'D'},
		"moved.go": {Path: "moved.go", OldPath: "old.go", Code: 'R'},
	}
	if len(got.Committed) != len(wantCommitted) {
		t.Fatalf("Committed = %+v, want %d entries matching %+v", got.Committed, len(wantCommitted), wantCommitted)
	}
	for _, c := range got.Committed {
		if want, ok := wantCommitted[c.Path]; !ok || c != want {
			t.Errorf("Committed has %+v, want %+v", c, want)
		}
	}

	for _, want := range []FileChange{
		{Path: "staged.go", Code: 'A'},
		{Path: "both.go", Code: 'A'},
		{Path: "stable2.go", OldPath: "stable.go", Code: 'R'},
	} {
		if !slices.Contains(got.Staged, want) {
			t.Errorf("Staged = %+v, want it to contain %+v", got.Staged, want)
		}
	}
	for _, want := range []FileChange{{Path: "keep.go", Code: 'M'}, {Path: "both.go", Code: 'M'}, {Path: "scratch.txt", Code: '?'}} {
		if !slices.Contains(got.Unstaged, want) {
			t.Errorf("Unstaged = %+v, want it to contain %+v", got.Unstaged, want)
		}
	}
}

// A conflict must never show as ready to commit.
func TestFilesMarksAConflictUnstaged(t *testing.T) {
	dir := t.TempDir()
	testutil.NewGitRepo(t, dir, map[string]string{"c.go": "line1\nline2\nline3\n"})
	r := realRunner(t)

	run(t, dir, "git", "checkout", "-q", "-b", "feature")
	writeFile(t, dir, "c.go", "line1\nfeature\nline3\n")
	commitAll(t, dir, "feature change")

	run(t, dir, "git", "checkout", "-q", "main")
	writeFile(t, dir, "c.go", "line1\nmain\nline3\n")
	commitAll(t, dir, "main change")

	merge := exec.Command("git", "merge", "feature")
	merge.Dir = dir
	merge.CombinedOutput() // a conflict is expected; the exit code is not the point

	got, err := Files(ctx(t), r, dir, "main")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(got.Unstaged, FileChange{Path: "c.go", Code: 'U'}) {
		t.Errorf("Unstaged = %+v, want c.go U", got.Unstaged)
	}
	for _, c := range got.Staged {
		if c.Path == "c.go" {
			t.Errorf("Staged = %+v, want no c.go: a conflict is never ready to commit", got.Staged)
		}
	}
}

// The index and working tree need no base, so they still come back.
func TestFilesWithAnUnknownBaseStillListsTheWorktree(t *testing.T) {
	dir := t.TempDir()
	testutil.NewGitRepo(t, dir, map[string]string{"a.go": "package main\n"})
	r := realRunner(t)
	writeFile(t, dir, "a.go", "package main\n\nfunc a() {}\n")

	got, err := Files(ctx(t), r, dir, "nosuch")
	if err != nil {
		t.Fatalf("an unresolvable base must not fail Files: %v", err)
	}
	if got.CommittedUnknown == "" {
		t.Error("CommittedUnknown = \"\", want a reason the base could not be read")
	}
	if got.Committed != nil {
		t.Errorf("Committed = %+v, want nil with an unresolvable base", got.Committed)
	}
	if !slices.Contains(got.Unstaged, FileChange{Path: "a.go", Code: 'M'}) {
		t.Errorf("Unstaged = %+v, want a.go M even though the base could not be read", got.Unstaged)
	}
}

// Files refuses an option-lookalike base before any git subprocess runs.
func TestFilesRejectsAnInvalidBase(t *testing.T) {
	var calls []string
	r := recorder(testutil.FakeRunner(nil), &calls)
	if _, err := Files(ctx(t), r, "/wt", "bad\x01ref"); err == nil {
		t.Error("Files with an invalid base = nil error, want a refusal")
	}
	if len(calls) != 0 {
		t.Errorf("calls = %v, want none: an invalid base must be refused before any subprocess runs", calls)
	}
}

// Committed is HEAD against the merge base of base and HEAD, colored for a pager.
func TestFileDiffCommittedArgv(t *testing.T) {
	r := testutil.FakeRunner(map[testutil.Key]testutil.Result{
		{Dir: "/wt", Line: "git --no-optional-locks diff --color=always --merge-base main HEAD -- a.go"}: {Stdout: "diff\n"},
	})
	out, err := FileDiff(ctx(t), r, "/wt", "main", Committed, FileChange{Path: "a.go", Code: 'M'})
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != "diff\n" {
		t.Errorf("out = %q, want the recorded diff", out)
	}
}

// Both paths are passed so git's diff shows the rename header.
func TestFileDiffCommittedRenameArgv(t *testing.T) {
	r := testutil.FakeRunner(map[testutil.Key]testutil.Result{
		{Dir: "/wt", Line: "git --no-optional-locks diff --color=always --merge-base main HEAD -- old.go new.go"}: {Stdout: "diff\n"},
	})
	if _, err := FileDiff(ctx(t), r, "/wt", "main", Committed, FileChange{Path: "new.go", OldPath: "old.go", Code: 'R'}); err != nil {
		t.Fatal(err)
	}
}

// The staged bucket diffs the index against HEAD.
func TestFileDiffStagedArgv(t *testing.T) {
	r := testutil.FakeRunner(map[testutil.Key]testutil.Result{
		{Dir: "/wt", Line: "git --no-optional-locks diff --color=always --cached -- a.go"}: {Stdout: "diff\n"},
	})
	if _, err := FileDiff(ctx(t), r, "/wt", "main", Staged, FileChange{Path: "a.go", Code: 'M'}); err != nil {
		t.Fatal(err)
	}
}

func TestFileDiffStagedRenameArgv(t *testing.T) {
	r := testutil.FakeRunner(map[testutil.Key]testutil.Result{
		{Dir: "/wt", Line: "git --no-optional-locks diff --color=always --cached -- old.go new.go"}: {Stdout: "diff\n"},
	})
	if _, err := FileDiff(ctx(t), r, "/wt", "main", Staged, FileChange{Path: "new.go", OldPath: "old.go", Code: 'R'}); err != nil {
		t.Fatal(err)
	}
}

// Unstaged is the worktree against the index.
func TestFileDiffUnstagedArgv(t *testing.T) {
	r := testutil.FakeRunner(map[testutil.Key]testutil.Result{
		{Dir: "/wt", Line: "git --no-optional-locks diff --color=always -- a.go"}: {Stdout: "diff\n"},
	})
	if _, err := FileDiff(ctx(t), r, "/wt", "main", Unstaged, FileChange{Path: "a.go", Code: 'M'}); err != nil {
		t.Fatal(err)
	}
}

// An untracked file's diff treats exit 1 as success, since --no-index exits 1 when it
// finds differences.
func TestFileDiffUntrackedArgvTreatsExitOneAsSuccess(t *testing.T) {
	r := testutil.FakeRunner(map[testutil.Key]testutil.Result{
		{Dir: "/wt", Line: "git --no-optional-locks diff --color=always --no-index -- /dev/null a.go"}: {
			Stdout: "diff\n",
			Err:    &xexec.ExitError{Code: 1},
		},
	})
	out, err := FileDiff(ctx(t), r, "/wt", "main", Unstaged, FileChange{Path: "a.go", Code: '?'})
	if err != nil {
		t.Fatalf("FileDiff on --no-index exit 1 = %v, want success", err)
	}
	if string(out) != "diff\n" {
		t.Errorf("out = %q, want the recorded diff", out)
	}
}

func TestFileDiffUntrackedArgvReportsOtherFailures(t *testing.T) {
	r := testutil.FakeRunner(map[testutil.Key]testutil.Result{
		{Dir: "/wt", Line: "git --no-optional-locks diff --color=always --no-index -- /dev/null a.go"}: {
			Err: &xexec.ExitError{Code: 2},
		},
	})
	if _, err := FileDiff(ctx(t), r, "/wt", "main", Unstaged, FileChange{Path: "a.go", Code: '?'}); err == nil {
		t.Error("FileDiff on --no-index exit 2 = nil error, want a failure")
	}
}

// A conflict carries no OldPath, so it never takes the rename shape.
func TestFileDiffConflictArgv(t *testing.T) {
	r := testutil.FakeRunner(map[testutil.Key]testutil.Result{
		{Dir: "/wt", Line: "git --no-optional-locks diff --color=always -- a.go"}: {Stdout: "diff\n"},
	})
	if _, err := FileDiff(ctx(t), r, "/wt", "main", Unstaged, FileChange{Path: "a.go", Code: 'U'}); err != nil {
		t.Fatal(err)
	}
}

func TestFileDiffRejectsAnInvalidBaseForCommitted(t *testing.T) {
	var calls []string
	r := recorder(testutil.FakeRunner(nil), &calls)
	if _, err := FileDiff(ctx(t), r, "/wt", "bad\x01ref", Committed, FileChange{Path: "a.go", Code: 'M'}); err == nil {
		t.Error("FileDiff with an invalid base = nil error, want a refusal")
	}
	if len(calls) != 0 {
		t.Errorf("calls = %v, want none: an invalid base must be refused before any subprocess runs", calls)
	}
}

// Only the committed bucket compares against base, so only it validates base.
func TestFileDiffIgnoresAnInvalidBaseOutsideCommitted(t *testing.T) {
	r := testutil.FakeRunner(map[testutil.Key]testutil.Result{
		{Dir: "/wt", Line: "git --no-optional-locks diff --color=always --cached -- a.go"}: {Stdout: "diff\n"},
	})
	if _, err := FileDiff(ctx(t), r, "/wt", "bad\x01ref", Staged, FileChange{Path: "a.go", Code: 'M'}); err != nil {
		t.Errorf("FileDiff for Staged with an invalid base = %v, want nil: staged never compares against base", err)
	}
}

// Committed compares HEAD against the merge base, never the uncommitted edits on top.
func TestFileDiffOfACommittedFileShowsOnlyTheCommittedHunk(t *testing.T) {
	dir := t.TempDir()
	testutil.NewGitRepo(t, dir, map[string]string{"a.go": "one\n"})
	r := realRunner(t)
	run(t, dir, "git", "checkout", "-q", "-b", "task")
	writeFile(t, dir, "a.go", "one\ntwo\n")
	commitAll(t, dir, "add two")
	writeFile(t, dir, "a.go", "one\ntwo\nthree\n") // uncommitted; must not appear

	out, err := FileDiff(ctx(t), r, dir, "main", Committed, FileChange{Path: "a.go", Code: 'M'})
	if err != nil {
		t.Fatal(err)
	}
	text := string(out)
	if !strings.Contains(text, "two") {
		t.Errorf("diff = %q, want the committed hunk", text)
	}
	if strings.Contains(text, "three") {
		t.Errorf("diff = %q, want no uncommitted hunk", text)
	}
	if !strings.Contains(text, "\x1b[") {
		t.Errorf("diff = %q, want ANSI color from --color=always", text)
	}
}

func TestFileDiffOfAStagedFileShowsOnlyTheIndexHunk(t *testing.T) {
	dir := t.TempDir()
	testutil.NewGitRepo(t, dir, map[string]string{"a.go": "one\n"})
	r := realRunner(t)
	writeFile(t, dir, "a.go", "one\nstaged\n")
	run(t, dir, "git", "add", "a.go")
	writeFile(t, dir, "a.go", "one\nstaged\nunstaged\n") // unstaged; must not appear

	out, err := FileDiff(ctx(t), r, dir, "main", Staged, FileChange{Path: "a.go", Code: 'M'})
	if err != nil {
		t.Fatal(err)
	}
	text := string(out)
	if !strings.Contains(text, "staged") {
		t.Errorf("diff = %q, want the index hunk", text)
	}
	if strings.Contains(text, "unstaged") {
		t.Errorf("diff = %q, want no worktree hunk beyond the index", text)
	}
}

// An already-staged change shows as context, not as an addition.
func TestFileDiffOfAnUnstagedFileShowsOnlyTheWorktreeHunk(t *testing.T) {
	dir := t.TempDir()
	testutil.NewGitRepo(t, dir, map[string]string{"a.go": "one\n"})
	r := realRunner(t)
	writeFile(t, dir, "a.go", "one\nstaged\n")
	run(t, dir, "git", "add", "a.go")
	writeFile(t, dir, "a.go", "one\nstaged\nunstaged\n")

	out, err := FileDiff(ctx(t), r, dir, "main", Unstaged, FileChange{Path: "a.go", Code: 'M'})
	if err != nil {
		t.Fatal(err)
	}
	if text := string(out); !strings.Contains(text, "unstaged") {
		t.Errorf("diff = %q, want the worktree hunk", text)
	}
}

func TestFileDiffOfAnUntrackedFileShowsTheWholeFileAsAdded(t *testing.T) {
	dir := t.TempDir()
	testutil.NewGitRepo(t, dir, nil)
	r := realRunner(t)
	writeFile(t, dir, "new.txt", "hello\n")

	out, err := FileDiff(ctx(t), r, dir, "main", Unstaged, FileChange{Path: "new.txt", Code: '?'})
	if err != nil {
		t.Fatalf("FileDiff on an untracked file returned an error even though exit 1 means success: %v", err)
	}
	if !strings.Contains(string(out), "hello") {
		t.Errorf("diff = %q, want the new file's content as an addition", out)
	}
}

// Explicit pathspecs for both paths keep git's rename detection firing.
func TestFileDiffOfACommittedRenameShowsTheRenameHeader(t *testing.T) {
	dir := t.TempDir()
	testutil.NewGitRepo(t, dir, map[string]string{"old.go": "package main\n\nfunc Old() int { return 1 }\n"})
	r := realRunner(t)
	run(t, dir, "git", "checkout", "-q", "-b", "task")
	run(t, dir, "git", "mv", "old.go", "new.go")
	commitAll(t, dir, "rename")

	out, err := FileDiff(ctx(t), r, dir, "main", Committed, FileChange{Path: "new.go", OldPath: "old.go", Code: 'R'})
	if err != nil {
		t.Fatal(err)
	}
	text := string(out)
	if !strings.Contains(text, "rename from old.go") || !strings.Contains(text, "rename to new.go") {
		t.Errorf("diff = %q, want a rename header", text)
	}
}

func TestFileDiffOfAConflictReturnsGitsCombinedDiff(t *testing.T) {
	dir := t.TempDir()
	testutil.NewGitRepo(t, dir, map[string]string{"c.go": "line1\nline2\nline3\n"})
	r := realRunner(t)

	run(t, dir, "git", "checkout", "-q", "-b", "feature")
	writeFile(t, dir, "c.go", "line1\nfeature\nline3\n")
	commitAll(t, dir, "feature change")

	run(t, dir, "git", "checkout", "-q", "main")
	writeFile(t, dir, "c.go", "line1\nmain\nline3\n")
	commitAll(t, dir, "main change")

	merge := exec.Command("git", "merge", "feature")
	merge.Dir = dir
	merge.CombinedOutput() // a conflict is expected; the exit code is not the point

	out, err := FileDiff(ctx(t), r, dir, "main", Unstaged, FileChange{Path: "c.go", Code: 'U'})
	if err != nil {
		t.Fatal(err)
	}
	text := string(out)
	if !strings.Contains(text, "<<<<<<<") || !strings.Contains(text, ">>>>>>>") {
		t.Errorf("diff = %q, want conflict markers from git's combined diff", text)
	}
}
