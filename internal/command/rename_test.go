package command

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"testing"

	"github.com/petersng/bosun/internal/task"
	"github.com/petersng/bosun/internal/testutil"
	"github.com/petersng/bosun/internal/tmux"
)

// renameEnv is statusLineEnv with stderr captured for refusals.
func renameEnv(t *testing.T) (env Env, stdout, stderr *bytes.Buffer, f *task.File) {
	t.Helper()
	env, stdout, f = statusLineEnv(t)
	stderr = &bytes.Buffer{}
	env.Stderr = stderr
	return env, stdout, stderr, f
}

// nameTask records a display name before a test runs.
func nameTask(t *testing.T, env Env, slug, name string) {
	t.Helper()
	if _, err := task.Rename(filepath.Join(env.Paths.Worktrees, slug), name); err != nil {
		t.Fatal(err)
	}
}

// suggestName records a pending topic suggestion.
func suggestName(t *testing.T, env Env, slug, name string) {
	t.Helper()
	if _, err := task.Update(filepath.Join(env.Paths.Worktrees, slug), func(f *task.File) { f.SuggestedName = name }); err != nil {
		t.Fatal(err)
	}
}

// nameOnDisk re-reads the name recorded in task.json.
func nameOnDisk(t *testing.T, env Env, slug string) string {
	t.Helper()
	f, _, err := loadTask(env, slug)
	if err != nil {
		t.Fatalf("re-reading %s: %v", slug, err)
	}
	return f.Name
}

// A name given on the command line is saved trimmed with no prompt, and the result
// is reported.
func TestRenameWritesTheNameGivenOnTheCommandLine(t *testing.T) {
	env, stdout, stderr, f := renameEnv(t)

	if code := Rename(context.Background(), env, []string{f.Slug, "  Email Work  "}); code != ExitOK {
		t.Fatalf("exit = %d, want %d: %s", code, ExitOK, stderr)
	}
	if got, want := stdout.String(), "named "+f.Slug+" \"Email Work\"\n"; got != want {
		t.Errorf("stdout = %q, want %q", got, want)
	}
	if got := nameOnDisk(t, env, f.Slug); got != "Email Work" {
		t.Errorf("recorded name = %q, want the name trimmed and written", got)
	}
}

// An empty name restores the slug.
func TestRenameClearsTheNameGivenAnEmptyOne(t *testing.T) {
	env, stdout, stderr, f := renameEnv(t)
	nameTask(t, env, f.Slug, "Email Work")

	if code := Rename(context.Background(), env, []string{f.Slug, ""}); code != ExitOK {
		t.Fatalf("exit = %d, want %d: %s", code, ExitOK, stderr)
	}
	if got, want := stdout.String(), "cleared the name of "+f.Slug+"\n"; got != want {
		t.Errorf("stdout = %q, want %q", got, want)
	}
	if got := nameOnDisk(t, env, f.Slug); got != "" {
		t.Errorf("recorded name = %q, want it cleared", got)
	}
}

// With no name given, bosun rename asks on stdout and saves the reply.
func TestRenamePromptsWhenGivenNoName(t *testing.T) {
	env, stdout, stderr, f := renameEnv(t)
	env.Stdin = strings.NewReader("Email Work\n")

	if code := Rename(context.Background(), env, []string{f.Slug}); code != ExitOK {
		t.Fatalf("exit = %d, want %d: %s", code, ExitOK, stderr)
	}
	if got := nameOnDisk(t, env, f.Slug); got != "Email Work" {
		t.Errorf("recorded name = %q, want the line read from the popup", got)
	}
	if got, want := stdout.String(), "task: "+f.Slug+"\nnow:  "+f.Slug+"\n\nname (empty clears it): named "+f.Slug+" \"Email Work\"\n"; got != want {
		t.Errorf("stdout = %q, want %q", got, want)
	}
}

// The prompt shows the current name, or the slug when unnamed, since a popup cannot
// prefill the old name.
func TestRenamePromptSaysWhatTheTaskIsCalledNow(t *testing.T) {
	for _, c := range []struct{ named, want string }{
		{"", "acme-happy-panda-0915"},
		{"Email Work", "Email Work"},
	} {
		env, stdout, _, f := renameEnv(t)
		if c.named != "" {
			nameTask(t, env, f.Slug, c.named)
		}
		env.Stdin = strings.NewReader("\n")

		Rename(context.Background(), env, []string{f.Slug})

		if out := stdout.String(); !strings.Contains(out, "now:  "+c.want) {
			t.Errorf("named %q: prompt does not say the task is called %q:\n%s", c.named, c.want, out)
		}
	}
}

