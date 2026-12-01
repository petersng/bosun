package command

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/petersng/bosun/internal/events"
	"github.com/petersng/bosun/internal/paths"
)

// logEnv builds an Env with a temp event log, current and rotated.
func logEnv(t *testing.T) (Env, *bytes.Buffer, *bytes.Buffer) {
	t.Helper()
	dir := t.TempDir()
	var stdout, stderr bytes.Buffer
	return Env{
		Paths: paths.Paths{
			Events:        filepath.Join(dir, "events.jsonl"),
			EventsRotated: filepath.Join(dir, "events.jsonl.1"),
		},
		Stdout: &stdout,
		Stderr: &stderr,
	}, &stdout, &stderr
}

// eventLine marshals e as one JSONL line, splicing extra raw JSON before the
// closing brace for fields events.Event lacks.
func eventLine(t *testing.T, e events.Event, extra string) string {
	t.Helper()
	b, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	if extra == "" {
		return string(b)
	}
	return string(b[:len(b)-1]) + "," + extra + "}"
}

func writeEventLog(t *testing.T, path string, lines ...string) {
	t.Helper()
	var buf bytes.Buffer
	for _, l := range lines {
		buf.WriteString(l)
		buf.WriteByte('\n')
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
}

func logTS(sec int) time.Time {
	return time.Date(2026, 9, 10, 14, 0, sec, 0, time.UTC)
}

func TestLogTailLimitsAndOrdersOldestFirst(t *testing.T) {
	env, stdout, stderr := logEnv(t)
	writeEventLog(t, env.Paths.Events,
		eventLine(t, events.Event{TS: logTS(0), Seq: 1, Event: events.TaskCreated, Slug: "a"}, ""),
		eventLine(t, events.Event{TS: logTS(1), Seq: 2, Event: events.TaskCreated, Slug: "b"}, ""),
		eventLine(t, events.Event{TS: logTS(2), Seq: 3, Event: events.TaskCreated, Slug: "c"}, ""),
	)

	code := Log(context.Background(), env, []string{"--tail", "2"})
	if code != ExitOK {
		t.Fatalf("exit = %d, want %d\nstderr: %s", code, ExitOK, stderr)
	}
	if stderr.Len() != 0 {
		t.Errorf("stderr = %q, want empty", stderr.String())
	}
	lines := strings.Split(strings.TrimRight(stdout.String(), "\n"), "\n")
	if len(lines) != 3 { // header + 2 rows
		t.Fatalf("got %d lines, want 3 (header + 2 rows): %q", len(lines), stdout.String())
	}
	row1, row2 := strings.Fields(lines[1]), strings.Fields(lines[2])
	if row1[2] != "b" || row2[2] != "c" {
		t.Errorf("slugs = %q, %q, want b then c (the last 2, oldest first)", row1[2], row2[2])
	}
}

// --tail 0 shows no events, since history.NoLimit, not 0, means all.
func TestLogTailZeroShowsNoEventsExplicitly(t *testing.T) {
	env, stdout, stderr := logEnv(t)
	writeEventLog(t, env.Paths.Events,
		eventLine(t, events.Event{TS: logTS(0), Seq: 1, Event: events.TaskCreated, Slug: "a"}, ""),
		eventLine(t, events.Event{TS: logTS(1), Seq: 2, Event: events.TaskCreated, Slug: "b"}, ""),
	)

	code := Log(context.Background(), env, []string{"--tail", "0"})
	if code != ExitOK {
		t.Fatalf("exit = %d, want %d\nstderr: %s", code, ExitOK, stderr)
	}
	lines := strings.Split(strings.TrimRight(stdout.String(), "\n"), "\n")
	if len(lines) != 1 {
		t.Errorf("got %d lines, want just the header (not a full dump): %q", len(lines), stdout.String())
	}

	stdout.Reset()
	if code := Log(context.Background(), env, []string{"--tail", "0", "--json"}); code != ExitOK {
		t.Fatalf("json mode exit = %d, want %d", code, ExitOK)
	}
	if stdout.Len() != 0 {
		t.Errorf("json --tail 0 stdout = %q, want empty", stdout.String())
	}
}

// A negative --tail is a usage error, not a silent full dump.
func TestLogTailNegativeIsUsageError(t *testing.T) {
	env, stdout, stderr := logEnv(t)

	code := Log(context.Background(), env, []string{"--tail", "-1"})
	if code != ExitUsage {
		t.Fatalf("exit = %d, want %d\nstderr: %s", code, ExitUsage, stderr)
	}
	if stdout.Len() != 0 {
		t.Errorf("stdout = %q, want empty", stdout.String())
	}
	if stderr.Len() == 0 {
		t.Error("stderr is empty, want a usage message")
	}
}

// --json re-emits Raw, so newer fields survive.
func TestLogJSONPassesThroughUnknownFields(t *testing.T) {
	env, stdout, stderr := logEnv(t)
	writeEventLog(t, env.Paths.Events,
		eventLine(t, events.Event{TS: logTS(0), Seq: 1, Event: events.TaskCreated, Slug: "x"}, `"new_field":"kept"`),
	)

	code := Log(context.Background(), env, []string{"--json"})
	if code != ExitOK {
		t.Fatalf("exit = %d, want %d\nstderr: %s", code, ExitOK, stderr)
	}
	if stderr.Len() != 0 {
		t.Errorf("stderr = %q, want empty", stderr.String())
	}
	lines := strings.Split(strings.TrimRight(stdout.String(), "\n"), "\n")
	if len(lines) != 1 {
		t.Fatalf("got %d JSON lines, want 1: %q", len(lines), stdout.String())
	}
	var decoded map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &decoded); err != nil {
		t.Fatalf("line is not valid JSON: %v\nline: %s", err, lines[0])
	}
	if decoded["new_field"] != "kept" {
		t.Errorf("decoded = %+v, want new_field=kept preserved by re-emitting Raw", decoded)
	}
	if decoded["slug"] != "x" {
		t.Errorf("decoded = %+v, want the known slug field too", decoded)
	}
}

