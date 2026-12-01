package git

import (
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/petersng/bosun/internal/testutil"
	"github.com/petersng/bosun/internal/xexec"
)

// A "no changes" summary over uncommitted edits would send the user looking elsewhere.
func TestDiffStatCountsUncommittedWork(t *testing.T) {
	repo, r := newRepo(t), realRunner(t)
	wt := filepath.Join(t.TempDir(), "wt")
	if err := Add(ctx(t), r, repo, wt, "you/email", "main", true); err != nil {
		t.Fatal(err)
	}
	writeFile(t, wt, "committed.txt", "one\n")
	commitAll(t, wt, "committed work")
	writeFile(t, wt, "committed.txt", "one\ntwo\n")

	c, err := DiffStat(ctx(t), r, wt, "main")
	if err != nil {
		t.Fatalf("DiffStat: %v", err)
	}
	if c.Files != 1 || c.Insertions != 2 {
		t.Errorf("Changes = %+v, want 1 file and 2 insertions: uncommitted work counts too", c)
	}
	if !strings.Contains(c.Stat, "committed.txt") {
		t.Errorf("Stat = %q, want it to name the changed file", c.Stat)
	}
}

// A base that moved on is compared at the merge base, so its new commits never read as deletions.
func TestDiffStatIgnoresCommitsAddedToBase(t *testing.T) {
	repo, r := newRepo(t), realRunner(t)
	wt := filepath.Join(t.TempDir(), "wt")
	if err := Add(ctx(t), r, repo, wt, "you/email", "main", true); err != nil {
		t.Fatal(err)
	}
	// A commit lands on main after the worktree branched off it.
	writeFile(t, repo, "mainline.txt", "shipped elsewhere\n")
	commitAll(t, repo, "someone else's work")

	c, err := DiffStat(ctx(t), r, wt, "main")
	if err != nil {
		t.Fatalf("DiffStat: %v", err)
	}
	if c.Files != 0 || c.Deletions != 0 {
		t.Errorf("Changes = %+v, want nothing: a moved base must not read as this task's deletions", c)
	}
}

// A git failure must not read as a zero summary, which renders as "no changes".
func TestDiffStatReportsAnUnreadableRepo(t *testing.T) {
	r := testutil.FakeRunner(map[testutil.Key]testutil.Result{
		{Dir: "/wt", Line: "git --no-optional-locks diff --stat --merge-base main --"}: {Err: errors.New("fatal: detected dubious ownership")},
	})
	if _, err := DiffStat(ctx(t), r, "/wt", "main"); err == nil {
		t.Fatal("DiffStat on a repo git could not read returned no error")
	}
}

// The summary and the pager text must come from the same comparison.
func TestDiffStatAndDiffAgreeOnWhatChanged(t *testing.T) {
	repo, r := newRepo(t), realRunner(t)
	wt := filepath.Join(t.TempDir(), "wt")
	if err := Add(ctx(t), r, repo, wt, "you/email", "main", true); err != nil {
		t.Fatal(err)
	}
	writeFile(t, repo, "mainline.txt", "shipped elsewhere\n")
	commitAll(t, repo, "someone else's work")
	writeFile(t, wt, "agent.txt", "agent work\n")
	commitAll(t, wt, "the agent's work")

	c, err := DiffStat(ctx(t), r, wt, "main")
	if err != nil {
		t.Fatalf("DiffStat: %v", err)
	}
	out, err := Diff(ctx(t), r, wt, "main")
	if err != nil {
		t.Fatalf("Diff: %v", err)
	}
	text := string(out)
	// The summary is pinned to the one file the worktree changed before the
	// two are compared, so agreement cannot be satisfied by both reading empty.
	if c.Files != 1 || c.Insertions != 1 {
		t.Errorf("Changes = %+v, want 1 file and 1 insertion: the worktree's own commit", c)
	}
	if (c.Files > 0) != (strings.TrimSpace(text) != "") {
		t.Fatalf("summary (%+v) and diff text (%q) disagree about whether anything changed", c, text)
	}
	if !strings.Contains(text, "agent.txt") || strings.Contains(text, "mainline.txt") {
		t.Errorf("diff = %q, want only the worktree's own change", text)
	}
}