// bosun rename resolves both a session name and a task shell's name to the task.
func TestRenameAcceptsASessionNameAndATaskShellsName(t *testing.T) {
	env, _, stderr, f := renameEnv(t)

	if code := Rename(context.Background(), env, []string{task.SessionName(f.Slug), "Email Work"}); code != ExitOK {
		t.Fatalf("exit = %d for a session name, want %d: %s", code, ExitOK, stderr)
	}
	env.Stdin = strings.NewReader("Shell Work\n")
	if code := Rename(context.Background(), env, []string{task.ShellSessionName(f.Slug)}); code != ExitOK {
		t.Fatalf("exit = %d for a task shell's name, want %d: %s", code, ExitOK, stderr)
	}
	if got := nameOnDisk(t, env, f.Slug); got != "Shell Work" {
		t.Errorf("recorded name = %q, want the name given through the shell's session", got)
	}
}

// The popup gets no task argument since display-popup expands no formats, so bosun
// rename resolves its session from $TMUX.
func TestRenameResolvesItsOwnSessionFromTmuxVar(t *testing.T) {
	env, _, stderr, f := renameEnv(t)
	env.Stdin = strings.NewReader("Email Work\n")
	env.TmuxVar = "/tmp/sock,123,7"
	env.Tmux = tmux.Client{Socket: "s", Runner: testutil.FakeRunner(map[testutil.Key]testutil.Result{
		tmuxSessionNameKey("s", "7"): {Stdout: "%1|" + task.SessionName(f.Slug) + "\n"},
	})}

	if code := Rename(context.Background(), env, nil); code != ExitOK {
		t.Fatalf("exit = %d, want %d: %s", code, ExitOK, stderr)
	}
	if got := nameOnDisk(t, env, f.Slug); got != "Email Work" {
		t.Errorf("recorded name = %q, want the popup to have named its own session's task", got)
	}
}

// Outside tmux with no task named, bosun rename refuses rather than prompting.
func TestRenameRefusesOutsideTmuxWithNoTaskNamed(t *testing.T) {
	env, stdout, stderr, _ := renameEnv(t)
	env.TmuxVar = ""

	if code := Rename(context.Background(), env, nil); code == ExitOK {
		t.Fatalf("exit = %d, want a failure with no session to resolve", code)
	}
	if got := stderr.String(); !strings.Contains(got, "not inside tmux") {
		t.Errorf("stderr = %q, want the refusal explained", got)
	}
	if stdout.Len() != 0 {
		t.Errorf("stdout = %q, want nothing: there was no task to prompt about", stdout.String())
	}
}

// An unknown task exits with the not-found code.
func TestRenameReportsATaskThatDoesNotExist(t *testing.T) {
	env, stdout, stderr, _ := renameEnv(t)

	if code := Rename(context.Background(), env, []string{"no-such-task", "Email Work"}); code != ExitNotFound {
		t.Fatalf("exit = %d, want %d", code, ExitNotFound)
	}
	if got := stderr.String(); !strings.HasPrefix(got, "bosun rename: ") || !strings.Contains(got, "no-such-task") {
		t.Errorf("stderr = %q, want the command and the task it could not find", got)
	}
	if stdout.Len() != 0 {
		t.Errorf("stdout = %q, want nothing: no task was named", stdout.String())
	}
}

// A name too long or with a control character exits 2, leaving the name unchanged.
func TestRenameRefusesANameNoSurfaceCanShow(t *testing.T) {
	for _, name := range []string{strings.Repeat("x", task.MaxNameLen+1), "Email\aWork"} {
		env, stdout, stderr, f := renameEnv(t)
		nameTask(t, env, f.Slug, "Email Work")

		if code := Rename(context.Background(), env, []string{f.Slug, name}); code != ExitUsage {
			t.Errorf("name %q: exit = %d, want %d", name, code, ExitUsage)
		}
		if got := stderr.String(); !strings.Contains(got, task.NameRule) {
			t.Errorf("name %q: stderr = %q, want the rule the name broke", name, got)
		}
		if got := nameOnDisk(t, env, f.Slug); got != "Email Work" {
			t.Errorf("name %q: recorded name = %q, want the refusal to have changed nothing", name, got)
		}
		if stdout.Len() != 0 {
			t.Errorf("name %q: stdout = %q, want nothing: nothing was named", name, stdout.String())
		}
	}
}

// An unknown flag and too many arguments both exit usage and print the usage line.
func TestRenameRefusesAnUnknownFlagAndTooManyArguments(t *testing.T) {
	for _, args := range [][]string{{"--force"}, {"--name", "Email Work"}, {"a", "b", "c"}} {
		env, stdout, stderr, _ := renameEnv(t)

		if code := Rename(context.Background(), env, args); code != ExitUsage {
			t.Errorf("args %q: exit = %d, want %d", args, code, ExitUsage)
		}
		if got := stderr.String(); !strings.Contains(got, "usage: bosun rename") {
			t.Errorf("args %q: stderr = %q, want the usage line", args, got)
		}
		if stdout.Len() != 0 {
			t.Errorf("args %q: stdout = %q, want nothing", args, stdout.String())
		}
	}
}

