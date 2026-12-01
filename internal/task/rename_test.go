package task

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/petersng/bosun/internal/config"
)

// renameFixture writes sample() into a fresh task directory.
func renameFixture(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := sample().Write(dir); err != nil {
		t.Fatal(err)
	}
	return dir
}

// taskJSON reads a task directory's raw task.json bytes.
func taskJSON(t *testing.T, dir string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, FileName))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// taskKeys decodes task.json's top-level keys, so a test can see a field
// omitempty left out.
func taskKeys(t *testing.T, dir string) map[string]json.RawMessage {
	t.Helper()
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(taskJSON(t, dir), &keys); err != nil {
		t.Fatal(err)
	}
	return keys
}

// Rename writes and replaces the name, and clearing drops the key itself.
func TestRenameWritesReplacesAndClearsTheName(t *testing.T) {
	dir := renameFixture(t)
	for _, want := range []string{"Billing fix", "Billing rollback", ""} {
		f, err := Rename(dir, want)
		if err != nil {
			t.Fatalf("Rename(%q): %v", want, err)
		}
		if f.Name != want {
			t.Errorf("Rename(%q) returned Name %q", want, f.Name)
		}
		if got := readTask(t, dir).Name; got != want {
			t.Errorf("re-read Name = %q, want %q", got, want)
		}
	}
	if _, ok := taskKeys(t, dir)["name"]; ok {
		t.Errorf("a cleared name left a name key behind:\n%s", taskJSON(t, dir))
	}
}

// The trim runs before the length check.
func TestRenameTrimsOuterWhitespace(t *testing.T) {
	longest := strings.Repeat("a", MaxNameLen)
	cases := map[string]string{
		"  Billing fix \n":     "Billing fix",
		"  \t" + longest + " ": longest,
	}
	for in, want := range cases {
		dir := renameFixture(t)
		f, err := Rename(dir, in)
		if err != nil {
			t.Fatalf("Rename(%q): %v", in, err)
		}
		if onDisk := readTask(t, dir).Name; f.Name != want || onDisk != want {
			t.Errorf("Rename(%q) stored %q (on disk %q), want %q", in, f.Name, onDisk, want)
		}
	}
}

// Control characters and overlong names never reach disk.
func TestRenameRefusesANameNoRowCanShow(t *testing.T) {
	cases := []struct {
		name string
		in   string
	}{
		{"control character", "billing\tfix"},
		{"escape sequence", "\x1b[31mred"},
		{"41 characters", strings.Repeat("a", MaxNameLen+1)},
		{"41 multibyte characters", strings.Repeat("漢", MaxNameLen+1)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := renameFixture(t)
			before := taskJSON(t, dir)

			f, err := Rename(dir, tc.in)
			if !errors.Is(err, ErrInvalidName) || !IsAny(err, NameErrs) {
				t.Fatalf("Rename(%q) = %+v, %v, want ErrInvalidName, a name error", tc.in, f, err)
			}
			if !bytes.Equal(taskJSON(t, dir), before) {
				t.Errorf("a refused rename rewrote task.json:\n%s", taskJSON(t, dir))
			}
		})
	}
}

// The length cap counts runes, not bytes.
func TestRenameAcceptsFortyMultibyteRunes(t *testing.T) {
	for _, want := range []string{strings.Repeat("é", MaxNameLen), strings.Repeat("漢", MaxNameLen)} {
		dir := renameFixture(t)
		f, err := Rename(dir, want)
		if err != nil {
			t.Fatalf("Rename(%q): %v", want, err)
		}
		if onDisk := readTask(t, dir).Name; f.Name != want || onDisk != want {
			t.Errorf("Rename stored %q (on disk %q), want %q", f.Name, onDisk, want)
		}
	}
}

// The write goes through Update, not a blind Write.
func TestRenameKeepsFieldsItDoesNotOwn(t *testing.T) {
	dir := renameFixture(t)
	want := sample()
	want.Name = "Billing fix"

	if _, err := Rename(dir, want.Name); err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff(want, readTask(t, dir)); diff != "" {
		t.Errorf("a rename changed more than the name (-want +got):\n%s", diff)
	}
}

