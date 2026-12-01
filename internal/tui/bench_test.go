package tui

import (
	"fmt"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/petersng/bosun/internal/config"
	"github.com/petersng/bosun/internal/gh"
	"github.com/petersng/bosun/internal/prstatus"
	"github.com/petersng/bosun/internal/render/rendertest"
	"github.com/petersng/bosun/internal/task"
)

// benchTaskCount is how many rows BenchmarkDashboardView renders.
const benchTaskCount = 50

// benchModel is benchTaskCount golden tasks at 200x60, color on, PR cells loaded.
func benchModel(previewHidden bool) Model {
	m := newTestModel(nilReconcile)
	pinClock(&m)
	m.previewHidden = previewHidden
	m.deps.Task.Cfg.Repos = []config.Repo{{Name: "backend", Path: "/src/backend"}}
	m.deps.Task.Cfg.Workspaces = goldenWorkspaces()
	m.deps.PRRow = (&prLoads{}).row
	m, _ = update(m, tea.WindowSizeMsg{Width: 200, Height: 60})

	golden := rendertest.GoldenTasks()
	tasks := make([]task.Task, 0, benchTaskCount)
	for i := range benchTaskCount {
		t := golden[i%len(golden)]
		file := *t.File
		t.File = &file
		t.Slug = fmt.Sprintf("%s-%02d", t.Slug, i)
		tasks = append(tasks, t)
	}
	m, _ = update(m, tasksMsg{tasks: tasks})

	rows := map[string]prstatus.Bar{}
	for i, t := range m.tasks {
		pr := gh.PR{Number: 40 + i, State: "OPEN", Unresolved: i % 3, Pending: i % 4, Total: 5}
		rows[t.Key()] = prstatus.Bar{Repos: []prstatus.Repo{{Name: "backend", PR: pr}}}
	}
	m, _ = update(m, columnMsg(m, rows))
	return m
}

// A dashboard frame is rendered after every message, so its cost matters.
func BenchmarkDashboardView(b *testing.B) {
	for _, bc := range []struct {
		name   string
		hidden bool
	}{{"preview", false}, {"nopreview", true}} {
		b.Run(bc.name, func(b *testing.B) {
			m := benchModel(bc.hidden)
			b.ReportAllocs()
			for b.Loop() {
				_ = m.View()
			}
		})
	}
}
