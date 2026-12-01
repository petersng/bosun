package agent

import (
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/petersng/bosun/internal/config"
)

func mustResolve(t *testing.T, name string, o config.Agent) Definition {
	t.Helper()
	d, err := Resolve(name, o)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestArgvNoPrompt(t *testing.T) {
	d := mustResolve(t, "mytool", config.Agent{Cmd: "mytool", Args: []string{"--flag"}})
	argv, stdin, err := Argv(d, "")
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff([]string{"mytool", "--flag"}, argv); diff != "" {
		t.Errorf("mismatch (-want +got):\n%s", diff)
	}
	if stdin != "" {
		t.Errorf("stdin = %q, want empty", stdin)
	}
}

func TestArgvWholeElementSubstitution(t *testing.T) {
	d := mustResolve(t, "x", config.Agent{Cmd: "x", PromptMode: "argv", PromptArgs: []string{"-p", "{prompt}"}})
	argv, _, err := Argv(d, "fix $(rm -rf /) the bug")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"x", "-p", "fix $(rm -rf /) the bug"}
	if diff := cmp.Diff(want, argv); diff != "" {
		t.Errorf("mismatch (-want +got):\n%s", diff)
	}
}

func TestArgvSubstringSubstitution(t *testing.T) {
	d := mustResolve(t, "x", config.Agent{Cmd: "x", PromptMode: "argv", PromptArgs: []string{"--message={prompt}"}})
	argv, _, err := Argv(d, "hello")
	if err != nil {
		t.Fatal(err)
	}
	if argv[1] != "--message=hello" {
		t.Errorf("argv[1] = %q", argv[1])
	}
}

// A prompt that would lead an argv element is refused, since with claude's preset "--
// dangerously-skip-permissions" would act as a flag.
func TestArgvRejectsAPromptThatWouldBecomeAFlag(t *testing.T) {
	d := mustResolve(t, "claude", config.Agent{})
	for _, prompt := range []string{"--dangerously-skip-permissions", "- add tests", "-p"} {
		argv, _, err := Argv(d, prompt)
		if err == nil {
			t.Errorf("Argv(%q) = %q, want an error rather than a flag", prompt, argv)
			continue
		}
		if !strings.Contains(err.Error(), "option") || !strings.Contains(err.Error(), "begin it with a word") {
			t.Errorf("Argv(%q) err = %v, want it to say why and how to rephrase", prompt, err)
		}
	}
}

// A dash prompt inside a larger element is kept; only a prompt that would lead an element
// is refused.
func TestArgvKeepsADashPromptInsideALargerElement(t *testing.T) {
	d := mustResolve(t, "x", config.Agent{Cmd: "x", PromptMode: "argv", PromptArgs: []string{"--message={prompt}"}})
	argv, _, err := Argv(d, "-x fix it")
	if err != nil || argv[1] != "--message=-x fix it" {
		t.Errorf("Argv = %q, %v, want --message=-x fix it", argv, err)
	}
	for _, mode := range []config.PromptMode{config.PromptModeStdin, config.PromptModeSendKeys} {
		d := mustResolve(t, "x", config.Agent{Cmd: "x", PromptMode: mode, ReadyPattern: "> $"})
		if _, _, err := Argv(d, "--dangerously-skip-permissions"); err != nil {
			t.Errorf("%s mode: Argv err = %v, want the prompt accepted", mode, err)
		}
	}
}

func TestArgvMissingPlaceholderIsAnError(t *testing.T) {
	d := mustResolve(t, "x", config.Agent{Cmd: "x", PromptMode: "argv", PromptArgs: []string{"--go"}})
	if _, _, err := Argv(d, "hello"); err == nil {
		t.Fatal("want an error rather than a silently dropped prompt")
	}
}

func TestArgvStdinMode(t *testing.T) {
	d := mustResolve(t, "x", config.Agent{Cmd: "x", PromptMode: "stdin"})
	argv, stdin, err := Argv(d, "do the thing")
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff([]string{"x"}, argv); diff != "" {
		t.Errorf("argv mismatch (-want +got):\n%s", diff)
	}
	if stdin != "do the thing" {
		t.Errorf("stdin = %q", stdin)
	}
}

