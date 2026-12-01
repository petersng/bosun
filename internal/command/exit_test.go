package command

import (
	"bytes"
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/petersng/bosun/internal/config"
	"github.com/petersng/bosun/internal/events"
	"github.com/petersng/bosun/internal/paths"
	"github.com/petersng/bosun/internal/task"
	"github.com/petersng/bosun/internal/tmux"
	"github.com/petersng/bosun/internal/xexec"
)

// notFoundRunner answers every call as if the program were missing from PATH.
func notFoundRunner(name string) xexec.Runner {
	return func(context.Context, string, string, ...string) ([]byte, error) {
		return nil, fmt.Errorf("%s: %w", name, exec.ErrNotFound)
	}
}

// missingToolEnv builds an Env with one readable task whose every subprocess
// reports its binary missing.
func missingToolEnv(t *testing.T) (Env, *bytes.Buffer, *bytes.Buffer) {
	t.Helper()
	root := t.TempDir()
	worktrees := filepath.Join(root, "worktrees")
	dir := filepath.Join(worktrees, "email")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	f := &task.File{
		Slug: "email", Branch: "you/email", Base: "main", Workspace: "app",
		Primary: "backend", Agent: "test",
		Repos: []task.RepoRef{{Name: "backend", Source: root, Worktree: filepath.Join(root, "backend")}},
	}
	if err := f.Write(dir); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	return Env{
		Paths:    paths.Paths{Worktrees: worktrees, Config: filepath.Join(root, "config.toml")},
		Cfg:      &config.Config{DetachKey: config.TmuxKeys{"C-]"}, TmuxSocket: "bosun-test"},
		Stdout:   &stdout,
		Stderr:   &stderr,
		Now:      time.Now,
		Runner:   notFoundRunner("git"),
		Events:   events.New(filepath.Join(root, "events.jsonl"), 1<<20, time.Now),
		LookPath: func(string) (string, error) { return "", exec.ErrNotFound },
		Tmux:     tmux.Client{Socket: "bosun-test", Runner: notFoundRunner("tmux")},
	}, &stdout, &stderr
}

// A missing binary exits 7 from every command that shells out.
func TestMissingBinaryExitsToolMissing(t *testing.T) {
	commands := map[string]func(Env) int{
		"attach": func(env Env) int { return Attach(context.Background(), env, []string{"email"}) },
		"stop":   func(env Env) int { return Stop(context.Background(), env, []string{"email"}) },
		"diff":   func(env Env) int { return Diff(context.Background(), env, []string{"email", "--stat"}) },
		"ls":     func(env Env) int { return List(context.Background(), env, nil) },
		"ls --json": func(env Env) int {
			return List(context.Background(), env, []string{"--json"})
		},
		"follow escalating to attach": func(env Env) int {
			return Follow(context.Background(), env, []string{"email"}, func(task.Task) (bool, error) {
				return true, nil
			})
		},
	}
	for name, run := range commands {
		t.Run(name, func(t *testing.T) {
			env, _, stderr := missingToolEnv(t)
			if code := run(env); code != ExitToolMissing {
				t.Fatalf("exit = %d, want %d\nstderr: %s", code, ExitToolMissing, stderr)
			}
		})
	}
}

// bosun restart matches bosun new's exit 7 for a missing --agent binary.
func TestRestartMissingAgentBinaryExitsToolMissing(t *testing.T) {
	env, _, stderr := missingToolEnv(t)
	env.Self = "/bin/true"
	t.Setenv("PATH", "") // Launcher.Restart resolves the agent on the real PATH

	code := Restart(context.Background(), env, []string{"email", "--agent", "codex", "--yes"})
	if code != ExitToolMissing {
		t.Fatalf("exit = %d, want %d\nstderr: %s", code, ExitToolMissing, stderr)
	}
}

// bosun ls does not exit 0 when a tmux failure leaves every live agent reading
// exited.
func TestListReportsAPaneSnapshotFailure(t *testing.T) {
	env, stdout, stderr := missingToolEnv(t)
	// Not "no server running", which reads as zero sessions with exit 0.
	env.Tmux = tmux.Client{Socket: "bosun-test", Runner: func(context.Context, string, string, ...string) ([]byte, error) {
		return nil, fmt.Errorf("tmux: connection refused")
	}}

	if code := List(context.Background(), env, []string{"--json"}); code != ExitFailure {
		t.Fatalf("exit = %d, want %d\nstderr: %s", code, ExitFailure, stderr)
	}
	if !strings.Contains(stdout.String(), `"status": "exited"`) {
		t.Fatalf("stdout does not carry the derived row the exit code is warning about:\n%s", stdout)
	}
	if stderr.Len() == 0 {
		t.Error("stderr is empty, want the tmux failure as plain text")
	}
}

