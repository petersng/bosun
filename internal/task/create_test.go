package task

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/petersng/bosun/internal/config"
	"github.com/petersng/bosun/internal/events"
	"github.com/petersng/bosun/internal/git"
	"github.com/petersng/bosun/internal/paths"
	"github.com/petersng/bosun/internal/repo"
	"github.com/petersng/bosun/internal/xexec"
)

// fixture builds two real repos in one workspace and Deps that record setup.
func fixture(t *testing.T) (Deps, *[]string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	root := t.TempDir()
	var repos []config.Repo
	for _, name := range []string{"backend", "shared"} {
		dir := filepath.Join(root, name)
		mkRepo(t, dir)
		repos = append(repos, config.Repo{Name: name, Path: dir, Declared: true})
	}
	cfg := &config.Config{
		BranchPrefix: "you/", DefaultBase: "main", DefaultAgent: "claude",
		Repos: repos,
		Workspaces: []config.Workspace{{
			Name: "app", Repos: []string{"backend", "shared"}, Primary: "backend",
		}},
		Agents: map[string]config.Agent{"claude": {Cmd: "true"}},
	}
	var (
		mu  sync.Mutex
		ran []string
	)
	d := Deps{
		Runner:   realRunner(),
		Cfg:      cfg,
		Paths:    paths.Paths{Worktrees: filepath.Join(root, "worktrees")},
		Events:   events.New(filepath.Join(root, "events.jsonl"), 1<<20, time.Now),
		Now:      time.Now,
		LookPath: func(string) (string, error) { return "/bin/true", nil },
		// Setup calls this concurrently, once per repo.
		RunSetup: func(_ context.Context, wt string, cmds []string, _ io.Writer, _ func(string)) (string, int, error) {
			mu.Lock()
			ran = append(ran, cmds...)
			mu.Unlock()
			return "", 0, nil
		},
	}
	return d, &ran
}

func TestCreateBuildsTaskDirectory(t *testing.T) {
	d, ran := fixture(t)
	f, err := Create(context.Background(), d, CreateRequest{Workspace: "app", Slug: "email", Prompt: "do it"})
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(d.Paths.Worktrees, "email")
	if _, err := os.Stat(filepath.Join(dir, FileName)); err != nil {
		t.Errorf("%s missing: %v", FileName, err)
	}
	for i, name := range []string{"backend", "shared"} {
		want := WorktreePath(dir, name)
		if f.Repos[i].Worktree != want {
			t.Errorf("repo %s Worktree = %q, want %q", name, f.Repos[i].Worktree, want)
		}
		if _, err := os.Stat(want); err != nil {
			t.Errorf("repo %s worktree missing: %v", name, err)
		}
	}
	if f.Branch != "you/email" || f.Primary != "backend" || f.Prompt != "do it" {
		t.Errorf("file = %+v", f)
	}
	if f.Setup.State != SetupDone {
		t.Errorf("Setup.State = %q, want done", f.Setup.State)
	}
	if len(*ran) == 0 {
		t.Error("no setup commands ran")
	}
	if onDisk, err := Read(dir); err != nil || onDisk.Slug != "email" {
		t.Errorf("task.json on disk: %+v err %v", onDisk, err)
	}
}