func TestArgvSendKeysModeCarriesNoPrompt(t *testing.T) {
	d := mustResolve(t, "x", config.Agent{Cmd: "x", PromptMode: "send_keys", ReadyPattern: "> $"})
	argv, stdin, err := Argv(d, "typed later")
	if err != nil {
		t.Fatal(err)
	}
	if len(argv) != 1 || stdin != "" {
		t.Errorf("argv = %v stdin = %q, want the prompt delivered by tmux instead", argv, stdin)
	}
}

func TestArgvNeverSplitsCmd(t *testing.T) {
	d := mustResolve(t, "x", config.Agent{Cmd: "npx claude"})
	argv, _, err := Argv(d, "")
	if err != nil {
		t.Fatal(err)
	}
	if argv[0] != "npx claude" {
		t.Errorf("argv[0] = %q, want cmd kept whole so flags go in args", argv[0])
	}
}

func TestEnvExpandsReferences(t *testing.T) {
	d := mustResolve(t, "x", config.Agent{Cmd: "x", Env: map[string]string{
		"AGENT_KEY": "$MY_KEY",
		"LITERAL":   "plain",
	}})
	got := Env(d, []string{"MY_KEY=secret"}, map[string]string{"BOSUN_TASK": "email"})
	want := []string{"AGENT_KEY=secret", "BOSUN_TASK=email", "LITERAL=plain", "MY_KEY=secret"}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("mismatch (-want +got):\n%s", diff)
	}
}

func TestEnvBaseIsInherited(t *testing.T) {
	d := mustResolve(t, "x", config.Agent{Cmd: "x"})
	got := Env(d, []string{"PATH=/usr/bin", "HOME=/home/user"}, nil)
	want := []string{"HOME=/home/user", "PATH=/usr/bin"}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("mismatch (-want +got):\n%s", diff)
	}
}

func TestEnvPrecedenceBaseThenAgentThenTask(t *testing.T) {
	d := mustResolve(t, "x", config.Agent{Cmd: "x", Env: map[string]string{
		"AGENT_ONLY": "agent_value", // only in base and agent: agent should win
		"ALL_THREE":  "agent_value", // in base, agent, and task: task should win
	}})
	base := []string{"AGENT_ONLY=base_value", "ALL_THREE=base_value", "BASE_ONLY=base_value"}
	taskEnv := map[string]string{"ALL_THREE": "task_value"}
	got := Env(d, base, taskEnv)
	want := []string{
		"AGENT_ONLY=agent_value",
		"ALL_THREE=task_value",
		"BASE_ONLY=base_value",
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("mismatch (-want +got):\n%s", diff)
	}
}

func TestEnvNoDuplicateKeysAcrossLayers(t *testing.T) {
	d := mustResolve(t, "x", config.Agent{Cmd: "x", Env: map[string]string{"DUP": "agent_value"}})
	got := Env(d, []string{"DUP=base_value"}, map[string]string{"DUP": "task_value"})
	if len(got) != 1 {
		t.Fatalf("got %v, want exactly one entry for a key present in all three layers", got)
	}
	if got[0] != "DUP=task_value" {
		t.Errorf("got %q, want the task layer's value to win", got[0])
	}
}

func TestRepoEnvName(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"acme-api", "BOSUN_REPO_ACME_API"},
		{"index.services", "BOSUN_REPO_INDEX_SERVICES"},
		{"solo", "BOSUN_REPO_SOLO"},
	} {
		got, err := RepoEnvName(tc.in)
		if err != nil {
			t.Fatal(err)
		}
		if got != tc.want {
			t.Errorf("RepoEnvName(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
	if _, err := RepoEnvName("a b"); err == nil {
		t.Error("want an error for a name that is not a valid variable after mapping")
	}
}

func TestArgvMultiplePlaceholders(t *testing.T) {
	d := mustResolve(t, "x", config.Agent{Cmd: "x", PromptMode: "argv", PromptArgs: []string{"{prompt}-{prompt}", "{prompt}"}})
	argv, _, err := Argv(d, "P")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"x", "P-P", "P"}
	if diff := cmp.Diff(want, argv); diff != "" {
		t.Errorf("mismatch (-want +got):\n%s", diff)
	}
}

func TestEnvTaskEnvPrecedence(t *testing.T) {
	d := mustResolve(t, "x", config.Agent{Cmd: "x", Env: map[string]string{
		"KEY": "agent_value",
	}})
	got := Env(d, nil, map[string]string{"KEY": "task_value"})
	want := []string{"KEY=task_value"}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("mismatch (-want +got):\n%s", diff)
	}
}

