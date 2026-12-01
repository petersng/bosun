package command

import (
	"context"
	"testing"

	"github.com/petersng/bosun/internal/notify"
	"github.com/petersng/bosun/internal/task"
)

// The agent session and its shell both flag the task, silently.
func TestFlagMarksTheSessionsTask(t *testing.T) {
	for _, session := range []string{"bosun/happy-panda-0915", "bosun/happy-panda-0915/shell"} {
		t.Run(session, func(t *testing.T) {
			env, _ := notifyEnv(t, notifyConfig(), "")
			writeTask(t, env, &task.File{Slug: "happy-panda-0915"})

			if code := Flag(context.Background(), env, []string{session}); code != ExitOK {
				t.Fatalf("exit = %d, want %d", code, ExitOK)
			}
			pending, _ := notify.Pending(env.Paths.Bells)
			if got := pending["happy-panda-0915"]; !got.Flagged || !got.At.Equal(bellTime) {
				t.Errorf("markers = %+v, want happy-panda-0915 flagged at %v", pending, bellTime)
			}
		})
	}
}

// A session with no task leaves no marker and fails, so the key keeps the client attached.
func TestFlagRefusesASessionWithNoTask(t *testing.T) {
	env, _ := notifyEnv(t, notifyConfig(), "")
	if code := Flag(context.Background(), env, []string{"bosun/gone-task-0915"}); code != ExitNotFound {
		t.Errorf("exit = %d, want %d", code, ExitNotFound)
	}
	if pending, _ := notify.Pending(env.Paths.Bells); len(pending) != 0 {
		t.Errorf("markers = %v, want none", pending)
	}
}

func TestFlagNeedsOneSession(t *testing.T) {
	env, _ := notifyEnv(t, notifyConfig(), "")
	if code := Flag(context.Background(), env, nil); code != ExitUsage {
		t.Errorf("exit = %d, want %d", code, ExitUsage)
	}
}
