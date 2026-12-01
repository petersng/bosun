package render

import (
	"bytes"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/mattn/go-runewidth"

	"github.com/petersng/bosun/internal/git"
	"github.com/petersng/bosun/internal/render/rendertest"
	"github.com/petersng/bosun/internal/task"
)

// Colorless table output matches testdata/ls.golden byte for byte.
func TestTableMatchesGolden(t *testing.T) {
	var buf bytes.Buffer
	if err := Table(&buf, rendertest.GoldenTasks(), false); err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile("testdata/ls.golden")
	if err != nil {
		t.Fatal(err)
	}
	if buf.String() != string(want) {
		t.Errorf("table output does not match golden:\ngot:\n%s\nwant:\n%s", buf.String(), want)
	}
}

func TestTableNoColorEmitsNoEscapes(t *testing.T) {
	var buf bytes.Buffer
	if err := Table(&buf, rendertest.GoldenTasks(), false); err != nil {
		t.Fatal(err)
	}
	if strings.ContainsRune(buf.String(), '\x1b') {
		t.Errorf("output with color=false contains an escape byte:\n%q", buf.String())
	}
}

// With color on, only the padded STATUS cell is styled.
func TestTableColorEmitsEscapesForStatus(t *testing.T) {
	var buf bytes.Buffer
	if err := Table(&buf, rendertest.GoldenTasks(), true); err != nil {
		t.Fatal(err)
	}
	const want = "\x1b[1;33mwaiting         \x1b[0m" // bold yellow, padded to 16
	if !strings.Contains(buf.String(), want) {
		t.Errorf("waiting row does not carry %q:\n%q", want, buf.String())
	}
}

func TestTableWaitingRowShowsLabelAndTruncatesPrompt(t *testing.T) {
	var buf bytes.Buffer
	if err := Table(&buf, rendertest.GoldenTasks(), false); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(buf.String(), "\n")
	if len(lines) < 2 {
		t.Fatalf("expected a header and at least one row, got %d lines", len(lines))
	}
	row := lines[1] // first task row, right after the header
	if !strings.Contains(row, "waiting") {
		t.Errorf("waiting row does not show its label:\n%s", row)
	}
	const full = "read ACME-1421, plan the email notification flow, no code yet"
	if strings.Contains(row, full) {
		t.Errorf("waiting row contains the untruncated prompt, want it cut short:\n%s", row)
	}
	if !strings.Contains(row, "read ACME-1421, plan the email notifi...") {
		t.Errorf("waiting row does not carry the prompt cut to its column:\n%s", row)
	}
}

func TestTableShowsUnknownNotCleanForAnUnreadableRepo(t *testing.T) {
	tasks := []task.Task{{
		Slug:   "broken-git",
		File:   &task.File{Agent: "claude"},
		Status: task.StatusRunning,
		Repos:  []task.RepoState{{Name: "repo", Err: errors.New("exit 128: not a git repository")}},
	}}
	var buf bytes.Buffer
	if err := Table(&buf, tasks, false); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(buf.String(), "\n")
	if len(lines) < 2 {
		t.Fatalf("expected a header and at least one row, got %d lines", len(lines))
	}
	row := lines[1]
	if strings.Contains(row, "clean") {
		t.Errorf("row claims clean for an unreadable repo:\n%s", row)
	}
	if !strings.Contains(row, "?") {
		t.Errorf("row does not show the unknown marker:\n%s", row)
	}
}

// Each status has a pinned escape, and an unknown one stays unstyled.
func TestStyleIsPinnedPerStatus(t *testing.T) {
	for _, c := range []struct {
		status task.Status
		want   string
	}{
		{task.StatusSetup, "\x1b[36mx\x1b[0m"},
		{task.StatusInterrupted, "\x1b[33mx\x1b[0m"},
		{task.StatusRunning, "\x1b[32mx\x1b[0m"},
		{task.StatusWaiting, "\x1b[1;33mx\x1b[0m"},
		{task.StatusIdle, "\x1b[2mx\x1b[0m"},
		{task.StatusStopped, "\x1b[90mx\x1b[0m"},
		{task.StatusExited, "\x1b[90mx\x1b[0m"},
		{task.StatusBroken, "\x1b[31mx\x1b[0m"},
		{task.StatusOrphan, "\x1b[31mx\x1b[0m"},
		{task.Status("mystery"), "x"},
	} {
		if got := statusStyle(c.status).Render("x"); got != c.want {
			t.Errorf("statusStyle(%q).Render(x) = %q, want %q", c.status, got, c.want)
		}
	}
}

// FillRow keeps a 0-255 color as given rather than rounding it to a basic one.
func TestFillRowKeepsTheColorItIsGiven(t *testing.T) {
	for _, c := range []struct{ color, want string }{
		{"4", "\x1b[44mrow\x1b[0m"},
		{"205", "\x1b[48;5;205mrow\x1b[0m"},
		{"#5f87d7", "\x1b[48;5;68mrow\x1b[0m"},
	} {
		if got := FillRow("row", c.color); got != c.want {
			t.Errorf("FillRow(row, %q) = %q, want %q", c.color, got, c.want)
		}
	}
}

func TestFillRowRunsPastAStyledCell(t *testing.T) {
	got := FillRow("a\x1b[1;31m!\x1b[0mb", "4")
	if want := "\x1b[44ma\x1b[1;31m!\x1b[0m\x1b[44mb\x1b[0m"; got != want {
		t.Errorf("FillRow = %q, want %q", got, want)
	}
}

