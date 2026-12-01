package command

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/petersng/bosun/internal/config"
	"github.com/petersng/bosun/internal/events"
	"github.com/petersng/bosun/internal/paths"
	"github.com/petersng/bosun/internal/task"
	"github.com/petersng/bosun/internal/testutil"
)

// hostilePrompt carries every shell metacharacter agent-exec must neutralize.
const hostilePrompt = "before $(whoami); echo `id` and 'quoted'\nafter the newline"

// agentExecEnv builds an Env with one agent, "tester", under a temp Worktrees
// root. LookPath resolves any name to a fake path.
func agentExecEnv(t *testing.T, agentCfg config.Agent) (Env, *bytes.Buffer) {
	t.Helper()
	// Resolved, since a symlinked temp dir (macOS) would add a second uploads rule.
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	env := Env{
		Paths:  paths.Paths{Worktrees: filepath.Join(root, "worktrees")},
		Cfg:    &config.Config{Agents: map[string]config.Agent{"tester": agentCfg}},
		Stdout: &bytes.Buffer{},
		Stderr: &stderr,
		LookPath: func(name string) (string, error) {
			return "/usr/bin/" + name, nil
		},
	}
	return env, &stderr
}

// baseTaskFile has two repos, one hyphenated, to exercise agent.RepoEnvName.
func baseTaskFile(agentName, prompt string) *task.File {
	return &task.File{
		Slug: "demo", Workspace: "app", Branch: "you/demo", Base: "main",
		Primary: "backend", Agent: agentName, Prompt: prompt,
		Repos: []task.RepoRef{
			{Name: "backend", Source: "/src/backend", Worktree: "/wt/demo/backend"},
			{Name: "acme-shared", Source: "/src/shared", Worktree: "/wt/demo/shared"},
		},
	}
}

func writeTask(t *testing.T, env Env, f *task.File) {
	t.Helper()
	dir := filepath.Join(env.Paths.Worktrees, f.Slug)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := f.Write(dir); err != nil {
		t.Fatal(err)
	}
}

// A hostile prompt reaches argv as one unchanged element.
func TestAgentExecPlanBuildsArgvFromTaskFile(t *testing.T) {
	env, _ := agentExecEnv(t, config.Agent{
		Cmd: "agentbin", PromptMode: "argv", PromptArgs: []string{"{prompt}"},
	})
	f := baseTaskFile("tester", hostilePrompt)
	writeTask(t, env, f)

	argv, _, _, _, err := agentExecPlan(env, f.Slug, false, os.Environ())
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"agentbin", hostilePrompt}
	if diff := cmp.Diff(want, argv); diff != "" {
		t.Errorf("argv mismatch (-want +got):\n%s", diff)
	}
	if len(argv) != 2 || argv[1] != hostilePrompt {
		t.Fatalf("prompt did not arrive as one unchanged argv element: %#v", argv)
	}
}

// Stdin mode never puts the prompt in argv.
func TestAgentExecPlanStdinMode(t *testing.T) {
	env, _ := agentExecEnv(t, config.Agent{Cmd: "agentbin", PromptMode: "stdin"})
	f := baseTaskFile("tester", "do the thing")
	writeTask(t, env, f)

	argv, stdin, _, _, err := agentExecPlan(env, f.Slug, false, os.Environ())
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff([]string{"agentbin"}, argv); diff != "" {
		t.Errorf("argv mismatch (-want +got):\n%s", diff)
	}
	if stdin != "do the thing" {
		t.Errorf("stdin = %q, want the prompt", stdin)
	}
}

// send-keys mode puts no prompt in argv, since DeliverPrompt types it in later.
func TestAgentExecPlanSendKeysCarriesNoPrompt(t *testing.T) {
	env, _ := agentExecEnv(t, config.Agent{Cmd: "agentbin", PromptMode: "send_keys", ReadyPattern: "> $"})
	f := baseTaskFile("tester", "typed later")
	writeTask(t, env, f)

	argv, stdin, _, _, err := agentExecPlan(env, f.Slug, false, os.Environ())
	if err != nil {
		t.Fatal(err)
	}
	if len(argv) != 1 || stdin != "" {
		t.Errorf("argv = %v stdin = %q, want the prompt delivered by tmux instead", argv, stdin)
	}
}

