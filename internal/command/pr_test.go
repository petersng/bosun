package command

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/petersng/bosun/internal/config"
	"github.com/petersng/bosun/internal/events"
	"github.com/petersng/bosun/internal/gh"
	"github.com/petersng/bosun/internal/paths"
	"github.com/petersng/bosun/internal/task"
	"github.com/petersng/bosun/internal/testutil"
	"github.com/petersng/bosun/internal/xexec"
)

// prTaskEnv builds a live task directory with one plain temp dir per repo, since
// recordings answer every call. Both runners start empty, so an unrecorded call fails.
func prTaskEnv(t *testing.T, cfg *config.Config, repoNames []string) (env Env, f *task.File, eventsPath string, stdout, stderr *bytes.Buffer) {
	t.Helper()
	root := t.TempDir()
	worktreesRoot := filepath.Join(root, "worktrees")
	dir := filepath.Join(worktreesRoot, "email-notifications")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}

	var repos []task.RepoRef
	for _, name := range repoNames {
		wt := filepath.Join(root, name)
		if err := os.MkdirAll(wt, 0o755); err != nil {
			t.Fatal(err)
		}
		repos = append(repos, task.RepoRef{Name: name, Source: filepath.Join(root, "source-"+name), Worktree: wt})
	}

	f = &task.File{
		Slug: "email-notifications", Branch: "you/email-notifications", Base: "main",
		Workspace: "app", Primary: repoNames[0], Agent: "test", Repos: repos,
	}
	if err := f.Write(dir); err != nil {
		t.Fatal(err)
	}

	if cfg == nil {
		cfg = &config.Config{}
	}
	eventsPath = filepath.Join(root, "events.jsonl")
	var out, errBuf bytes.Buffer
	env = Env{
		Paths:    paths.Paths{Worktrees: worktreesRoot},
		Cfg:      cfg,
		Stdout:   &out,
		Stderr:   &errBuf,
		Now:      time.Now,
		Runner:   testutil.FakeRunner(nil),
		GHRunner: testutil.FakeRunner(nil),
		Events:   events.New(eventsPath, 1<<20, time.Now),
	}
	return env, f, eventsPath, &out, &errBuf
}

// gitAheadKeys records git.Stat calls for a clean, never-pushed worktree at dir,
// ahead commits above base.
func gitAheadKeys(dir, base string, ahead int) map[testutil.Key]testutil.Result {
	return map[testutil.Key]testutil.Result{
		{Dir: dir, Line: "git --no-optional-locks status --porcelain=v1 -z --untracked-files=all --branch"}: {Stdout: "## you/x\x00"},
		{Dir: dir, Line: "git rev-list --count " + base + "..HEAD --"}:                                      {Stdout: fmt.Sprintf("%d\n", ahead)},
	}
}

// gitWorktreeKeys records the worktree listing pr's branch sync reads. The
// source's checkout and the task's worktree differ, so reading the wrong entry fails.
func gitWorktreeKeys(r task.RepoRef, base, branch string) map[testutil.Key]testutil.Result {
	listing := fmt.Sprintf("worktree %s\nHEAD 1111111\nbranch refs/heads/%s\n\nworktree %s\nHEAD 1111111\nbranch refs/heads/%s\n",
		r.Source, base, r.Worktree, branch)
	return map[testutil.Key]testutil.Result{
		{Dir: r.Source, Line: "git worktree list --porcelain"}: {Stdout: listing},
	}
}

func ghListKey(dir, branch string) testutil.Key {
	return testutil.Key{Dir: dir, Line: "gh pr list --head " + branch + " --json number,url"}
}

func gitPushKey(dir, branch string) testutil.Key {
	return testutil.Key{Dir: dir, Line: "git push -u -- origin " + branch}
}