// Skipped malformed lines are reported on stderr, keeping stdout clean in both
// modes.
func TestLogReportsSkippedMalformedLinesOnStderr(t *testing.T) {
	env, stdout, stderr := logEnv(t)
	writeEventLog(t, env.Paths.Events,
		eventLine(t, events.Event{TS: logTS(0), Seq: 1, Event: events.TaskCreated, Slug: "one"}, ""),
		"not json at all",
		eventLine(t, events.Event{TS: logTS(1), Seq: 2, Event: events.TaskCreated, Slug: "two"}, ""),
	)

	code := Log(context.Background(), env, nil)
	if code != ExitOK {
		t.Fatalf("exit = %d, want %d\nstderr: %s", code, ExitOK, stderr)
	}
	if strings.Contains(stdout.String(), "not json") {
		t.Errorf("stdout contains the malformed line, want it skipped: %q", stdout.String())
	}
	if !strings.Contains(stdout.String(), "one") || !strings.Contains(stdout.String(), "two") {
		t.Errorf("stdout missing valid entries: %q", stdout.String())
	}
	if !strings.Contains(stderr.String(), "1") || !strings.Contains(stderr.String(), "malformed") {
		t.Errorf("stderr = %q, want it to report 1 skipped malformed line", stderr.String())
	}
	if strings.Contains(stdout.String(), "malformed") {
		t.Errorf("stdout contains the malformed-line report, want it on stderr only: %q", stdout.String())
	}

	stdout.Reset()
	stderr.Reset()
	if code := Log(context.Background(), env, []string{"--json"}); code != ExitOK {
		t.Fatalf("json mode exit = %d, want %d\nstderr: %s", code, ExitOK, stderr)
	}
	for _, l := range strings.Split(strings.TrimRight(stdout.String(), "\n"), "\n") {
		var v map[string]any
		if err := json.Unmarshal([]byte(l), &v); err != nil {
			t.Errorf("json line failed to parse: %v: %q", err, l)
		}
	}
	if !strings.Contains(stderr.String(), "malformed") {
		t.Errorf("stderr = %q, want the malformed-line report under --json too", stderr.String())
	}
}

// History rows are tagged and show durations: open tasks say so, and unknown
// creation never renders the zero time's year.
func TestListHistoryRowsAreTaggedAndShowDurations(t *testing.T) {
	env, stdout, stderr := logEnv(t)
	writeEventLog(t, env.Paths.Events,
		eventLine(t, events.Event{TS: logTS(0), Seq: 1, Event: events.TaskCreated, Slug: "done", Agent: "claude"}, ""),
		eventLine(t, events.Event{TS: logTS(30), Seq: 2, Event: events.TaskRemoved, Slug: "done"}, ""),
		eventLine(t, events.Event{TS: logTS(40), Seq: 3, Event: events.TaskCreated, Slug: "open", Agent: "claude"}, ""),
		eventLine(t, events.Event{TS: logTS(50), Seq: 4, Event: events.TaskRemoved, Slug: "ghost"}, ""),
	)

	code := List(context.Background(), env, []string{"--history"})
	if code != ExitOK {
		t.Fatalf("exit = %d, want %d\nstderr: %s", code, ExitOK, stderr)
	}
	if stderr.Len() != 0 {
		t.Errorf("stderr = %q, want empty (no malformed lines)", stderr.String())
	}
	out := stdout.String()
	if strings.Contains(out, "0001") {
		t.Errorf("stdout contains the zero time's year, want unknown creation never rendered that way: %q", out)
	}

	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	if len(lines) != 4 { // header + done, open, ghost, oldest first
		t.Fatalf("got %d lines, want 4: %q", len(lines), out)
	}
	doneRow, openRow, ghostRow := strings.Fields(lines[1]), strings.Fields(lines[2]), strings.Fields(lines[3])
	if doneRow[0] != "done" || doneRow[2] != "30s" {
		t.Errorf("done row = %v, want slug=done duration=30s", doneRow)
	}
	if openRow[0] != "open" || openRow[2] != "open" {
		t.Errorf("open row = %v, want slug=open duration=open (still running)", openRow)
	}
	if ghostRow[0] != "ghost" || ghostRow[2] != "unknown" {
		t.Errorf("ghost row = %v, want slug=ghost duration=unknown (creation rotated out)", ghostRow)
	}
}