// The plan sets the task variables and one BOSUN_REPO_<NAME> per repo.
func TestAgentExecPlanSetsTaskEnvironment(t *testing.T) {
	env, _ := agentExecEnv(t, config.Agent{Cmd: "agentbin", PromptMode: "argv", PromptArgs: []string{"{prompt}"}})
	f := baseTaskFile("tester", "hi")
	writeTask(t, env, f)

	_, _, _, environ, err := agentExecPlan(env, f.Slug, false, os.Environ())
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, kv := range environ {
		k, v, _ := strings.Cut(kv, "=")
		got[k] = v
	}
	want := map[string]string{
		"BOSUN_TASK":             f.Slug,
		"BOSUN_BRANCH":           f.Branch,
		"BOSUN_WORKSPACE":        f.Workspace,
		"BOSUN_PRIMARY":          f.Primary,
		"BOSUN_REPO_BACKEND":     "/wt/demo/backend",
		"BOSUN_REPO_ACME_SHARED": "/wt/demo/shared",
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %q, want %q (full environ: %v)", k, got[k], v, environ)
		}
	}
}

func environMap(environ []string) map[string]string {
	m := make(map[string]string, len(environ))
	for _, kv := range environ {
		k, v, _ := strings.Cut(kv, "=")
		m[k] = v
	}
	return m
}

// The base layer is the real process environment.
func TestAgentExecPlanEnvironIncludesInheritedProcessVars(t *testing.T) {
	env, _ := agentExecEnv(t, config.Agent{Cmd: "agentbin", PromptMode: "argv", PromptArgs: []string{"{prompt}"}})
	f := baseTaskFile("tester", "hi")
	writeTask(t, env, f)

	_, _, _, environ, err := agentExecPlan(env, f.Slug, false, os.Environ())
	if err != nil {
		t.Fatal(err)
	}
	got := environMap(environ)
	if got["PATH"] != os.Getenv("PATH") {
		t.Errorf("PATH = %q, want the inherited process value %q", got["PATH"], os.Getenv("PATH"))
	}
	if got["HOME"] != os.Getenv("HOME") {
		t.Errorf("HOME = %q, want the inherited process value %q", got["HOME"], os.Getenv("HOME"))
	}
	if got["BOSUN_TASK"] != f.Slug {
		t.Errorf("BOSUN_TASK = %q, want %q alongside the inherited vars", got["BOSUN_TASK"], f.Slug)
	}
}

// Task variables win over inherited ones.
func TestAgentExecPlanTaskVarOverridesInheritedVar(t *testing.T) {
	t.Setenv("BOSUN_TASK", "inherited-should-not-win")
	env, _ := agentExecEnv(t, config.Agent{Cmd: "agentbin", PromptMode: "argv", PromptArgs: []string{"{prompt}"}})
	f := baseTaskFile("tester", "hi")
	writeTask(t, env, f)

	_, _, _, environ, err := agentExecPlan(env, f.Slug, false, os.Environ())
	if err != nil {
		t.Fatal(err)
	}
	if got := environMap(environ)["BOSUN_TASK"]; got != f.Slug {
		t.Errorf("BOSUN_TASK = %q, want the task value %q to win over the inherited one", got, f.Slug)
	}
}

// The environment layers in order: inherited, then agent env, then task variables.
func TestAgentExecPlanAgentEnvOverridesInheritedButLosesToTaskVar(t *testing.T) {
	t.Setenv("PATH", "/inherited/bin")
	env, _ := agentExecEnv(t, config.Agent{
		Cmd: "agentbin", PromptMode: "argv", PromptArgs: []string{"{prompt}"},
		Env: map[string]string{"PATH": "/agent/bin", "BOSUN_TASK": "agent-declared-should-lose"},
	})
	f := baseTaskFile("tester", "hi")
	writeTask(t, env, f)

	_, _, _, environ, err := agentExecPlan(env, f.Slug, false, os.Environ())
	if err != nil {
		t.Fatal(err)
	}
	got := environMap(environ)
	if got["PATH"] != "/agent/bin" {
		t.Errorf("PATH = %q, want the agent's declared value to override the inherited one", got["PATH"])
	}
	if got["BOSUN_TASK"] != f.Slug {
		t.Errorf("BOSUN_TASK = %q, want the task value %q to still beat the agent's own declaration", got["BOSUN_TASK"], f.Slug)
	}
}