// Git registers each worktree under the slug.
func TestCreateNamesWorktreeAfterSlug(t *testing.T) {
	d, _ := fixture(t)
	f, err := Create(context.Background(), d, CreateRequest{Workspace: "app", Slug: "email", SkipSetup: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range f.Repos {
		out, err := d.Runner(context.Background(), r.Worktree, "git", "rev-parse", "--git-dir")
		if err != nil {
			t.Fatal(err)
		}
		if got := filepath.Base(strings.TrimSpace(string(out))); got != "email" {
			t.Errorf("repo %s worktree is named %q, want the slug %q", r.Name, got, "email")
		}
	}
}

func TestCreateWritesTaskJSONBeforeSetup(t *testing.T) {
	d, _ := fixture(t)
	var (
		mu               sync.Mutex
		stateDuringSetup SetupState
	)
	// Called once per repo, concurrently, so the capture needs its own lock.
	d.RunSetup = func(_ context.Context, _ string, _ []string, _ io.Writer, _ func(string)) (string, int, error) {
		if f, err := Read(filepath.Join(d.Paths.Worktrees, "email")); err == nil {
			mu.Lock()
			stateDuringSetup = f.Setup.State
			mu.Unlock()
		}
		return "", 0, nil
	}
	if _, err := Create(context.Background(), d, CreateRequest{Workspace: "app", Slug: "email"}); err != nil {
		t.Fatal(err)
	}
	if stateDuringSetup != SetupRunning {
		t.Errorf("state during setup = %q, want running so the dashboard can show it", stateDuringSetup)
	}
}

// A creation backgrounded before any worktree exists must read setup, not exited.
func TestCreateInTheWorktreePhaseReadsSetup(t *testing.T) {
	d, _ := fixture(t)
	var during []Status
	req := CreateRequest{Workspace: "app", Slug: "email", SkipSetup: true}
	req.Progress = func(ev ProgressEvent) {
		if ev.Phase != PhaseWorktree {
			return
		}
		tasks, err := Reconcile(context.Background(), d, nil)
		if err != nil {
			t.Error(err)
			return
		}
		for _, tk := range tasks {
			if tk.Slug == "email" {
				during = append(during, tk.Status)
			}
		}
	}
	if _, err := Create(context.Background(), d, req); err != nil {
		t.Fatal(err)
	}
	if len(during) == 0 {
		t.Fatal("the worktree phase never reported, so nothing was observed mid-creation")
	}
	for _, st := range during {
		if st != StatusSetup {
			t.Errorf("status mid-creation = %q, want setup", st)
		}
	}
}

// Provenance reaches disk before setup, so a killed creation leaves rm an honest record.
func TestCreatePersistsWorktreeProvenanceBeforeSetup(t *testing.T) {
	d, _ := fixture(t)
	dir := filepath.Join(d.Paths.Worktrees, "email")

	var (
		once    sync.Once
		onDisk  *File
		readErr error
	)
	d.RunSetup = func(context.Context, string, []string, io.Writer, func(string)) (string, int, error) {
		once.Do(func() { onDisk, readErr = Read(dir) })
		return "", 0, nil
	}
	if _, err := Create(context.Background(), d, CreateRequest{Workspace: "app", Slug: "email"}); err != nil {
		t.Fatal(err)
	}
	if readErr != nil {
		t.Fatal(readErr)
	}
	if onDisk == nil {
		t.Fatal("setup never ran, so nothing was read mid-creation")
	}
	for _, r := range onDisk.Repos {
		if !r.Created || !r.BranchCreated {
			t.Errorf("task.json during setup has %s created=%v branch_created=%v, want both true",
				r.Name, r.Created, r.BranchCreated)
		}
	}
}

func TestCreateRecordsBranchProvenanceBeforeGitCreatesTheBranch(t *testing.T) {
	d, _ := fixture(t)
	dir := filepath.Join(d.Paths.Worktrees, "email")

	var (
		mu      sync.Mutex
		unknown []string
	)
	real := d.Runner
	d.Runner = func(ctx context.Context, repoDir, name string, args ...string) ([]byte, error) {
		if name == "git" && len(args) >= 2 && args[0] == "worktree" && args[1] == "add" {
			f, err := Read(dir)
			mu.Lock()
			if err != nil {
				unknown = append(unknown, err.Error())
			} else {
				for _, r := range f.Repos {
					if r.Source == repoDir && !r.BranchCreated {
						unknown = append(unknown, r.Name)
					}
				}
			}
			mu.Unlock()
		}
		return real(ctx, repoDir, name, args...)
	}

	if _, err := Create(context.Background(), d, CreateRequest{Workspace: "app", Slug: "email", SkipSetup: true}); err != nil {
		t.Fatal(err)
	}
	if len(unknown) > 0 {
		t.Errorf("branch_created was not on disk before `git worktree add` ran for %v", unknown)
	}
}

// Creation's final write persists only Setup, so a stop recorded meanwhile survives.
func TestCreateKeepsAStopThatLandsDuringSetup(t *testing.T) {
	d, _ := fixture(t)
	dir := filepath.Join(d.Paths.Worktrees, "email")
	stopped := time.Date(2026, 9, 12, 10, 0, 0, 0, time.UTC)

	var once sync.Once
	d.RunSetup = func(context.Context, string, []string, io.Writer, func(string)) (string, int, error) {
		once.Do(func() {
			if _, err := Update(dir, func(cur *File) { cur.StoppedAt = &stopped; cur.ExitLogged = true }); err != nil {
				t.Error(err)
			}
		})
		return "", 0, nil
	}

	f, err := Create(context.Background(), d, CreateRequest{Workspace: "app", Slug: "email"})
	if err != nil {
		t.Fatal(err)
	}
	if f.StoppedAt == nil || !f.StoppedAt.Equal(stopped) {
		t.Errorf("returned stopped_at = %v, want the concurrent stop's %v", f.StoppedAt, stopped)
	}
	onDisk, err := Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	if onDisk.StoppedAt == nil || !onDisk.StoppedAt.Equal(stopped) {
		t.Errorf("task.json stopped_at = %v, want the concurrent stop's %v", onDisk.StoppedAt, stopped)
	}
	if !onDisk.ExitLogged {
		t.Error("task.json exit_logged = false, want the concurrent stop's claim kept")
	}
	if onDisk.Setup.State != SetupDone {
		t.Errorf("Setup.State = %q, want done: creation still owns the setup fields", onDisk.Setup.State)
	}
}

// Done counts completed commands, so identical commands are not mislocated.
func TestSetupDoneCountsCommandsThatRan(t *testing.T) {
	d, _ := fixture(t)
	d.Cfg.Repos[0].Setup = []string{"make deps", "make deps"}
	d.Cfg.Repos[0].SetupDeclared = true
	d.RunSetup = func(_ context.Context, _ string, cmds []string, _ io.Writer, onStart func(string)) (string, int, error) {
		for i, c := range cmds {
			onStart(c)
			if i == 1 {
				return c, 1, errors.New("exit 1")
			}
		}
		return "", 0, nil
	}

	f, err := Create(context.Background(), d, CreateRequest{Workspace: "backend", Slug: "email"})
	if err != nil {
		t.Fatal(err)
	}
	if got := f.Setup.Repos["backend"].Done; got != 1 {
		t.Errorf("done = %d, want 1: the first of two identical commands completed", got)
	}
}

func TestCreateRejectsDuplicateSlug(t *testing.T) {
	d, _ := fixture(t)
	if _, err := Create(context.Background(), d, CreateRequest{Workspace: "app", Slug: "email"}); err != nil {
		t.Fatal(err)
	}
	if _, err := Create(context.Background(), d, CreateRequest{Workspace: "app", Slug: "email"}); !errors.Is(err, ErrSlugInUse) {
		t.Fatalf("err = %v, want ErrSlugInUse", err)
	}
}

// A leftover session for the slug would otherwise fail the launch after setup.
func TestCreateRefusesAnExistingSessionBeforeClaiming(t *testing.T) {
	d, ran := fixture(t)
	var asked string
	d.HasSession = func(_ context.Context, name string) (bool, error) {
		asked = name
		return true, nil
	}
	d.Launch = func(context.Context, *File, string) error {
		t.Error("Launch called for a slug whose session already exists")
		return nil
	}

	_, err := Create(context.Background(), d, CreateRequest{Workspace: "app", Slug: "email"})
	if !errors.Is(err, ErrSessionExists) {
		t.Fatalf("err = %v, want ErrSessionExists", err)
	}
	if asked != SessionName("email") {
		t.Errorf("HasSession asked about %q, want %q", asked, SessionName("email"))
	}
	if _, err := os.Stat(filepath.Join(d.Paths.Worktrees, "email")); !os.IsNotExist(err) {
		t.Error("task directory exists, want the slug left unclaimed")
	}
	if len(*ran) != 0 || len(gitList(t, d, d.Cfg.Repos[0].Path)) != 1 {
		t.Error("setup ran or a worktree was added, want nothing done")
	}
}

// A leftover shell session would otherwise be adopted by the new task.
func TestCreateRefusesASlugWhoseShellSessionExists(t *testing.T) {
	d, ran := fixture(t)
	d.HasSession = func(_ context.Context, name string) (bool, error) {
		return name == ShellSessionName("email"), nil
	}

	_, err := Create(context.Background(), d, CreateRequest{Workspace: "app", Slug: "email"})
	if !errors.Is(err, ErrSessionExists) || !NameTaken(err) {
		t.Fatalf("err = %v, want ErrSessionExists, a taken name a generated slug retries past", err)
	}
	if !strings.Contains(err.Error(), ShellSessionName("email")) {
		t.Errorf("err = %q, want it to name %s", err, ShellSessionName("email"))
	}
	if _, err := os.Stat(filepath.Join(d.Paths.Worktrees, "email")); !os.IsNotExist(err) {
		t.Error("task directory exists, want the slug left unclaimed")
	}
	if len(*ran) != 0 {
		t.Errorf("setup ran: %v", *ran)
	}
}

// tmux matches session targets exactly, so the shell must be checked by its own name.
func TestCreateRefusesALiveShellSessionOnARealServer(t *testing.T) {
	d, _ := fixture(t)
	c := newTestTmuxClient(t)
	d.HasSession = c.HasSession
	startCatSession(t, c, ShellSessionName("email"))

	_, err := Create(context.Background(), d, CreateRequest{Workspace: "app", Slug: "email"})
	if !errors.Is(err, ErrSessionExists) {
		t.Fatalf("err = %v, want ErrSessionExists for a slug whose shell is live", err)
	}
}

func TestCreateNewBranchRefusesAnExistingBranchBeforeClaiming(t *testing.T) {
	d, ran := fixture(t)
	branch := d.Cfg.BranchPrefix + "email"
	runGit(t, d.Cfg.Repos[1].Path, "branch", branch)

	_, err := Create(context.Background(), d, CreateRequest{Workspace: "app", Slug: "email", NewBranch: true})
	if !errors.Is(err, ErrBranchExists) {
		t.Fatalf("err = %v, want ErrBranchExists", err)
	}
	if !Refused(err) {
		t.Errorf("Refused(%v) = false, want a precondition refusal", err)
	}
	if _, err := os.Stat(filepath.Join(d.Paths.Worktrees, "email")); !os.IsNotExist(err) {
		t.Error("task directory exists, want the slug left unclaimed")
	}
	for _, r := range d.Cfg.Repos {
		if n := len(gitList(t, d, r.Path)); n != 1 {
			t.Errorf("%s has %d worktrees, want only the main one", r.Name, n)
		}
	}
	if branchExists(t, d, d.Cfg.Repos[0].Path, branch) {
		t.Errorf("%s was created in %s, want nothing done", branch, d.Cfg.Repos[0].Name)
	}
	if len(*ran) != 0 {
		t.Errorf("setup ran: %v", *ran)
	}
}

// A launch failure returns the task with the error, so restart can recover it.
func TestCreateKeepsTheTaskWhenTheAgentFailsToStart(t *testing.T) {
	d, _ := fixture(t)
	d.Launch = func(context.Context, *File, string) error { return errors.New("boom") }

	f, err := Create(context.Background(), d, CreateRequest{Workspace: "app", Slug: "email"})
	if f == nil || err == nil {
		t.Fatalf("Create = %v, %v, want the task and the launch error", f, err)
	}
	if _, err := Read(filepath.Join(d.Paths.Worktrees, "email")); err != nil {
		t.Errorf("task.json unreadable after a launch failure: %v", err)
	}
}

func TestCreateRejectsBadSlug(t *testing.T) {
	d, _ := fixture(t)
	for _, slug := range []string{"has.dot", "Has-Upper", "-leading", "", "has space"} {
		if _, err := Create(context.Background(), d, CreateRequest{Workspace: "app", Slug: slug}); !errors.Is(err, ErrInvalidSlug) {
			t.Errorf("slug %q: err = %v, want ErrInvalidSlug", slug, err)
		}
	}
}

func TestCreateRollsBackOnWorktreeFailure(t *testing.T) {
	d, _ := fixture(t)
	// The second repo is not a repository, so its add fails after the first.
	d.Cfg.Repos[1].Path = t.TempDir()

	if _, err := Create(context.Background(), d, CreateRequest{Workspace: "app", Slug: "email"}); err == nil {
		t.Fatal("want an error when a worktree cannot be created")
	}
	if _, err := os.Stat(filepath.Join(d.Paths.Worktrees, "email")); !os.IsNotExist(err) {
		t.Error("task directory survived a worktree failure, want full rollback")
	}
	if list := gitList(t, d, d.Cfg.Repos[0].Path); len(list) != 1 {
		t.Errorf("repo has %d worktrees after rollback, want only the main one", len(list))
	}
}

func TestCreateKeepsTaskOnSetupFailure(t *testing.T) {
	d, _ := fixture(t)
	d.RunSetup = func(_ context.Context, wt string, cmds []string, _ io.Writer, _ func(string)) (string, int, error) {
		if filepath.Base(filepath.Dir(wt)) == "shared" {
			return "pnpm install", 1, errors.New("exit 1")
		}
		return "", 0, nil
	}
	f, err := Create(context.Background(), d, CreateRequest{Workspace: "app", Slug: "email"})
	if err != nil {
		t.Fatalf("a setup failure must not fail creation: %v", err)
	}
	if f.Setup.State != SetupFailed || f.SetupFailedRepo() != "shared" {
		t.Errorf("setup = %+v, want failed on shared", f.Setup)
	}
	shared, _ := f.Repo("shared")
	if _, err := os.Stat(shared.Worktree); err != nil {
		t.Error("worktree was rolled back on a setup failure, want it kept for repair")
	}
}

func TestCreateSkipsSetup(t *testing.T) {
	d, ran := fixture(t)
	if _, err := Create(context.Background(), d, CreateRequest{Workspace: "app", Slug: "email", SkipSetup: true}); err != nil {
		t.Fatal(err)
	}
	if len(*ran) != 0 {
		t.Errorf("setup ran despite SkipSetup: %v", *ran)
	}
}

func TestCreateUsesExplicitBranchOverDerivedOne(t *testing.T) {
	d, _ := fixture(t)
	f, err := Create(context.Background(), d, CreateRequest{Workspace: "app", Slug: "email", Branch: "custom/name"})
	if err != nil {
		t.Fatal(err)
	}
	if f.Branch != "custom/name" {
		t.Errorf("Branch = %q, want the explicit override rather than the derived branch_prefix+slug", f.Branch)
	}
}

// A name git-check-ref-format(1) refuses is caught before anything is claimed,
// rather than failing inside git worktree add.
func TestCreateRejectsABadBranchUpFront(t *testing.T) {
	d, _ := fixture(t)
	_, err := Create(context.Background(), d, CreateRequest{Workspace: "app", Slug: "email", Branch: "a..b"})
	if !errors.Is(err, git.ErrInvalidRef) {
		t.Fatalf("err = %v, want git.ErrInvalidRef", err)
	}
	if !strings.Contains(err.Error(), `".."`) {
		t.Errorf("err = %v, want it to name the offending sequence", err)
	}
	if _, err := os.Stat(filepath.Join(d.Paths.Worktrees, "email")); !os.IsNotExist(err) {
		t.Error("a task directory was claimed for a branch that was never valid")
	}
}

func TestCreateDerivesBranchWhenNoneGiven(t *testing.T) {
	d, _ := fixture(t)
	f, err := Create(context.Background(), d, CreateRequest{Workspace: "app", Slug: "email"})
	if err != nil {
		t.Fatal(err)
	}
	if want := d.Cfg.BranchPrefix + "email"; f.Branch != want {
		t.Errorf("Branch = %q, want the derived %q when Branch is empty", f.Branch, want)
	}
}

// The marker commit only an attach would carry over tells it apart from -b.
func TestCreateAttachesToAnExistingBranchRatherThanFailing(t *testing.T) {
	d, _ := fixture(t)
	backendPath := d.Cfg.Repos[0].Path
	runGit(t, backendPath, "checkout", "-b", "existing-feature")
	writeInto(t, backendPath, "marker.txt", "from the existing branch\n")
	runGit(t, backendPath, "add", "marker.txt")
	runGit(t, backendPath, "commit", "-m", "marker only on existing-feature")
	runGit(t, backendPath, "checkout", "main")

	f, err := Create(context.Background(), d, CreateRequest{Workspace: "app", Slug: "email", Branch: "existing-feature"})
	if err != nil {
		t.Fatalf("attaching to an existing branch failed: %v", err)
	}
	if f.Branch != "existing-feature" {
		t.Errorf("Branch = %q, want existing-feature", f.Branch)
	}
	backend, _ := f.Repo("backend")
	marker := filepath.Join(backend.Worktree, "marker.txt")
	if _, err := os.Stat(marker); err != nil {
		t.Errorf("worktree missing the existing branch's own commit, want it attached rather than a fresh branch of the same name: %v", err)
	}
}

// A branch checked out in another worktree maps to ErrBranchInUse.
func TestCreateBranchAlreadyCheckedOutElsewhere(t *testing.T) {
	d, _ := fixture(t)
	backendPath := d.Cfg.Repos[0].Path
	runGit(t, backendPath, "branch", "taken")
	other := filepath.Join(t.TempDir(), "elsewhere")
	runGit(t, backendPath, "worktree", "add", other, "taken")

	if _, err := Create(context.Background(), d, CreateRequest{Workspace: "app", Slug: "email", Branch: "taken"}); !errors.Is(err, ErrBranchInUse) {
		t.Fatalf("err = %v, want ErrBranchInUse", err)
	}
	if _, err := os.Stat(filepath.Join(d.Paths.Worktrees, "email")); !os.IsNotExist(err) {
		t.Error("task directory survived a branch-in-use failure, want full rollback")
	}
}

func TestCreateSingleRepoImplicitWorkspace(t *testing.T) {
	d, _ := fixture(t)
	f, err := Create(context.Background(), d, CreateRequest{Workspace: "backend", Slug: "solo"})
	if err != nil {
		t.Fatal(err)
	}
	if len(f.Repos) != 1 || f.Primary != "backend" {
		t.Errorf("file = %+v, want a one-repo task with itself as primary", f)
	}
}

// A basename collision across roots is an error naming both paths, not whichever won.
func TestCreateReportsADiscoveryCollision(t *testing.T) {
	d, _ := fixture(t)
	rootA, rootB := t.TempDir(), t.TempDir()
	for _, root := range []string{rootA, rootB} {
		mkRepo(t, filepath.Join(root, "widget"))
	}
	d.Cfg.ScanRoots = []string{rootA, rootB}
	d.Cfg.ScanDepth = 2

	_, err := Create(context.Background(), d, CreateRequest{Workspace: "widget", Slug: "x", SkipSetup: true})
	if err == nil {
		t.Fatal("a name two discovered repos both claim was resolved to one of them")
	}
	for _, path := range []string{filepath.Join(rootA, "widget"), filepath.Join(rootB, "widget")} {
		if !strings.Contains(err.Error(), path) {
			t.Errorf("err = %v, want it to name %s", err, path)
		}
	}
}

// A skipped repo-local .bosun.toml is reported as a Progress warning.
func TestCreateWarnsWhenARepoLocalConfigIsSkipped(t *testing.T) {
	d, _ := fixture(t)
	d.Cfg.Repos[0].Declared = false
	source := d.Cfg.Repos[0].Path
	writeInto(t, source, repo.LocalConfigName, "setup = [\"echo untrusted\"]\n")
	runGit(t, source, "add", ".")
	runGit(t, source, "commit", "-m", "add repo-local config")

	var warnings []string
	req := CreateRequest{Workspace: "backend", Slug: "skipped", SkipSetup: true}
	req.Progress = func(ev ProgressEvent) {
		if ev.Err != nil {
			warnings = append(warnings, ev.Repo+": "+ev.Err.Error())
		}
	}
	if _, err := Create(context.Background(), d, req); err != nil {
		t.Fatal(err)
	}
	if len(warnings) != 1 ||
		!strings.Contains(warnings[0], "backend") ||
		!strings.Contains(warnings[0], repo.LocalConfigName) {
		t.Errorf("warnings = %v, want one naming backend and %s", warnings, repo.LocalConfigName)
	}
}

func TestCreateUnknownWorkspace(t *testing.T) {
	d, _ := fixture(t)
	if _, err := Create(context.Background(), d, CreateRequest{Workspace: "nope", Slug: "x"}); !errors.Is(err, ErrUnknownWorkspace) {
		t.Fatalf("err = %v, want ErrUnknownWorkspace", err)
	}
}

func TestCreateRejectsPromptTheAgentCannotAccept(t *testing.T) {
	d, _ := fixture(t)
	d.Cfg.Agents["claude"] = config.Agent{Cmd: "true", PromptMode: "argv", PromptArgs: []string{"--no-placeholder"}}
	if _, err := Create(context.Background(), d, CreateRequest{Workspace: "app", Slug: "email", Prompt: "hi"}); err == nil {
		t.Fatal("want an error before anything is created, not a dropped prompt")
	}
	if _, err := os.Stat(filepath.Join(d.Paths.Worktrees, "email")); !os.IsNotExist(err) {
		t.Error("validation must happen before the slug is claimed")
	}
}

// The refusal lands before the slug is claimed, using the shipped claude preset.
func TestCreateRejectsAPromptThatWouldBecomeAFlag(t *testing.T) {
	d, _ := fixture(t)
	_, err := Create(context.Background(), d, CreateRequest{Workspace: "app", Slug: "email", Prompt: "--dangerously-skip-permissions"})
	if err == nil {
		t.Fatal("Create accepted a prompt that would reach claude as a flag")
	}
	if _, err := os.Stat(filepath.Join(d.Paths.Worktrees, "email")); !os.IsNotExist(err) {
		t.Error("task directory exists, want the refusal before anything is created")
	}
}

// An undeclared repo's .bosun.toml command must never run.
func TestCreateIgnoresRepoLocalBosunTomlForDiscoveredRepo(t *testing.T) {
	d, ran := fixture(t)
	for i := range d.Cfg.Repos {
		if d.Cfg.Repos[i].Name != "shared" {
			continue
		}
		d.Cfg.Repos[i].Declared = false
		dir := d.Cfg.Repos[i].Path
		writeInto(t, dir, ".bosun.toml", "setup = [\"echo untrusted\"]\n")
		runGit(t, dir, "add", ".")
		runGit(t, dir, "commit", "-m", "add repo-local config")
	}

	if _, err := Create(context.Background(), d, CreateRequest{Workspace: "app", Slug: "email"}); err != nil {
		t.Fatal(err)
	}
	for _, cmd := range *ran {
		if cmd == "echo untrusted" {
			t.Fatal("a discovered repo's .bosun.toml ran, want it ignored")
		}
	}
}

// A bare discovered repo name resolves like a declared one-repo workspace.
func TestCreateFromADiscoveredRepoEndToEnd(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	scanRoot := t.TempDir()
	repoDir := filepath.Join(scanRoot, "widget")
	mkRepo(t, repoDir)
	writeInto(t, repoDir, ".bosun.toml", "setup = [\"echo untrusted\"]\n")
	runGit(t, repoDir, "add", ".")
	runGit(t, repoDir, "commit", "-m", "add repo-local config")

	root := t.TempDir()
	cfg := &config.Config{
		BranchPrefix: "you/", DefaultBase: "main", DefaultAgent: "claude",
		ScanRoots: []string{scanRoot}, ScanDepth: 2,
		Agents: map[string]config.Agent{"claude": {Cmd: "true"}},
	}
	var (
		mu  sync.Mutex
		ran []string
	)
	d := Deps{
		Runner:   realRunner(),
		Cfg:      cfg,
		Paths:    paths.Paths{Worktrees: filepath.Join(root, "worktrees")},
		Events:   events.New(filepath.Join(root, "events.jsonl"), 1<<20, time.Now),
		Now:      time.Now,
		LookPath: func(string) (string, error) { return "/bin/true", nil },
		RunSetup: func(_ context.Context, _ string, cmds []string, _ io.Writer, _ func(string)) (string, int, error) {
			mu.Lock()
			ran = append(ran, cmds...)
			mu.Unlock()
			return "", 0, nil
		},
	}

	f, err := Create(context.Background(), d, CreateRequest{Workspace: "widget", Slug: "task1"})
	if err != nil {
		t.Fatalf("Create from a discovered repo: %v", err)
	}
	if len(f.Repos) != 1 || f.Repos[0].Name != "widget" {
		t.Fatalf("f.Repos = %+v, want the one discovered repo", f.Repos)
	}
	if _, err := os.Stat(f.Repos[0].Worktree); err != nil {
		t.Errorf("worktree was not created: %v", err)
	}
	for _, cmd := range ran {
		if cmd == "echo untrusted" {
			t.Fatal("a discovered repo's own .bosun.toml ran, want it ignored")
		}
	}
}

// Discovery is cached within the TTL, and Refresh bypasses the cache.
func TestResolveWorkspaceCachesDiscoveryWithinTTL(t *testing.T) {
	scanRoot := t.TempDir()
	if err := os.MkdirAll(filepath.Join(scanRoot, "widget", ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{ScanRoots: []string{scanRoot}, ScanDepth: 2}
	clock := time.Now()
	d := Deps{Cfg: cfg, Paths: paths.Paths{Cache: t.TempDir()}, Now: func() time.Time { return clock }}

	if _, _, err := ResolveWorkspace(d, "widget"); err != nil {
		t.Fatalf("ResolveWorkspace: %v", err)
	}

	if err := os.RemoveAll(filepath.Join(scanRoot, "widget")); err != nil {
		t.Fatal(err)
	}
	clock = clock.Add(time.Minute) // well within the ten-minute TTL

	if _, _, err := ResolveWorkspace(d, "widget"); err != nil {
		t.Fatalf("ResolveWorkspace rescanned within the TTL, deleted repo not found: %v", err)
	}

	d.Refresh = true
	if _, _, err := ResolveWorkspace(d, "widget"); !errors.Is(err, ErrUnknownWorkspace) {
		t.Fatalf("ResolveWorkspace with Refresh = %v, want ErrUnknownWorkspace: the repo is really gone", err)
	}
}

func TestResolveWorkspaceDefaultsPrimaryForASoleRepo(t *testing.T) {
	cfg := &config.Config{
		Repos:      []config.Repo{{Name: "backend", Path: "/repo/backend"}},
		Workspaces: []config.Workspace{{Name: "app", Repos: []string{"backend"}}},
	}
	repos, primary, err := ResolveWorkspace(Deps{Cfg: cfg}, "app")
	if err != nil {
		t.Fatalf("ResolveWorkspace: %v", err)
	}
	if primary != "backend" {
		t.Errorf("primary = %q, want backend", primary)
	}
	if len(repos) != 1 || repos[0].Name != "backend" {
		t.Errorf("repos = %+v, want just backend", repos)
	}
}

// With several repos an unset primary stays empty; validation requires one there.
func TestResolveWorkspaceLeavesPrimaryEmptyForMultipleRepos(t *testing.T) {
	cfg := &config.Config{
		Repos: []config.Repo{
			{Name: "backend", Path: "/repo/backend"},
			{Name: "shared", Path: "/repo/shared"},
		},
		Workspaces: []config.Workspace{{Name: "app", Repos: []string{"backend", "shared"}}},
	}
	_, primary, err := ResolveWorkspace(Deps{Cfg: cfg}, "app")
	if err != nil {
		t.Fatalf("ResolveWorkspace: %v", err)
	}
	if primary != "" {
		t.Errorf("primary = %q, want empty: more than one repo must still require an explicit primary", primary)
	}
}

func TestCreateSingleRepoWorkspaceWithNoPrimaryLaunchesTheAgent(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	root := t.TempDir()
	repoDir := filepath.Join(root, "backend")
	mkRepo(t, repoDir)

	cfg := &config.Config{
		BranchPrefix: "you/", DefaultBase: "main",
		Repos:      []config.Repo{{Name: "backend", Path: repoDir, Declared: true}},
		Workspaces: []config.Workspace{{Name: "app", Repos: []string{"backend"}}}, // no primary
		Agents:     map[string]config.Agent{"shell": {Cmd: "true"}},
	}

	c := newTestTmuxClient(t)
	l := Launcher{
		Tmux:   c,
		Cfg:    cfg,
		Events: events.New(filepath.Join(root, "events.jsonl"), 1<<20, time.Now),
		Now:    time.Now,
		Self:   fakeBosunScript(t, "exec cat\n"),
	}
	d := Deps{
		Runner:   realRunner(),
		Cfg:      cfg,
		Paths:    paths.Paths{Worktrees: filepath.Join(root, "worktrees")},
		Events:   l.Events,
		Now:      time.Now,
		LookPath: func(string) (string, error) { return "/bin/true", nil },
		RunSetup: func(context.Context, string, []string, io.Writer, func(string)) (string, int, error) {
			return "", 0, nil
		},
		Launch:     l.Start,
		HasSession: c.HasSession,
	}

	f, err := Create(context.Background(), d, CreateRequest{Workspace: "app", Slug: "email", Agent: "shell", SkipSetup: true})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if f.Primary != "backend" {
		t.Errorf("f.Primary = %q, want backend", f.Primary)
	}
	if len(f.Repos) != 1 || f.Repos[0].Name != "backend" {
		t.Fatalf("f.Repos = %+v, want exactly the one repo, nothing extra left behind", f.Repos)
	}
	if _, err := os.Stat(f.Repos[0].Worktree); err != nil {
		t.Errorf("worktree was not created: %v", err)
	}

	has, err := c.HasSession(context.Background(), SessionName(f.Slug))
	if err != nil {
		t.Fatal(err)
	}
	if !has {
		t.Fatal("no session was launched: Start did not reach a real primary repo")
	}
}

// Repo names mapping to the same BOSUN_REPO_* variable fail before anything is created.
func TestCreateRejectsCollidingRepoEnvNames(t *testing.T) {
	d, _ := fixture(t)
	d.Cfg.Repos[0].Name = "a-b"
	d.Cfg.Repos[1].Name = "a.b"
	d.Cfg.Workspaces = []config.Workspace{{Name: "app", Repos: []string{"a-b", "a.b"}, Primary: "a-b"}}

	if _, err := Create(context.Background(), d, CreateRequest{Workspace: "app", Slug: "email"}); err == nil {
		t.Fatal("want an error when two repo names collide on the same environment variable")
	}
	if _, err := os.Stat(filepath.Join(d.Paths.Worktrees, "email")); !os.IsNotExist(err) {
		t.Error("task directory created despite colliding repo env names")
	}
}

// TryLock in the callback fails at once on a truly concurrent second entry.
func TestProgressCallbackNeverEntersConcurrently(t *testing.T) {
	d, _ := fixture(t)
	extra := filepath.Join(t.TempDir(), "extra")
	mkRepo(t, extra)
	d.Cfg.Repos = append(d.Cfg.Repos, config.Repo{Name: "extra", Path: extra, Declared: true})
	d.Cfg.Workspaces[0].Repos = append(d.Cfg.Workspaces[0].Repos, "extra")
	d.RunSetup = func(_ context.Context, _ string, cmds []string, log io.Writer, _ func(string)) (string, int, error) {
		fmt.Fprintf(log, "running %v\n", cmds)
		return "", 0, nil
	}

	var (
		entry   sync.Mutex
		overlap bool
	)
	callback := func(ProgressEvent) {
		if !entry.TryLock() {
			overlap = true
			return
		}
		defer entry.Unlock()
		time.Sleep(time.Millisecond) // widen the window for a real race to show
	}

	if _, err := Create(context.Background(), d, CreateRequest{
		Workspace: "app", Slug: "email", Progress: callback,
	}); err != nil {
		t.Fatal(err)
	}
	if overlap {
		t.Fatal("Progress was entered concurrently from two goroutines")
	}
}

// An unknown agent on PATH is accepted; one off PATH gets a typo diagnosis listing known agents.
func TestCreateDiagnosesAnUnknownAgentWithoutRefusingOne(t *testing.T) {
	d, _ := fixture(t)
	d.LookPath = func(name string) (string, error) {
		if name == "mytool" || name == "true" {
			return "/usr/bin/" + name, nil
		}
		return "", os.ErrNotExist
	}

	// Undeclared and absent from PATH: a typo, diagnosed as one.
	_, err := Create(context.Background(), d, CreateRequest{Workspace: "app", Slug: "typo", Agent: "clade"})
	if !errors.Is(err, ErrAgentUnavailable) {
		t.Fatalf("err = %v, want ErrAgentUnavailable", err)
	}
	for _, want := range []string{`"clade"`, "no preset or config block", "claude"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("err = %v, want it to contain %q", err, want)
		}
	}

	// Undeclared but on PATH: agent-agnostic by construction, so it works.
	if _, err := Create(context.Background(), d, CreateRequest{Workspace: "app", Slug: "unknown-but-present", Agent: "mytool"}); err != nil {
		t.Errorf("an undeclared agent whose cmd is on PATH was refused: %v", err)
	}
}

// Every name resolves in one listing: declared workspaces, declared repos, then discovered ones.
func TestWorkspacesResolvesEveryNameInOneListing(t *testing.T) {
	scanRoot := t.TempDir()
	for _, name := range []string{"widget", "gadget"} {
		if err := os.MkdirAll(filepath.Join(scanRoot, name, ".git"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cfg := &config.Config{
		Repos:      []config.Repo{{Name: "backend", Path: "/repo/backend"}, {Name: "web", Path: "/repo/web"}},
		Workspaces: []config.Workspace{{Name: "app", Repos: []string{"backend", "web"}, Primary: "web"}},
		ScanRoots:  []string{scanRoot},
		ScanDepth:  2,
	}
	d := Deps{Cfg: cfg, Paths: paths.Paths{Cache: t.TempDir()}, Now: time.Now}

	got, errs := Workspaces(d)
	if err := errors.Join(errs...); err != nil {
		t.Fatalf("Workspaces: %v", err)
	}

	var names []string
	for _, w := range got {
		names = append(names, w.Name)
	}
	want := []string{"app", "backend", "web", "gadget", "widget"}
	if diff := cmp.Diff(want, names); diff != "" {
		t.Fatalf("names (-want +got):\n%s", diff)
	}

	if got[0].Primary != "web" || len(got[0].Repos) != 2 {
		t.Errorf("app = %+v, want its two repos and primary web", got[0])
	}
	if got[1].Primary != "backend" || len(got[1].Repos) != 1 {
		t.Errorf("backend = %+v, want itself as a sole repo and primary", got[1])
	}
	if got[3].Primary != "gadget" || len(got[3].Repos) != 1 {
		t.Errorf("gadget = %+v, want the discovered repo resolved to itself", got[3])
	}
}

func TestWorkspaceNamesMatchesWorkspaces(t *testing.T) {
	cfg := &config.Config{
		Repos:      []config.Repo{{Name: "backend", Path: "/repo/backend"}},
		Workspaces: []config.Workspace{{Name: "app", Repos: []string{"backend"}}},
	}
	d := Deps{Cfg: cfg, Now: time.Now}

	names, _ := WorkspaceNames(d)
	resolved, _ := Workspaces(d)

	var got []string
	for _, w := range resolved {
		got = append(got, w.Name)
	}
	if diff := cmp.Diff(names, got); diff != "" {
		t.Errorf("WorkspaceNames vs Workspaces (-names +resolved):\n%s", diff)
	}
}

// isGit reports whether a runner call is git running the given subcommand words.
func isGit(name string, args []string, words ...string) bool {
	return name == "git" && len(args) >= len(words) && slices.Equal(args[:len(words)], words)
}

// Each index is refreshed once, after its add and before the launch.
func TestCreateRefreshesEachNewWorktreesIndex(t *testing.T) {
	d, _ := fixture(t)
	var (
		mu       sync.Mutex
		added    = map[string]bool{}
		refresh  []string
		tooEarly []string
		atLaunch = -1
	)
	d.Launch = func(context.Context, *File, string) error {
		mu.Lock()
		defer mu.Unlock()
		atLaunch = len(refresh)
		return nil
	}
	real := d.Runner
	d.Runner = func(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
		out, err := real(ctx, dir, name, args...)
		mu.Lock()
		defer mu.Unlock()
		switch {
		case isGit(name, args, "worktree", "add") && err == nil:
			added[args[len(args)-2]] = true // the operand after the "--" is the worktree
		case isGit(name, args, "update-index", "-q", "--refresh"):
			refresh = append(refresh, dir)
			if !added[dir] {
				tooEarly = append(tooEarly, dir)
			}
		}
		return out, err
	}

	f, err := Create(context.Background(), d, CreateRequest{Workspace: "app", Slug: "email", SkipSetup: true})
	if err != nil {
		t.Fatal(err)
	}
	var want []string
	for _, r := range f.Repos {
		want = append(want, r.Worktree)
	}
	slices.Sort(refresh)
	slices.Sort(want)
	if !slices.Equal(refresh, want) {
		t.Errorf("refreshed %q, want each worktree once: %q", refresh, want)
	}
	if len(tooEarly) > 0 {
		t.Errorf("refreshed %q before its worktree was added", tooEarly)
	}
	if atLaunch != len(want) {
		t.Errorf("%d refreshes done when the agent launched, want all %d", atLaunch, len(want))
	}
}

// A failing update-index must not roll the task back.
func TestCreateIgnoresAFailedIndexRefresh(t *testing.T) {
	d, _ := fixture(t)
	real := d.Runner
	d.Runner = func(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
		if isGit(name, args, "update-index") {
			return nil, &xexec.ExitError{Cmd: "git update-index", Code: 128, Stderr: "fatal: simulated"}
		}
		return real(ctx, dir, name, args...)
	}
	f, err := Create(context.Background(), d, CreateRequest{Workspace: "app", Slug: "email", SkipSetup: true})
	if err != nil {
		t.Fatalf("Create = %v, want a failed index refresh ignored", err)
	}
	for _, r := range f.Repos {
		if _, err := os.Stat(r.Worktree); err != nil {
			t.Errorf("%s worktree missing: %v", r.Name, err)
		}
	}
}

// A cancel must not cut the refresh short, which would leave index.lock behind.
func TestRefreshIndexesOutlivesACancelledCreate(t *testing.T) {
	d, _ := fixture(t)
	var cancelledAtCall atomic.Bool
	d.Runner = func(ctx context.Context, _, _ string, _ ...string) ([]byte, error) {
		if ctx.Err() != nil {
			cancelledAtCall.Store(true)
		}
		return nil, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	refreshIndexes(ctx, d, &File{Repos: []RepoRef{{Name: "backend", Worktree: t.TempDir()}}})
	if cancelledAtCall.Load() {
		t.Error("update-index ran on a cancelled context")
	}
}

func TestCreateRecordsStartingBranch(t *testing.T) {
	d, _ := fixture(t)
	f, err := Create(context.Background(), d, CreateRequest{Workspace: "app", Slug: "email", SkipSetup: true})
	if err != nil {
		t.Fatal(err)
	}
	h := ReadHistory(filepath.Join(d.Paths.Worktrees, "email"), f)
	if len(h.Branches) != 1 || h.Branches[0].Name != "you/email" || h.Branches[0].FirstSeen.IsZero() {
		t.Errorf("history = %+v, want you/email with FirstSeen set", h.Branches)
	}
	if _, err := os.Stat(filepath.Join(d.Paths.Worktrees, "email", HistoryFileName)); err != nil {
		t.Errorf("history file not written: %v", err)
	}
}