// ghCreateKey mirrors gh.Client.Create's argv, so expected keys cannot drift.
func ghCreateKey(dir, title, body, base, head string, draft bool, labels []string) testutil.Key {
	args := []string{"gh", "pr", "create", "--title", title, "--body", body, "--base", base, "--head", head}
	if draft {
		args = append(args, "--draft")
	}
	for _, l := range labels {
		args = append(args, "--label", l)
	}
	return testutil.Key{Dir: dir, Line: strings.Join(args, " ")}
}

// prRunKeys records one repo's full run: status, no open PR, push, and create.
func prRunKeys(f *task.File, dir, title, body string, ahead int, draft bool, labels []string, url string) map[testutil.Key]testutil.Result {
	recorded := gitAheadKeys(dir, f.Base, ahead)
	recorded[ghListKey(dir, f.Branch)] = testutil.Result{Stdout: "[]"}
	recorded[gitPushKey(dir, f.Branch)] = testutil.Result{}
	recorded[ghCreateKey(dir, title, body, f.Base, f.Branch, draft, labels)] = testutil.Result{Stdout: url + "\n"}
	return recorded
}

type recordedPRCall struct {
	dir  string
	name string
	args []string
}

// useFake points both runners at one recording set and returns the call log for
// exact argv checks. The append is locked since pr gathers repos concurrently.
func useFake(env *Env, recorded map[testutil.Key]testutil.Result) *[]recordedPRCall {
	underlying := testutil.FakeRunner(recorded)
	var calls []recordedPRCall
	var mu sync.Mutex
	env.Runner = func(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
		mu.Lock()
		calls = append(calls, recordedPRCall{dir: dir, name: name, args: append([]string{}, args...)})
		mu.Unlock()
		return underlying(ctx, dir, name, args...)
	}
	env.GHRunner = env.Runner
	return &calls
}

// readEventLog decodes every line of path as an events.Event.
func readEventLog(t *testing.T, path string) []events.Event {
	t.Helper()
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var out []events.Event
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if line == "" {
			continue
		}
		var e events.Event
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatalf("line is not valid JSON: %v\n%s", err, line)
		}
		out = append(out, e)
	}
	return out
}

func TestPRTitleIsTitleCaseFromSlug(t *testing.T) {
	got := prTitle("email-notifications")
	if got != "Email Notifications" {
		t.Errorf("prTitle = %q, want %q", got, "Email Notifications")
	}
}

// A repo with nothing ahead never reaches push or gh.
func TestPRSkipsReposWithNoCommits(t *testing.T) {
	env, f, _, stdout, stderr := prTaskEnv(t, nil, []string{"backend"})
	useFake(&env, gitAheadKeys(f.Repos[0].Worktree, "main", 0))

	code := PR(context.Background(), env, []string{f.Slug})
	if code != ExitOK {
		t.Fatalf("exit = %d, want %d\nstderr: %s", code, ExitOK, stderr)
	}
	if !strings.Contains(stdout.String(), "backend") || !strings.Contains(stdout.String(), "nothing to push") {
		t.Errorf("stdout = %q, want a message naming the skipped repo", stdout.String())
	}
}

// git push and gh both route through GHRunner, and each fake answers only its own
// half.
func TestPRRoutesGitPushAndGHThroughGHRunner(t *testing.T) {
	env, f, _, stdout, stderr := prTaskEnv(t, nil, []string{"backend"})
	wt := f.Repos[0].Worktree

	env.Runner = testutil.FakeRunner(gitAheadKeys(wt, f.Base, 1))
	env.GHRunner = testutil.FakeRunner(map[testutil.Key]testutil.Result{
		gitPushKey(wt, f.Branch): {},
		ghListKey(wt, f.Branch):  {Stdout: "[]"},
		ghCreateKey(wt, "Email Notifications", "", f.Base, f.Branch, false, nil): {
			Stdout: "https://github.com/o/r/pull/1\n",
		},
	})

	code := PR(context.Background(), env, []string{f.Slug})
	if code != ExitOK {
		t.Fatalf("exit = %d, want %d\nstdout: %s\nstderr: %s", code, ExitOK, stdout, stderr)
	}
	if !strings.Contains(stdout.String(), "https://github.com/o/r/pull/1") {
		t.Errorf("stdout = %q, want the created PR's URL", stdout.String())
	}
}