// "$VAR" agent env entries resolve against the inherited environment.
func TestAgentExecPlanAgentEnvDollarVarExpandsFromInheritedEnvironment(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "sk-real-value")
	env, _ := agentExecEnv(t, config.Agent{
		Cmd: "agentbin", PromptMode: "argv", PromptArgs: []string{"{prompt}"},
		Env: map[string]string{"ANTHROPIC_API_KEY": "$ANTHROPIC_API_KEY"},
	})
	f := baseTaskFile("tester", "hi")
	writeTask(t, env, f)

	_, _, _, environ, err := agentExecPlan(env, f.Slug, false, os.Environ())
	if err != nil {
		t.Fatal(err)
	}
	if got := environMap(environ)["ANTHROPIC_API_KEY"]; got != "sk-real-value" {
		t.Errorf("ANTHROPIC_API_KEY = %q, want the inherited process value", got)
	}
}

func TestAgentExecPlanEnvironHasNoDuplicateKeys(t *testing.T) {
	t.Setenv("BOSUN_TASK", "inherited-collides-with-task-var")
	env, _ := agentExecEnv(t, config.Agent{
		Cmd: "agentbin", PromptMode: "argv", PromptArgs: []string{"{prompt}"},
		Env: map[string]string{"BOSUN_TASK": "agent-also-collides"},
	})
	f := baseTaskFile("tester", "hi")
	writeTask(t, env, f)

	_, _, _, environ, err := agentExecPlan(env, f.Slug, false, os.Environ())
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]int{}
	for _, kv := range environ {
		k, _, _ := strings.Cut(kv, "=")
		seen[k]++
	}
	for k, n := range seen {
		if n != 1 {
			t.Errorf("%s appears %d times in environ, want exactly once", k, n)
		}
	}
}

// Stdin and exec launches get the same environment.
func TestAgentExecPlanEnvironIsIdenticalRegardlessOfPromptMode(t *testing.T) {
	agentEnv := map[string]string{"CUSTOM": "value"}
	f := baseTaskFile("tester", "hi")

	argvEnv, _ := agentExecEnv(t, config.Agent{
		Cmd: "agentbin", PromptMode: "argv", PromptArgs: []string{"{prompt}"}, Env: agentEnv,
	})
	writeTask(t, argvEnv, f)
	_, _, _, argvEnviron, err := agentExecPlan(argvEnv, f.Slug, false, os.Environ())
	if err != nil {
		t.Fatal(err)
	}

	stdinEnv, _ := agentExecEnv(t, config.Agent{
		Cmd: "agentbin", PromptMode: "stdin", Env: agentEnv,
	})
	writeTask(t, stdinEnv, f)
	_, _, _, stdinEnviron, err := agentExecPlan(stdinEnv, f.Slug, false, os.Environ())
	if err != nil {
		t.Fatal(err)
	}

	if diff := cmp.Diff(argvEnviron, stdinEnviron); diff != "" {
		t.Errorf("environ differs between prompt modes (-argv +stdin):\n%s", diff)
	}
}

// writeLaunchEnvFile writes environ in the handoff file's NUL-separated format
// and points LaunchEnvVar at it.
func writeLaunchEnvFile(t *testing.T, environ []string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), ".launch-env-test")
	if err := os.WriteFile(path, []byte(strings.Join(environ, "\x00")), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(task.LaunchEnvVar, path)
	return path
}

// The agent gets the launcher's environment, not one only the tmux server had.
func TestLaunchEnvReplacesTheServerEnvironment(t *testing.T) {
	t.Setenv("BOSUN_TEST_SERVER_ONLY", "leaked")
	t.Setenv("AWS_PROFILE", "prod")
	t.Setenv("TERM", "tmux-256color")
	t.Setenv("TMUX", "/tmp/tmux-1000/bosun,1,0")
	path := writeLaunchEnvFile(t, []string{
		"AWS_PROFILE=dev", "MULTI=line one\nline two",
		"TERM=xterm-256color", "TMUX=/tmp/tmux-1000/default,9,0",
	})

	var stderr bytes.Buffer
	got := environMap(launchEnv(&stderr))
	if _, ok := got["BOSUN_TEST_SERVER_ONLY"]; ok {
		t.Error("a variable only the tmux server had reached the agent")
	}
	want := map[string]string{
		"AWS_PROFILE": "dev", "MULTI": "line one\nline two",
		"TERM": "tmux-256color", "TMUX": "/tmp/tmux-1000/bosun,1,0",
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %q, want %q", k, got[k], v)
		}
	}
	if _, ok := got[task.LaunchEnvVar]; ok {
		t.Errorf("%s reached the agent, want it consumed", task.LaunchEnvVar)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("handoff file still exists after agent-exec read it: %v", err)
	}
	if stderr.Len() != 0 {
		t.Errorf("stderr = %q, want no warning when the file is there", stderr.String())
	}
}

