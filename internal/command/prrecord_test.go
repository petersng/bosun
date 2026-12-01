package command

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/petersng/bosun/internal/gh"
	"github.com/petersng/bosun/internal/task"
	"github.com/petersng/bosun/internal/testutil"
)

const recordURL = "https://github.com/o/api/pull/7"

func ghRepoViewKey(dir string) testutil.Key {
	return testutil.Key{Dir: dir, Line: "gh repo view --json nameWithOwner -q .nameWithOwner"}
}

func ghPRViewKey(dir, url string) testutil.Key {
	return testutil.Key{Dir: dir, Line: "gh pr view " + url + " --json number,url,state,title,headRefName"}
}

// recordFake answers the two gh calls pr-record makes for one repo.
func recordFake(dir, nameWithOwner, url, head string) map[testutil.Key]testutil.Result {
	return map[testutil.Key]testutil.Result{
		ghRepoViewKey(dir):    {Stdout: nameWithOwner + "\n"},
		ghPRViewKey(dir, url): {Stdout: `{"number":7,"url":"` + url + `","state":"OPEN","title":"Add x","headRefName":"` + head + `"}`},
	}
}

func hookInput(t *testing.T, tool, command, stdout string) string {
	t.Helper()
	payload := map[string]any{
		"tool_name":     tool,
		"tool_input":    map[string]string{"command": command},
		"tool_response": map[string]string{"stdout": stdout, "stderr": ""},
	}
	data, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func historyPath(env Env, f *task.File) string {
	return filepath.Join(env.Paths.Worktrees, f.Slug, task.HistoryFileName)
}

func TestPRRecordHookRecordsCreatedPR(t *testing.T) {
	env, f, _, stdout, stderr := prTaskEnv(t, nil, []string{"api"})
	env.GHRunner = testutil.FakeRunner(recordFake(f.Repos[0].Worktree, "o/api", recordURL, f.Branch))
	env.Stdin = strings.NewReader(hookInput(t, "Bash", "gh pr create --fill", "Creating pull request\n"+recordURL+"\n"))
	t.Setenv(TaskEnvVar, f.Slug)

	if code := PRRecord(context.Background(), env, nil); code != ExitOK {
		t.Fatalf("exit = %d", code)
	}
	if stdout.Len() != 0 || stderr.Len() != 0 {
		t.Errorf("hook wrote output: %q %q", stdout, stderr)
	}
	_, dir, _ := task.Load(env.Paths.Worktrees, f.Slug)
	h := task.ReadHistory(dir, f)
	want := task.RecordedPR{Repo: "api", NameWithOwner: "o/api", Number: 7, URL: recordURL, Title: "Add x", State: gh.StateOpen}
	if got := h.Branches[0].PRs; len(got) != 1 || got[0] != want {
		t.Errorf("PRs = %+v, want [%+v]", got, want)
	}
}

// A manual run in a task shell has a terminal on stdin; reading it would hang.
func TestPRRecordHookIgnoresATerminal(t *testing.T) {
	pty, err := os.OpenFile("/dev/ptmx", os.O_RDWR, 0)
	if err != nil {
		t.Skip("no pseudo-terminal:", err)
	}
	defer pty.Close()
	t.Setenv(TaskEnvVar, "x")
	if input, ok := HookInput(pty); ok || input != nil {
		t.Errorf("HookInput(terminal) = %q, %v, want it ignored without reading", input, ok)
	}
}

func TestPRRecordHookIgnores(t *testing.T) {
	good := hookInput(t, "Bash", "gh pr create", recordURL)
	tests := []struct{ name, task, stdin string }{
		{"no task", "", good},
		{"other tool", "x", hookInput(t, "Edit", "gh pr create", recordURL)},
		{"other command", "x", hookInput(t, "Bash", "gh pr view 7", recordURL)},
		{"malformed json", "x", "{nope"},
		{"no url", "x", hookInput(t, "Bash", "gh pr create", "nothing here")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env, f, _, stdout, stderr := prTaskEnv(t, nil, []string{"api"})
			env.GHRunner = testutil.FakeRunner(recordFake(f.Repos[0].Worktree, "o/api", recordURL, f.Branch))
			env.Stdin = strings.NewReader(tt.stdin)
			slug := tt.task
			if slug != "" {
				slug = f.Slug
			}
			t.Setenv(TaskEnvVar, slug)

			if code := PRRecord(context.Background(), env, nil); code != ExitOK {
				t.Errorf("exit = %d", code)
			}
			if stdout.Len() != 0 || stderr.Len() != 0 {
				t.Errorf("hook wrote output: %q %q", stdout, stderr)
			}
			if _, err := os.Stat(historyPath(env, f)); err == nil {
				t.Error("history file written")
			}
		})
	}
}