// An existing PR skips Create but still pushes, or new commits would strand locally.
func TestPRReusesAnExistingPR(t *testing.T) {
	env, f, eventsPath, stdout, stderr := prTaskEnv(t, nil, []string{"backend"})
	wt := f.Repos[0].Worktree

	recorded := gitAheadKeys(wt, f.Base, 2)
	recorded[ghListKey(wt, f.Branch)] = testutil.Result{Stdout: `[{"number":42,"url":"https://github.com/o/r/pull/42"}]`}
	recorded[gitPushKey(wt, f.Branch)] = testutil.Result{}
	calls := useFake(&env, recorded)

	code := PR(context.Background(), env, []string{f.Slug})
	if code != ExitOK {
		t.Fatalf("exit = %d, want %d\nstderr: %s", code, ExitOK, stderr)
	}
	if !strings.Contains(stdout.String(), "https://github.com/o/r/pull/42") {
		t.Errorf("stdout = %q, want the reused PR's URL", stdout.String())
	}

	evs := readEventLog(t, eventsPath)
	if len(evs) != 1 || evs[0].Event != events.PROpened || evs[0].Number != 42 || evs[0].Repo != "backend" {
		t.Errorf("events = %+v, want one pr_opened naming the reused PR", evs)
	}

	var pushed, created bool
	for _, c := range *calls {
		if c.name == "git" && len(c.args) > 0 && c.args[0] == "push" {
			pushed = true
		}
		if c.name == "gh" && len(c.args) > 1 && c.args[0] == "pr" && c.args[1] == "create" {
			created = true
		}
	}
	if !pushed {
		t.Error("push was never called; reusing a PR must not skip pushing new commits")
	}
	if created {
		t.Error("gh pr create was called despite an existing PR")
	}
}

// bosun pr pushes with no force flag, then creates the PR with the template body and
// the labels.
func TestPRPushesThenCreatesWithLabels(t *testing.T) {
	bodyPath := filepath.Join(t.TempDir(), "pr-body.md")
	body := "## What\n\n* Adds email notifications\n"
	if err := os.WriteFile(bodyPath, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg := &config.Config{PR: config.PR{BodyTemplate: bodyPath, Labels: []string{"needs-review"}}}
	env, f, eventsPath, stdout, stderr := prTaskEnv(t, cfg, []string{"backend"})
	wt := f.Repos[0].Worktree

	calls := useFake(&env, prRunKeys(f, wt, "Email Notifications", body, 3, false,
		[]string{"needs-review"}, "https://github.com/o/r/pull/9"))

	code := PR(context.Background(), env, []string{f.Slug})
	if code != ExitOK {
		t.Fatalf("exit = %d, want %d\nstderr: %s", code, ExitOK, stderr)
	}
	if !strings.Contains(stdout.String(), "https://github.com/o/r/pull/9") {
		t.Errorf("stdout = %q, want the created PR's URL", stdout.String())
	}

	evs := readEventLog(t, eventsPath)
	if len(evs) != 1 || evs[0].Number != 9 || evs[0].Repo != "backend" {
		t.Errorf("events = %+v, want one pr_opened for backend, number 9", evs)
	}

	for _, c := range *calls {
		if c.name != "git" || len(c.args) == 0 || c.args[0] != "push" {
			continue
		}
		for _, a := range c.args {
			if a == "-f" || a == "--force" || a == "--force-with-lease" {
				t.Fatalf("push argv %v contains a force flag %q", c.args, a)
			}
		}
	}
}

// The template reaches gh byte for byte, and no template means an empty body.
func TestPRBodyIsTheTemplateAndNothingBosunAdds(t *testing.T) {
	// Trailing spaces, a blank first line and no final newline survive only if untouched.
	body := "\n## What   \n\n* Adds email notifications\n\n## Why\n\n* Users asked for it"

	for _, tc := range []struct {
		name     string
		template string
		want     string
	}{
		{"a configured template", body, body},
		{"no template configured", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &config.Config{}
			if tc.template != "" {
				bodyPath := filepath.Join(t.TempDir(), "pr-body.md")
				if err := os.WriteFile(bodyPath, []byte(tc.template), 0o600); err != nil {
					t.Fatal(err)
				}
				cfg.PR.BodyTemplate = bodyPath
			}

			env, f, _, _, stderr := prTaskEnv(t, cfg, []string{"backend"})
			wt := f.Repos[0].Worktree
			calls := useFake(&env, prRunKeys(f, wt, "Email Notifications", tc.want, 1, false, nil,
				"https://github.com/o/r/pull/5"))

			if code := PR(context.Background(), env, []string{f.Slug}); code != ExitOK {
				t.Fatalf("exit = %d, want %d\nstderr: %s", code, ExitOK, stderr)
			}

			gotBody, found := "", false
			for _, c := range *calls {
				if c.name != "gh" || len(c.args) < 2 || c.args[0] != "pr" || c.args[1] != "create" {
					continue
				}
				for i, a := range c.args {
					if a == "--body" && i+1 < len(c.args) {
						gotBody, found = c.args[i+1], true
					}
				}
			}
			if !found {
				t.Fatal("no gh pr create call was recorded")
			}
			if gotBody != tc.want {
				t.Fatalf("body sent to gh pr create = %q, want %q", gotBody, tc.want)
			}
		})
	}
}