// A missing handoff file still starts the agent, with the pane saying why.
func TestLaunchEnvFallsBackWithAWarning(t *testing.T) {
	t.Setenv("BOSUN_TEST_SERVER_VAR", "server")
	t.Setenv(task.LaunchEnvVar, filepath.Join(t.TempDir(), "gone"))

	var stderr bytes.Buffer
	got := environMap(launchEnv(&stderr))
	if got["BOSUN_TEST_SERVER_VAR"] != "server" {
		t.Errorf("fallback environment lost BOSUN_TEST_SERVER_VAR: %v", got)
	}
	if _, ok := got[task.LaunchEnvVar]; ok {
		t.Errorf("%s reached the agent in the fallback", task.LaunchEnvVar)
	}
	if !strings.Contains(stderr.String(), "warning") {
		t.Errorf("stderr = %q, want a warning that the launching environment is missing", stderr.String())
	}
}

// "$VAR" reads the launching shell's value, not the tmux server's.
func TestAgentEnvDollarVarExpandsFromTheLaunchingEnvironment(t *testing.T) {
	t.Setenv("AWS_PROFILE", "prod")
	env, _ := agentExecEnv(t, config.Agent{
		Cmd: "agentbin", PromptMode: "argv", PromptArgs: []string{"{prompt}"},
		Env: map[string]string{"PROFILE": "$AWS_PROFILE"},
	})
	f := baseTaskFile("tester", "hi")
	writeTask(t, env, f)

	_, _, _, environ, err := agentExecPlan(env, f.Slug, false, []string{"AWS_PROFILE=dev"})
	if err != nil {
		t.Fatal(err)
	}
	if got := environMap(environ)["PROFILE"]; got != "dev" {
		t.Errorf("PROFILE = %q, want the launching shell's dev", got)
	}
}

// Dir is the primary worktree, not the task directory.
func TestAgentExecPlanRunsInPrimaryWorktree(t *testing.T) {
	env, _ := agentExecEnv(t, config.Agent{Cmd: "agentbin", PromptMode: "argv", PromptArgs: []string{"{prompt}"}})
	f := baseTaskFile("tester", "hi")
	writeTask(t, env, f)

	_, _, dir, _, err := agentExecPlan(env, f.Slug, false, os.Environ())
	if err != nil {
		t.Fatal(err)
	}
	if dir != "/wt/demo/backend" {
		t.Errorf("dir = %q, want the primary repo's worktree", dir)
	}
}

// An unknown slug fails with task.ErrTaskNotFound.
func TestAgentExecPlanUnknownSlugIsAnError(t *testing.T) {
	env, _ := agentExecEnv(t, config.Agent{Cmd: "agentbin"})
	_, _, _, _, err := agentExecPlan(env, "does-not-exist", false, nil)
	if !errors.Is(err, task.ErrTaskNotFound) {
		t.Fatalf("err = %v, want task.ErrTaskNotFound", err)
	}
}

func TestAgentExecRequiresExactlyOneArg(t *testing.T) {
	env, _ := agentExecEnv(t, config.Agent{Cmd: "agentbin"})
	for _, args := range [][]string{nil, {}, {"a", "b"}} {
		if code := AgentExec(context.Background(), env, args); code != ExitUsage {
			t.Errorf("AgentExec(%v) = %d, want ExitUsage", args, code)
		}
	}
}

// AgentExec maps an unknown task to the not-found exit code.
func TestAgentExecUnknownTaskReturnsNotFound(t *testing.T) {
	env, stderr := agentExecEnv(t, config.Agent{Cmd: "agentbin"})
	if code := AgentExec(context.Background(), env, []string{"missing"}); code != ExitNotFound {
		t.Fatalf("exit = %d, want ExitNotFound\nstderr: %s", code, stderr)
	}
}

