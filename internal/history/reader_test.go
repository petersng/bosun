package history

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/petersng/bosun/internal/events"
	"github.com/petersng/bosun/internal/paths"
)

func testPaths(t *testing.T) paths.Paths {
	t.Helper()
	dir := t.TempDir()
	return paths.Paths{
		Events:        filepath.Join(dir, "events.jsonl"),
		EventsRotated: filepath.Join(dir, "events.jsonl.1"),
	}
}

// line marshals e as one JSONL line, splicing extra (raw JSON fields, no
// braces) into the object.
func line(t *testing.T, e events.Event, extra string) string {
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

func writeFile(t *testing.T, path string, lines ...string) {
	t.Helper()
	content := ""
	for _, l := range lines {
		content += l + "\n"
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func ts(sec int) time.Time {
	return time.Date(2026, 9, 10, 14, 0, sec, 0, time.UTC)
}

func TestReadSpansRotation(t *testing.T) {
	p := testPaths(t)
	writeFile(t, p.EventsRotated,
		line(t, events.Event{TS: ts(0), Seq: 1, Event: events.TaskCreated, Slug: "old"}, ""),
	)
	writeFile(t, p.Events,
		line(t, events.Event{TS: ts(1), Seq: 1, Event: events.TaskCreated, Slug: "new"}, ""),
	)

	entries, malformed, err := Read(p, NoLimit)
	if err != nil {
		t.Fatal(err)
	}
	if malformed != 0 {
		t.Errorf("malformed = %d, want 0", malformed)
	}
	if len(entries) != 2 {
		t.Fatalf("got %d entries, want 2", len(entries))
	}
	if entries[0].Slug != "old" || entries[1].Slug != "new" {
		t.Errorf("order = %q, %q, want rotated (old) before current (new)", entries[0].Slug, entries[1].Slug)
	}
}

func TestReadSkipsMalformedLinesAndCountsThem(t *testing.T) {
	p := testPaths(t)
	writeFile(t, p.Events,
		line(t, events.Event{TS: ts(0), Seq: 1, Event: events.TaskCreated, Slug: "one"}, ""),
		"not json at all",
		"",
		line(t, events.Event{TS: ts(1), Seq: 2, Event: events.TaskCreated, Slug: "two"}, ""),
		`{"ts":"2026-09-10T14:00:02Z","seq":3,"event":"task_c`, // torn append, no closing
	)

	entries, malformed, err := Read(p, NoLimit)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Fatalf("got %d entries, want 2", len(entries))
	}
	if malformed != 2 {
		t.Errorf("malformed = %d, want 2 (the garbage line and the torn line, not the blank one)", malformed)
	}
}

func TestReadMissingLogIsEmptyNotAnError(t *testing.T) {
	p := testPaths(t) // neither file created

	entries, malformed, err := Read(p, NoLimit)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 || malformed != 0 {
		t.Errorf("got %d entries, %d malformed, want 0, 0", len(entries), malformed)
	}
}

func TestReadMissingRotatedGenerationIsEmptyNotAnError(t *testing.T) {
	p := testPaths(t) // EventsRotated never created, the common case before any rotation
	writeFile(t, p.Events, line(t, events.Event{TS: ts(0), Seq: 1, Event: events.TaskCreated, Slug: "only"}, ""))

	entries, _, err := Read(p, NoLimit)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Slug != "only" {
		t.Errorf("entries = %+v, want just the current log's event", entries)
	}
}

func TestReadReturnsARealErrorNotEmpty(t *testing.T) {
	p := testPaths(t)
	// A directory opens fine but fails to read: a real read error.
	if err := os.Mkdir(p.Events, 0o755); err != nil {
		t.Fatal(err)
	}

	if _, _, err := Read(p, NoLimit); err == nil {
		t.Fatal("want an error when the log path cannot actually be read")
	}
}

func TestReadLimitReturnsTheMostRecent(t *testing.T) {
	p := testPaths(t)
	writeFile(t, p.EventsRotated,
		line(t, events.Event{TS: ts(0), Seq: 1, Event: events.TaskCreated, Slug: "a"}, ""),
		line(t, events.Event{TS: ts(1), Seq: 2, Event: events.TaskCreated, Slug: "b"}, ""),
	)
	writeFile(t, p.Events,
		line(t, events.Event{TS: ts(2), Seq: 1, Event: events.TaskCreated, Slug: "c"}, ""),
		line(t, events.Event{TS: ts(3), Seq: 2, Event: events.TaskCreated, Slug: "d"}, ""),
	)

	entries, _, err := Read(p, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Fatalf("got %d entries, want 2", len(entries))
	}
	if entries[0].Slug != "c" || entries[1].Slug != "d" {
		t.Errorf("entries = %q, %q, want the most recent two, oldest first", entries[0].Slug, entries[1].Slug)
	}
}

func TestReadKeepsRawBytesForUnknownFields(t *testing.T) {
	p := testPaths(t)
	writeFile(t, p.Events,
		line(t, events.Event{TS: ts(0), Seq: 1, Event: events.TaskCreated, Slug: "x"}, `"new_field":"kept"`),
	)

	entries, _, err := Read(p, NoLimit)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("got %d entries, want 1", len(entries))
	}
	if !bytes.Contains(entries[0].Raw, []byte(`"new_field":"kept"`)) {
		t.Errorf("Raw = %s, want it to still carry a field events.Event does not know about", entries[0].Raw)
	}
	if entries[0].Slug != "x" {
		t.Errorf("Slug = %q, want the known fields decoded too", entries[0].Slug)
	}
}

func TestTasksPairsCreatedToRemoved(t *testing.T) {
	entries := []Entry{
		{Event: events.Event{TS: ts(0), Seq: 1, Event: events.TaskCreated, Slug: "email", Workspace: "w", Branch: "b", Agent: "claude"}},
		{Event: events.Event{TS: ts(30), Seq: 2, Event: events.TaskRemoved, Slug: "email"}},
	}

	records := Tasks(entries)
	if len(records) != 1 {
		t.Fatalf("got %d records, want 1", len(records))
	}
	r := records[0]
	if r.Slug != "email" || r.Workspace != "w" || r.Branch != "b" || r.Agent != "claude" {
		t.Errorf("record = %+v, want fields carried over from the creation", r)
	}
	if !r.Created.Equal(ts(0)) || !r.Removed.Equal(ts(30)) {
		t.Errorf("Created = %v, Removed = %v", r.Created, r.Removed)
	}
	if r.Duration != 30*time.Second {
		t.Errorf("Duration = %v, want 30s", r.Duration)
	}
}

// A reused slug yields one Record per lifetime, never one merged record.
func TestTasksHandlesAReusedSlug(t *testing.T) {
	entries := []Entry{
		{Event: events.Event{TS: ts(0), Seq: 1, Event: events.TaskCreated, Slug: "email", Branch: "b1"}},
		{Event: events.Event{TS: ts(10), Seq: 2, Event: events.TaskRemoved, Slug: "email"}},
		{Event: events.Event{TS: ts(20), Seq: 1, Event: events.TaskCreated, Slug: "email", Branch: "b2"}},
		{Event: events.Event{TS: ts(50), Seq: 2, Event: events.TaskRemoved, Slug: "email"}},
	}

	records := Tasks(entries)
	if len(records) != 2 {
		t.Fatalf("got %d records, want 2", len(records))
	}
	if records[0].Branch != "b1" || !records[0].Created.Equal(ts(0)) || !records[0].Removed.Equal(ts(10)) {
		t.Errorf("first record = %+v, want the first creation paired with the first removal", records[0])
	}
	if records[1].Branch != "b2" || !records[1].Created.Equal(ts(20)) || !records[1].Removed.Equal(ts(50)) {
		t.Errorf("second record = %+v, want the second (most recent) creation paired with the second removal", records[1])
	}
	if records[0].Duration != 10*time.Second || records[1].Duration != 30*time.Second {
		t.Errorf("durations = %v, %v, want 10s and 30s, each measured inside its own lifetime",
			records[0].Duration, records[1].Duration)
	}
}

func TestTasksHandlesAnUnpairedCreation(t *testing.T) {
	entries := []Entry{
		{Event: events.Event{TS: ts(0), Seq: 1, Event: events.TaskCreated, Slug: "live"}},
	}

	records := Tasks(entries)
	if len(records) != 1 {
		t.Fatalf("got %d records, want 1", len(records))
	}
	if !records[0].Removed.IsZero() {
		t.Errorf("Removed = %v, want the zero time for a still-live task", records[0].Removed)
	}
	if records[0].Duration != 0 {
		t.Errorf("Duration = %v, want 0", records[0].Duration)
	}
}

func TestTasksOrdersBySeqWithinTheSameMillisecond(t *testing.T) {
	// Same instant for both; only file order tells them apart.
	same := ts(0)
	entries := []Entry{
		{Event: events.Event{TS: same, Seq: 1, Event: events.TaskCreated, Slug: "a"}},
		{Event: events.Event{TS: same, Seq: 2, Event: events.TaskCreated, Slug: "b"}},
		{Event: events.Event{TS: same, Seq: 3, Event: events.TaskRemoved, Slug: "a"}},
		{Event: events.Event{TS: same, Seq: 4, Event: events.TaskRemoved, Slug: "b"}},
	}

	records := Tasks(entries)
	if len(records) != 2 {
		t.Fatalf("got %d records, want 2", len(records))
	}
	if records[0].Slug != "a" || records[1].Slug != "b" {
		t.Errorf("order = %q, %q, want a closed before b, matching file order", records[0].Slug, records[1].Slug)
	}
}

func TestTasksPairsByFileOrderWhenSeqRepeatsAcrossGenerations(t *testing.T) {
	entries := []Entry{
		{Event: events.Event{TS: ts(0), Seq: 1, Event: events.TaskCreated, Slug: "email", Branch: "b1"}},
		{Event: events.Event{TS: ts(5), Seq: 2, Event: events.TaskRemoved, Slug: "email"}},
		{Event: events.Event{TS: ts(10), Seq: 1, Event: events.TaskCreated, Slug: "email", Branch: "b2"}},
		{Event: events.Event{TS: ts(15), Seq: 2, Event: events.TaskRemoved, Slug: "email"}},
	}

	records := Tasks(entries)
	if len(records) != 2 {
		t.Fatalf("got %d records, want 2", len(records))
	}
	if records[0].Duration <= 0 || records[1].Duration <= 0 {
		t.Fatalf("durations = %v, %v, want both positive; a seq sort would make one negative", records[0].Duration, records[1].Duration)
	}
	if !records[0].Created.Equal(ts(0)) || !records[0].Removed.Equal(ts(5)) {
		t.Errorf("first record = %+v, want it paired within its own generation", records[0])
	}
	if !records[1].Created.Equal(ts(10)) || !records[1].Removed.Equal(ts(15)) {
		t.Errorf("second record = %+v, want it paired within its own generation", records[1])
	}
}

func TestTasksHandlesARemovalWithNoCreationInView(t *testing.T) {
	entries := []Entry{
		{Event: events.Event{TS: ts(5), Seq: 1, Event: events.TaskRemoved, Slug: "ghost"}},
	}

	records := Tasks(entries)
	if len(records) != 1 {
		t.Fatalf("got %d records, want 1, want the removal kept rather than dropped", len(records))
	}
	r := records[0]
	if r.Slug != "ghost" || !r.Created.IsZero() || !r.Removed.Equal(ts(5)) || r.Duration != 0 {
		t.Errorf("record = %+v, want zero Created and Duration with Removed still set", r)
	}
}

func TestReadLimitCanCutOffACreationTasksStillPairs(t *testing.T) {
	p := testPaths(t)
	writeFile(t, p.Events,
		line(t, events.Event{TS: ts(0), Seq: 1, Event: events.TaskCreated, Slug: "email"}, ""),
		line(t, events.Event{TS: ts(30), Seq: 2, Event: events.TaskRemoved, Slug: "email"}, ""),
	)

	entries, _, err := Read(p, 1) // keeps only the removal
	if err != nil {
		t.Fatal(err)
	}

	records := Tasks(entries)
	if len(records) != 1 {
		t.Fatalf("got %d records, want 1", len(records))
	}
	if !records[0].Created.IsZero() || records[0].Duration != 0 {
		t.Errorf("record = %+v, want zero Created and Duration since the limit cut off the creation", records[0])
	}
}

// A repeated creation with no removal between is one task starting over.
func TestTasksHandlesARepeatedCreationWithNoRemovalBetween(t *testing.T) {
	entries := []Entry{
		{Event: events.Event{TS: ts(0), Seq: 1, Event: events.TaskCreated, Slug: "email", Branch: "first-attempt"}},
		{Event: events.Event{TS: ts(5), Seq: 2, Event: events.TaskCreated, Slug: "email", Branch: "retry"}},
	}

	records := Tasks(entries)
	if len(records) != 1 {
		t.Fatalf("got %d records, want 1 (the retry replaces the failed attempt), got %+v", len(records), records)
	}
	r := records[0]
	if r.Branch != "retry" || !r.Created.Equal(ts(5)) {
		t.Errorf("record = %+v, want the second (retry) creation's fields", r)
	}
	if !r.Removed.IsZero() || r.Duration != 0 {
		t.Errorf("record = %+v, want it still open", r)
	}
}

// Duration is measured from the retry.
func TestTasksHandlesARepeatedCreationThenRemoval(t *testing.T) {
	entries := []Entry{
		{Event: events.Event{TS: ts(0), Seq: 1, Event: events.TaskCreated, Slug: "email"}},
		{Event: events.Event{TS: ts(5), Seq: 2, Event: events.TaskCreated, Slug: "email"}},
		{Event: events.Event{TS: ts(8), Seq: 3, Event: events.TaskRemoved, Slug: "email"}},
	}

	records := Tasks(entries)
	if len(records) != 1 {
		t.Fatalf("got %d records, want 1, got %+v", len(records), records)
	}
	r := records[0]
	if !r.Created.Equal(ts(5)) || !r.Removed.Equal(ts(8)) {
		t.Errorf("record = %+v, want it paired with the retry, not the failed first attempt", r)
	}
	if r.Duration <= 0 {
		t.Errorf("Duration = %v, want positive, never negative", r.Duration)
	}
}

func TestTasksRetryResetsSetupFailedAndPRs(t *testing.T) {
	entries := []Entry{
		{Event: events.Event{TS: ts(0), Seq: 1, Event: events.TaskCreated, Slug: "email"}},
		{Event: events.Event{TS: ts(1), Seq: 2, Event: events.SetupFailed, Slug: "email"}},
		{Event: events.Event{TS: ts(2), Seq: 3, Event: events.PROpened, Slug: "email", Number: 12}},
		{Event: events.Event{TS: ts(5), Seq: 4, Event: events.TaskCreated, Slug: "email"}},
	}

	records := Tasks(entries)
	if len(records) != 1 {
		t.Fatalf("got %d records, want 1, got %+v", len(records), records)
	}
	r := records[0]
	if r.SetupFailed {
		t.Errorf("SetupFailed = true, want the retry to clear the failed first attempt's flag")
	}
	if len(r.PRs) != 0 {
		t.Errorf("PRs = %v, want the retry to clear the first attempt's PR list", r.PRs)
	}
}

func TestTasksCollectsPRNumbers(t *testing.T) {
	entries := []Entry{
		{Event: events.Event{TS: ts(0), Seq: 1, Event: events.TaskCreated, Slug: "email"}},
		{Event: events.Event{TS: ts(1), Seq: 2, Event: events.PROpened, Slug: "email", Number: 12}},
		{Event: events.Event{TS: ts(2), Seq: 3, Event: events.PROpened, Slug: "email", Number: 34}},
		{Event: events.Event{TS: ts(3), Seq: 4, Event: events.TaskRemoved, Slug: "email"}},
	}

	records := Tasks(entries)
	if len(records) != 1 {
		t.Fatalf("got %d records, want 1", len(records))
	}
	want := []int{12, 34}
	if !equalInts(records[0].PRs, want) {
		t.Errorf("PRs = %v, want %v", records[0].PRs, want)
	}
}

func TestTasksMarksSetupFailed(t *testing.T) {
	entries := []Entry{
		{Event: events.Event{TS: ts(0), Seq: 1, Event: events.TaskCreated, Slug: "email"}},
		{Event: events.Event{TS: ts(1), Seq: 2, Event: events.SetupFailed, Slug: "email"}},
		{Event: events.Event{TS: ts(2), Seq: 3, Event: events.TaskRemoved, Slug: "email"}},
	}

	records := Tasks(entries)
	if len(records) != 1 || !records[0].SetupFailed {
		t.Fatalf("records = %+v, want one record with SetupFailed set", records)
	}
}

// Events whose creation rotated away are still kept.
func TestTasksAttributesOrphanedPROpenedAndSetupFailed(t *testing.T) {
	entries := []Entry{
		{Event: events.Event{TS: ts(0), Seq: 1, Event: events.SetupFailed, Slug: "email"}},
		{Event: events.Event{TS: ts(1), Seq: 2, Event: events.PROpened, Slug: "email", Number: 7}},
	}

	records := Tasks(entries)
	if len(records) != 1 {
		t.Fatalf("got %d records, want 1, got %+v", len(records), records)
	}
	r := records[0]
	if r.Slug != "email" || !r.Created.IsZero() || !r.SetupFailed || !equalInts(r.PRs, []int{7}) {
		t.Errorf("record = %+v, want it carrying both orphaned events", r)
	}
}

// Clock skew clamps the duration to zero, while the raw timestamps are kept.
func TestTasksClampsNegativeDurationToZero(t *testing.T) {
	entries := []Entry{
		{Event: events.Event{TS: ts(50), Seq: 1, Event: events.TaskCreated, Slug: "email"}},
		{Event: events.Event{TS: ts(0), Seq: 2, Event: events.TaskRemoved, Slug: "email"}},
	}

	records := Tasks(entries)
	if len(records) != 1 {
		t.Fatalf("got %d records, want 1", len(records))
	}
	r := records[0]
	if r.Duration != 0 {
		t.Errorf("Duration = %v, want 0, never negative", r.Duration)
	}
	if !r.Created.Equal(ts(50)) || !r.Removed.Equal(ts(0)) {
		t.Errorf("record = %+v, want the raw timestamps kept even though duration clamps", r)
	}
}

func TestTasksReopenedSlugStillOpenEmitsExactlyTwoRecords(t *testing.T) {
	entries := []Entry{
		{Event: events.Event{TS: ts(0), Seq: 1, Event: events.TaskCreated, Slug: "email"}},
		{Event: events.Event{TS: ts(10), Seq: 2, Event: events.TaskRemoved, Slug: "email"}},
		{Event: events.Event{TS: ts(20), Seq: 1, Event: events.TaskCreated, Slug: "email"}},
	}

	records := Tasks(entries)
	if len(records) != 2 {
		t.Fatalf("got %d records, want 2, got %+v", len(records), records)
	}
	if !records[0].Removed.Equal(ts(10)) {
		t.Errorf("first record = %+v, want the closed first life", records[0])
	}
	if !records[1].Created.Equal(ts(20)) || !records[1].Removed.IsZero() {
		t.Errorf("second record = %+v, want the still-open second life", records[1])
	}
}

func TestTasksOrdersByFirstEventAcrossOpenAndClosedTasks(t *testing.T) {
	entries := []Entry{
		{Event: events.Event{TS: ts(0), Seq: 1, Event: events.TaskCreated, Slug: "a"}},
		{Event: events.Event{TS: ts(1), Seq: 2, Event: events.TaskCreated, Slug: "b"}},
		{Event: events.Event{TS: ts(2), Seq: 3, Event: events.TaskRemoved, Slug: "b"}},
		{Event: events.Event{TS: ts(3), Seq: 4, Event: events.TaskRemoved, Slug: "ghost"}},
		{Event: events.Event{TS: ts(4), Seq: 5, Event: events.TaskCreated, Slug: "c"}},
	}

	records := Tasks(entries)
	if len(records) != 4 {
		t.Fatalf("got %d records, want 4, got %+v", len(records), records)
	}
	gotOrder := []string{records[0].Slug, records[1].Slug, records[2].Slug, records[3].Slug}
	wantOrder := []string{"a", "b", "ghost", "c"}
	for i := range wantOrder {
		if gotOrder[i] != wantOrder[i] {
			t.Fatalf("order = %v, want %v (chronological by first event, not closed-before-open)", gotOrder, wantOrder)
		}
	}
	if !records[0].Removed.IsZero() {
		t.Errorf("a's record = %+v, want it still open", records[0])
	}
	if !records[3].Removed.IsZero() {
		t.Errorf("c's record = %+v, want it still open", records[3])
	}
}

func equalInts(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