// An unnamed task and an unreadable task.json both fall back to the slug.
func TestDisplayNameFallsBackToTheSlug(t *testing.T) {
	cases := []struct {
		name string
		file *File
		want string
	}{
		{"named", &File{Name: "Billing fix", Title: "Billing", Prompt: "fix billing"}, "Billing fix"},
		{"titled", &File{Title: "Billing", Prompt: "fix billing"}, "Billing"},
		{"prompted", &File{Prompt: "fix billing"}, "email"},
		{"unnamed", &File{}, "email"},
		{"unreadable", nil, "email"},
	}
	for _, tc := range cases {
		if got := DisplayName(tc.file, "email"); got != tc.want {
			t.Errorf("DisplayName(%s) = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// The prompt's first line labels a task before its agent sets a title, cut on a whole word.
func TestAutoLabelFallsBackToThePrompt(t *testing.T) {
	short := &File{Prompt: "  fix   billing\nthen test it"}
	autoLabel(short, config.AutoNameFollow, "")
	if short.Title != "fix billing" {
		t.Errorf("Title = %q, want the prompt's first line", short.Title)
	}
	f := &File{Prompt: "read ACME-1421, plan the email notifications work and then build it"}
	autoLabel(f, config.AutoNameFollow, "")
	got := f.Title
	if want := "read ACME-1421, plan the email…"; got != want {
		t.Errorf("Title = %q, want %q", got, want)
	}
	if n := len([]rune(got)); n > MaxNameLen {
		t.Errorf("Label is %d runes, want at most %d", n, MaxNameLen)
	}
}

// A leading status glyph is stripped, and slug, host and placeholder titles are rejected.
func TestTitleLabelKeepsOnlyATopic(t *testing.T) {
	cases := []struct{ title, want string }{
		{"✳ Auto name sessions", "Auto name sessions"},
		{"⠐ Auto name sessions", "Auto name sessions"},
		{"Auto name sessions", "Auto name sessions"},
		{"", ""},
		{"✳", ""},
		{"email", ""},
		{"✳ Claude Code", ""},
		{hostname(), ""},
	}
	for _, tc := range cases {
		if got := titleLabel(tc.title, "email"); got != tc.want {
			t.Errorf("titleLabel(%q) = %q, want %q", tc.title, got, tc.want)
		}
	}
}

// Reading drops what CleanName would refuse rather than failing the task.
func TestReadRepairsANameBosunDidNotWrite(t *testing.T) {
	cases := []struct {
		name, written, want string
	}{
		{"a newline", "line one\nline two", "line oneline two"},
		{"a tab", "billing\tretry", "billingretry"},
		{"an escape", "billing\x1b[31m", "billing[31m"},
		{"surrounding space", "  billing retry  ", "billing retry"},
		{"past the cap", strings.Repeat("x", MaxNameLen+10), strings.Repeat("x", MaxNameLen)},
		{"a name bosun wrote", "billing retry", "billing retry"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			f := sample()
			f.Name = c.written
			if err := f.Write(dir); err != nil {
				t.Fatal(err)
			}

			read, err := Read(dir)
			if err != nil {
				t.Fatalf("Read: %v", err)
			}
			if read.Name != c.want {
				t.Errorf("Read name = %q, want %q", read.Name, c.want)
			}
		})
	}
}

// safeName's output passes CleanName and is idempotent.
func TestSafeNameAgreesWithCleanName(t *testing.T) {
	inputs := []string{
		"", "billing retry", "  padded  ", "line\nbreak", "tab\tseparated",
		"\x1b[31mred", strings.Repeat("x", MaxNameLen+20), strings.Repeat("é", MaxNameLen+1),
		"\u200bzero width", "\u202ereversed", "\u00a0nbsp\u00a0", "只是一个名字",
	}
	for _, in := range inputs {
		safe := safeName(in)

		clean, err := CleanName(safe)
		if err != nil {
			t.Errorf("safeName(%q) = %q, which CleanName refuses: %v", in, safe, err)
		}
		if clean != safe {
			t.Errorf("CleanName(safeName(%q)) = %q, want safeName's own %q", in, clean, safe)
		}
		if again := safeName(safe); again != safe {
			t.Errorf("safeName is not idempotent on %q: %q then %q", in, safe, again)
		}
	}
}