// writeScript writes an executable shell script, skipping without /bin/sh.
func writeScript(t *testing.T, dir, name, body string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell scripts are not portable to windows")
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// agentExecLaunch is one real launch in a subprocess, since syscall.Exec would
// replace the test process.
type agentExecLaunch struct {
	launchDir  string // where bosun itself starts, never the worktree
	worktree   string // the task's primary worktree, where the agent must start
	agentCmd   string
	promptMode config.PromptMode
	prompt     string
	wantExit   int
	tmpDir     string // TMPDIR for the launch, so a caller can inspect what it left
}

// run launches AgentExec in a subprocess and returns its pid. An exec keeps
// the pid, so the agent's pid shows whether a supervisor survived.
func (l agentExecLaunch) run(t *testing.T) int {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("syscall.Exec is not available on windows")
	}
	worktrees := filepath.Join(t.TempDir(), "worktrees")
	f := &task.File{
		Slug: "demo", Workspace: "app", Branch: "you/demo", Base: "main",
		Primary: "backend", Agent: "tester", Prompt: l.prompt,
		Repos: []task.RepoRef{{Name: "backend", Source: l.worktree, Worktree: l.worktree}},
	}
	taskDir := filepath.Join(worktrees, f.Slug)
	if err := os.MkdirAll(taskDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := f.Write(taskDir); err != nil {
		t.Fatal(err)
	}

	// Bounded, since a prompt handover that fails blocks and would hang the binary.
	ctx := testutil.Context(t)
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestAgentExecEndToEndHelperProcess$")
	cmd.Dir = l.launchDir
	cmd.Env = append(os.Environ(),
		"BOSUN_AGENTEXEC_E2E_HELPER=1",
		"BOSUN_AGENTEXEC_WORKTREES="+worktrees,
		"BOSUN_AGENTEXEC_AGENT_CMD="+l.agentCmd,
		"BOSUN_AGENTEXEC_PROMPT_MODE="+string(l.promptMode),
		"BOSUN_AGENTEXEC_SLUG="+f.Slug,
	)
	if l.tmpDir != "" {
		cmd.Env = append(cmd.Env, "TMPDIR="+l.tmpDir)
	}
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		t.Fatalf("agent-exec never reached the agent: handing over the %d byte prompt blocked before the exec\n%s", len(l.prompt), out)
	}
	if code := cmd.ProcessState.ExitCode(); code != l.wantExit {
		t.Fatalf("agent-exec exit = %d, want %d (%v)\n%s", code, l.wantExit, err, out)
	}
	return cmd.Process.Pid
}

// agentExecDirs returns a primary worktree and a separate launch directory, so
// a missing chdir is detectable.
func agentExecDirs(t *testing.T) (worktree, launchDir string) {
	t.Helper()
	root := t.TempDir()
	worktree, launchDir = filepath.Join(root, "worktree"), filepath.Join(root, "launched-from")
	for _, dir := range []string{worktree, launchDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return worktree, launchDir
}

// mustReadFile reads path or fails with msg, saying what the file would prove.
func mustReadFile(t *testing.T, path, msg string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%s: %v", msg, err)
	}
	return string(b)
}

// The agent's working directory is the primary worktree, via a relative-path write.
func TestAgentExecStartsInThePrimaryWorktree(t *testing.T) {
	worktree, launchDir := agentExecDirs(t)
	agentCmd := writeScript(t, t.TempDir(), "record-cwd.sh", "#!/bin/sh\npwd > cwd.txt\n")

	agentExecLaunch{launchDir: launchDir, worktree: worktree,
		agentCmd: agentCmd, promptMode: config.PromptModeArgv, prompt: "hi"}.run(t)

	if _, err := os.Stat(filepath.Join(worktree, "cwd.txt")); err != nil {
		stray, _ := os.ReadFile(filepath.Join(launchDir, "cwd.txt"))
		t.Fatalf("the agent did not start in the primary worktree %s; it started in %q",
			worktree, strings.TrimSpace(string(stray)))
	}
}

// hugePrompt exceeds any pipe's capacity (64 KiB default, 1 MiB max), and
// nothing drains the pipe until the agent runs.
func hugePrompt() string {
	var b strings.Builder
	b.WriteString(hostilePrompt)
	for b.Len() < 1<<20 {
		b.WriteString("\nfiller line pushing the prompt past any pipe buffer")
	}
	b.WriteString("\nend of prompt")
	return b.String()
}