// When tmux cannot name the current session, bosun rename says why rather than
// naming some other task.
func TestRenameReportsATmuxThatCannotNameItsSession(t *testing.T) {
	env, stdout, stderr, f := renameEnv(t)
	nameTask(t, env, f.Slug, "Email Work")
	env.Stdin = strings.NewReader("Something Else\n")
	env.TmuxVar = "/tmp/sock,123,7"
	env.Tmux = tmux.Client{Socket: "s", Runner: testutil.FakeRunner(nil)}

	if code := Rename(context.Background(), env, nil); code == ExitOK {
		t.Fatalf("exit = %d, want a failure when tmux cannot name the session", code)
	}
	// The message must be tmux's own failure, not a later task-not-found.
	if got := stderr.String(); !strings.Contains(got, "display-message") {
		t.Errorf("stderr = %q, want the tmux call that failed", got)
	}
	if stdout.Len() != 0 {
		t.Errorf("stdout = %q, want nothing: no task was named", stdout.String())
	}
	if got := nameOnDisk(t, env, f.Slug); got != "Email Work" {
		t.Errorf("recorded name = %q, want the task left as it was", got)
	}
}

// A closed popup terminal and a missing stdin are told apart, and neither reads as
// an empty name that clears the label.
func TestRenameRefusesWhenThereIsNoNameToRead(t *testing.T) {
	cases := []struct {
		name  string
		stdin io.Reader
		want  string
	}{
		{"no stdin at all", nil, "nothing to read a name from"},
		{"a terminal that went away", strings.NewReader(""), "no name was typed"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			env, stdout, stderr, f := renameEnv(t)
			nameTask(t, env, f.Slug, "Email Work")
			env.Stdin = c.stdin

			if code := Rename(context.Background(), env, []string{f.Slug}); code == ExitOK {
				t.Fatalf("exit = %d, want a failure: no name was read", code)
			}
			if got := stderr.String(); !strings.Contains(got, c.want) {
				t.Errorf("stderr = %q, want %q", got, c.want)
			}
			if got := nameOnDisk(t, env, f.Slug); got != "Email Work" {
				t.Errorf("recorded name = %q, want the name left as it was", got)
			}
			if !strings.Contains(stdout.String(), "Email Work") {
				t.Errorf("stdout = %q, want the prompt naming the task first", stdout.String())
			}
		})
	}
}

// The prompt offers the suggested name: enter or spaces take it, "-" dismisses it, a
// typed name wins, and "." clears.
func TestRenamePromptOffersTheSuggestedName(t *testing.T) {
	const suggestion = "Socket Reconnect"
	for _, c := range []struct {
		name, typed, wantName, wantDismissed, wantResult string
	}{
		{"enter takes it", "\n", suggestion, "", `named %s "Socket Reconnect"`},
		{"a dash dismisses it", "-\n", "Email Work", suggestion, `kept the name of %s, dismissing "Socket Reconnect"`},
		{"a typed name wins", "Other Work\n", "Other Work", "", `named %s "Other Work"`},
		{"only spaces take it", "  \n", suggestion, "", `named %s "Socket Reconnect"`},
		{"a dot clears the name", ".\n", "", "", "cleared the name of %s"},
	} {
		t.Run(c.name, func(t *testing.T) {
			env, stdout, stderr, f := renameEnv(t)
			nameTask(t, env, f.Slug, "Email Work")
			suggestName(t, env, f.Slug, suggestion)
			env.Stdin = strings.NewReader(c.typed)

			if code := Rename(context.Background(), env, []string{f.Slug}); code != ExitOK {
				t.Fatalf("exit = %d, want %d: %s", code, ExitOK, stderr)
			}
			prompt := "task: " + f.Slug + "\nnow:  Email Work\nsuggested: " + suggestion + "\n\n" +
				"name (enter takes the suggestion, - keeps the current one, . clears it): "
			if got, want := stdout.String(), prompt+fmt.Sprintf(c.wantResult, f.Slug)+"\n"; got != want {
				t.Errorf("stdout = %q, want %q", got, want)
			}
			got, _, err := loadTask(env, f.Slug)
			if err != nil {
				t.Fatal(err)
			}
			if got.Name != c.wantName || got.SuggestedName != "" || got.DismissedName != c.wantDismissed {
				t.Errorf("name, suggested, dismissed = %q, %q, %q, want %q, \"\", %q",
					got.Name, got.SuggestedName, got.DismissedName, c.wantName, c.wantDismissed)
			}
		})
	}
}

// With no suggestion pending, "-" is a plain name and an empty line clears.
func TestRenameWithoutASuggestionTakesADashAsAName(t *testing.T) {
	for _, c := range []struct{ typed, want string }{{"-\n", "-"}, {"\n", ""}} {
		env, _, stderr, f := renameEnv(t)
		nameTask(t, env, f.Slug, "Email Work")
		env.Stdin = strings.NewReader(c.typed)

		if code := Rename(context.Background(), env, []string{f.Slug}); code != ExitOK {
			t.Fatalf("typed %q: exit = %d, want %d: %s", c.typed, code, ExitOK, stderr)
		}
		if got := nameOnDisk(t, env, f.Slug); got != c.want {
			t.Errorf("typed %q: recorded name = %q, want %q", c.typed, got, c.want)
		}
	}
}