// The dry run names only the repos with commits, agreeing with a real run.
func TestPRDryRunNamesOnlyTheReposWithCommits(t *testing.T) {
	env, f, _, stdout, stderr := prTaskEnv(t, &config.Config{PR: config.PR{Labels: []string{"needs-review"}}},
		[]string{"backend", "shared", "app"})

	// Only backend is ahead of base, and it already has a PR open.
	recorded := map[testutil.Key]testutil.Result{}
	for _, r := range f.Repos {
		ahead := 0
		if r.Name == "backend" {
			ahead = 1
		}
		for k, v := range gitAheadKeys(r.Worktree, f.Base, ahead) {
			recorded[k] = v
		}
	}
	recorded[ghListKey(f.Repos[0].Worktree, f.Branch)] = testutil.Result{
		Stdout: `[{"number":482,"url":"https://github.com/x/y/pull/482"}]`,
	}
	calls := useFake(&env, recorded)

	code := PR(context.Background(), env, []string{f.Slug, "--dry-run", "--draft"})
	if code != ExitOK {
		t.Fatalf("exit = %d, want %d\nstderr: %s", code, ExitOK, stderr)
	}
	out := stdout.String()
	if n := strings.Count(out, "would push"); n != 1 {
		t.Errorf("stdout has %d would-push lines, want 1, the one repo with a commit:\n%s", n, out)
	}
	for _, want := range []string{
		`title "Email Notifications"`, "draft true", "labels needs-review",
		"backend: would push 1 commit(s)", "update pull request https://github.com/x/y/pull/482",
		"shared: nothing to push", "app: nothing to push",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("stdout = %q, want substring %q", out, want)
		}
	}
	probes := 0
	for _, c := range *calls {
		argv := strings.Join(append([]string{c.name}, c.args...), " ")
		if strings.Contains(argv, "push") || strings.Contains(argv, "pr create") {
			t.Errorf("dry run wrote: %s", argv)
		}
		if strings.HasPrefix(argv, "gh pr list") {
			probes++
		}
	}
	// The probes fan out, so a repo the report then skips must never be asked about.
	if probes != 1 {
		t.Errorf("gh pr list ran %d times, want 1", probes)
	}
}

