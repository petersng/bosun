package task

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/petersng/bosun/internal/xexec"
)

// A command cut short by the runner is recorded with exit -1.
func TestShellRecordsATimedOutCommandWithNoExitStatus(t *testing.T) {
	const cmd = "sleep 0.2"
	const limit = 20 * time.Millisecond

	capped := Shell(xexec.NewStreamTimed(1, limit))
	failed, exit, err := capped(context.Background(), t.TempDir(), []string{cmd}, io.Discard, nil)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("capped setup err = %v, want the %s cap to cut %q short", err, limit, cmd)
	}
	if failed != cmd || exit != -1 {
		t.Errorf("capped setup recorded %q exit %d, want %q exit -1", failed, exit, cmd)
	}
}

// An expired cap is recorded as a failed command.
func TestSetupTimeoutFailureIsRecordedLikeAnyFailure(t *testing.T) {
	d, _ := fixture(t)
	f, err := Create(context.Background(), d, CreateRequest{Workspace: "backend", Slug: "email", SkipSetup: true})
	if err != nil {
		t.Fatal(err)
	}
	// Only the cap can end this command.
	writeInto(t, f.Repos[0].Worktree, ".bosun.toml", "setup = [\"sleep 30\"]\n")
	d.RunSetup = Shell(xexec.NewStreamTimed(1, 20*time.Millisecond))

	start := time.Now()
	got, err := RerunSetup(context.Background(), d, f.Slug, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("setup took %s, want the cap to have bounded a 30s command", elapsed)
	}

	rs := got.Setup.Repos["backend"]
	if got.Setup.State != SetupFailed || rs.State != SetupFailed {
		t.Errorf("setup = %+v, want failed: the command never finished", got.Setup)
	}
	if rs.FailedCmd != "sleep 30" || rs.Exit != -1 {
		t.Errorf("recorded %q exit %d, want \"sleep 30\" exit -1", rs.FailedCmd, rs.Exit)
	}
	log, err := os.ReadFile(SetupLogPath(filepath.Join(d.Paths.Worktrees, f.Slug), "backend"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(log), "$ sleep 30") {
		t.Errorf("setup log = %q, want the command that was cut off named", log)
	}
}

// The named repo reruns in its own worktree.
func TestRerunSetupRerunsOnlyNamedRepo(t *testing.T) {
	d, _ := fixture(t)
	f, err := Create(context.Background(), d, CreateRequest{Workspace: "app", Slug: "email", SkipSetup: true})
	if err != nil {
		t.Fatal(err)
	}
	backend, _ := f.Repo("backend")
	shared, _ := f.Repo("shared")

	var mu sync.Mutex
	ranIn := map[string]bool{}
	d.RunSetup = func(_ context.Context, wt string, _ []string, _ io.Writer, _ func(string)) (string, int, error) {
		mu.Lock()
		ranIn[wt] = true
		mu.Unlock()
		return "", 0, nil
	}

	got, err := RerunSetup(context.Background(), d, "email", "shared", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !ranIn[shared.Worktree] {
		t.Errorf("shared's own worktree never ran setup: %v", ranIn)
	}
	if ranIn[backend.Worktree] {
		t.Errorf("backend ran too, want only the named repo: %v", ranIn)
	}
	if got.Setup.Repos["shared"].State != SetupDone {
		t.Errorf("shared state = %+v, want done", got.Setup.Repos["shared"])
	}
	if _, ok := got.Setup.Repos["backend"]; ok {
		t.Errorf("backend was touched by a shared-only rerun: %+v", got.Setup.Repos["backend"])
	}
}

// Another repo's failure keeps the state failed.
func TestRerunSetupSubsetLeavesOtherRepoFailureAggregated(t *testing.T) {
	d, _ := fixture(t)
	f, err := Create(context.Background(), d, CreateRequest{Workspace: "app", Slug: "email", SkipSetup: true})
	if err != nil {
		t.Fatal(err)
	}

	d.RunSetup = func(_ context.Context, wt string, _ []string, _ io.Writer, _ func(string)) (string, int, error) {
		if filepath.Base(filepath.Dir(wt)) == "shared" {
			return "pnpm install", 1, errors.New("exit 1")
		}
		return "", 0, nil
	}
	got, err := RerunSetup(context.Background(), d, f.Slug, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if got.Setup.State != SetupFailed || got.SetupFailedRepo() != "shared" {
		t.Fatalf("setup = %+v, want failed on shared before the subset rerun", got.Setup)
	}

	d.RunSetup = func(context.Context, string, []string, io.Writer, func(string)) (string, int, error) {
		return "", 0, nil // backend always succeeds
	}
	got, err = RerunSetup(context.Background(), d, f.Slug, "backend", nil)
	if err != nil {
		t.Fatal(err)
	}
	if got.Setup.Repos["backend"].State != SetupDone {
		t.Errorf("backend state = %+v, want done", got.Setup.Repos["backend"])
	}
	if got.Setup.State != SetupFailed {
		t.Errorf("Setup.State = %q, want still failed: shared was never rerun", got.Setup.State)
	}
}

// A broken .bosun.toml fails rather than running nothing.
func TestRerunSetupFailsOnAMalformedRepoConfig(t *testing.T) {
	d, _ := fixture(t)
	f, err := Create(context.Background(), d, CreateRequest{Workspace: "backend", Slug: "email", SkipSetup: true})
	if err != nil {
		t.Fatal(err)
	}
	writeInto(t, f.Repos[0].Worktree, ".bosun.toml", "setup = [\n")

	var ran int
	d.RunSetup = func(context.Context, string, []string, io.Writer, func(string)) (string, int, error) {
		ran++
		return "", 0, nil
	}
	var reasons []string
	got, err := RerunSetup(context.Background(), d, "email", "", func(ev ProgressEvent) {
		if ev.Err != nil {
			reasons = append(reasons, ev.Err.Error())
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.Setup.State != SetupFailed || got.SetupFailedRepo() != "backend" {
		t.Errorf("setup = %+v, want failed on backend rather than a silent no-op", got.Setup)
	}
	if ran != 0 {
		t.Errorf("setup commands ran %d times for a repo whose config could not be read", ran)
	}
	if !slices.ContainsFunc(reasons, func(r string) bool { return strings.Contains(r, ".bosun.toml") }) {
		t.Errorf("progress errors = %v, want the unreadable .bosun.toml named", reasons)
	}
}

func TestRerunSetupUnknownRepoNamesTaskRepos(t *testing.T) {
	d, _ := fixture(t)
	f, err := Create(context.Background(), d, CreateRequest{Workspace: "app", Slug: "email", SkipSetup: true})
	if err != nil {
		t.Fatal(err)
	}

	_, err = RerunSetup(context.Background(), d, f.Slug, "nope", nil)
	if !errors.Is(err, ErrUnknownRepo) {
		t.Fatalf("err = %v, want ErrUnknownRepo", err)
	}
	if !strings.Contains(err.Error(), "backend") || !strings.Contains(err.Error(), "shared") {
		t.Errorf("err = %v, want it to name backend and shared", err)
	}
}

func TestRerunSetupRefusesWhileSetupRuns(t *testing.T) {
	d, _ := fixture(t)
	f, err := Create(context.Background(), d, CreateRequest{Workspace: "backend", Slug: "email", SkipSetup: true})
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(d.Paths.Worktrees, f.Slug)
	f.Setup.State, f.Setup.OwnerPID = SetupRunning, os.Getpid()
	if err := f.Write(dir); err != nil {
		t.Fatal(err)
	}
	d.RunSetup = func(context.Context, string, []string, io.Writer, func(string)) (string, int, error) {
		t.Error("setup ran while another run still owned the task")
		return "", 0, nil
	}

	_, err = RerunSetup(context.Background(), d, f.Slug, "", nil)
	if !errors.Is(err, ErrSetupRunning) || !IsAny(err, PreconditionErrs) {
		t.Fatalf("err = %v, want a precondition ErrSetupRunning", err)
	}
}

// A second rerun started before the first records its running state is
// refused by the first's setup lock, and a finished rerun leaves no user data.
func TestRerunSetupRefusesWhileAnotherRerunHoldsTheLock(t *testing.T) {
	d, _ := fixture(t)
	f, err := Create(context.Background(), d, CreateRequest{Workspace: "backend", Slug: "email", SkipSetup: true})
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(d.Paths.Worktrees, f.Slug)
	unlock, err := lockSetup(dir, f.Slug)
	if err != nil {
		t.Fatal(err)
	}
	d.RunSetup = func(context.Context, string, []string, io.Writer, func(string)) (string, int, error) {
		t.Error("setup ran while another rerun held the setup lock")
		return "", 0, nil
	}

	_, err = RerunSetup(context.Background(), d, f.Slug, "", nil)
	if !errors.Is(err, ErrSetupRunning) || !IsAny(err, PreconditionErrs) {
		t.Fatalf("err = %v, want a precondition ErrSetupRunning", err)
	}

	unlock()
	d.RunSetup = func(context.Context, string, []string, io.Writer, func(string)) (string, int, error) {
		return "", 0, nil
	}
	if _, err := RerunSetup(context.Background(), d, f.Slug, "", nil); err != nil {
		t.Fatalf("rerun after the lock was released: %v", err)
	}
	if extra, err := unownedEntries(dir, f); err != nil || len(extra) > 0 {
		t.Errorf("unownedEntries = %v, %v, want the setup lock owned", extra, err)
	}
}

func TestRerunSetupUnknownTask(t *testing.T) {
	d, _ := fixture(t)
	if _, err := RerunSetup(context.Background(), d, "nope", "", nil); !errors.Is(err, ErrTaskNotFound) {
		t.Fatalf("err = %v, want ErrTaskNotFound", err)
	}
}

func TestRerunSetupNoFilterRunsEveryRepo(t *testing.T) {
	d, _ := fixture(t)
	f, err := Create(context.Background(), d, CreateRequest{Workspace: "app", Slug: "email", SkipSetup: true})
	if err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	ran := map[string]bool{}
	d.RunSetup = func(_ context.Context, wt string, _ []string, _ io.Writer, _ func(string)) (string, int, error) {
		mu.Lock()
		ran[wt] = true
		mu.Unlock()
		return "", 0, nil
	}

	got, err := RerunSetup(context.Background(), d, f.Slug, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	backend, _ := f.Repo("backend")
	shared, _ := f.Repo("shared")
	if !ran[backend.Worktree] || !ran[shared.Worktree] {
		t.Errorf("ran = %v, want both worktrees", ran)
	}
	if got.Setup.State != SetupDone {
		t.Errorf("Setup.State = %q, want done", got.Setup.State)
	}
}

// A rerun writes back only its setup state.
func TestRerunSetupKeepsAConcurrentStopsTimestamp(t *testing.T) {
	d, _ := fixture(t)
	f, err := Create(context.Background(), d, CreateRequest{Workspace: "app", Slug: "email", SkipSetup: true})
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(d.Paths.Worktrees, f.Slug)

	stopped := time.Date(2026, 9, 12, 10, 0, 0, 0, time.UTC)
	var once sync.Once
	d.RunSetup = func(context.Context, string, []string, io.Writer, func(string)) (string, int, error) {
		// Another process stops the agent while setup is still running.
		once.Do(func() {
			if _, err := Update(dir, func(cur *File) { cur.StoppedAt = &stopped; cur.ExitLogged = true }); err != nil {
				t.Error(err)
			}
		})
		return "", 0, nil
	}

	got, err := RerunSetup(context.Background(), d, f.Slug, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if got.StoppedAt == nil || !got.StoppedAt.Equal(stopped) {
		t.Errorf("returned stopped_at = %v, want the concurrent stop's %v", got.StoppedAt, stopped)
	}
	onDisk, err := Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	if onDisk.StoppedAt == nil || !onDisk.StoppedAt.Equal(stopped) {
		t.Errorf("task.json stopped_at = %v, want the concurrent stop's %v", onDisk.StoppedAt, stopped)
	}
	if onDisk.Setup.State != SetupDone {
		t.Errorf("Setup.State = %q, want done: the rerun still owns the setup fields", onDisk.Setup.State)
	}
}

func TestSetupResultNamesTheTaskRepoAndStep(t *testing.T) {
	f := sample()
	if got, want := SetupResult(t.TempDir(), f), "setup done for email"; got != want {
		t.Errorf("SetupResult = %q, want %q", got, want)
	}

	f.Setup.State = SetupFailed
	f.Setup.Repos["shared"] = RepoSetup{State: SetupFailed, FailedCmd: "pnpm install", Exit: 1}
	want := `setup failed for email in shared: "pnpm install" exited 1, and no setup log was written`
	if got := SetupResult(t.TempDir(), f); got != want {
		t.Errorf("SetupResult = %q, want %q", got, want)
	}
}
