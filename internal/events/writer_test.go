package events

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
)

// childLogEnv makes a re-executed test binary a second process writing the
// log it names.
const childLogEnv = "BOSUN_TEST_EVENTS_CHILD_LOG"

const childEvents = 25

func TestMain(m *testing.M) {
	if path := os.Getenv(childLogEnv); path != "" {
		w := New(path, 1<<20, time.Now)
		w.ErrorSink = os.Stderr
		for i := 0; i < childEvents; i++ {
			w.Log(Event{Event: TaskCreated, Slug: "child"})
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func fixedNow() func() time.Time {
	t0 := time.Date(2026, 9, 10, 14, 0, 0, 0, time.UTC)
	return func() time.Time { return t0 }
}

func readLines(t *testing.T, path string) []Event {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out []Event
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if line == "" {
			continue
		}
		var e Event
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatalf("line is not valid JSON: %v\n%s", err, line)
		}
		out = append(out, e)
	}
	return out
}

func TestLogAppendsWithIncreasingSeq(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	w := New(path, 1<<20, fixedNow())
	w.Log(Event{Event: TaskCreated, Slug: "email"})
	w.Log(Event{Event: AgentStarted, Slug: "email"})

	got := readLines(t, path)
	if len(got) != 2 {
		t.Fatalf("got %d events, want 2", len(got))
	}
	if got[0].Seq != 1 || got[1].Seq != 2 {
		t.Errorf("seq = %d, %d, want 1, 2", got[0].Seq, got[1].Seq)
	}
	if got[0].TS.IsZero() {
		t.Error("TS was not filled in")
	}
}

// assertSeqRun checks the log holds want events with unique, gap-free seqs.
func assertSeqRun(t *testing.T, got []Event, want int) {
	t.Helper()
	if len(got) != want {
		t.Fatalf("log holds %d events, want %d", len(got), want)
	}
	seqs := make([]int64, len(got))
	for i, e := range got {
		seqs[i] = e.Seq
	}
	slices.Sort(seqs)
	for i, seq := range seqs {
		if seq != int64(i+1) {
			t.Fatalf("seq values collide or skip: sorted seq[%d] = %d, want %d", i, seq, i+1)
		}
	}
}

func TestLogTruncatesFreeText(t *testing.T) {
	long := strings.Repeat("x", 2000)
	cases := []struct {
		name  string
		event Event
		field func(Event) string
	}{
		{"cmd", Event{Event: SetupFailed, Slug: "email", Cmd: long}, func(e Event) string { return e.Cmd }},
		{"prompt", Event{Event: TaskCreated, Slug: "email", Prompt: long}, func(e Event) string { return e.Prompt }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "events.jsonl")
			w := New(path, 1<<20, fixedNow())
			w.Log(tc.event)

			if got := tc.field(readLines(t, path)[0]); len(got) > maxFreeText {
				t.Errorf("field is %d bytes, want at most %d so a record stays under the atomic append size", len(got), maxFreeText)
			}
		})
	}
}

func TestTruncateCutsOnARuneBoundary(t *testing.T) {
	got := truncate(strings.Repeat("é", maxFreeText))
	if !utf8.ValidString(got) {
		t.Errorf("truncate split a multi-byte rune: tail is %q", got[max(0, len(got)-8):])
	}
}