// The dry run probes every repo at once.
func TestPRDryRunProbesEveryRepoAtOnce(t *testing.T) {
	names := []string{"backend", "shared", "app", "web", "docs"}
	env, f, _, _, stderr := prTaskEnv(t, nil, names)

	recorded := map[testutil.Key]testutil.Result{}
	for _, r := range f.Repos {
		maps.Copy(recorded, gitAheadKeys(r.Worktree, f.Base, 1))
		recorded[ghListKey(r.Worktree, f.Branch)] = testutil.Result{Stdout: "[]"}
	}
	useFake(&env, recorded)
	underlying := env.GHRunner
	enter, peak := concurrentGate(len(names))
	env.GHRunner = func(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
		if name == "gh" {
			enter()
		}
		return underlying(ctx, dir, name, args...)
	}

	if code := PR(context.Background(), env, []string{f.Slug, "--dry-run"}); code != ExitOK {
		t.Fatalf("exit = %d, want %d\nstderr: %s", code, ExitOK, stderr)
	}
	if got, want := peak(), len(names); got != want {
		t.Errorf("at most %d probes ran at once, want all %d: the dry run's probes were serialized", got, want)
	}
}

// --title overrides the derived title.
func TestPRTitleOverridesTheDerivedOne(t *testing.T) {
	env, f, _, stdout, stderr := prTaskEnv(t, nil, []string{"backend"})
	wt := f.Repos[0].Worktree
	useFake(&env, prRunKeys(f, wt, "Send the digest", "", 2, false, nil, "https://github.com/x/y/pull/7"))

	code := PR(context.Background(), env, []string{f.Slug, "--title", "Send the digest"})
	if code != ExitOK {
		t.Fatalf("exit = %d, want %d\nstderr: %s", code, ExitOK, stderr)
	}
	if !strings.Contains(stdout.String(), "pull/7") {
		t.Errorf("stdout = %q, want the created pull request URL", stdout.String())
	}

	if code := PR(context.Background(), env, []string{f.Slug, "--title", "  "}); code != ExitUsage {
		t.Errorf("blank --title exit = %d, want %d", code, ExitUsage)
	}
}

// A deleted upstream base makes ahead unknown, which must refuse rather than exit 0
// with nothing pushed.
func TestPRRefusesWhenAheadIsUnknown(t *testing.T) {
	env, f, _, stdout, stderr := prTaskEnv(t, nil, []string{"backend"})
	wt := f.Repos[0].Worktree
	useFake(&env, map[testutil.Key]testutil.Result{
		{Dir: wt, Line: "git --no-optional-locks status --porcelain=v1 -z --untracked-files=all --branch"}: {Stdout: "## you/x\x00"},
		{Dir: wt, Line: "git rev-list --count " + f.Base + "..HEAD --"}: {
			Err: &xexec.ExitError{Cmd: "git rev-list", Code: 128,
				Stderr: "fatal: ambiguous argument 'main..HEAD': unknown revision or path not in the working tree."},
		},
	})

	code := PR(context.Background(), env, []string{f.Slug})
	if code != ExitFailure {
		t.Fatalf("exit = %d, want %d\nstdout: %s\nstderr: %s", code, ExitFailure, stdout, stderr)
	}
	if strings.Contains(stdout.String(), "nothing to push") {
		t.Errorf("stdout = %q, want no claim about what is ahead of an unresolvable base", stdout.String())
	}
	if !strings.Contains(stderr.String(), "cannot tell what is ahead of main") {
		t.Errorf("stderr = %q, want the unknown count named", stderr.String())
	}
}