func TestListHistoryReportsSkippedMalformedLinesOnStderr(t *testing.T) {
	env, stdout, stderr := logEnv(t)
	writeEventLog(t, env.Paths.Events,
		eventLine(t, events.Event{TS: logTS(0), Seq: 1, Event: events.TaskCreated, Slug: "one"}, ""),
		"not json at all",
		eventLine(t, events.Event{TS: logTS(30), Seq: 2, Event: events.TaskRemoved, Slug: "one"}, ""),
	)

	code := List(context.Background(), env, []string{"--history"})
	if code != ExitOK {
		t.Fatalf("exit = %d, want %d\nstderr: %s", code, ExitOK, stderr)
	}
	if !strings.Contains(stderr.String(), "malformed") {
		t.Errorf("stderr = %q, want it to report the skipped malformed line", stderr.String())
	}
	if strings.Contains(stdout.String(), "malformed") {
		t.Errorf("stdout = %q, want the malformed report on stderr only", stdout.String())
	}
}

// History JSON has its own row type: kind marks it, and unknown fields are omitted
// rather than zero.
func TestListHistoryJSONIsADifferentRowType(t *testing.T) {
	env, stdout, stderr := logEnv(t)
	writeEventLog(t, env.Paths.Events,
		eventLine(t, events.Event{TS: logTS(0), Seq: 1, Event: events.TaskCreated, Slug: "done"}, ""),
		eventLine(t, events.Event{TS: logTS(30), Seq: 2, Event: events.TaskRemoved, Slug: "done"}, ""),
		eventLine(t, events.Event{TS: logTS(40), Seq: 3, Event: events.TaskCreated, Slug: "open"}, ""),
		eventLine(t, events.Event{TS: logTS(50), Seq: 4, Event: events.TaskRemoved, Slug: "ghost"}, ""),
	)

	code := List(context.Background(), env, []string{"--history", "--json"})
	if code != ExitOK {
		t.Fatalf("exit = %d, want %d\nstderr: %s", code, ExitOK, stderr)
	}

	var rows []map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &rows); err != nil {
		t.Fatalf("stdout is not valid JSON: %v\n%s", err, stdout.String())
	}
	if len(rows) != 3 {
		t.Fatalf("got %d rows, want 3", len(rows))
	}
	byslug := map[string]map[string]any{}
	for _, r := range rows {
		if r["kind"] != "history" {
			t.Errorf("row %+v missing kind=history, want --history --json tagged as a different row type", r)
		}
		if _, hasStatus := r["status"]; hasStatus {
			t.Errorf("row %+v carries an ls-style status field, want the history shape only", r)
		}
		byslug[r["slug"].(string)] = r
	}

	done := byslug["done"]
	if done["open"] != false {
		t.Errorf("done row open = %v, want false", done["open"])
	}
	if done["duration_seconds"] != float64(30) {
		t.Errorf("done duration_seconds = %v, want 30", done["duration_seconds"])
	}
	if _, ok := done["created_at"]; !ok {
		t.Errorf("done row missing created_at")
	}

	open := byslug["open"]
	if open["open"] != true {
		t.Errorf("open row open = %v, want true", open["open"])
	}
	if _, ok := open["duration_seconds"]; ok {
		t.Errorf("open row = %+v, want duration_seconds omitted while still running, not a misleading zero", open)
	}
	if _, ok := open["removed_at"]; ok {
		t.Errorf("open row = %+v, want removed_at omitted while still running", open)
	}

	ghost := byslug["ghost"]
	if _, ok := ghost["created_at"]; ok {
		t.Errorf("ghost row = %+v, want created_at omitted, never the zero time, since its creation rotated out of view", ghost)
	}
	if _, ok := ghost["duration_seconds"]; ok {
		t.Errorf("ghost row = %+v, want duration_seconds omitted since the start is unknown", ghost)
	}
	if ghost["open"] != false {
		t.Errorf("ghost row open = %v, want false (it was removed)", ghost["open"])
	}
}