// Stdin mode still execs, so the agent keeps bosun's pid; the huge prompt proves
// handover completes first.
func TestAgentExecStdinModeLeavesNoSupervisor(t *testing.T) {
	worktree, launchDir := agentExecDirs(t)
	agentCmd := writeScript(t, t.TempDir(), "read-stdin.sh",
		"#!/bin/sh\necho $$ > pid.txt\ncat > prompt.txt\n")
	prompt := hugePrompt()
	tmpDir := t.TempDir()

	pid := agentExecLaunch{launchDir: launchDir, worktree: worktree, agentCmd: agentCmd,
		promptMode: config.PromptModeStdin, prompt: prompt, tmpDir: tmpDir}.run(t)

	gotPid := strings.TrimSpace(mustReadFile(t, filepath.Join(worktree, "pid.txt"),
		"the agent never recorded its pid in the primary worktree"))
	if gotPid != strconv.Itoa(pid) {
		t.Errorf("the agent runs as pid %s while bosun was launched as pid %d: a bosun supervisor survived the launch, so stopping the pane signals bosun and orphans the agent", gotPid, pid)
	}
	got := mustReadFile(t, filepath.Join(worktree, "prompt.txt"), "the agent never read its prompt")
	if got != prompt {
		t.Errorf("the agent read %d bytes of prompt, want the whole %d", len(got), len(prompt))
	}
	left, err := os.ReadDir(tmpDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(left) != 0 {
		t.Errorf("the launch left %d file(s) in %s, want the prompt unlinked as soon as it was open", len(left), tmpDir)
	}
}

// Stdin mode exits with the agent's own exit code, with no wrapper translating it.
func TestAgentExecStdinModeForwardsTheAgentsExitCode(t *testing.T) {
	worktree, launchDir := agentExecDirs(t)
	agentCmd := writeScript(t, t.TempDir(), "fail.sh", "#!/bin/sh\ncat >/dev/null\nexit 7\n")

	agentExecLaunch{launchDir: launchDir, worktree: worktree, agentCmd: agentCmd,
		promptMode: config.PromptModeStdin, prompt: "x", wantExit: 7}.run(t)
}

// A hostile prompt never reaches a shell: its marker file never appears.
func TestAgentExecEndToEndNeverInvokesAShell(t *testing.T) {
	worktree, launchDir := agentExecDirs(t)
	scripts := t.TempDir()
	outPath := filepath.Join(scripts, "argv.out")
	markerPath := filepath.Join(scripts, "pwned")
	printArgs := writeScript(t, scripts, "print-args.sh", fmt.Sprintf(
		"#!/bin/sh\nprintf '%%s' \"$1\" > %q\nexit 0\n", outPath))
	hostile := fmt.Sprintf("do the work; $(touch %s) `id` 'quoted'\nnext line", markerPath)

	agentExecLaunch{launchDir: launchDir, worktree: worktree,
		agentCmd: printArgs, promptMode: config.PromptModeArgv, prompt: hostile}.run(t)

	got := mustReadFile(t, outPath, "the exec'd program never ran")
	if got != hostile {
		t.Errorf("argv[1] arrived as %q, want %q", got, hostile)
	}
	if _, err := os.Stat(markerPath); !os.IsNotExist(err) {
		t.Errorf("marker file %s exists: the command substitution in the prompt ran, meaning something invoked a shell", markerPath)
	}
}

// The agent's environment comes from the launching invocation, even when tmux
// started from an environment the launcher lacks.
func TestAgentEnvironmentComesFromTheLaunchingInvocation(t *testing.T) {
	c := newSessionTmuxClient(t)
	first := exec.Command("tmux", "-L", c.Socket, "-f", c.ConfPath, "new-session", "-d", "-s", "first", "cat")
	first.Env = append(os.Environ(), "BOSUN_TEST_SERVER_ONLY=leaked")
	if out, err := first.CombinedOutput(); err != nil {
		t.Fatalf("starting the server: %v\n%s", err, out)
	}
	t.Setenv("BOSUN_TEST_LAUNCHER_ONLY", "from-launcher")

	root := t.TempDir()
	envOut := filepath.Join(root, "agent-env.txt")
	agentCmd := writeScript(t, root, "envdump", fmt.Sprintf("#!/bin/sh\nenv > %q.tmp && mv %q.tmp %q\nexec cat\n", envOut, envOut, envOut))
	worktrees := filepath.Join(root, "worktrees")
	self := writeScript(t, root, "bosun", fmt.Sprintf(
		"#!/bin/sh\nBOSUN_AGENTEXEC_TMUX_HELPER=1 BOSUN_HELPER_WORKTREES=%q BOSUN_HELPER_AGENT=%q exec %q -test.run='^TestAgentExecTmuxHelperProcess$' \"$@\"\n",
		worktrees, agentCmd, os.Args[0]))
	f := &task.File{Slug: "envtask", Primary: "repo", Agent: "envdump",
		Repos: []task.RepoRef{{Name: "repo", Source: root, Worktree: root}}}
	dir := filepath.Join(worktrees, f.Slug)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := f.Write(dir); err != nil {
		t.Fatal(err)
	}

	cfg := &config.Config{Agents: map[string]config.Agent{"envdump": {Cmd: agentCmd}}}
	l := task.Launcher{Tmux: c, Cfg: cfg, Events: events.New(filepath.Join(root, "events.jsonl"), 1<<20, time.Now), Now: time.Now, Self: self}
	if err := l.Start(context.Background(), f, dir); err != nil {
		t.Fatalf("Start: %v", err)
	}
	var data []byte
	testutil.WaitUntil(t, 10*time.Second, "the agent never wrote its environment", func() bool {
		var err error
		data, err = os.ReadFile(envOut)
		return err == nil
	})

	got := environMap(strings.Split(strings.TrimSpace(string(data)), "\n"))
	if _, ok := got["BOSUN_TEST_SERVER_ONLY"]; ok {
		t.Error("a variable only the tmux server had reached the agent")
	}
	if got["BOSUN_TEST_LAUNCHER_ONLY"] != "from-launcher" {
		t.Errorf("BOSUN_TEST_LAUNCHER_ONLY = %q, want the launching invocation's value", got["BOSUN_TEST_LAUNCHER_ONLY"])
	}
	if !strings.Contains(got["TMUX"], c.Socket) {
		t.Errorf("TMUX = %q, want the pane's own server %s", got["TMUX"], c.Socket)
	}
	if leftover, _ := filepath.Glob(filepath.Join(dir, ".launch-env-*")); len(leftover) != 0 {
		t.Errorf("handoff files left after the agent started: %v", leftover)
	}
}

// This is the binary the pane runs, and it skips when run as a normal test.
func TestAgentExecTmuxHelperProcess(t *testing.T) {
	if os.Getenv("BOSUN_AGENTEXEC_TMUX_HELPER") != "1" {
		t.Skip("only runs inside the pane TestAgentEnvironmentComesFromTheLaunchingInvocation starts")
	}
	env := Env{
		Paths: paths.Paths{Worktrees: os.Getenv("BOSUN_HELPER_WORKTREES")},
		Cfg: &config.Config{Agents: map[string]config.Agent{"envdump": {
			Cmd: os.Getenv("BOSUN_HELPER_AGENT"), PromptMode: "argv", PromptArgs: []string{"{prompt}"},
		}}},
		Stdout: os.Stdout, Stderr: os.Stderr, LookPath: exec.LookPath,
	}
	args := flag.Args()
	if len(args) != 2 || args[0] != "agent-exec" {
		t.Fatalf("helper argv = %q, want agent-exec <slug>", args)
	}
	os.Exit(AgentExec(context.Background(), env, args[1:]))
}

// This is the subprocess entry point for agentExecLaunch.run, not a real test.
func TestAgentExecEndToEndHelperProcess(t *testing.T) {
	if os.Getenv("BOSUN_AGENTEXEC_E2E_HELPER") != "1" {
		t.Skip("only runs as a subprocess of the agent-exec launch tests")
	}
	agentCfg := config.Agent{
		Cmd:        os.Getenv("BOSUN_AGENTEXEC_AGENT_CMD"),
		PromptMode: config.PromptMode(os.Getenv("BOSUN_AGENTEXEC_PROMPT_MODE")),
	}
	if agentCfg.PromptMode.NeedsPromptArgs() {
		agentCfg.PromptArgs = []string{"{prompt}"}
	}
	env := Env{
		Paths:    paths.Paths{Worktrees: os.Getenv("BOSUN_AGENTEXEC_WORKTREES")},
		Cfg:      &config.Config{Agents: map[string]config.Agent{"tester": agentCfg}},
		Stdout:   os.Stdout,
		Stderr:   os.Stderr,
		LookPath: exec.LookPath,
	}
	// Reached only if syscall.Exec failed.
	code := AgentExec(context.Background(), env, []string{os.Getenv("BOSUN_AGENTEXEC_SLUG")})
	os.Exit(code)
}

// bosun agent-exec repeats creation's collision check, for older or hand-edited
// task.json files.
func TestAgentExecPlanRefusesCollidingRepoEnvNames(t *testing.T) {
	env, _ := agentExecEnv(t, config.Agent{Cmd: "agentbin"})
	f := baseTaskFile("tester", "")
	f.Repos = []task.RepoRef{
		{Name: "acme-shared", Source: "/src/a", Worktree: "/wt/demo/a"},
		{Name: "acme.shared", Source: "/src/b", Worktree: "/wt/demo/b"},
	}
	f.Primary = "acme-shared"
	writeTask(t, env, f)

	_, _, _, _, err := agentExecPlan(env, f.Slug, false, os.Environ())
	if err == nil {
		t.Fatal("two repo names mapping to one variable were accepted")
	}
	for _, want := range []string{"acme-shared", "acme.shared", "BOSUN_REPO_ACME_SHARED"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("err = %v, want it to name %q", err, want)
		}
	}
}