func TestPRRecordManualNeedsTask(t *testing.T) {
	env, _, _, _, stderr := prTaskEnv(t, nil, []string{"api"})
	t.Setenv(TaskEnvVar, "")

	if code := PRRecord(context.Background(), env, []string{recordURL}); code != ExitUsage {
		t.Errorf("exit = %d, want %d", code, ExitUsage)
	}
	if !strings.Contains(stderr.String(), "usage") {
		t.Errorf("stderr = %q", stderr)
	}
	if code := PRRecord(context.Background(), env, []string{"not-a-url", "--task", "x"}); code != ExitUsage {
		t.Errorf("bad URL exit = %d, want %d", code, ExitUsage)
	}
}

func TestPRRecordManualRecordsOnHeadBranch(t *testing.T) {
	env, f, _, stdout, _ := prTaskEnv(t, nil, []string{"api"})
	env.GHRunner = testutil.FakeRunner(recordFake(f.Repos[0].Worktree, "o/api", recordURL, "x"))
	t.Setenv(TaskEnvVar, "")

	if code := PRRecord(context.Background(), env, []string{recordURL, "--task", f.Slug}); code != ExitOK {
		t.Fatalf("exit = %d", code)
	}
	if got := stdout.String(); got != "recorded #7 on x\n" {
		t.Errorf("stdout = %q", got)
	}
	_, dir, _ := task.Load(env.Paths.Worktrees, f.Slug)
	var found bool
	for _, b := range task.ReadHistory(dir, f).Branches {
		found = found || (b.Name == "x" && len(b.PRs) == 1 && b.PRs[0].Number == 7)
	}
	if !found {
		t.Errorf("history lacks branch x with the PR: %+v", task.ReadHistory(dir, f))
	}
}

func TestPRRecordUnmatchedRepoKeepsEmptyRepo(t *testing.T) {
	env, f, _, _, _ := prTaskEnv(t, nil, []string{"api"})
	wt := f.Repos[0].Worktree
	rec := recordFake(wt, "o/other", recordURL, f.Branch)
	env.GHRunner = testutil.FakeRunner(rec)
	t.Setenv(TaskEnvVar, f.Slug)

	if code := PRRecord(context.Background(), env, []string{recordURL}); code != ExitOK {
		t.Fatalf("exit = %d", code)
	}
	_, dir, _ := task.Load(env.Paths.Worktrees, f.Slug)
	got := task.ReadHistory(dir, f).Branches[0].PRs
	if len(got) != 1 || got[0].Repo != "" || got[0].NameWithOwner != "o/api" {
		t.Errorf("PRs = %+v, want one with empty Repo", got)
	}
}

func TestPRRecordHookRecordsOnlyTheFirstURL(t *testing.T) {
	env, f, _, _, _ := prTaskEnv(t, nil, []string{"api"})
	env.GHRunner = testutil.FakeRunner(recordFake(f.Repos[0].Worktree, "o/api", recordURL, f.Branch))
	env.Stdin = strings.NewReader(hookInput(t, "Bash", "gh pr create --fill && gh pr list",
		recordURL+"\nhttps://github.com/o/api/pull/3\n"))
	t.Setenv(TaskEnvVar, f.Slug)

	PRRecord(context.Background(), env, nil)
	_, dir, _ := task.Load(env.Paths.Worktrees, f.Slug)
	if got := task.ReadHistory(dir, f).Branches[0].PRs; len(got) != 1 || got[0].Number != 7 {
		t.Errorf("PRs = %+v, want only #7", got)
	}
}
