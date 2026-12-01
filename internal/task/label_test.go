package task

import (
	"fmt"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/petersng/bosun/internal/config"
)

// Each case moves a task's automatic label through one poll.
func TestAutoLabel(t *testing.T) {
	cases := []struct {
		name      string
		mode      config.AutoName
		file      File
		paneLabel string
		want      File
	}{
		{
			name:      "off clears the label and the title it came from",
			mode:      config.AutoNameOff,
			file:      File{Title: "Email digest", PaneTitle: "Email digest", SuggestedName: "Retries"},
			paneLabel: "Email digest",
			want:      File{},
		},
		{
			name:      "title mode drops a suggestion",
			mode:      config.AutoNameTitle,
			file:      File{Title: "Email digest", PaneTitle: "Email digest", SuggestedName: "Retries"},
			paneLabel: "Email digest",
			want:      File{Title: "Email digest", PaneTitle: "Email digest"},
		},
		{
			name:      "follow keeps a suggestion",
			mode:      config.AutoNameFollow,
			file:      File{Title: "Email digest", PaneTitle: "Email digest", SuggestedName: "Retries"},
			paneLabel: "Email digest",
			want:      File{Title: "Email digest", PaneTitle: "Email digest", SuggestedName: "Retries"},
		},
		{
			name:      "a new agent title wins",
			mode:      config.AutoNameFollow,
			file:      File{Title: "Retries", PaneTitle: "Email digest", PreviousTitle: "Email digest"},
			paneLabel: "Billing export",
			want:      File{Title: "Billing export", PaneTitle: "Billing export", PreviousTitle: "Email digest"},
		},
		{
			name:      "an unchanged agent title keeps a topic rename",
			mode:      config.AutoNameFollow,
			file:      File{Title: "Retries", PaneTitle: "Email digest", PreviousTitle: "Email digest"},
			paneLabel: "Email digest",
			want:      File{Title: "Retries", PaneTitle: "Email digest", PreviousTitle: "Email digest"},
		},
		{
			name:      "no agent title keeps the recorded label",
			mode:      config.AutoNameFollow,
			file:      File{Title: "Email digest", PaneTitle: "Email digest", Prompt: "send it"},
			paneLabel: "",
			want:      File{Title: "Email digest", PaneTitle: "Email digest", Prompt: "send it"},
		},
		{
			name: "the prompt labels a task before its agent sets a title",
			mode: config.AutoNameSuggest,
			file: File{Prompt: "send the digest\nthen test it"},
			want: File{Title: "send the digest", Prompt: "send the digest\nthen test it"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.file
			autoLabel(&got, tc.mode, tc.paneLabel)
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("autoLabel (-want +got):\n%s", diff)
			}
		})
	}
}

// labelFixture is renameFixture with an automatic label already recorded.
func labelFixture(t *testing.T, mutate func(*File)) string {
	t.Helper()
	dir := renameFixture(t)
	if _, err := Update(dir, func(f *File) {
		f.Title = "Email digest"
		if mutate != nil {
			mutate(f)
		}
	}); err != nil {
		t.Fatal(err)
	}
	return dir
}

// record runs RecordTopic at the next minute of a fixed clock.
func record(t *testing.T, dir string, mode config.AutoName, step int, v *Verdict) TopicOutcome {
	t.Helper()
	now := time.Date(2026, 9, 27, 10, step, 0, 0, time.UTC)
	out, err := RecordTopic(dir, mode, fmt.Sprint("mark", step), now, v)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func verdict(kind, label string) *Verdict { return &Verdict{Kind: kind, Label: label} }

// Only two new verdicts in a row rename, and a same or related one in between resets the count.
func TestRecordTopicWaitsForTwoNewVerdictsInARow(t *testing.T) {
	dir := labelFixture(t, nil)

	if out := record(t, dir, config.AutoNameFollow, 1, verdict(VerdictNew, "Billing export")); out != (TopicOutcome{}) {
		t.Errorf("first new verdict = %+v, want no change yet", out)
	}
	f := readTask(t, dir)
	if f.Title != "Email digest" || f.Topic.Streak != 1 || f.Topic.Pending != "Billing export" {
		t.Errorf("Title, Topic = %q, %+v, want the label kept and Billing export pending", f.Title, f.Topic)
	}

	for i, kind := range []string{VerdictSame, VerdictRelated} {
		if i > 0 {
			record(t, dir, config.AutoNameFollow, 2, verdict(VerdictNew, "Billing export"))
		}
		record(t, dir, config.AutoNameFollow, 3, verdict(kind, "Email digest tests"))
		f := readTask(t, dir)
		if f.Title != "Email digest" || f.Topic.Streak != 0 || f.Topic.Pending != "" {
			t.Errorf("after a %s verdict, Title, Topic = %q, %+v, want the label kept and the streak reset", kind, f.Title, f.Topic)
		}
	}

	record(t, dir, config.AutoNameFollow, 4, verdict(VerdictNew, "Billing export"))
	out := record(t, dir, config.AutoNameFollow, 5, verdict(VerdictNew, "Billing export"))
	if want := (TopicOutcome{Renamed: "Billing export", From: "Email digest"}); out != want {
		t.Errorf("second new verdict = %+v, want %+v", out, want)
	}
	f = readTask(t, dir)
	if f.Title != "Billing export" || f.PreviousTitle != "Email digest" || f.SuggestedName != "" {
		t.Errorf("Title, PreviousTitle, SuggestedName = %q, %q, %q, want a rename from Email digest",
			f.Title, f.PreviousTitle, f.SuggestedName)
	}
	if f.Topic.Streak != 0 || f.Topic.Pending != "" || f.Topic.Mark != "mark5" {
		t.Errorf("Topic = %+v, want the streak spent and the mark recorded", f.Topic)
	}
}

// A user name and suggest mode get a suggestion, never a rename.
func TestRecordTopicSuggestsWhereItMayNotRename(t *testing.T) {
	cases := map[string]struct {
		mode   config.AutoName
		mutate func(*File)
	}{
		"follow with a given name": {config.AutoNameFollow, func(f *File) { f.Name = "Mine" }},
		"suggest":                  {config.AutoNameSuggest, nil},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			dir := labelFixture(t, tc.mutate)
			before := readTask(t, dir)
			record(t, dir, tc.mode, 1, verdict(VerdictNew, "Billing export"))
			out := record(t, dir, tc.mode, 2, verdict(VerdictNew, "Billing export"))
			if want := (TopicOutcome{Suggested: "Billing export"}); out != want {
				t.Errorf("outcome = %+v, want %+v", out, want)
			}
			f := readTask(t, dir)
			if f.Name != before.Name || f.Title != before.Title || f.SuggestedName != "Billing export" {
				t.Errorf("Name, Title, SuggestedName = %q, %q, %q, want the labels kept and Billing export suggested",
					f.Name, f.Title, f.SuggestedName)
			}
		})
	}
}