func TestTruncateBudgetsForJSONEscaping(t *testing.T) {
	cases := map[string]string{
		"control characters":  strings.Repeat("\x01", 2000),
		"html escapes":        strings.Repeat("<&>", 700),
		"quotes and slashes":  strings.Repeat(`"\`, 1000),
		"line separators":     strings.Repeat("\u2028", 700),
		"invalid utf8":        strings.Repeat("\xff", 2000),
		"multi-byte literals": strings.Repeat("é", 2000),
	}
	for name, in := range cases {
		t.Run(name, func(t *testing.T) {
			encoded, err := json.Marshal(truncate(in))
			if err != nil {
				t.Fatal(err)
			}
			if size := len(encoded) - 2; size > maxFreeText { // less the surrounding quotes
				t.Errorf("free text encodes to %d bytes, want at most %d: escaping was not counted", size, maxFreeText)
			}
		})
	}
}

// A log record stays under the atomic append size even with hostile free text in every
// field.
func TestLogRecordStaysUnderTheAtomicAppendSize(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	w := New(path, 1<<20, fixedNow())
	w.Log(Event{
		Event:     TaskCreated,
		Slug:      strings.Repeat("s", 64), // slugs are capped at 64 characters
		Workspace: "acme",
		Branch:    "you/" + strings.Repeat("b", 60),
		Base:      "main",
		Repos:     []string{"acme-api", "acme-shared", "acme-app", "acme-infra", "acme-web"},
		Agent:     "claude",
		Session:   "bosun/" + strings.Repeat("s", 64),
		URL:       "https://github.com/example/" + strings.Repeat("r", 40) + "/pull/482",
		Cmd:       strings.Repeat("\x01", 4000),
		Prompt:    strings.Repeat("é", 4000),
	})

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) >= 4096 {
		t.Errorf("record is %d bytes, want under the 4096 that makes a single append atomic", len(data))
	}
}

func TestRotatesAtLimit(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "events.jsonl")
	if err := os.WriteFile(path, []byte(strings.Repeat("{}\n", 100)), 0o600); err != nil {
		t.Fatal(err)
	}
	w := New(path, 100, fixedNow())
	w.Log(Event{Event: TaskCreated, Slug: "fresh"})

	if _, err := os.Stat(path + ".1"); err != nil {
		t.Fatalf("rotated file missing: %v", err)
	}
	got := readLines(t, path)
	if len(got) != 1 || got[0].Slug != "fresh" {
		t.Errorf("current log = %+v, want only the new event", got)
	}
}

// A log under the limit is not rotated, which protects the previous generation.
func TestRotateIfNeededLeavesALogUnderTheLimitAlone(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "events.jsonl")
	rotated := path + ".1"
	if err := os.WriteFile(rotated, []byte("real history\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("fresh\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	w := New(path, 1<<20, fixedNow()) // maxBytes is large: path is well under it
	w.rotateIfNeeded()

	got, err := os.ReadFile(rotated)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "real history\n" {
		t.Errorf("rotated generation = %q, want the real history preserved", got)
	}
}

// A lock file left by a crash mid rotation does not stop the next rotation.
func TestRotationIgnoresALeftoverLockFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "events.jsonl")
	if err := os.WriteFile(path, []byte(strings.Repeat("{}\n", 100)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+".rotate.lock", nil, 0o600); err != nil {
		t.Fatal(err)
	}

	w := New(path, 100, fixedNow())
	w.Log(Event{Event: TaskCreated, Slug: "fresh"})

	if _, err := os.Stat(path + ".1"); err != nil {
		t.Fatalf("rotation did not happen: %v", err)
	}
}

func TestLogIsSafeUnderConcurrency(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	w := New(path, 1<<20, fixedNow())
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			w.Log(Event{Event: TaskCreated, Slug: "email"})
		}()
	}
	wg.Wait()
	if got := readLines(t, path); len(got) != 50 {
		t.Errorf("wrote %d events, want 50 with no interleaved lines", len(got))
	}
}

// Two Writers racing on one log never hand out the same seq.
func TestSeparateWritersDoNotShareSeq(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	const writers, perWriter = 8, 25
	var wg sync.WaitGroup
	for i := 0; i < writers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			w := New(path, 1<<20, fixedNow())
			for j := 0; j < perWriter; j++ {
				w.Log(Event{Event: TaskCreated, Slug: "email"})
			}
		}()
	}
	wg.Wait()

	assertSeqRun(t, readLines(t, path), writers*perWriter)
}

// Seq stays unique across processes, so the lock is more than a goroutine mutex.
func TestSeqIsUniqueAcrossProcesses(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	const procs = 2
	var wg sync.WaitGroup
	failures := make(chan error, procs)
	for i := 0; i < procs; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cmd := exec.Command(os.Args[0])
			cmd.Env = append(os.Environ(), childLogEnv+"="+path)
			if out, err := cmd.CombinedOutput(); err != nil {
				failures <- fmt.Errorf("child writer failed: %v\n%s", err, out)
			}
		}()
	}
	wg.Wait()
	close(failures)
	for err := range failures {
		t.Fatal(err)
	}

	assertSeqRun(t, readLines(t, path), procs*childEvents)
}

func TestLogNeverFailsTheCaller(t *testing.T) {
	// A path inside a file rather than a directory can never be opened.
	dir := t.TempDir()
	blocker := filepath.Join(dir, "blocker")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	var sink strings.Builder
	w := New(filepath.Join(blocker, "events.jsonl"), 1<<20, fixedNow())
	w.ErrorSink = &sink
	w.Log(Event{Event: TaskCreated, Slug: "email"}) // must not panic
	if sink.Len() == 0 {
		t.Error("the failure was swallowed entirely, want it reported to the sink")
	}
}

func TestNewSeedsSeqFromCurrentLog(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "events.jsonl")
	if err := os.WriteFile(path, []byte(`{"ts":"2026-09-10T14:00:00Z","seq":7,"event":"task_created","slug":"first"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	w := New(path, 1<<20, fixedNow())
	w.Log(Event{Event: AgentStarted, Slug: "second"})

	got := readLines(t, path)
	if len(got) != 2 {
		t.Fatalf("got %d events, want 2", len(got))
	}
	if got[1].Seq != 8 {
		t.Errorf("seq = %d, want 8", got[1].Seq)
	}
}

func TestNewSeedsSeqFromRotatedLog(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "events.jsonl")
	rotated := path + ".1"
	if err := os.WriteFile(rotated, []byte(`{"ts":"2026-09-10T14:00:00Z","seq":12,"event":"task_created","slug":"old"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Current log is empty, as right after a rotation.
	if err := os.WriteFile(path, []byte(""), 0o600); err != nil {
		t.Fatal(err)
	}
	w := New(path, 1<<20, fixedNow())
	w.Log(Event{Event: TaskCreated, Slug: "new"})

	got := readLines(t, path)
	if len(got) != 1 {
		t.Fatalf("got %d events, want 1", len(got))
	}
	if got[0].Seq != 13 {
		t.Errorf("seq = %d, want 13", got[0].Seq)
	}
}

// Blank trailing lines are skipped, so trailing padding never restarts seq.
func TestLastSeqInFileSkipsBlankTrailingLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	record := `{"ts":"2026-09-10T14:00:00Z","seq":9,"event":"task_created","slug":"one"}` + "\n"
	if err := os.WriteFile(path, []byte(record+"\n  \n\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := lastSeqInFile(path); got != 9 {
		t.Errorf("lastSeqInFile = %d, want 9", got)
	}
}

func TestNewHandlesTruncatedFinalLine(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "events.jsonl")
	complete1 := `{"ts":"2026-09-10T14:00:00Z","seq":3,"event":"task_created","slug":"one"}
`
	complete2 := `{"ts":"2026-09-10T14:00:00Z","seq":4,"event":"agent_started","slug":"two"}
`
	truncated := `{"ts":"2026-09-10T14:00:00Z","seq":5,"event":"task
`
	if err := os.WriteFile(path, []byte(complete1+complete2+truncated), 0o600); err != nil {
		t.Fatal(err)
	}
	// First Writer should seed from seq=4 (last complete) and write seq=5
	w1 := New(path, 1<<20, fixedNow())
	w1.Log(Event{Event: PromptSendFailed, Slug: "four"})

	// Second Writer should seed from seq=5 and write seq=6
	w2 := New(path, 1<<20, fixedNow())
	w2.Log(Event{Event: PROpened, Slug: "five"})

	data, _ := os.ReadFile(path)
	lines := strings.Split(string(data), "\n")
	var events []Event
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var e Event
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			continue
		}
		events = append(events, e)
	}
	if len(events) < 2 {
		t.Fatalf("got %d valid events, want at least 2", len(events))
	}
	// Last two complete events should be seq=5 and seq=6
	if events[len(events)-2].Seq != 5 || events[len(events)-1].Seq != 6 {
		t.Errorf("last two events have seq=%d,%d, want 5,6", events[len(events)-2].Seq, events[len(events)-1].Seq)
	}
}

func TestNewOnCorruptLogStartsAtOne(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "events.jsonl")
	if err := os.WriteFile(path, []byte("garbage\nmore garbage\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// No valid JSON, so the first event is seq=1.
	w := New(path, 1<<20, fixedNow())
	w.Log(Event{Event: TaskCreated, Slug: "first"})

	// The next writer finds seq=1 from the first writer's event.
	w2 := New(path, 1<<20, fixedNow())
	w2.Log(Event{Event: AgentStarted, Slug: "second"})

	data, _ := os.ReadFile(path)
	lines := strings.Split(string(data), "\n")
	var events []Event
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" || line == "garbage" || line == "more garbage" {
			continue
		}
		var e Event
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			continue
		}
		events = append(events, e)
	}
	if len(events) < 2 {
		t.Fatalf("got %d valid events, want 2", len(events))
	}
	if events[0].Seq != 1 || events[1].Seq != 2 {
		t.Errorf("events have seq=%d,%d, want 1,2", events[0].Seq, events[1].Seq)
	}
}

func TestMultipleWritersProduceIncreasingSeq(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "events.jsonl")
	w1 := New(path, 1<<20, fixedNow())
	w1.Log(Event{Event: TaskCreated, Slug: "email"})
	w1.Log(Event{Event: AgentStarted, Slug: "email"})

	w2 := New(path, 1<<20, fixedNow())
	w2.Log(Event{Event: AgentStopped, Slug: "email"})
	w2.Log(Event{Event: TaskRemoved, Slug: "email"})

	got := readLines(t, path)
	if len(got) != 4 {
		t.Fatalf("got %d events, want 4", len(got))
	}
	for i, want := range []int64{1, 2, 3, 4} {
		if got[i].Seq != want {
			t.Errorf("event %d: seq = %d, want %d", i, got[i].Seq, want)
		}
	}
}

func TestNewOnUnreadablePathReturnsUsableWriter(t *testing.T) {
	dir := t.TempDir()
	blocker := filepath.Join(dir, "blocker")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	// A path inside a file can never be created.
	unreachable := filepath.Join(blocker, "events.jsonl")
	var sink strings.Builder
	w := New(unreachable, 1<<20, fixedNow())
	w.ErrorSink = &sink
	if w == nil {
		t.Fatal("New returned nil for unreadable path")
	}
	// Log must not panic even though every write fails.
	w.Log(Event{Event: TaskCreated, Slug: "test"})
}