// A dry run only reads, even with a renamed branch, and leaves task.json untouched.
func TestPRDryRunWritesNothingAndReadsNoReflog(t *testing.T) {
	env, f, _, stdout, stderr := prTaskEnv(t, nil, []string{"backend", "shared"})
	const renamed = "you/email-renamed"
	recorded := map[testutil.Key]testutil.Result{}
	for _, r := range f.Repos {
		maps.Copy(recorded, gitWorktreeKeys(r, f.Base, renamed))
		maps.Copy(recorded, gitAheadKeys(r.Worktree, f.Base, 1))
		recorded[ghListKey(r.Worktree, renamed)] = testutil.Result{Stdout: "[]"}
	}
	calls := useFake(&env, recorded)
	taskFile := filepath.Join(env.Paths.Worktrees, f.Slug, task.FileName)
	before, err := os.Stat(taskFile)
	if err != nil {
		t.Fatal(err)
	}

	code := PR(context.Background(), env, []string{f.Slug, "--dry-run"})
	if code != ExitOK {
		t.Fatalf("exit = %d, want %d\nstderr: %s", code, ExitOK, stderr)
	}
	for _, c := range *calls {
		argv := strings.Join(append([]string{c.name}, c.args...), " ")
		if strings.Contains(argv, "push") || strings.Contains(argv, "pr create") || strings.Contains(argv, "reflog") {
			t.Errorf("dry run ran %q, want no push, no pull request opened and no reflog read", argv)
		}
	}
	for _, name := range []string{"backend", "shared"} {
		if !strings.Contains(stdout.String(), name) {
			t.Errorf("stdout = %q, want it to mention %s", stdout.String(), name)
		}
	}
	after, err := os.Stat(taskFile)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(before, after) {
		t.Error("task.json was rewritten by a dry run, want it left untouched")
	}
}

// The dry run reports the renamed branch without reading the reflog; a probe of the
// stale name fails.
func TestPRDryRunPreviewsARenamedBranch(t *testing.T) {
	env, f, _, stdout, stderr := prTaskEnv(t, nil, []string{"backend"})
	const renamed = "you/email-renamed"
	recorded := gitWorktreeKeys(f.Repos[0], f.Base, renamed)
	maps.Copy(recorded, gitAheadKeys(f.Repos[0].Worktree, f.Base, 2))
	recorded[ghListKey(f.Repos[0].Worktree, renamed)] = testutil.Result{Stdout: "[]"}
	useFake(&env, recorded)

	code := PR(context.Background(), env, []string{f.Slug, "--dry-run"})
	if code != ExitOK {
		t.Fatalf("exit = %d, want %d\nstderr: %s", code, ExitOK, stderr)
	}
	for _, want := range []string{"head " + renamed, "backend: would push 2 commit(s) on " + renamed} {
		if !strings.Contains(stdout.String(), want) {
			t.Errorf("stdout = %q, want substring %q", stdout.String(), want)
		}
	}
}

// A bad --repo exits before any sync, git call or write.
func TestPRUnknownRepoFlagExitsUsageBeforeAnySync(t *testing.T) {
	env, f, _, _, stderr := prTaskEnv(t, nil, []string{"backend"})
	calls := useFake(&env, nil)
	taskFile := filepath.Join(env.Paths.Worktrees, f.Slug, task.FileName)
	before, err := os.Stat(taskFile)
	if err != nil {
		t.Fatal(err)
	}

	code := PR(context.Background(), env, []string{f.Slug, "--repo", "nope"})
	if code != ExitUsage {
		t.Fatalf("exit = %d, want %d\nstderr: %s", code, ExitUsage, stderr)
	}
	if len(*calls) != 0 {
		t.Errorf("subprocess calls = %+v, want none before the usage error", *calls)
	}
	after, err := os.Stat(taskFile)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(before, after) {
		t.Error("task.json was rewritten before the usage error, want it untouched")
	}
}

// bosun pr exits 4 with nothing recorded when the task directory is gone.
func TestPRRequiresALiveTaskDirectory(t *testing.T) {
	env, _, _, _, stderr := prTaskEnv(t, nil, []string{"backend"})

	code := PR(context.Background(), env, []string{"nope"})
	if code != ExitNotFound {
		t.Fatalf("exit = %d, want %d\nstderr: %s", code, ExitNotFound, stderr)
	}
	if stderr.Len() == 0 {
		t.Error("stderr is empty, want a message naming the missing task")
	}
}