func TestRecordTopicNeverResuggestsADismissedLabel(t *testing.T) {
	dir := labelFixture(t, func(f *File) { f.DismissedName = "Billing export" })
	record(t, dir, config.AutoNameSuggest, 1, verdict(VerdictNew, "Billing export"))
	if out := record(t, dir, config.AutoNameSuggest, 2, verdict(VerdictNew, "Billing export")); out != (TopicOutcome{}) {
		t.Errorf("outcome = %+v, want no suggestion of a dismissed label", out)
	}
	if got := readTask(t, dir).SuggestedName; got != "" {
		t.Errorf("SuggestedName = %q, want none", got)
	}
	record(t, dir, config.AutoNameSuggest, 3, verdict(VerdictNew, "Invoice export"))
	if out := record(t, dir, config.AutoNameSuggest, 4, verdict(VerdictNew, "Invoice export")); out.Suggested != "Invoice export" {
		t.Errorf("outcome = %+v, want Invoice export suggested", out)
	}
}

// A failed check moves only CheckedAt, keeping the mark so the context is asked again.
func TestRecordTopicFailedCheckOnlyRestartsTheInterval(t *testing.T) {
	dir := labelFixture(t, nil)
	record(t, dir, config.AutoNameFollow, 1, verdict(VerdictNew, "Billing export"))
	before := readTask(t, dir)

	now := time.Date(2026, 9, 27, 11, 0, 0, 0, time.UTC)
	out, err := RecordTopic(dir, config.AutoNameFollow, "other mark", now, nil)
	if err != nil {
		t.Fatal(err)
	}
	if out != (TopicOutcome{}) {
		t.Errorf("outcome = %+v, want none", out)
	}
	want := before
	want.Topic = &TopicCheck{CheckedAt: now, Mark: "mark1", Streak: 1, Pending: "Billing export"}
	if diff := cmp.Diff(want, readTask(t, dir)); diff != "" {
		t.Errorf("a failed check changed more than CheckedAt (-want +got):\n%s", diff)
	}
}

// Two verdicts on one mark count once.
func TestRecordTopicIgnoresAContextAlreadyJudged(t *testing.T) {
	dir := labelFixture(t, nil)
	record(t, dir, config.AutoNameFollow, 1, verdict(VerdictNew, "Billing export"))
	now := time.Date(2026, 9, 27, 10, 2, 0, 0, time.UTC)
	out, err := RecordTopic(dir, config.AutoNameFollow, "mark1", now, verdict(VerdictNew, "Billing export"))
	if err != nil {
		t.Fatal(err)
	}
	if out != (TopicOutcome{}) {
		t.Errorf("outcome = %+v, want none for a context already judged", out)
	}
	if f := readTask(t, dir); f.Title != "Email digest" || f.Topic.Streak != 1 {
		t.Errorf("Title, Topic = %q, %+v, want the label kept and the streak still 1", f.Title, f.Topic)
	}
}

// A dismissal is remembered, and dismissing with none pending keeps the last one.
func TestDismissSuggestionRemembersIt(t *testing.T) {
	dir := labelFixture(t, func(f *File) { f.SuggestedName = "Billing export" })
	f, err := DismissSuggestion(dir)
	if err != nil {
		t.Fatal(err)
	}
	if f.SuggestedName != "" || f.DismissedName != "Billing export" {
		t.Errorf("SuggestedName, DismissedName = %q, %q, want Billing export dismissed", f.SuggestedName, f.DismissedName)
	}
	if f, err = DismissSuggestion(dir); err != nil || f.DismissedName != "Billing export" {
		t.Errorf("DismissedName = %q (%v), want a second dismiss to keep it", f.DismissedName, err)
	}
}

// Naming or clearing drops the suggestion.
func TestRenameAnswersASuggestion(t *testing.T) {
	for _, name := range []string{"Billing export", ""} {
		dir := labelFixture(t, func(f *File) { f.SuggestedName = "Billing export" })
		if _, err := Rename(dir, name); err != nil {
			t.Fatal(err)
		}
		if got := readTask(t, dir).SuggestedName; got != "" {
			t.Errorf("Rename(%q) left SuggestedName %q", name, got)
		}
	}
}
