package command

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
)

// bosun lazygit execs in the primary worktree, the shell's own directory.
func TestLazygitExecsInThePrimaryWorktree(t *testing.T) {
	env, _, _, f := filesEnv(t)
	argv := captureExec(t)

	Lazygit(context.Background(), env, []string{"amber"})

	if want := []string{"lazygit", "-p", f.Repos[0].Worktree}; !slices.Equal(argv(), want) {
		t.Errorf("exec argv = %q, want %q", argv(), want)
	}
}

// A missing lazygit says to install it and runs nothing.
func TestLazygitMissingSaysToInstallIt(t *testing.T) {
	env, _, stderr, _ := filesEnv(t)
	env.LookPath = func(string) (string, error) { return "", errors.New("not found") }
	argv := captureExec(t)

	if code := Lazygit(context.Background(), env, []string{"amber"}); code != ExitToolMissing {
		t.Errorf("exit = %d, want %d", code, ExitToolMissing)
	}
	if got := stderr.String(); !strings.Contains(got, lazygitMissing) {
		t.Errorf("stderr = %q, want it to say %q", got, lazygitMissing)
	}
	if argv() != nil {
		t.Errorf("exec argv = %q, want no exec without lazygit", argv())
	}
}

// bosun lazygit refuses the same no-task shapes as bosun files.
func TestLazygitWithNoTaskIsAUsageError(t *testing.T) {
	env, _, stderr, _ := filesEnv(t)
	for _, args := range [][]string{nil, {"a", "b"}, {"--force"}} {
		stderr.Reset()
		if code := Lazygit(context.Background(), env, args); code != ExitUsage {
			t.Errorf("args %q: exit = %d, want %d", args, code, ExitUsage)
		}
		want := lazygitUsage + "\n"
		if args == nil {
			want = "bosun lazygit: " + noTaskOutside + "\n" + want
		}
		if got := stderr.String(); got != want {
			t.Errorf("args %q: stderr = %q, want %q", args, got, want)
		}
	}
}