// Cell pads by drawn cells, not runes.
func TestCellPadsToDisplayWidth(t *testing.T) {
	for _, c := range []struct {
		name, in string
		width    int
	}{
		{"ascii", "email", 10},
		{"cjk", "計画", 10},
		{"emoji", "ship 🚢", 10},
		{"wider than its column", "計画を立ててから書く", 10},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := Cell(c.in, c.width)
			if w := runewidth.StringWidth(got); w != c.width {
				t.Errorf("Cell(%q, %d) = %q, %d cells wide, want exactly %d", c.in, c.width, got, w, c.width)
			}
		})
	}
}

// Truncate cuts to display width, fitting five wide runes in ten cells.
func TestTruncateCutsToDisplayWidth(t *testing.T) {
	for _, c := range []struct {
		name, in string
		width    int
	}{
		{"ascii fits", "plan the flow", 40},
		{"cjk", "計画を立ててから書く", 10},
		{"emoji run", "🚢🚢🚢🚢🚢🚢", 8},
		{"narrow column", "計画を立てる", 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := Truncate(c.in, c.width)
			if w := runewidth.StringWidth(got); w > c.width {
				t.Errorf("Truncate(%q, %d) = %q, %d cells wide, want at most %d", c.in, c.width, got, w, c.width)
			}
		})
	}
}

// TruncateLeft keeps the end and marks the cut unless the column is too narrow.
func TestTruncateLeftKeepsTheEnd(t *testing.T) {
	for _, c := range []struct {
		name, in string
		width    int
		want     string
	}{
		{"fits", "internal/tui/files.go", 40, "internal/tui/files.go"},
		{"cut", "internal/tui/files.go", 12, ".../files.go"},
		{"narrow column", "internal/tui/files.go", 3, ".go"},
		{"a wide rune split by the cut", "a計画/b.go", 9, "... /b.go"},
		{"control characters", "a\nb/c.go", 40, "a b/c.go"},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := TruncateLeft(c.in, c.width)
			if got != c.want {
				t.Errorf("TruncateLeft(%q, %d) = %q, want %q", c.in, c.width, got, c.want)
			}
			if w := runewidth.StringWidth(got); w > c.width {
				t.Errorf("TruncateLeft(%q, %d) = %q, %d cells wide, want at most %d", c.in, c.width, got, w, c.width)
			}
		})
	}
}

// A table row with a wide CJK prompt still fits its columns.
func TestTableRowFitsItsColumnsWithAWidePrompt(t *testing.T) {
	tk := task.Task{
		Slug:   "email",
		Status: task.StatusWaiting,
		File:   &task.File{Agent: "claude", Prompt: strings.Repeat("計画", 40)},
	}
	var buf bytes.Buffer
	if err := Table(&buf, []task.Task{tk}, false); err != nil {
		t.Fatal(err)
	}
	row := strings.Split(buf.String(), "\n")[1]
	want := lsWidths.Fixed() + lsWidths.Prompt
	if got := runewidth.StringWidth(row); got > want {
		t.Errorf("row is %d cells wide, want at most %d:\n%s", got, want, row)
	}
}

func TestGitSummary(t *testing.T) {
	tests := []struct {
		name string
		in   git.Status
		want string
	}{
		{"clean", git.Status{}, "clean"},
		{"staged only", git.Status{Staged: 2}, "+2"},
		{"mixed", git.Status{Staged: 6, Unstaged: 1, AheadBase: 2}, "+6 ~1 ^2"},
		{"untracked", git.Status{Untracked: 3}, "?3"},
		{
			"conflicted is distinct from staged and unstaged",
			git.Status{Staged: 1, Unstaged: 1, Conflicted: 2},
			"+1 ~1 !2",
		},
		{"conflicted alone", git.Status{Conflicted: 4}, "!4"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := GitSummary(tt.in); got != tt.want {
				t.Errorf("GitSummary(%+v) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

// Unresolved counts render as "?", never "clean".
func TestUnknownCountsRenderAsQuestionMark(t *testing.T) {
	if got := GitSummary(git.Status{Unknown: true}); got != "?" {
		t.Errorf("GitSummary(unknown) = %q, want %q", got, "?")
	}

	rows := []struct {
		name string
		task task.Task
	}{
		{"unresolvable base", task.Task{
			Slug: "stacked", File: &task.File{Agent: "claude"}, Status: task.StatusIdle,
			Git:   git.Status{Unknown: true},
			Repos: []task.RepoState{{Name: "repo", Status: git.Status{Unknown: true}}},
		}},
		{"broken task", task.Task{Slug: "corrupt", Status: task.StatusBroken}},
	}
	for _, row := range rows {
		var buf bytes.Buffer
		if err := Table(&buf, []task.Task{row.task}, false); err != nil {
			t.Fatal(err)
		}
		line := strings.Split(buf.String(), "\n")[1]
		if strings.Contains(line, "clean") {
			t.Errorf("%s: row claims clean:\n%s", row.name, line)
		}
		if !strings.Contains(line, "?") {
			t.Errorf("%s: row does not show the unknown marker:\n%s", row.name, line)
		}
	}
}

func TestTableMarksAFailedSetupAndDashesAnEmptyAgent(t *testing.T) {
	tk := failedSetupTask()
	if row := RowFor(tk); row.Agent != "-" || row.SetupFailed != "backend" {
		t.Fatalf("RowFor = %+v, want agent %q and the failing repo named", row, "-")
	}

	var buf bytes.Buffer
	if err := Table(&buf, []task.Task{tk}, false); err != nil {
		t.Fatal(err)
	}
	row := strings.Split(buf.String(), "\n")[1]
	if !strings.HasPrefix(row, "! ") || strings.Contains(row, "! email") {
		t.Errorf("ls row does not lead with the failed setup's marker:\n%q", row)
	}
	if !strings.Contains(row, "-") {
		t.Errorf("ls row leaves the agent column blank:\n%q", row)
	}
}