func TestRepoEnvNameValidation(t *testing.T) {
	if _, err := RepoEnvName(""); err == nil {
		t.Error("want an error for empty string")
	}
	if _, err := RepoEnvName("9lives"); err == nil {
		t.Error("want an error for a name starting with a digit")
	}
}

func TestArgvEmptyPromptWithTemplate(t *testing.T) {
	d := mustResolve(t, "x", config.Agent{Cmd: "x", PromptMode: "argv", PromptArgs: []string{"--message={prompt}"}})
	argv, _, err := Argv(d, "")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"x"}
	if diff := cmp.Diff(want, argv); diff != "" {
		t.Errorf("mismatch (-want +got):\n%s", diff)
	}
}

func TestEnvKeepsALiteralDollar(t *testing.T) {
	d := mustResolve(t, "x", config.Agent{Cmd: "x", Env: map[string]string{
		"PRICE":  "$5",
		"TRAIL":  "100$",
		"ESCAPE": "$$HOME",
	}})
	got := Env(d, []string{"HOME=/home/user"}, nil)
	want := []string{"ESCAPE=$HOME", "HOME=/home/user", "PRICE=$5", "TRAIL=100$"}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("mismatch (-want +got):\n%s", diff)
	}
}

func TestEnvExpandsReferencesInsideAValue(t *testing.T) {
	d := mustResolve(t, "x", config.Agent{Cmd: "x", Env: map[string]string{
		"MYPATH": "$HOME/bin:$PATH",
		"BRACED": "${HOME}x",
	}})
	got := Env(d, []string{"HOME=/home/user", "PATH=/usr/bin"}, nil)
	want := []string{"BRACED=/home/userx", "HOME=/home/user", "MYPATH=/home/user/bin:/usr/bin", "PATH=/usr/bin"}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("mismatch (-want +got):\n%s", diff)
	}
}

func TestEnvMissingReferenceExpandsEmpty(t *testing.T) {
	d := mustResolve(t, "x", config.Agent{Cmd: "x", Env: map[string]string{
		"FROM_UNSET": "$NOT_SET",
		"FROM_EMPTY": "$SET_EMPTY",
		"BOTH":       "$NOT_SET/$ALSO_NOT_SET",
	}})
	base := []string{"SET_EMPTY="}
	got := Env(d, base, nil)
	want := []string{"BOTH=/", "FROM_EMPTY=", "FROM_UNSET=", "SET_EMPTY="}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("Env mismatch (-want +got):\n%s", diff)
	}
}

func TestRepoEnvNamesMapsEveryRepo(t *testing.T) {
	got, err := RepoEnvNames([]string{"acme-api", "index.services", "solo"})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"acme-api":       "BOSUN_REPO_ACME_API",
		"index.services": "BOSUN_REPO_INDEX_SERVICES",
		"solo":           "BOSUN_REPO_SOLO",
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("mismatch (-want +got):\n%s", diff)
	}
}

// Repo names differing only in a separator collide, since both map to BOSUN_REPO_A_B.
func TestRepoEnvNamesRejectsACollision(t *testing.T) {
	_, err := RepoEnvNames([]string{"a-b", "a.b"})
	if err == nil {
		t.Fatal("want an error rather than one worktree under both names")
	}
	for _, want := range []string{`"a-b"`, `"a.b"`, "BOSUN_REPO_A_B"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("err = %v, want it to name %s", err, want)
		}
	}
	if _, err := RepoEnvNames([]string{"a b"}); err == nil {
		t.Error("want an error for a name that is not a valid variable after mapping")
	}
}
