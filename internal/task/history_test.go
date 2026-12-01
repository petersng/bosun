package task

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/petersng/bosun/internal/gh"
)

func names(entries []BranchEntry) []string {
	out := make([]string, len(entries))
	for i, e := range entries {
		out[i] = e.Name
	}
	return out
}

func TestReadHistoryMissingFileHasCurrentBranch(t *testing.T) {
	f := &File{Branch: "you/email"}
	got := ReadHistory(t.TempDir(), f)
	want := History{Version: historyVersion, Branches: []BranchEntry{{Name: "you/email"}}}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Fatalf("history (-want +got):\n%s", diff)
	}
}

func TestReadHistoryCorruptOrNewerVersionFallsBack(t *testing.T) {
	for _, content := range []string{"{", `{"version":99,"branches":[{"name":"other"}]}`} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, HistoryFileName), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		got := ReadHistory(dir, &File{Branch: "you/email"})
		if g := names(got.Branches); len(g) != 1 || g[0] != "you/email" {
			t.Errorf("content %q: branches = %v, want only you/email", content, g)
		}
	}
}

func TestUpdateHistoryWritesOnlyOnChange(t *testing.T) {
	dir := t.TempDir()
	f := &File{Branch: "you/email"}
	if _, err := UpdateHistory(dir, f, func(*History) bool { return false }); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, HistoryFileName)); !os.IsNotExist(err) {
		t.Fatalf("history file exists after no-op update: %v", err)
	}
	if _, err := UpdateHistory(dir, f, func(h *History) bool { return h.Touch("you/b", time.Now()) }); err != nil {
		t.Fatal(err)
	}
	if got := ReadHistory(dir, f); len(got.Branches) != 2 {
		t.Fatalf("branches = %v, want 2", names(got.Branches))
	}
}

func TestRecordPRReplacesSameNumber(t *testing.T) {
	now := time.Date(2026, 11, 5, 0, 0, 0, 0, time.UTC)
	h := History{}
	pr := RecordedPR{NameWithOwner: "o/r", Number: 7, Title: "old", State: gh.StateOpen}
	if !h.RecordPR("b", pr, now) {
		t.Fatal("first record reported no change")
	}
	if h.RecordPR("b", pr, now) {
		t.Error("identical PR reported a change")
	}
	pr.Title, pr.State = "new", gh.StateMerged
	if !h.RecordPR("b", pr, now) {
		t.Fatal("changed PR reported no change")
	}
	if h.RecordPR("b", pr, now.Add(time.Hour)) {
		t.Error("identical PR with a later now reported a change")
	}
	h.RecordPR("b", RecordedPR{NameWithOwner: "o/r", Number: 8}, now)
	got := h.Branches[0].PRs
	if len(got) != 2 || got[0].Title != "new" || got[0].State != gh.StateMerged || got[1].Number != 8 {
		t.Fatalf("PRs = %+v", got)
	}
}

func TestRenameMergesEntries(t *testing.T) {
	t1 := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	t2 := t1.Add(time.Hour)
	h := History{Branches: []BranchEntry{
		{Name: "a", FirstSeen: t1, LastSeen: t1, PRs: []RecordedPR{{NameWithOwner: "o/r", Number: 1, Title: "old"}, {NameWithOwner: "o/r", Number: 3}}},
		{Name: "b", FirstSeen: t2, LastSeen: t2, PRs: []RecordedPR{{NameWithOwner: "o/r", Number: 2}, {NameWithOwner: "o/r", Number: 3}}},
	}}
	if !h.Rename("a", "b") {
		t.Fatal("rename reported no change")
	}
	if len(h.Branches) != 1 {
		t.Fatalf("branches = %v, want merged into one", names(h.Branches))
	}
	e := h.Branches[0]
	if e.Name != "b" || !e.FirstSeen.Equal(t1) || !e.LastSeen.Equal(t2) || len(e.PRs) != 3 {
		t.Fatalf("merged entry = %+v", e)
	}
	if h.Rename("missing", "x") {
		t.Error("renaming a missing branch reported a change")
	}

	h = History{Branches: []BranchEntry{{Name: "a"}}}
	h.Rename("a", "c")
	if got := names(h.Branches); len(got) != 1 || got[0] != "c" {
		t.Fatalf("in-place rename = %v", got)
	}
}