// The reflog entry a real `git branch -m` leaves is read as rename evidence.
func TestRenamedFromDetectsARename(t *testing.T) {
	repo, r := newRepo(t), realRunner(t)
	wt := filepath.Join(t.TempDir(), "wt")
	if err := Add(ctx(t), r, repo, wt, "you/email", "main", true); err != nil {
		t.Fatal(err)
	}
	if _, err := r(ctx(t), wt, "git", "branch", "-m", "you/email", "you/email-renamed"); err != nil {
		t.Fatal(err)
	}

	ok, err := RenamedFrom(ctx(t), r, repo, "you/email", "you/email-renamed")
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Error("RenamedFrom = false, want true after a real git branch -m")
	}
}

func TestRenamedFromReportsFalseForABranchNeverRenamed(t *testing.T) {
	repo, r := newRepo(t), realRunner(t)
	if err := Add(ctx(t), r, repo, filepath.Join(t.TempDir(), "wt"), "you/x", "main", true); err != nil {
		t.Fatal(err)
	}

	ok, err := RenamedFrom(ctx(t), r, repo, "you/old", "you/x")
	if err != nil {
		t.Fatal(err)
	}
	if ok {
		t.Error("RenamedFrom = true, want false: you/x was created, never renamed")
	}
}

// A commit after the rename must not hide the rename entry beneath it.
func TestRenamedFromScansEveryEntry(t *testing.T) {
	repo, r := newRepo(t), realRunner(t)
	wt := filepath.Join(t.TempDir(), "wt")
	if err := Add(ctx(t), r, repo, wt, "you/email", "main", true); err != nil {
		t.Fatal(err)
	}
	if _, err := r(ctx(t), wt, "git", "branch", "-m", "you/email", "you/email-renamed"); err != nil {
		t.Fatal(err)
	}
	writeFile(t, wt, "work.txt", "more\n")
	commitAll(t, wt, "work after the rename")

	ok, err := RenamedFrom(ctx(t), r, repo, "you/email", "you/email-renamed")
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Error("RenamedFrom = false, want true: a later commit must not hide the rename entry")
	}
}

// An empty reflog (core.logAllRefUpdates=false) reports false rather than an error.
func TestRenamedFromReportsFalseForAnEmptyReflog(t *testing.T) {
	repo, r := newRepo(t), realRunner(t)
	if _, err := r(ctx(t), repo, "git", "config", "core.logAllRefUpdates", "false"); err != nil {
		t.Fatal(err)
	}
	wt := filepath.Join(t.TempDir(), "wt")
	if err := Add(ctx(t), r, repo, wt, "you/email", "main", true); err != nil {
		t.Fatal(err)
	}
	if _, err := r(ctx(t), wt, "git", "branch", "-m", "you/email", "you/email-renamed"); err != nil {
		t.Fatal(err)
	}

	ok, err := RenamedFrom(ctx(t), r, repo, "you/email", "you/email-renamed")
	if err != nil {
		t.Fatal(err)
	}
	if ok {
		t.Error("RenamedFrom = true, want false: reflogs are disabled, so no evidence exists")
	}
}

// git diff never reports untracked files, so only staged or modified ones count.
func TestDiffStatSkipsUntrackedFiles(t *testing.T) {
	repo, r := newRepo(t), realRunner(t)
	wt := filepath.Join(t.TempDir(), "wt")
	if err := Add(ctx(t), r, repo, wt, "you/email", "main", true); err != nil {
		t.Fatal(err)
	}
	writeFile(t, wt, "untracked.txt", "x\n")

	c, err := DiffStat(ctx(t), r, wt, "main")
	if err != nil {
		t.Fatalf("DiffStat: %v", err)
	}
	if c.Files != 0 {
		t.Errorf("Changes = %+v, want nothing: git diff does not report untracked files", c)
	}
	cmd := exec.Command("git", "add", "-A")
	cmd.Dir = wt
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git add: %v\n%s", err, out)
	}
	if c, err = DiffStat(ctx(t), r, wt, "main"); err != nil || c.Files != 1 {
		t.Errorf("Changes after staging = %+v (err %v), want 1 file", c, err)
	}
}

