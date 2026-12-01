package command

import (
	"context"
	"strings"
	"testing"

	"github.com/petersng/bosun/internal/config"
	"github.com/petersng/bosun/internal/task"
)

// Session help lists the task, action letters, and each key's action and setting,
// then waits.
func TestSessionHelpListsActionsAndKeysThenWaits(t *testing.T) {
	env, stdout, f := statusLineEnv(t)
	attachedKeys(env.Cfg)
	env.Cfg.DetachKey = config.TmuxKeys{"C-]", "M-q"}
	env.Cfg.UploadKey = nil
	fetchPR(&env, true)
	waited := &waitReader{}
	env.Stdin = waited

	if code := SessionHelp(context.Background(), env, []string{task.SessionName(f.Slug)}); code != ExitOK {
		t.Fatalf("exit = %d, want %d", code, ExitOK)
	}
	out := stdout.String()
	for _, want := range []string{
		"happy-panda-0915", "PR actions",
		"c  fix conflicts", "r  review comments (2)", "M-a opens these",
		"C-] / M-q", "back to wherever you attached from", "detach_key",
		"M-?", "this help", "help_key", "press any key to close",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("popup does not show %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "upload_key") {
		t.Errorf("popup lists the unbound upload_key:\n%s", out)
	}
	if !waited.read {
		t.Error("the popup exited without waiting for enter")
	}
}

// Session help says when there is nothing to do rather than showing an empty
// section.
func TestSessionHelpSaysWhenThereIsNothingToDo(t *testing.T) {
	env, stdout, f := statusLineEnv(t)
	attachedKeys(env.Cfg)

	if code := SessionHelp(context.Background(), env, []string{task.SessionName(f.Slug)}); code != ExitOK {
		t.Fatalf("exit = %d, want %d", code, ExitOK)
	}
	if out := stdout.String(); !strings.Contains(out, "nothing to do right now") {
		t.Errorf("popup does not say there is nothing to do:\n%s", out)
	}
}

// An unknown task fails at once, since dispatch holds failures.
func TestSessionHelpFailsAtOnceForAnUnknownTask(t *testing.T) {
	env, _, _ := statusLineEnv(t)
	var stderr strings.Builder
	env.Stderr = &stderr
	waited := &waitReader{}
	env.Stdin = waited

	if code := SessionHelp(context.Background(), env, []string{task.SessionName("no-such-task")}); code == ExitOK {
		t.Fatalf("exit = %d, want a failure for a task that does not exist", code)
	}
	if waited.read {
		t.Error("the popup waited on a failure the dispatch already holds open")
	}
	if !strings.Contains(stderr.String(), "no-such-task") {
		t.Errorf("stderr does not name the missing task: %q", stderr.String())
	}
}

// Every attached key setting has a described action, so new key settings stay
// described.
func TestEveryAttachedKeyHasAnAction(t *testing.T) {
	cfg := config.Defaults()
	for _, a := range cfg.AttachedKeys() {
		if a.Description == "" {
			t.Errorf("%s has no description", a.Setting)
		}
	}
}