func TestOrderedPutsCurrentFirst(t *testing.T) {
	base := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	h := History{Branches: []BranchEntry{
		{Name: "old", LastSeen: base},
		{Name: "cur", LastSeen: base},
		{Name: "new", LastSeen: base.Add(time.Hour)},
		{Name: "also-old", LastSeen: base},
	}}
	want := []string{"cur", "new", "also-old", "old"}
	if diff := cmp.Diff(want, names(h.Ordered("cur"))); diff != "" {
		t.Fatalf("order (-want +got):\n%s", diff)
	}
	if got := h.Others("cur"); got != 3 {
		t.Errorf("Others = %d, want 3", got)
	}
}

func TestUpdateHistoryConcurrentWritersKeepBoth(t *testing.T) {
	dir := t.TempDir()
	f := &File{Branch: "cur"}
	const n = 20
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			branch := fmt.Sprintf("b%d", i)
			if _, err := UpdateHistory(dir, f, func(h *History) bool { return h.Touch(branch, time.Now()) }); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if got := ReadHistory(dir, f); len(got.Branches) != n+1 {
		t.Fatalf("branches = %d, want %d", len(got.Branches), n+1)
	}
}

func TestRecordedPRFromAndLookup(t *testing.T) {
	pr := gh.PR{Number: 7, URL: "https://github.com/o/r/pull/7", Title: "Seven", State: gh.StateOpen}
	rec, ok := RecordedPRFrom("api", pr)
	want := RecordedPR{Repo: "api", NameWithOwner: "o/r", Number: 7, URL: pr.URL, Title: "Seven", State: gh.StateOpen}
	if !ok || rec != want {
		t.Errorf("RecordedPRFrom = %+v, %v, want %+v", rec, ok, want)
	}
	if _, ok := RecordedPRFrom("api", gh.PR{URL: "nope"}); ok {
		t.Error("RecordedPRFrom accepted a non-PR URL")
	}
	h := History{}
	h.RecordPR("b", rec, time.Now())
	if got, ok := h.PR("b", "o/r", 7); !ok || got != rec {
		t.Errorf("PR = %+v, %v, want %+v", got, ok, rec)
	}
	for _, miss := range []struct {
		branch, repo string
		number       int
	}{{"other", "o/r", 7}, {"b", "x/y", 7}, {"b", "o/r", 8}} {
		if _, ok := h.PR(miss.branch, miss.repo, miss.number); ok {
			t.Errorf("PR(%+v) found a PR", miss)
		}
	}
}

func TestUpdateHistoryNeverOverwritesNewerVersion(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, HistoryFileName)
	const newer = `{"version":99,"branches":[{"name":"other"}]}`
	if err := os.WriteFile(path, []byte(newer), 0o600); err != nil {
		t.Fatal(err)
	}
	h, err := UpdateHistory(dir, &File{Branch: "cur"}, func(h *History) bool { return h.Touch("x", time.Now()) })
	if err != nil {
		t.Fatal(err)
	}
	if got := names(h.Branches); len(got) != 1 || got[0] != "cur" {
		t.Errorf("returned branches = %v", got)
	}
	if data, _ := os.ReadFile(path); string(data) != newer {
		t.Errorf("file overwritten: %s", data)
	}
}

func TestEmptyBranchIsIgnored(t *testing.T) {
	now := time.Now()
	if got := ReadHistory(t.TempDir(), &File{}); len(got.Branches) != 0 {
		t.Errorf("ReadHistory branches = %v, want none", names(got.Branches))
	}
	h := History{}
	if h.Touch("", now) || h.RecordPR("", RecordedPR{Number: 1}, now) || len(h.Branches) != 0 {
		t.Errorf("empty branch changed history: %+v", h)
	}
}

func TestTouchBackfillsAndBumps(t *testing.T) {
	t1 := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	t2 := t1.Add(time.Hour)
	h := History{Branches: []BranchEntry{{Name: "a"}}}
	if !h.Touch("a", t1) {
		t.Fatal("touching a zero entry reported no change")
	}
	if e := h.Branches[0]; !e.FirstSeen.Equal(t1) || !e.LastSeen.Equal(t1) {
		t.Fatalf("entry = %+v, want both times %v", e, t1)
	}
	if h.Touch("a", t1) {
		t.Error("same time reported a change")
	}
	if !h.Touch("a", t2) {
		t.Fatal("later time reported no change")
	}
	if e := h.Branches[0]; !e.FirstSeen.Equal(t1) || !e.LastSeen.Equal(t2) {
		t.Fatalf("entry = %+v, want first %v last %v", e, t1, t2)
	}
}
