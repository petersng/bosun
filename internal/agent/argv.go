package agent

import (
	"fmt"
	"maps"
	"os"
	"regexp"
	"sort"
	"strings"

	"github.com/petersng/bosun/internal/config"
)

// promptPlaceholder is replaced by the prompt in argv mode, textually within
// each element, so "--message={prompt}" works.
const promptPlaceholder = "{prompt}"

// envNamePattern is what a variable name must look like after mapping.
var envNamePattern = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)

// envRefPattern matches a $NAME or ${NAME} name; any other "$" stays literal.
var envRefPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// Argv builds the command line for an agent and the text to write to its
// stdin. The prompt is never interpolated into a shell string: it becomes
// its own argv element, a separate stdin return, or a later tmux delivery.
func Argv(d Definition, prompt string) (argv []string, stdin string, err error) {
	argv = d.baseArgv()
	if prompt == "" {
		// Empty prompt in argv mode drops the entire prompt_args, so an agent
		// invoked without a prompt receives none of its prompt-passing flags.
		return argv, "", nil
	}
	switch d.PromptMode {
	case config.PromptModeArgv:
		var substituted bool
		for _, a := range d.PromptArgs {
			if strings.Contains(a, promptPlaceholder) {
				s := strings.ReplaceAll(a, promptPlaceholder, prompt)
				// A dash the prompt put at the front makes the agent parse it as a
				// flag. Inserting "--" is safe only for parsers that honour it.
				if strings.HasPrefix(s, "-") && !strings.HasPrefix(a, "-") {
					return nil, "", fmt.Errorf(
						"agent %q: a prompt starting with %q would reach %s as a command-line option, not as a prompt; begin it with a word instead",
						d.Name, "-", d.Name)
				}
				a = s
				substituted = true
			}
			argv = append(argv, a)
		}
		if !substituted {
			return nil, "", fmt.Errorf(
				"agent %q: prompt_args %v contains no %s, so the prompt would be dropped",
				d.Name, d.PromptArgs, promptPlaceholder)
		}
		return argv, "", nil
	case config.PromptModeStdin:
		return argv, prompt, nil
	default: // send_keys
		return argv, "", nil
	}
}

// baseArgv is the agent's command and fixed args, in a fresh slice.
func (d Definition) baseArgv() []string {
	return append([]string{d.Cmd}, d.Args...)
}

// Env layers an agent's env over base, task variables last, never reading the
// process environment. References expand per name, unset ones to empty.
func Env(d Definition, base []string, taskEnv map[string]string) []string {
	inherited := inheritedEnv(base)
	merged := make(map[string]string, len(inherited)+len(d.Env)+len(taskEnv))
	maps.Copy(merged, inherited)
	for k, v := range d.Env {
		merged[k] = expandEnvRefs(v, inherited)
	}
	maps.Copy(merged, taskEnv)
	out := make([]string, 0, len(merged))
	for k, v := range merged {
		out = append(out, k+"="+v)
	}
	sort.Strings(out)
	return out
}

// inheritedEnv splits "K=V" entries into a lookup, later entries winning.
func inheritedEnv(base []string) map[string]string {
	out := make(map[string]string, len(base))
	for _, kv := range base {
		if k, v, ok := strings.Cut(kv, "="); ok {
			out[k] = v
		}
	}
	return out
}

// expandEnvRefs rewrites the references in v per the rules documented on Env.
func expandEnvRefs(v string, lookup map[string]string) string {
	return os.Expand(v, func(name string) string {
		switch {
		case name == "$": // the "$$" escape
			return "$"
		case !envRefPattern.MatchString(name):
			// Not a name, so the "$" os.Expand consumed was literal text.
			return "$" + name
		}
		return lookup[name]
	})
}

// RepoEnvName maps a repo name to the variable carrying its worktree path.
// Hyphens and dots become underscores, so RepoEnvNames rejects collisions.
func RepoEnvName(repo string) (string, error) {
	mapped := strings.ToUpper(strings.NewReplacer("-", "_", ".", "_").Replace(repo))
	if !envNamePattern.MatchString(mapped) {
		return "", fmt.Errorf("repo name %q does not map to a valid environment variable", repo)
	}
	return "BOSUN_REPO_" + mapped, nil
}

// RepoEnvNames maps every repo name in a workspace to its variable, erroring
// when two names map to the same one.
func RepoEnvNames(repos []string) (map[string]string, error) {
	byRepo := make(map[string]string, len(repos))
	byVar := make(map[string]string, len(repos))
	for _, repo := range repos {
		name, err := RepoEnvName(repo)
		if err != nil {
			return nil, err
		}
		if prev, dup := byVar[name]; dup {
			return nil, fmt.Errorf("repo names %q and %q both map to environment variable %s, rename one of them",
				prev, repo, name)
		}
		byVar[name] = repo
		byRepo[repo] = name
	}
	return byRepo, nil
}