// uploadRule is the claude permission rule for tool on an uploads directory.
func uploadRule(tool, dir string) string {
	return tool + "(/" + dir + "/**)"
}

// The rules come after the prompt, since the flag is variadic, and the directory exists.
func TestAgentExecPlanLetsClaudeReadUploads(t *testing.T) {
	env, _ := agentExecEnv(t, config.Agent{})
	env.Cfg.Agents["claude"] = config.Agent{Cmd: "agentbin"}
	f := baseTaskFile("claude", "fix it")
	writeTask(t, env, f)

	argv, _, _, _, err := agentExecPlan(env, f.Slug, false, os.Environ())
	if err != nil {
		t.Fatal(err)
	}
	dir, err := task.TaskDir(env.Paths.Worktrees, f.Slug)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"agentbin", "fix it", "--allowedTools", uploadRule("Read", task.UploadDir(dir)), uploadRule("Edit", task.UploadDir(dir))}
	if diff := cmp.Diff(want, argv); diff != "" {
		t.Errorf("argv mismatch (-want +got):\n%s", diff)
	}
	if info, err := os.Stat(task.UploadDir(dir)); err != nil || !info.IsDir() {
		t.Errorf("uploads dir = %v, %v, want it created for claude to read", info, err)
	}
}

// A symlinked worktree root gets a rule for the path as given and as resolved.
func TestAgentExecPlanCoversASymlinkedUploadsDir(t *testing.T) {
	env, _ := agentExecEnv(t, config.Agent{})
	env.Cfg.Agents["claude"] = config.Agent{Cmd: "agentbin"}
	real := env.Paths.Worktrees
	link := filepath.Join(filepath.Dir(real), "link")
	if err := os.MkdirAll(real, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	env.Paths.Worktrees = link
	f := baseTaskFile("claude", "fix it")
	writeTask(t, env, f)

	argv, _, _, _, err := agentExecPlan(env, f.Slug, false, os.Environ())
	if err != nil {
		t.Fatal(err)
	}
	viaLink, resolved := filepath.Join(link, f.Slug, ".uploads"), filepath.Join(real, f.Slug, ".uploads")
	want := []string{
		"agentbin", "fix it",
		"--allowedTools", uploadRule("Read", viaLink), uploadRule("Edit", viaLink),
		"--allowedTools", uploadRule("Read", resolved), uploadRule("Edit", resolved),
	}
	if diff := cmp.Diff(want, argv); diff != "" {
		t.Errorf("argv mismatch (-want +got):\n%s", diff)
	}
}

// The agent still launches, without the rules, and the pane says why.
func TestAgentExecPlanLaunchesWithoutUploadsWhenTheDirFails(t *testing.T) {
	env, stderr := agentExecEnv(t, config.Agent{})
	env.Cfg.Agents["claude"] = config.Agent{Cmd: "agentbin"}
	f := baseTaskFile("claude", "fix it")
	writeTask(t, env, f)
	dir, err := task.TaskDir(env.Paths.Worktrees, f.Slug)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(task.UploadDir(dir), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	argv, _, _, _, err := agentExecPlan(env, f.Slug, false, os.Environ())
	if err != nil {
		t.Fatalf("agentExecPlan = %v, want the launch to go ahead", err)
	}
	if diff := cmp.Diff([]string{"agentbin", "fix it"}, argv); diff != "" {
		t.Errorf("argv mismatch (-want +got):\n%s", diff)
	}
	if !strings.Contains(stderr.String(), "warning: uploads are unavailable") {
		t.Errorf("stderr = %q, want the warning", stderr.String())
	}
}

// --resume launches resume_args with no prompt, still followed by the uploads dir.
func TestAgentExecPlanResumesInPlaceOfThePrompt(t *testing.T) {
	env, _ := agentExecEnv(t, config.Agent{})
	env.Cfg.Agents["claude"] = config.Agent{Cmd: "agentbin"}
	f := baseTaskFile("claude", "fix it")
	writeTask(t, env, f)

	argv, stdin, _, _, err := agentExecPlan(env, f.Slug, true, os.Environ())
	if err != nil {
		t.Fatal(err)
	}
	dir, err := task.TaskDir(env.Paths.Worktrees, f.Slug)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"agentbin", "--continue", "--allowedTools", uploadRule("Read", task.UploadDir(dir)), uploadRule("Edit", task.UploadDir(dir))}
	if diff := cmp.Diff(want, argv); diff != "" || stdin != "" {
		t.Errorf("stdin = %q, argv mismatch (-want +got):\n%s", stdin, diff)
	}
}
