package tui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"github.com/petersng/bosun/internal/gh"
	"github.com/petersng/bosun/internal/prstatus"
	"github.com/petersng/bosun/internal/task"
)

// prBarModel is a loaded dashboard whose selected task has the given PR bar.
func prBarModel(t *testing.T, bar prstatus.Bar) Model {
	t.Helper()
	m := sizedTestModel(100, 24)
	m.color = true
	m, _ = update(m, tasksMsg{tasks: []task.Task{{Slug: "alpha", Status: task.StatusIdle, File: &task.File{}}}})
	m.prBar, m.prBarKey = bar, m.tasks[0].Key()
	return m
}

// The URL goes on the message line as plain text, since render.Truncate would turn a hyperlink's
// control characters into a second visible URL.
func TestOpenPRPutsTheURLOnTheMessageLine(t *testing.T) {
	const url = "https://github.com/petersng/bosun/pull/695"
	m := prBarModel(t, prstatus.Bar{Workspace: "acme", Repos: []prstatus.Repo{
		{Name: "backend", Head: "aaa", PR: gh.PR{Number: 695, URL: url, State: "OPEN", HeadOID: "aaa"}},
	}})

	m, _ = update(m, runeMsg("o"))

	if !strings.Contains(m.message, url) {
		t.Errorf("message = %q, want the URL as copyable text", m.message)
	}
	if strings.ContainsRune(m.message, '\x1b') {
		t.Errorf("message = %q, want no escape: the message line strips them", m.message)
	}
	// Through the real render, since that is where the stripping would show.
	if !strings.Contains(ansi.Strip(m.View()), url) {
		t.Errorf("the URL does not survive onto the screen:\n%s", m.View())
	}
}

func TestOpenPRSaysWhenThereIsNoPR(t *testing.T) {
	m := prBarModel(t, prstatus.Bar{Workspace: "acme", Branch: "you/email",
		Repos: []prstatus.Repo{{Name: "backend", Head: "aaa"}}})

	m, _ = update(m, runeMsg("o"))

	if !strings.Contains(m.message, "no pull request") {
		t.Errorf("message = %q, want it to say there is no pull request", m.message)
	}
}

// Every repo's URL is listed, since each repo has its own PR.
func TestOpenPRNamesEveryRepo(t *testing.T) {
	const a, b = "https://github.com/o/app/pull/1", "https://github.com/o/api/pull/2"
	m := prBarModel(t, prstatus.Bar{Workspace: "acme", Labeled: true, Repos: []prstatus.Repo{
		{Name: "app", Head: "aaa", PR: gh.PR{Number: 1, URL: a, State: "OPEN", HeadOID: "aaa"}},
		{Name: "api", Head: "bbb", PR: gh.PR{Number: 2, URL: b, State: "OPEN", HeadOID: "bbb"}},
	}})

	m, _ = update(m, runeMsg("o"))

	plain := ansi.Strip(m.message)
	for _, want := range []string{a, b} {
		if !strings.Contains(plain, want) {
			t.Errorf("message = %q, want it to name %q", plain, want)
		}
	}
}

// Before its load lands, the placeholder bar has no repos, so the message says loading rather
// than no PR.
func TestOpenPRSaysLoadingBeforeTheBarArrives(t *testing.T) {
	m := sizedTestModel(100, 24)
	m, _ = update(m, tasksMsg{tasks: []task.Task{{
		Slug: "alpha", Status: task.StatusIdle,
		File: &task.File{Branch: "you/email"},
	}}})
	// No prBarKey, so nothing has been loaded for this row yet.

	m, _ = update(m, runeMsg("o"))

	if strings.Contains(m.message, "no pull request") {
		t.Errorf("message = %q, want it not to answer before anything looked", m.message)
	}
	if !strings.Contains(m.message, "loading") {
		t.Errorf("message = %q, want it to say the load is still running", m.message)
	}
}
