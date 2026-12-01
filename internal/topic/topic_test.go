package topic

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/petersng/bosun/internal/agent"
	"github.com/petersng/bosun/internal/config"
	"github.com/petersng/bosun/internal/task"
	"github.com/petersng/bosun/internal/tmux"
)

var start = time.Date(2026, 9, 27, 9, 0, 0, 0, time.UTC)

type call struct {
	dir  string
	argv []string
}

// fakeAsk stands in for the label command, answering with outs in turn, then err.
type fakeAsk struct {
	calls []call
	outs  []string
	err   error
}

func (f *fakeAsk) run(_ context.Context, dir, name string, args ...string) ([]byte, error) {
	f.calls = append(f.calls, call{dir: dir, argv: append([]string{name}, args...)})
	if len(f.outs) == 0 {
		return nil, f.err
	}
	out := f.outs[0]
	f.outs = f.outs[1:]
	return []byte(out), nil
}

// newTask writes an unnamed task labeled "Email digest" with a live agent pane.
func newTask(t *testing.T, worktree string) task.Task {
	t.Helper()
	dir := t.TempDir()
	f := &task.File{
		Slug: "email", Title: "Email digest", Primary: "backend", Agent: "claude", CreatedAt: start,
		Repos: []task.RepoRef{{Name: "backend", Worktree: worktree}},
	}
	if err := f.Write(dir); err != nil {
		t.Fatal(err)
	}
	return reread(t, task.Task{Dir: dir, Slug: "email", Pane: tmux.Pane{Target: "%1"}})
}

// reread refreshes tk's File from disk.
func reread(t *testing.T, tk task.Task) task.Task {
	t.Helper()
	f, err := task.Read(tk.Dir)
	if err != nil {
		t.Fatal(err)
	}
	tk.File = f
	return tk
}

func resolve(t *testing.T, name string) agent.Definition {
	t.Helper()
	def, err := agent.Resolve(name, config.Agent{})
	if err != nil {
		t.Fatal(err)
	}
	return def
}

// deps wires a check to ask, a pane showing *screen, and a clock reading *now.
func deps(ask *fakeAsk, screen *[]string, now *time.Time, claudeDir string) Deps {
	cfg := config.Defaults()
	return Deps{
		Cfg: &cfg,
		Run: ask.run,
		Capture: func(context.Context, string) ([]string, error) {
			return *screen, nil
		},
		Now:       func() time.Time { return *now },
		ClaudeDir: claudeDir,
	}
}

func TestParseVerdict(t *testing.T) {
	cases := []struct {
		name, out string
		want      task.Verdict
		wantErr   string
	}{
		{name: "plain", out: `{"verdict": "new", "label": "Billing export"}`, want: task.Verdict{Kind: "new", Label: "Billing export"}},
		{name: "fenced", out: "```json\n{\"verdict\": \"same\", \"label\": \"Email digest\"}\n```\n", want: task.Verdict{Kind: "same", Label: "Email digest"}},
		{name: "prose", out: "Sure! {\"verdict\": \"related\", \"label\": \"Digest tests\"} Hope that helps.", want: task.Verdict{Kind: "related", Label: "Digest tests"}},
		{name: "bad kind", out: `{"verdict": "maybe", "label": "x"}`, wantErr: "is not same, related or new"},
		{name: "no JSON", out: "I cannot tell.", wantErr: "printed no verdict"},
		{name: "broken JSON", out: `{"verdict": }`, wantErr: "topic check verdict"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseVerdict(tc.out)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Errorf("err = %v, want one containing %q", err, tc.wantErr)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Errorf("parseVerdict = %+v, %v, want %+v", got, err, tc.want)
			}
		})
	}
}

func TestScreenTail(t *testing.T) {
	if got := screenTail([]string{"", "  one  ", "   ", "two", ""}); got != "  one\ntwo" {
		t.Errorf("screenTail = %q, want the non-blank lines trimmed on the right", got)
	}
	var screen []string
	for i := range screenLines + 5 {
		screen = append(screen, fmt.Sprint("line ", i))
	}
	got := strings.Split(screenTail(screen), "\n")
	if len(got) != screenLines || got[0] != "line 5" {
		t.Errorf("screenTail kept %d lines from %q, want the last %d", len(got), got[0], screenLines)
	}
	if screenTail([]string{"", " "}) != "" {
		t.Error("screenTail of a blank screen is not empty")
	}
}

func TestDue(t *testing.T) {
	claude, gemini := resolve(t, "claude"), resolve(t, "gemini")
	checked := &task.TopicCheck{CheckedAt: start.Add(time.Hour)}
	cases := []struct {
		name  string
		mode  config.AutoName
		def   agent.Definition
		pane  tmux.Pane
		topic *task.TopicCheck
		after time.Duration
		want  bool
	}{
		{name: "interval passed since creation", mode: config.AutoNameFollow, def: claude, after: 30 * time.Minute, want: true},
		{name: "interval not yet passed", mode: config.AutoNameFollow, def: claude, after: 29 * time.Minute},
		{name: "suggest mode", mode: config.AutoNameSuggest, def: claude, after: time.Hour, want: true},
		{name: "title mode", mode: config.AutoNameTitle, def: claude, after: time.Hour},
		{name: "off", mode: config.AutoNameOff, def: claude, after: time.Hour},
		{name: "agent with no label model", mode: config.AutoNameFollow, def: gemini, after: time.Hour},
		{name: "dead pane", mode: config.AutoNameFollow, def: claude, pane: tmux.Pane{Target: "%1", Dead: true}, after: time.Hour},
		{name: "no pane", mode: config.AutoNameFollow, def: claude, pane: tmux.Pane{}, after: time.Hour},
		{name: "counted from the last check", mode: config.AutoNameFollow, def: claude, topic: checked, after: 80 * time.Minute},
		{name: "last check passed", mode: config.AutoNameFollow, def: claude, topic: checked, after: 90 * time.Minute, want: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config.Defaults()
			cfg.AutoName = tc.mode
			now := start.Add(tc.after)
			pane := tc.pane
			if pane == (tmux.Pane{}) && tc.name != "no pane" {
				pane = tmux.Pane{Target: "%1"}
			}
			tk := task.Task{File: &task.File{CreatedAt: start, Topic: tc.topic}, Pane: pane}
			d := Deps{Cfg: &cfg, Now: func() time.Time { return now }}
			if got := Due(d, tk, tc.def); got != tc.want {
				t.Errorf("Due = %v, want %v", got, tc.want)
			}
		})
	}
}