// A partial failure still finishes the other repos, reports both outcomes failure
// first, and exits non-zero.
func TestPRPartialFailureFinishesOthersAndExitsNonZero(t *testing.T) {
	env, f, eventsPath, stdout, stderr := prTaskEnv(t, nil, []string{"shared", "backend"})

	backend, ok := f.Repo("backend")
	if !ok {
		t.Fatal("fixture missing backend")
	}
	shared, ok := f.Repo("shared")
	if !ok {
		t.Fatal("fixture missing shared")
	}

	recorded := prRunKeys(f, backend.Worktree, "Email Notifications", "", 1, false, nil, "https://github.com/o/r/pull/11")
	for k, v := range gitAheadKeys(shared.Worktree, f.Base, 1) {
		recorded[k] = v
	}
	recorded[ghListKey(shared.Worktree, f.Branch)] = testutil.Result{
		Err: &xexec.ExitError{Code: 1, Stderr: "gh: authentication required"},
	}
	useFake(&env, recorded)

	code := PR(context.Background(), env, []string{f.Slug})
	if code == ExitOK {
		t.Fatalf("exit = %d, want non-zero since shared failed\nstdout: %s\nstderr: %s", code, stdout, stderr)
	}
	if !strings.Contains(stdout.String(), "https://github.com/o/r/pull/11") {
		t.Errorf("stdout = %q, want backend's success reported", stdout.String())
	}
	if !strings.Contains(stderr.String(), "shared") {
		t.Errorf("stderr = %q, want shared's failure named", stderr.String())
	}

	evs := readEventLog(t, eventsPath)
	if len(evs) != 1 || evs[0].Repo != "backend" {
		t.Errorf("events = %+v, want exactly one pr_opened, for backend only", evs)
	}
}

// --repo picks only that repo. The excluded repo is fully recorded, so lost scoping
// shows as an extra repo on stdout.
func TestPRWithRepoFlag(t *testing.T) {
	env, f, _, stdout, stderr := prTaskEnv(t, nil, []string{"backend", "shared"})
	backend, shared := f.Repos[0].Worktree, f.Repos[1].Worktree

	recorded := prRunKeys(f, shared, "Email Notifications", "", 1, false, nil, "https://github.com/o/r/pull/3")
	for k, v := range prRunKeys(f, backend, "Email Notifications", "", 2, false, nil, "https://github.com/o/r/pull/99") {
		recorded[k] = v
	}
	useFake(&env, recorded)

	code := PR(context.Background(), env, []string{f.Slug, "--repo", "shared"})
	if code != ExitOK {
		t.Fatalf("exit = %d, want %d\nstderr: %s", code, ExitOK, stderr)
	}
	out := stdout.String()
	if !strings.Contains(out, "shared") || !strings.Contains(out, "pull/3") {
		t.Errorf("stdout = %q, want the filtered repo's pull request", out)
	}
	if strings.Contains(out, "backend") || strings.Contains(out, "pull/99") {
		t.Errorf("stdout = %q, want backend untouched by --repo shared", out)
	}
}

// --draft reaches gh pr create.
func TestPRDraftFlagReachesCreate(t *testing.T) {
	env, f, _, stdout, stderr := prTaskEnv(t, nil, []string{"backend"})
	wt := f.Repos[0].Worktree
	calls := useFake(&env, prRunKeys(f, wt, "Email Notifications", "", 1, true, nil, "https://github.com/o/r/pull/4"))

	code := PR(context.Background(), env, []string{f.Slug, "--draft"})
	if code != ExitOK {
		t.Fatalf("exit = %d, want %d\nstderr: %s", code, ExitOK, stderr)
	}
	if !strings.Contains(stdout.String(), "https://github.com/o/r/pull/4") {
		t.Errorf("stdout = %q, want the created PR's URL", stdout.String())
	}

	found := false
	for _, c := range *calls {
		if c.name != "gh" || len(c.args) < 2 || c.args[0] != "pr" || c.args[1] != "create" {
			continue
		}
		for _, a := range c.args {
			if a == "--draft" {
				found = true
			}
		}
	}
	if !found {
		t.Error("gh pr create argv did not include --draft")
	}
}

