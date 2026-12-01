package tui

import (
	"fmt"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/petersng/bosun/internal/task"
)

// sixTasks builds task-0 through task-5.
func sixTasks() []task.Task {
	out := make([]task.Task, 6)
	for i := range out {
		out[i] = task.Task{Slug: fmt.Sprintf("task-%d", i), Status: task.StatusIdle}
	}
	return out
}

// withoutTask returns tasks with slug removed.
func withoutTask(tasks []task.Task, slug string) []task.Task {
	out := make([]task.Task, 0, len(tasks))
	for _, t := range tasks {
		if t.Slug != slug {
			out = append(out, t)
		}
	}
	return out
}

// Removing the selected task lands on the nearest row, not the top, so the next x or r stays
// nearby.
func TestRemovingTheSelectedTaskLandsOnTheNearestRow(t *testing.T) {
	cases := []struct {
		removed, want string
	}{
		{"task-4", "task-5"},
		{"task-5", "task-4"}, // nothing sorts after it, so the new last row
		{"task-0", "task-1"},
	}
	for _, c := range cases {
		m := newTestModel(nilReconcile)
		m, _ = update(m, tasksMsg{tasks: sixTasks()})
		m.setSelected(c.removed)

		m, _ = update(m, tasksMsg{tasks: withoutTask(sixTasks(), c.removed)})
		if m.selected != c.want {
			t.Errorf("removing %s selected %q, want the nearest row %q", c.removed, m.selected, c.want)
		}
	}
}

func TestFilterHidingTheSelectionLandsOnTheNearestMatch(t *testing.T) {
	m := newTestModel(nilReconcile)
	m, _ = update(m, tasksMsg{tasks: []task.Task{
		{Slug: "a1", Status: task.StatusIdle},
		{Slug: "a2", Status: task.StatusIdle},
		{Slug: "b1", Status: task.StatusIdle},
		{Slug: "b2", Status: task.StatusIdle},
		{Slug: "c1", Status: task.StatusIdle},
		{Slug: "c2", Status: task.StatusIdle},
	}})
	m.setSelected("b2")

	m, _ = update(m, runeMsg("/"))
	m, _ = update(m, runeMsg("1"))

	if got := len(m.filteredTasks()); got != 3 {
		t.Fatalf("setup assumption: %q should match a1, b1 and c1, got %d", m.filter, got)
	}
	if m.selected != "c1" {
		t.Errorf("selected = %q, want the nearest remaining match c1, not the first row", m.selected)
	}
}

func TestFilterMatchesTheNameAsWellAsTheSlug(t *testing.T) {
	tasks := []task.Task{
		{Slug: "happy-otter-0918", File: &task.File{Name: "billing retry"}, Status: task.StatusIdle},
		{Slug: "brave-lynx-0918", File: &task.File{Name: "signup emails"}, Status: task.StatusIdle},
		{Slug: "billing-cleanup", Status: task.StatusIdle},
	}
	cases := []struct {
		filter string
		want   []string
	}{
		{"billing", []string{"billing-cleanup", "happy-otter-0918"}}, // name and slug alike
		{"signup", []string{"brave-lynx-0918"}},
		{"otter", []string{"happy-otter-0918"}}, // the slug a named row stopped showing
		{"RETRY", []string{"happy-otter-0918"}}, // names match case-insensitively too
	}
	for _, c := range cases {
		m := newTestModel(nilReconcile)
		m, _ = update(m, tasksMsg{tasks: tasks})
		m.filter = c.filter

		var got []string
		for _, t := range m.filteredTasks() {
			got = append(got, t.Slug)
		}
		if fmt.Sprint(got) != fmt.Sprint(c.want) {
			t.Errorf("filter %q matched %q, want %q", c.filter, got, c.want)
		}
	}
}

// The filter result follows both a poll's new tasks and a filter edit.
func TestFilteredTasksFollowPollsAndEdits(t *testing.T) {
	m := newTestModel(nilReconcile)
	m, _ = update(m, tasksMsg{tasks: []task.Task{{Slug: "a1", Status: task.StatusIdle}, {Slug: "b2", Status: task.StatusIdle}}})
	m, _ = update(m, runeMsg("/"))
	m, _ = update(m, runeMsg("1"))
	if got := taskKeys(m.filteredTasks()); fmt.Sprint(got) != "[a1]" {
		t.Fatalf("filter 1 matched %q, want [a1]", got)
	}

	m, _ = update(m, tasksMsg{tasks: []task.Task{{Slug: "a1", Status: task.StatusIdle}, {Slug: "c1", Status: task.StatusIdle}}})
	if got := taskKeys(m.filteredTasks()); fmt.Sprint(got) != "[a1 c1]" {
		t.Errorf("after a poll, filter 1 matched %q, want [a1 c1]", got)
	}

	m, _ = update(m, tea.KeyMsg{Type: tea.KeyBackspace})
	m, _ = update(m, runeMsg("c"))
	if got := taskKeys(m.filteredTasks()); fmt.Sprint(got) != "[c1]" {
		t.Errorf("after editing to c, matched %q, want [c1]", got)
	}
}

// A Model built without New still takes a poll and a rescan.
func TestSetTasksWithoutConfigCache(t *testing.T) {
	m := newTestModel(nilReconcile)
	m.configCache = nil
	m, _ = update(m, rescanMsg{})
	m.setTasks([]task.Task{{Slug: "a"}})
	if m.configCache == nil {
		t.Error("setTasks left configCache nil")
	}
}

// A resolved workspace outlives a poll but not R's rescan; agent answers outlive both.
func TestRescanForgetsWorkspaceAnswers(t *testing.T) {
	m := newTestModel(nilReconcile)
	m.configCache.workspaceOK["kept"] = true
	m.configCache.agentOK["claude"] = true
	m, _ = update(m, tasksMsg{})
	if !m.configCache.workspaceOK["kept"] {
		t.Fatal("a poll dropped the cached workspace answer")
	}
	m, _ = update(m, rescanMsg{})
	if len(m.configCache.workspaceOK) != 0 || !m.configCache.agentOK["claude"] {
		t.Errorf("after rescan workspace=%v agent=%v, want workspaces forgotten and agents kept",
			m.configCache.workspaceOK, m.configCache.agentOK)
	}
}
