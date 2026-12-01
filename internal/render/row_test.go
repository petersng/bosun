package render

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/petersng/bosun/internal/git"
	"github.com/petersng/bosun/internal/task"
)

// prunableTask reads running but has prunable worktrees, so the list calls it stale.
func prunableTask() task.Task {
	return task.Task{
		Slug:     "email",
		Status:   task.StatusRunning,
		Prunable: true,
		File:     &task.File{Slug: "email", Agent: "claude", Repos: []task.RepoRef{{Name: "backend"}}},
		Repos:    []task.RepoState{{Name: "backend"}},
	}
}

func TestTableShowsStaleForAPrunableTask(t *testing.T) {
	var buf bytes.Buffer
	if err := Table(&buf, []task.Task{prunableTask()}, false); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	if !strings.Contains(out, "stale") {
		t.Errorf("ls table does not show a prunable task as stale:\n%s", out)
	}
	if strings.Contains(out, "running") {
		t.Errorf("ls table still calls a prunable task running:\n%s", out)
	}
}

func TestTasksJSONCarriesStale(t *testing.T) {
	dtos := TasksJSON([]task.Task{prunableTask()})
	if len(dtos) != 1 {
		t.Fatalf("got %d rows, want 1", len(dtos))
	}
	if !dtos[0].Stale {
		t.Error("stale = false for a task whose worktrees are prunable")
	}
	if dtos[0].Status != string(task.StatusRunning) {
		t.Errorf("status = %q, want the derived status: stale is a separate field", dtos[0].Status)
	}

	data, err := json.Marshal(dtos[0])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"stale":true`) {
		t.Errorf("JSON row has no stale field: %s", data)
	}

	// A healthy task omits it entirely rather than carrying a false.
	healthy := prunableTask()
	healthy.Prunable = false
	data, err = json.Marshal(TasksJSON([]task.Task{healthy})[0])
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "stale") {
		t.Errorf("JSON row carries stale for a healthy task: %s", data)
	}
}

// RowFor ranks broken or orphan first, then stale, then interrupted setup, then the rest.
func TestRowForPrecedence(t *testing.T) {
	unreadable := []task.RepoState{{Name: "backend", Err: errors.New("exit 128: dubious ownership")}}
	cases := []struct {
		name      string
		task      task.Task
		wantLabel string
		wantGit   string
		wantStale bool
	}{
		{"broken", task.Task{Status: task.StatusBroken}, "broken", "?", false},
		{"orphan", task.Task{Status: task.StatusOrphan}, "orphan", "?", false},
		{
			"stale wins over a live status",
			task.Task{Status: task.StatusRunning, Prunable: true, File: &task.File{}},
			"stale", "clean", true,
		},
		{
			"stale with an unreadable repo shows ?",
			task.Task{Status: task.StatusRunning, Prunable: true, File: &task.File{}, Repos: unreadable},
			"stale", "?", true,
		},
		{
			"interrupted keeps its own label",
			task.Task{Status: task.StatusInterrupted, File: &task.File{}},
			"interrupted", "clean", false,
		},
		{
			"stale wins over interrupted too",
			task.Task{Status: task.StatusInterrupted, Prunable: true, File: &task.File{}},
			"stale", "clean", true,
		},
		{
			"idle carries its elapsed time",
			task.Task{Status: task.StatusIdle, Since: 2*time.Hour + 30*time.Minute, File: &task.File{}},
			"idle 2h30m", "clean", false,
		},
		{
			"unreachable repo keeps the status and marks git unknown",
			task.Task{Status: task.StatusIdle, File: &task.File{}, Repos: unreadable},
			"idle", "?", false,
		},
		{
			"git summary for a dirty task",
			task.Task{Status: task.StatusRunning, File: &task.File{}, Git: git.Status{Staged: 2, AheadBase: 1}},
			"running", "+2 ^1", false,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := RowFor(c.task)
			if got.Label != c.wantLabel || got.gitCell() != c.wantGit || got.Stale != c.wantStale {
				t.Errorf("RowFor = %+v, want label %q git %q stale %v", got, c.wantLabel, c.wantGit, c.wantStale)
			}
		})
	}
}

// RowFor names the workspace, worktree and branch, and dashes what a row with no task.json
// lacks.
func TestRowForNamesWorkspaceWorktreeAndBranch(t *testing.T) {
	cases := []struct {
		name                            string
		task                            task.Task
		wantWorkspace, wantTree, wantBr string
	}{
		{
			"generated slug",
			task.Task{Slug: "acme-api-happy-panda-0915", File: &task.File{Workspace: "acme-api", Branch: "you/email"}},
			"acme-api", "happy-panda-0915", "you/email",
		},
		{
			"hand-named slug",
			task.Task{Slug: "fix-timeout", File: &task.File{Workspace: "acme", Branch: "fix-timeout"}},
			"acme", "fix-timeout", "fix-timeout",
		},
		{"broken task", task.Task{Slug: "corrupt", Status: task.StatusBroken}, "-", "corrupt", "-"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := RowFor(c.task)
			if got.Workspace != c.wantWorkspace || got.Worktree != c.wantTree || got.Branch != c.wantBr {
				t.Errorf("RowFor = %+v, want workspace %q worktree %q branch %q", got, c.wantWorkspace, c.wantTree, c.wantBr)
			}
		})
	}
}

// RowFor shows the display name in WORKTREE, else the workspace-trimmed slug.
func TestRowForShowsTheDisplayNameInWorktree(t *testing.T) {
	cases := []struct {
		name     string
		task     task.Task
		wantTree string
	}{
		{
			"a name replaces the slug",
			task.Task{Slug: "acme-api-happy-panda-0915", Status: task.StatusRunning,
				File: &task.File{Workspace: "acme-api", Name: "socket reconnect"}},
			"socket reconnect",
		},
		{
			"no name leaves the trimmed slug",
			task.Task{Slug: "acme-api-happy-panda-0915", Status: task.StatusRunning,
				File: &task.File{Workspace: "acme-api"}},
			"happy-panda-0915",
		},
		{
			"broken task has no task.json to name it",
			task.Task{Slug: "corrupt", Status: task.StatusBroken},
			"corrupt",
		},
		{
			"orphan task has none either",
			task.Task{Slug: "email-notifications", Status: task.StatusOrphan, Session: "bosun/email-notifications"},
			"email-notifications",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := RowFor(c.task).Worktree; got != c.wantTree {
				t.Errorf("RowFor(%+v).Worktree = %q, want %q", c.task, got, c.wantTree)
			}
		})
	}
}

// RowFor marks a shell orphan in BRANCH and leaves every other row's BRANCH untouched.
func TestRowForMarksAShellOrphanInBranch(t *testing.T) {
	cases := []struct {
		name       string
		task       task.Task
		wantBranch string
	}{
		{
			"agent orphan",
			task.Task{Status: task.StatusOrphan, Slug: "bosun/email-notifications", Session: "bosun/email-notifications"},
			"-",
		},
		{
			"shell orphan",
			task.Task{Status: task.StatusOrphan, Slug: "bosun/email-notifications/shell", Session: "bosun/email-notifications/shell"},
			"shell",
		},
		{
			"a normal task keeps its own branch",
			task.Task{Status: task.StatusRunning, File: &task.File{Branch: "you/email"}},
			"you/email",
		},
		{
			"broken task never reads shell out of a session it has none of",
			task.Task{Status: task.StatusBroken, Slug: "corrupt"},
			"-",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := RowFor(c.task).Branch; got != c.wantBranch {
				t.Errorf("RowFor(%+v).Branch = %q, want %q", c.task, got, c.wantBranch)
			}
		})
	}
}

// A zero-width column is left out with its space, and Fixed still lands where PROMPT
// starts.
func TestLineLeavesOutAZeroWidthColumn(t *testing.T) {
	w := Widths{Workspace: 9, Worktree: 8, Branch: 6, Status: 6, Git: 3, Prompt: 6}
	line := HeaderRow.Line(w, Paint{}, false)
	if want := "WORKSPACE WORKTREE BRANCH STATUS GIT PROMPT"; line != want {
		t.Errorf("header = %q, want %q", line, want)
	}
	if got := strings.Index(line, "PROMPT"); got != w.Fixed() {
		t.Errorf("PROMPT starts at column %d, want Fixed() = %d", got, w.Fixed())
	}
}

// failedSetupTask is a task whose setup failed in one repo.
func failedSetupTask() task.Task {
	return task.Task{
		Slug: "email", Status: task.StatusIdle,
		File: &task.File{Setup: task.Setup{State: task.SetupFailed, Repos: map[string]task.RepoSetup{
			"backend": {State: task.SetupFailed},
		}}},
	}
}

// A flagged row leads with its marker, and an unflagged row leaves that column blank.
func TestLineLeadsAFlaggedRowWithItsMarker(t *testing.T) {
	w := Widths{Marker: 1, Workspace: 9, Worktree: 8, Status: 6}

	if got, want := RowFor(failedSetupTask()).Line(w, Paint{}, false), "! -         email    idle  "; got != want {
		t.Errorf("flagged row = %q, want %q", got, want)
	}

	plain := RowFor(task.Task{Slug: "email", Status: task.StatusIdle})
	if got, want := plain.Line(w, Paint{}, false), "  -         email    idle  "; got != want {
		t.Errorf("unflagged row = %q, want %q", got, want)
	}
}

func TestLineColorsTheMarkerBoldRed(t *testing.T) {
	w := Widths{Marker: 1, Worktree: 8}
	if got, want := RowFor(failedSetupTask()).Line(w, Paint{}, true), "\x1b[1;31m!\x1b[0m email   "; got != want {
		t.Errorf("colored row = %q, want %q", got, want)
	}
}

// The cached escapes are byte for byte what lipgloss renders, cells with trailing spaces included.
func TestPaintMatchesLipgloss(t *testing.T) {
	for _, cell := range []string{"", "x", "running   ", "⠋ removing", " idle 5m "} {
		for _, s := range append(StatusOrder, "unlisted") {
			if got, want := StatusPaint(s).Render(cell), statusStyle(s).Render(cell); got != want {
				t.Errorf("StatusPaint(%s).Render(%q) = %q, want %q", s, cell, got, want)
			}
		}
		if got, want := markerPaint.Render(cell), styleMarker.Render(cell); got != want {
			t.Errorf("markerPaint.Render(%q) = %q, want %q", cell, got, want)
		}
	}
}

// unreadRepoTask is shaped like a reconciled task whose repo git could not read.
func unreadRepoTask() task.Task {
	return task.Task{
		Slug:   "email",
		Status: task.StatusRunning,
		File:   &task.File{Agent: "claude", Repos: []task.RepoRef{{Name: "backend"}}},
		Git:    git.Status{Unknown: true},
		Repos:  []task.RepoState{{Name: "backend", Err: errors.New("exit 128: dubious ownership")}},
	}
}

// An unread repo never renders clean: "?" in the row and unknown in the DTO.
func TestUnreadRepoNeverRendersClean(t *testing.T) {
	interrupted := unreadRepoTask()
	interrupted.Status = task.StatusInterrupted
	stale := unreadRepoTask()
	stale.Prunable = true

	for _, c := range []struct {
		name string
		task task.Task
	}{
		{"running", unreadRepoTask()},
		{"interrupted", interrupted},
		{"stale", stale},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := RowFor(c.task).Git; got != "?" {
				t.Errorf("row git = %q, want a bare ?", got)
			}
			dto := TasksJSON([]task.Task{c.task})[0]
			if dto.Git.Clean || !dto.Git.Unknown {
				t.Errorf("dto git = %+v, want unknown and not clean", dto.Git)
			}
		})
	}
}

// The status order is spelled out literally so a reorder fails here.
func TestStatusOrderIsPinned(t *testing.T) {
	want := []string{
		"waiting", "setup", "interrupted", "running", "idle",
		"stopped", "exited", "broken", "orphan",
	}
	if len(StatusOrder) != len(want) {
		t.Fatalf("StatusOrder has %d entries, want %d", len(StatusOrder), len(want))
	}
	for i, w := range want {
		if string(StatusOrder[i]) != w {
			t.Errorf("StatusOrder[%d] = %q, want %q", i, StatusOrder[i], w)
		}
	}
}

func TestStatusRankSortsAnUnlistedStatusLast(t *testing.T) {
	const listed = 9 // the nine statuses StatusOrder ranks
	if got := StatusRank(task.Status("mystery")); got < listed {
		t.Errorf("StatusRank(mystery) = %d, want at least %d so it sorts after every listed status", got, listed)
	}
}

// Truncate replaces control characters so a newline cannot split a row.
func TestTruncateReplacesControlCharacters(t *testing.T) {
	for _, c := range []struct{ name, in, want string }{
		{"newline", "plan the flow\nthen write it", "plan the flow then write it"},
		{"carriage return", "first\rsecond", "first second"},
		{"tab", "a\tb", "a b"},
		{"escape", "red \x1b[31mtext", "red  [31mtext"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := Truncate(c.in, 100); got != c.want {
				t.Errorf("Truncate(%q) = %q, want %q", c.in, got, c.want)
			}
		})
	}
}

func TestTableRowStaysOneLineWithAMultiLinePrompt(t *testing.T) {
	tk := task.Task{
		Slug:   "email",
		Status: task.StatusWaiting,
		File:   &task.File{Agent: "claude", Prompt: "read ACME-1421\n\nthen plan the flow"},
	}
	var buf bytes.Buffer
	if err := Table(&buf, []task.Task{tk}, false); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimRight(buf.String(), "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("table has %d lines, want a header and exactly one row:\n%s", len(lines), buf.String())
	}
	if !strings.Contains(lines[1], "read ACME-1421  then plan the flow") {
		t.Errorf("row does not carry the flattened prompt: %q", lines[1])
	}
}

// Line places PR between GIT and PROMPT, padded by visible cells.
func TestLinePadsThePRCellByWhatShows(t *testing.T) {
	w := Widths{Git: 3, PR: 8, Prompt: 6}
	if got, want := HeaderRow.Line(w, Paint{}, false), "GIT PR       PROMPT"; got != want {
		t.Errorf("header = %q, want %q", got, want)
	}

	r := Row{Git: "+1", PR: "\x1b]8;;https://x\x1b\\#7\x1b]8;;\x1b\\ \x1b[32m✔\x1b[0m", Prompt: "go"}
	line := r.Line(w, Paint{}, true)
	if got, want := ansi.Strip(line), "+1  #7 ✔     go"; got != want {
		t.Errorf("visible row = %q, want %q", got, want)
	}
}

// RowFor adds setup to an agent status, and each label fits both surfaces.
func TestRowForAddsSetupToAnAgentStatus(t *testing.T) {
	for _, tc := range []struct {
		name string
		t    task.Task
		want string
	}{
		{"running", task.Task{Status: task.StatusRunning, Provisioning: true}, "running, setup"},
		{"idle", task.Task{Status: task.StatusIdle, Since: 11 * time.Minute, Provisioning: true}, "idle 11m, setup"},
		{"setup alone", task.Task{Status: task.StatusSetup, Provisioning: true}, "setup"},
		{"setup done", task.Task{Status: task.StatusRunning}, "running"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.t.File = &task.File{}
			label := RowFor(tc.t).Label
			if label != tc.want {
				t.Errorf("Label = %q, want %q", label, tc.want)
			}
			if Cell(label, lsWidths.Status) != label+strings.Repeat(" ", lsWidths.Status-len(label)) {
				t.Errorf("%q does not fit STATUS", label)
			}
		})
	}
}
