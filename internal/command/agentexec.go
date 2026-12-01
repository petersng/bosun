package command

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/petersng/bosun/internal/agent"
	"github.com/petersng/bosun/internal/task"
	"github.com/petersng/bosun/internal/upload"
)

// AgentExec implements hidden `bosun agent-exec <task>`, tmux's fixed session
// argv. It builds the agent's argv so no shell sees the prompt, then execs it
// from the primary worktree so the agent owns the pane.
func AgentExec(_ context.Context, env Env, args []string) int {
	resume := len(args) == 2 && args[0] == task.ResumeFlag
	if resume {
		args = args[1:]
	}
	if len(args) != 1 {
		fmt.Fprintf(env.Stderr, "usage: bosun agent-exec [%s] <task>\n", task.ResumeFlag)
		return ExitUsage
	}
	slug := args[0]

	argv, stdin, dir, environ, err := agentExecPlan(env, slug, resume, launchEnv(env.Stderr))
	if err != nil {
		return reportTaskError(env, "agent-exec", err)
	}

	binary, err := env.LookPath(argv[0])
	if err != nil {
		fmt.Fprintf(env.Stderr, "bosun agent-exec: %v\n", err)
		return exitFor(missingTool(err))
	}

	// In stdin mode the prompt lands on fd 0 before the exec.
	if stdin != "" {
		if err := promptOntoStdin(stdin); err != nil {
			fmt.Fprintf(env.Stderr, "bosun agent-exec: handing the prompt to stdin: %v\n", err)
			return ExitFailure
		}
	}

	if err := os.Chdir(dir); err != nil {
		fmt.Fprintf(env.Stderr, "bosun agent-exec: %v\n", err)
		return ExitFailure
	}
	// Exec so the agent owns the pane and a signal to it reaches the agent.
	if err := syscall.Exec(binary, argv, environ); err != nil {
		fmt.Fprintf(env.Stderr, "bosun agent-exec: %v\n", err)
		return ExitFailure
	}
	return ExitFailure // unreachable on success
}

// paneVars describe the pane itself, so agent-exec's own values replace the
// launching shell's.
var paneVars = []string{"TERM", "TERM_PROGRAM", "TERM_PROGRAM_VERSION", "COLORTERM", "TMUX", "TMUX_PANE"}

// launchEnv returns the launching invocation's environment, read and deleted
// from LaunchEnvVar's file, else warns and uses the tmux server's.
func launchEnv(stderr io.Writer) []string {
	own := os.Environ()
	launched, err := task.ConsumeLaunchEnv(os.Getenv(task.LaunchEnvVar))
	if err != nil {
		fmt.Fprintf(stderr, "bosun agent-exec: warning: cannot read the launching environment (%v); starting from the tmux server's instead\n", err)
		return withoutVar(own, task.LaunchEnvVar)
	}
	base := withoutVar(launched, task.LaunchEnvVar)
	for _, name := range paneVars {
		base = withoutVar(base, name)
		if v, ok := os.LookupEnv(name); ok {
			base = append(base, name+"="+v)
		}
	}
	return base
}

func withoutVar(environ []string, name string) []string {
	out := make([]string, 0, len(environ))
	for _, kv := range environ {
		if k, _, _ := strings.Cut(kv, "="); k != name {
			out = append(out, kv)
		}
	}
	return out
}

// agentExecPlan is AgentExec's pure half: argv, stdin, dir and environment from
// the task file. resume launches resume_args in place of the prompt.
func agentExecPlan(env Env, slug string, resume bool, base []string) (argv []string, stdin, dir string, environ []string, err error) {
	f, taskDir, err := loadTask(env, slug)
	if err != nil {
		return nil, "", "", nil, err
	}
	def, err := agent.Resolve(f.Agent, env.Cfg.Agents[f.Agent])
	if err != nil {
		return nil, "", "", nil, err
	}
	if resume && len(def.ResumeArgs) > 0 {
		argv = def.ResumeArgv()
	} else if argv, stdin, err = agent.Argv(def, f.Prompt); err != nil {
		return nil, "", "", nil, err
	}
	argv = append(argv, uploadDirArgv(env, def, task.UploadDir(taskDir))...)
	primary, ok := f.Repo(f.Primary)
	if !ok {
		return nil, "", "", nil, fmt.Errorf("task %q: primary repo %q not found", slug, f.Primary)
	}

	taskEnv := map[string]string{
		TaskEnvVar:        f.Slug,
		"BOSUN_BRANCH":    f.Branch,
		"BOSUN_WORKSPACE": f.Workspace,
		"BOSUN_PRIMARY":   f.Primary,
	}
	// Repeat creation's collision check for task.json files written before it existed.
	names := make([]string, 0, len(f.Repos))
	for _, r := range f.Repos {
		names = append(names, r.Name)
	}
	byRepo, err := agent.RepoEnvNames(names)
	if err != nil {
		return nil, "", "", nil, err
	}
	for _, r := range f.Repos {
		taskEnv[byRepo[r.Name]] = r.Worktree
	}
	// Layered in order: launching shell, agent env, task variables.
	environ = agent.Env(def, base, taskEnv)
	return argv, stdin, primary.Worktree, environ, nil
}

// uploadDirArgv creates dir and returns the flags that let the agent use it.
// On failure it warns and the agent launches without uploads.
func uploadDirArgv(env Env, def agent.Definition, dir string) []string {
	addDir := def.AddDirArgv(dir)
	if len(addDir) == 0 {
		return nil
	}
	if err := upload.EnsureDir(dir); err != nil {
		fmt.Fprintf(env.Stderr, "bosun agent-exec: warning: uploads are unavailable (%v)\n", err)
		return nil
	}
	// claude checks a file against the path as given and as resolved, so a
	// symlinked worktree root needs a rule for each.
	if resolved, err := filepath.EvalSymlinks(dir); err == nil && resolved != dir {
		addDir = append(addDir, def.AddDirArgv(resolved)...)
	}
	return addDir
}

// promptOntoStdin makes fd 0 an unlinked read-only file holding the prompt, so
// the agent reads it then EOF with no bosun process left. A pipe would block
// past its capacity, since nothing reads it until the exec.
func promptOntoStdin(prompt string) error {
	f, err := os.CreateTemp("", "bosun-prompt-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err := io.WriteString(f, prompt); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	// open takes the lowest free fd, so closing fd 0 first avoids dup2, which
	// syscall lacks on linux/arm64.
	if err := syscall.Close(syscall.Stdin); err != nil {
		return err
	}
	fd, err := syscall.Open(f.Name(), syscall.O_RDONLY, 0)
	if err != nil {
		return err
	}
	if fd != syscall.Stdin {
		syscall.Close(fd)
		return fmt.Errorf("the prompt opened as fd %d rather than stdin", fd)
	}
	return nil
}