func TestPRUnknownFlagExitsUsage(t *testing.T) {
	env, _, _, stdout, _ := prTaskEnv(t, nil, []string{"backend"})

	code := PR(context.Background(), env, []string{"email-notifications", "--bogus"})
	if code != ExitUsage {
		t.Fatalf("exit = %d, want %d", code, ExitUsage)
	}
	if stdout.Len() != 0 {
		t.Errorf("stdout = %q, want empty", stdout.String())
	}
}

func TestPRWrongArgCountExitsUsage(t *testing.T) {
	env, _, _, _, _ := prTaskEnv(t, nil, []string{"backend"})

	code := PR(context.Background(), env, nil)
	if code != ExitUsage {
		t.Fatalf("exit = %d, want %d", code, ExitUsage)
	}
}

func TestPRRecordsOpenedPR(t *testing.T) {
	env, f, _, _, stderr := prTaskEnv(t, nil, []string{"backend"})
	wt := f.Repos[0].Worktree
	useFake(&env, prRunKeys(f, wt, "Email Notifications", "", 1, false, nil, "https://github.com/o/r/pull/9"))

	if code := PR(context.Background(), env, []string{f.Slug}); code != ExitOK {
		t.Fatalf("exit = %d\nstderr: %s", code, stderr)
	}
	dir := filepath.Join(env.Paths.Worktrees, f.Slug)
	h := task.ReadHistory(dir, f)
	want := task.RecordedPR{
		Repo: "backend", NameWithOwner: "o/r", Number: 9, URL: "https://github.com/o/r/pull/9",
		Title: "Email Notifications", State: gh.StateOpen,
	}
	var got []task.RecordedPR
	for _, b := range h.Branches {
		if b.Name == f.Branch {
			got = b.PRs
		}
	}
	if len(got) != 1 || got[0] != want {
		t.Errorf("recorded PRs = %+v, want [%+v]", got, want)
	}
}

func TestPRKeepsTheRecordedTitleOfAReusedPR(t *testing.T) {
	env, f, _, _, stderr := prTaskEnv(t, nil, []string{"backend"})
	wt := f.Repos[0].Worktree
	dir := filepath.Join(env.Paths.Worktrees, f.Slug)
	url := "https://github.com/o/r/pull/9"
	if _, err := task.UpdateHistory(dir, f, func(h *task.History) bool {
		return h.RecordPR(f.Branch, task.RecordedPR{Repo: "backend", NameWithOwner: "o/r", Number: 9, URL: url, Title: "Real title", State: gh.StateClosed}, time.Now())
	}); err != nil {
		t.Fatal(err)
	}
	recorded := gitAheadKeys(wt, f.Base, 1)
	recorded[ghListKey(wt, f.Branch)] = testutil.Result{Stdout: `[{"number":9,"url":"` + url + `"}]`}
	recorded[gitPushKey(wt, f.Branch)] = testutil.Result{}
	useFake(&env, recorded)

	if code := PR(context.Background(), env, []string{f.Slug}); code != ExitOK {
		t.Fatalf("exit = %d\nstderr: %s", code, stderr)
	}
	for _, b := range task.ReadHistory(dir, f).Branches {
		if b.Name == f.Branch && (len(b.PRs) != 1 || b.PRs[0].Title != "Real title" || b.PRs[0].State != gh.StateOpen) {
			t.Errorf("PRs = %+v, want the title kept and the state refreshed to open", b.PRs)
		}
	}
}
