package task

import (
	"os"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/petersng/bosun/internal/config"
)

// TopicCheck is the state of a task's topic checks: when the last one ran,
// the context it saw, and how many checks in a row found a new topic.
type TopicCheck struct {
	CheckedAt time.Time `json:"checked_at"`
	Mark      string    `json:"mark,omitempty"`
	Streak    int       `json:"streak,omitempty"`
	Pending   string    `json:"pending,omitempty"`
}

// Verdict is a topic check's answer: VerdictSame, VerdictRelated or
// VerdictNew, with the label it proposes for a new topic.
type Verdict struct {
	Kind  string `json:"verdict"`
	Label string `json:"label"`
}

// Verdict kinds. Only VerdictNew moves a label.
const (
	VerdictSame    = "same"
	VerdictRelated = "related"
	VerdictNew     = "new"
)

// newTopicStreak is how many checks in a row must find a new topic before a
// label moves, so one stray question never renames a task.
const newTopicStreak = 2

// TopicOutcome is what RecordTopic changed: a rename (From being the old
// label) or a suggested name. Both empty is no change.
type TopicOutcome struct {
	Renamed, From, Suggested string
}

// genericTitles are terminal titles an agent shows before it has a topic.
var genericTitles = []string{"claude code"}

// hostname is tmux's default pane title, shown until a program sets its own.
var hostname = sync.OnceValue(func() string {
	h, _ := os.Hostname()
	return h
})

// recordAutoLabel brings f's automatic label up to date with the agent pane's
// title, writing only when something changed.
func recordAutoLabel(dir string, f *File, mode config.AutoName, paneTitle, slug string) *File {
	next := *f
	autoLabel(&next, mode, titleLabel(paneTitle, slug))
	if next.Title == f.Title && next.PaneTitle == f.PaneTitle && next.SuggestedName == f.SuggestedName {
		return f
	}
	updated, err := Update(dir, func(cur *File) { autoLabel(cur, mode, titleLabel(paneTitle, slug)) })
	if err != nil {
		return f
	}
	return updated
}

// autoLabel sets f's automatic label: a changed agent title, else the label
// recorded, else the prompt's first line. An unchanged title never undoes a
// topic rename. Off clears it; a mode without topic checks drops suggestions.
func autoLabel(f *File, mode config.AutoName, paneLabel string) {
	if !mode.ChecksTopic() {
		f.SuggestedName = ""
	}
	switch {
	case !mode.Labels():
		f.Title, f.PaneTitle = "", ""
	case paneLabel != "" && paneLabel != f.PaneTitle:
		f.Title, f.PaneTitle = paneLabel, paneLabel
	case f.Title == "":
		line, _, _ := strings.Cut(strings.TrimSpace(f.Prompt), "\n")
		f.Title = fitLabel(line)
	}
}

// RecordTopic records a topic check on context mark; a nil verdict only
// restarts the interval. The second new topic in a row renames (follow mode)
// or suggests a name. A mark already recorded changes nothing, so two
// dashboards cannot count one change twice.
func RecordTopic(dir string, mode config.AutoName, mark string, now time.Time, v *Verdict) (TopicOutcome, error) {
	var out TopicOutcome
	_, err := Update(dir, func(f *File) {
		out = TopicOutcome{}
		if v != nil && f.Topic != nil && f.Topic.Mark == mark {
			return // another observer already judged this context
		}
		t := TopicCheck{CheckedAt: now}
		if f.Topic != nil {
			t = *f.Topic
			t.CheckedAt = now
		}
		f.Topic = &t
		if v == nil {
			return
		}
		t.Mark = mark
		label := fitLabel(v.Label)
		if v.Kind != VerdictNew || label == "" || strings.EqualFold(label, Label(f)) {
			t.Streak, t.Pending = 0, ""
			return
		}
		if t.Streak++; t.Streak < newTopicStreak {
			t.Pending = label
			return
		}
		t.Streak, t.Pending = 0, ""
		switch {
		case f.Name == "" && mode == config.AutoNameFollow:
			out.From, out.Renamed = f.Title, label
			f.PreviousTitle, f.Title = f.Title, label
		case label != f.DismissedName && label != f.SuggestedName:
			f.SuggestedName, out.Suggested = label, label
		}
	})
	return out, err
}

// titleLabel turns an agent pane's title into a label without its leading
// status glyph, or "" for one naming no topic (slug, host, placeholder).
func titleLabel(title, slug string) string {
	label := fitLabel(strings.TrimLeftFunc(title, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsNumber(r)
	}))
	if label == slug || label == hostname() || slices.Contains(genericTitles, strings.ToLower(label)) {
		return ""
	}
	return label
}

// fitLabel collapses s's whitespace and cuts it to MaxNameLen on a word
// boundary, marking the cut with an ellipsis.
func fitLabel(s string) string {
	label := strings.Join(strings.Fields(s), " ")
	if runes := []rune(label); len(runes) > MaxNameLen {
		label = string(runes[:MaxNameLen-1])
		if i := strings.LastIndexByte(label, ' '); i > 0 {
			label = label[:i]
		}
		label += "…"
	}
	return safeName(label)
}