// An unresolvable upstream reads as "" without failing the head lookup.
func TestHeadAndUpstreamReadsBothOrEmpty(t *testing.T) {
	r := testutil.FakeRunner(map[testutil.Key]testutil.Result{
		{Dir: "/wt", Line: "git rev-parse HEAD"}:        {Stdout: "abc123\n"},
		{Dir: "/wt", Line: "git rev-parse @{upstream}"}: {Err: &xexec.ExitError{Code: 128, Stderr: "no upstream configured"}},
	})
	head, upstream := HeadAndUpstream(context.Background(), r, "/wt")
	if head != "abc123" || upstream != "" {
		t.Errorf("HeadAndUpstream = %q, %q, want abc123 and empty", head, upstream)
	}
}

// The bar's * counts staged or unstaged changes, never untracked files.
func TestHasTrackedChangesIgnoresUntrackedFiles(t *testing.T) {
	const line = "git --no-optional-locks status --porcelain=v1 --untracked-files=no"
	for _, c := range []struct {
		out  string
		want bool
	}{{"", false}, {" M main.go\n", true}, {"A  new.go\n", true}} {
		r := testutil.FakeRunner(map[testutil.Key]testutil.Result{{Dir: "/wt", Line: line}: {Stdout: c.out}})
		if got := HasTrackedChanges(context.Background(), r, "/wt"); got != c.want {
			t.Errorf("status %q: HasTrackedChanges = %v, want %v", c.out, got, c.want)
		}
	}
}

// Every polled diff passes --no-optional-locks so none holds index.lock against an agent.
func TestDiffNeverTakesTheIndexLock(t *testing.T) {
	var ran []string
	r := recorder(func(context.Context, string, string, ...string) ([]byte, error) { return nil, nil }, &ran)
	const want = "git --no-optional-locks "
	for _, c := range []struct {
		name string
		run  func() error
	}{
		{"Diff", func() error { _, err := Diff(ctx(t), r, "/wt", "main"); return err }},
		{"DiffStat", func() error { _, err := DiffStat(ctx(t), r, "/wt", "main"); return err }},
		{"Files", func() error { _, err := Files(ctx(t), r, "/wt", "main"); return err }},
		{"FileDiff committed", func() error {
			_, err := FileDiff(ctx(t), r, "/wt", "main", Committed, FileChange{Path: "a.go", Code: 'M'})
			return err
		}},
		{"FileDiff staged", func() error {
			_, err := FileDiff(ctx(t), r, "/wt", "main", Staged, FileChange{Path: "a.go", Code: 'M'})
			return err
		}},
		{"FileDiff unstaged", func() error {
			_, err := FileDiff(ctx(t), r, "/wt", "main", Unstaged, FileChange{Path: "a.go", Code: 'M'})
			return err
		}},
		{"FileDiff untracked", func() error {
			_, err := FileDiff(ctx(t), r, "/wt", "main", Unstaged, FileChange{Path: "a.go", Code: '?'})
			return err
		}},
		{"FileDiff conflicted", func() error {
			_, err := FileDiff(ctx(t), r, "/wt", "main", Unstaged, FileChange{Path: "a.go", Code: 'U'})
			return err
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			ran = nil
			if err := c.run(); err != nil {
				t.Fatalf("%s: %v", c.name, err)
			}
			if len(ran) == 0 {
				t.Fatalf("%s ran no git at all", c.name)
			}
			for _, line := range ran {
				if !strings.HasPrefix(line, want) {
					t.Errorf("%s ran %q, want it to start with %q", c.name, line, want)
				}
			}
		})
	}
}

// A failed status is an error from TrackedChanges, though HasTrackedChanges reads it as clean.
func TestTrackedChangesReportsAFailedStatus(t *testing.T) {
	r := func(context.Context, string, string, ...string) ([]byte, error) { return nil, errors.New("boom") }
	if _, err := TrackedChanges(context.Background(), r, "/wt"); err == nil {
		t.Error("TrackedChanges hid a failed status")
	}
}