// A check asks only when the context changed, and the second new verdict in a row renames the
// task.
func TestCheckAsksOnlyWhenTheContextChanged(t *testing.T) {
	ask := &fakeAsk{outs: []string{
		`{"verdict": "new", "label": "Billing export"}`,
		`{"verdict": "new", "label": "Billing export"}`,
	}}
	screen := []string{"› export the billing CSV"}
	now := start.Add(time.Hour)
	d := deps(ask, &screen, &now, t.TempDir())
	codex := resolve(t, "codex")
	tk := newTask(t, t.TempDir())

	if out, err := Check(context.Background(), d, tk, codex); err != nil || out != (task.TopicOutcome{}) {
		t.Fatalf("first check = %+v, %v, want no change yet", out, err)
	}
	if len(ask.calls) != 1 {
		t.Fatalf("calls = %d, want 1", len(ask.calls))
	}
	c := ask.calls[0]
	if c.dir != os.TempDir() || c.argv[0] != "codex" || !strings.Contains(strings.Join(c.argv, " "), "-m gpt-6-luna") {
		t.Errorf("call = %+v, want codex on its label model in the temp dir", c)
	}
	if last := c.argv[len(c.argv)-1]; !strings.Contains(last, `Current title: "Email digest"`) || !strings.Contains(last, "export the billing CSV") {
		t.Errorf("prompt = %q, want the label and the screen in it", last)
	}

	tk = reread(t, tk)
	now = now.Add(time.Hour)
	if out, err := Check(context.Background(), d, tk, codex); err != nil || out != (task.TopicOutcome{}) {
		t.Errorf("unchanged check = %+v, %v, want nothing", out, err)
	}
	if len(ask.calls) != 1 {
		t.Errorf("calls = %d, want an unchanged screen to ask nothing", len(ask.calls))
	}
	if got := reread(t, tk).File.Topic.CheckedAt; !got.Equal(start.Add(time.Hour)) {
		t.Errorf("CheckedAt = %v, want an unchanged screen to record nothing", got)
	}

	screen = append(screen, "› and the invoice totals")
	out, err := Check(context.Background(), d, reread(t, tk), codex)
	if err != nil {
		t.Fatal(err)
	}
	if want := (task.TopicOutcome{Renamed: "Billing export", From: "Email digest"}); out != want {
		t.Errorf("second check = %+v, want %+v", out, want)
	}
	if got := reread(t, tk).File.Title; got != "Billing export" {
		t.Errorf("Title = %q, want the rename written", got)
	}
}

// A failed check records CheckedAt, so a broken label_cmd is not rerun every poll.
func TestCheckFailureStillRestartsTheInterval(t *testing.T) {
	ask := &fakeAsk{err: errors.New("exit status 1")}
	screen := []string{"› export the billing CSV"}
	now := start.Add(time.Hour)
	tk := newTask(t, t.TempDir())
	_, err := Check(context.Background(), deps(ask, &screen, &now, t.TempDir()), tk, resolve(t, "codex"))
	if err == nil || !strings.Contains(err.Error(), "exit status 1") {
		t.Errorf("err = %v, want the command's failure", err)
	}
	topic := reread(t, tk).File.Topic
	if topic == nil || !topic.CheckedAt.Equal(now) || topic.Mark != "" {
		t.Errorf("Topic = %+v, want CheckedAt moved and no mark recorded", topic)
	}
}

func TestCheckWithNothingOnScreen(t *testing.T) {
	ask := &fakeAsk{}
	screen := []string{"", "  "}
	now := start.Add(time.Hour)
	tk := newTask(t, t.TempDir())
	if _, err := Check(context.Background(), deps(ask, &screen, &now, t.TempDir()), tk, resolve(t, "codex")); !errors.Is(err, ErrNoContext) {
		t.Errorf("err = %v, want ErrNoContext", err)
	}
	if len(ask.calls) != 0 {
		t.Errorf("calls = %d, want none", len(ask.calls))
	}
}

// An agent with an empty label command errors rather than panicking.
func TestCheckOnAnAgentWithNoLabelCommand(t *testing.T) {
	ask := &fakeAsk{}
	screen := []string{"› export the billing CSV"}
	now := start.Add(time.Hour)
	tk := newTask(t, t.TempDir())
	if _, err := Check(context.Background(), deps(ask, &screen, &now, t.TempDir()), tk, resolve(t, "aider")); err == nil {
		t.Error("err = nil, want an agent with no label command refused")
	}
	if len(ask.calls) != 0 {
		t.Errorf("calls = %d, want none", len(ask.calls))
	}
}
