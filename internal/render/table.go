package render

import (
	"fmt"
	"io"
	"strings"
	"time"
	"unicode"

	"github.com/mattn/go-runewidth"

	"github.com/petersng/bosun/internal/events"
	"github.com/petersng/bosun/internal/history"
	"github.com/petersng/bosun/internal/task"
)

// lsWidths sizes the ls table's fixed columns for their widest realistic
// values, since Table takes no terminal width.
var lsWidths = Widths{Marker: 1, Workspace: 14, Worktree: 30, Branch: 20, Agent: colAgent, Status: 16, Git: 20, Prompt: 40}

const (
	// colTask and colAgent size bosun log and ls --history's slug and agent columns.
	colTask  = 24
	colAgent = 8

	// colLogTS fits an RFC3339 timestamp (20); colLogEvent the longest event
	// name, "prompt_send_failed" (19).
	colLogTS    = 20
	colLogEvent = 20

	// colDuration fits every duration cell, "unknown" included.
	colDuration = 10
)

// Table writes tasks to w in HeaderRow's columns, in the order given, through
// RowFor like the dashboard. Only STATUS carries color, and only when color is set.
func Table(w io.Writer, tasks []task.Task, color bool) error {
	if _, err := fmt.Fprintln(w, HeaderRow.Line(lsWidths, Paint{}, false)); err != nil {
		return err
	}
	for _, t := range tasks {
		if _, err := fmt.Fprintln(w, RowFor(t).Line(lsWidths, StatusPaint(t.Status), color)); err != nil {
			return err
		}
	}
	return nil
}

// statusText is the label, the idle time for idle, and ", setup" while setup
// still runs beside the agent.
func statusText(t task.Task) string {
	label := string(t.Status)
	if t.Status == task.StatusIdle && t.Since > 0 {
		label += " " + FormatDuration(t.Since)
	}
	if t.Provisioning && t.Status != task.StatusSetup {
		label += ", setup"
	}
	return label
}

// FormatDuration renders seconds, minutes, or hours and minutes. A negative
// duration, from a clock moving backwards, renders as zero.
func FormatDuration(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Round(time.Second)/time.Second))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d/time.Minute))
	default:
		h, m := int(d/time.Hour), int((d%time.Hour)/time.Minute)
		if m == 0 {
			return fmt.Sprintf("%dh", h)
		}
		return fmt.Sprintf("%dh%dm", h, m)
	}
}

// Truncate shortens s to width display cells (not runes), marking the cut with
// "...". Control characters become spaces so a newline cannot split a row.
func Truncate(s string, width int) string {
	s = strings.Map(printableOrSpace, s)
	if width <= 3 {
		return runewidth.Truncate(s, width, "")
	}
	return runewidth.Truncate(s, width, "...")
}

// TruncateLeft is Truncate cutting from the front, for a path whose file name
// matters most.
func TruncateLeft(s string, width int) string {
	s = strings.Map(printableOrSpace, s)
	over := runewidth.StringWidth(s) - width
	if over <= 0 {
		return s
	}
	mark := "..."
	if width <= len(mark) {
		mark = ""
	}
	return runewidth.TruncateLeft(s, over+len(mark), mark)
}

// printableOrSpace maps every control character (C0, DEL, C1) to a space.
func printableOrSpace(r rune) rune {
	if unicode.IsControl(r) {
		return ' '
	}
	return r
}

// Cell truncates and pads s to exactly width display cells.
func Cell(s string, width int) string {
	s = Truncate(s, width)
	if pad := width - runewidth.StringWidth(s); pad > 0 {
		s += strings.Repeat(" ", pad)
	}
	return s
}

// Plural is the "s" a count needs.
func Plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

// orDash returns "-", the missing-value marker, for an empty string.
func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// LogTable writes ts, event, slug, detail columns for `bosun log`, in the
// order history.Read gives, oldest first.
func LogTable(w io.Writer, entries []history.Entry) error {
	if err := writeRow(w, Cell("TS", colLogTS), Cell("EVENT", colLogEvent), Cell("SLUG", colTask), "DETAIL"); err != nil {
		return err
	}
	for _, e := range entries {
		err := writeRow(w,
			Cell(e.TS.UTC().Format(time.RFC3339), colLogTS),
			Cell(e.Event.Event, colLogEvent),
			Cell(e.Slug, colTask),
			eventDetail(e.Event),
		)
		if err != nil {
			return err
		}
	}
	return nil
}

func writeRow(w io.Writer, cells ...string) error {
	_, err := fmt.Fprintln(w, strings.Join(cells, " "))
	return err
}

// eventDetail renders an event's set optional fields as "key=value" pairs.
func eventDetail(e events.Event) string {
	var parts []string
	addStr := func(key, v string) {
		if v != "" {
			parts = append(parts, key+"="+v)
		}
	}
	addStr("workspace", e.Workspace)
	addStr("branch", e.Branch)
	addStr("base", e.Base)
	addStr("repo", e.Repo)
	addStr("agent", e.Agent)
	addStr("session", e.Session)
	addStr("cmd", e.Cmd)
	addStr("prompt", e.Prompt)
	addStr("reason", e.Reason)
	addStr("url", e.URL)
	addStr("waited", e.Waited)
	if len(e.Repos) > 0 {
		parts = append(parts, "repos="+strings.Join(e.Repos, ","))
	}
	if e.Exit != 0 {
		parts = append(parts, fmt.Sprintf("exit=%d", e.Exit))
	}
	if e.Number != 0 {
		parts = append(parts, fmt.Sprintf("number=%d", e.Number))
	}
	if e.WorktreesRemoved != 0 {
		parts = append(parts, fmt.Sprintf("worktrees_removed=%d", e.WorktreesRemoved))
	}
	if e.BranchKept {
		parts = append(parts, "branch_kept=true")
	}
	if len(parts) == 0 {
		return "-"
	}
	return strings.Join(parts, " ")
}

// HistoryTable writes a TASK, AGENT, DURATION, CREATED listing in the order
// history.Tasks gives, oldest first.
func HistoryTable(w io.Writer, records []history.Record) error {
	if err := writeRow(w, Cell("TASK", colTask), Cell("AGENT", colAgent), Cell("DURATION", colDuration), "CREATED"); err != nil {
		return err
	}
	for _, r := range records {
		err := writeRow(w,
			Cell(r.Slug, colTask),
			Cell(orDash(r.Agent), colAgent),
			Cell(historyDurationText(r), colDuration),
			historyCreatedText(r),
		)
		if err != nil {
			return err
		}
	}
	return nil
}

// historyDurationText is "open" for a live task, "unknown" when its creation
// rotated out of the log, else the duration.
func historyDurationText(r history.Record) string {
	switch {
	case r.Removed.IsZero():
		return "open"
	case r.Created.IsZero():
		return "unknown"
	default:
		return FormatDuration(r.Duration)
	}
}

// historyCreatedText says "unknown" rather than the year 0001 for a zero Created.
func historyCreatedText(r history.Record) string {
	if r.Created.IsZero() {
		return "unknown"
	}
	return r.Created.UTC().Format(time.RFC3339)
}
