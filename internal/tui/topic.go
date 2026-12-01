package tui

import (
	"errors"
	"fmt"
	"sync"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/petersng/bosun/internal/task"
	"github.com/petersng/bosun/internal/topic"
)

// topicDoneMsg carries one topic check's result for the task key names.
type topicDoneMsg struct {
	key, slug string
	out       task.TopicOutcome
	err       error
}

// startTopicChecks starts a background topic check for every due task that
// went from running to waiting or idle since prev, unless one already runs.
func (m *Model) startTopicChecks(prev, next []task.Task) tea.Cmd {
	if m.deps.CheckTopic == nil || m.deps.TopicDue == nil {
		return nil
	}
	before := make(map[string]task.Status, len(prev))
	for _, t := range prev {
		before[t.Key()] = t.Status
	}
	var cmds []tea.Cmd
	for _, t := range next {
		if before[t.Key()] != task.StatusRunning || !settled(t.Status) || m.topics[t.Key()] || !m.deps.TopicDue(t) {
			continue
		}
		m.topics[t.Key()] = true
		m.topicRuns.Add(1)
		cmds = append(cmds, m.topicCmd(t))
	}
	return tea.Batch(cmds...)
}

// topicStopWait bounds how long an exiting dashboard waits for its cancelled
// checks to end, so a model call is killed rather than left running unseen.
const topicStopWait = 2 * time.Second

// waitAtMost waits for wg up to d, since a check whose command Bubble Tea
// never ran would otherwise hold the exit forever.
func waitAtMost(wg *sync.WaitGroup, d time.Duration) {
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(d):
	}
}

// settled reports whether s marks a turn's end.
func settled(s task.Status) bool { return s == task.StatusWaiting || s == task.StatusIdle }

// topicCmd runs one check off the update loop; it bounds its own time and
// ends when the dashboard exits.
func (m *Model) topicCmd(t task.Task) tea.Cmd {
	check, ctx, runs := m.deps.CheckTopic, m.topicCtx, m.topicRuns
	return func() tea.Msg {
		defer runs.Done()
		out, err := check(ctx, t)
		return topicDoneMsg{key: t.Key(), slug: t.Slug, out: out, err: err}
	}
}

// applyTopicDone reports a rename or suggestion and polls so the row shows it.
// A failure, already in task.json, only takes an empty message line.
func (m *Model) applyTopicDone(msg topicDoneMsg) tea.Cmd {
	delete(m.topics, msg.key)
	switch {
	case msg.out.Renamed != "":
		from := msg.out.From
		if from == "" {
			from = msg.slug
		}
		m.message = fmt.Sprintf("renamed %q → %q", from, msg.out.Renamed)
	case msg.out.Suggested != "":
		m.message = m.suggestionNote(msg.slug, msg.out.Suggested)
	case msg.err != nil && !errors.Is(msg.err, topic.ErrNoContext) && m.message == "":
		m.message = fmt.Sprintf("%s: topic check failed: %v", msg.slug, msg.err)
		return nil
	default:
		return nil
	}
	return m.forceRefresh()
}

// suggestionNote names the suggested label and the key that renames it.
func (m *Model) suggestionNote(slug, suggested string) string {
	return fmt.Sprintf("%s: topic moved: %q", slug, suggested) + keyPhrase(m.keys.Rename, " · %s to rename")
}

// suggestion is the name a topic check suggested for t, "" when none waits.
func suggestion(t task.Task) string {
	if t.File == nil {
		return ""
	}
	return t.File.SuggestedName
}