// A mistyped flag is a usage error, not the retryable exit 5 a bad slug gives.
func TestSlugOnlyCommandsRejectAnUnknownFlag(t *testing.T) {
	commands := map[string]func(Env) int{
		"attach": func(env Env) int { return Attach(context.Background(), env, []string{"--forse", "email"}) },
		"stop":   func(env Env) int { return Stop(context.Background(), env, []string{"--forse"}) },
		"follow": func(env Env) int {
			return Follow(context.Background(), env, []string{"--forse"}, nil)
		},
	}
	for name, run := range commands {
		t.Run(name, func(t *testing.T) {
			// The flag is rejected before disk is read, so stderr is the whole fixture.
			var stderr bytes.Buffer
			if code := run(Env{Stderr: &stderr}); code != ExitUsage {
				t.Fatalf("exit = %d, want %d\nstderr: %s", code, ExitUsage, &stderr)
			}
			if !strings.Contains(stderr.String(), "--forse") {
				t.Errorf("stderr = %q, want the mistyped flag named", stderr.String())
			}
		})
	}
}

// An unknown workspace lists the real ones, since `bosun new my-feature` is usually
// a forgotten workspace.
func TestNewUnknownWorkspaceListsTheRealOnes(t *testing.T) {
	env, _, stderr := taskEnv(t)

	code := New(context.Background(), env, []string{"my-feature"})
	if code != ExitUsage {
		t.Fatalf("exit = %d, want %d\nstderr: %s", code, ExitUsage, stderr)
	}
	for _, want := range []string{"available:", "app", "backend", "shared"} {
		if !strings.Contains(stderr.String(), want) {
			t.Errorf("stderr = %q, want substring %q", stderr.String(), want)
		}
	}
}

// declaredSentinels parses errors.go's `Err… = errors.New("…")` declarations
// into name to message, so a new sentinel cannot go unclassified.
func declaredSentinels(t *testing.T) map[string]string {
	t.Helper()
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate this test's own source file")
	}
	path := filepath.Join(filepath.Dir(thisFile), "..", "task", "errors.go")
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		t.Fatalf("parsing %s: %v", path, err)
	}

	out := map[string]string{}
	ast.Inspect(file, func(n ast.Node) bool {
		spec, isValue := n.(*ast.ValueSpec)
		if !isValue || len(spec.Names) != 1 || len(spec.Values) != 1 ||
			!strings.HasPrefix(spec.Names[0].Name, "Err") {
			return true
		}
		call, isCall := spec.Values[0].(*ast.CallExpr)
		if !isCall || len(call.Args) != 1 {
			return true
		}
		lit, isLit := call.Args[0].(*ast.BasicLit)
		if !isLit || lit.Kind != token.STRING {
			return true
		}
		message, err := strconv.Unquote(lit.Value)
		if err != nil {
			t.Fatalf("%s: %v", spec.Names[0].Name, err)
		}
		out[spec.Names[0].Name] = message
		return true
	})
	if len(out) == 0 {
		t.Fatalf("no sentinels found in %s: the scan this test rests on has stopped working", path)
	}
	return out
}

// Every sentinel maps to its exit code and task.Refused agrees, reading the class
// lists so a new sentinel is covered.
func TestExitForClassifiesEverySentinel(t *testing.T) {
	classes := []struct {
		name string
		errs []error
		want int
		// Every class but NotFoundErrs is checked before Create claims a slug, so it
		// reads as a refusal, not a rollback.
		refused bool
	}{
		{"NameErrs", task.NameErrs, ExitUsage, true},
		{"PreconditionErrs", task.PreconditionErrs, ExitPrecondFail, true},
		{"ToolErrs", task.ToolErrs, ExitToolMissing, true},
		{"NotFoundErrs", task.NotFoundErrs, ExitNotFound, false},
	}

	classified := map[string]bool{}
	for _, c := range classes {
		for _, sentinel := range c.errs {
			classified[sentinel.Error()] = true
			wrapped := fmt.Errorf("creating email: %w", sentinel)
			if got := exitFor(wrapped); got != c.want {
				t.Errorf("exitFor(%v) = %d, want %d for a %s member", sentinel, got, c.want, c.name)
			}
			if got := task.Refused(wrapped); got != c.refused {
				t.Errorf("task.Refused(%v) = %v, want %v for a %s member", sentinel, got, c.refused, c.name)
			}
		}
	}

	// Deliberately in no class, so it takes the generic failure.
	if got := exitFor(fmt.Errorf("reading task.json: %w", task.ErrUnsupportedVersion)); got != ExitFailure {
		t.Errorf("exitFor(ErrUnsupportedVersion) = %d, want the generic %d", got, ExitFailure)
	}
	for name, message := range declaredSentinels(t) {
		if !classified[message] && name != "ErrUnsupportedVersion" {
			t.Errorf("task.%s is in no class in errors.go, so every command exits the generic %d for it", name, ExitFailure)
		}
	}
}

// The invalid slug message states the rule in words, not as a regexp.
func TestInvalidSlugMessageIsProse(t *testing.T) {
	err := task.ValidateSlug("Not A Slug")
	if err == nil {
		t.Fatal("ValidateSlug accepted a slug with spaces and capitals")
	}
	if strings.Contains(err.Error(), "[a-z0-9]") {
		t.Errorf("error = %q, want prose, not the raw pattern", err)
	}
	if !strings.Contains(err.Error(), "hyphen and underscore") {
		t.Errorf("error = %q, want it to say what a slug may contain", err)
	}
}
