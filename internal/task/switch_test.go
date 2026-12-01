package task

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"testing"

	"github.com/petersng/bosun/internal/git"
)

// branchesOf returns the branch each repo's worktree has checked out.
func branchesOf(t *testing.T, d Deps, f *File) []string {
	t.Helper()
	var out []string
	for _, r := range f.Repos {
		w, ok := git.FindWorktree(gitList(t, d, r.Source), r.Worktree)
		if !ok {
			t.Fatalf("%s: worktree not listed", r.Name)
		}
		out = append(out, w.Branch)
	}
	return out
}

// addBranch creates branch at main in every repo.
func addBranch(t *testing.T, f *File, branch string) {
	t.Helper()
	for _, r := range f.Repos {
		runGit(t, r.Source, "branch", branch, "main")
	}
}

func TestSwitchBranchMovesEveryRepo(t *testing.T) {
	d, f, dir := emailTask(t)
	addBranch(t, f, "feature")

	got, err := SwitchBranch(context.Background(), d, dir, f, "feature")
	if err != nil {
		t.Fatal(err)
	}
	if got.Branch != "feature" || readTask(t, dir).Branch != "feature" {
		t.Errorf("branch = %q on disk %q, want feature", got.Branch, readTask(t, dir).Branch)
	}
	for i, b := range branchesOf(t, d, f) {
		if b != "feature" {
			t.Errorf("repo %d on %q, want feature", i, b)
		}
	}
	names := map[string]bool{}
	for _, e := range ReadHistory(dir, got).Branches {
		names[e.Name] = true
	}
	if !names["you/email"] || !names["feature"] {
		t.Errorf("history = %v, want both branches", names)
	}
}

func TestSwitchBranchRefusals(t *testing.T) {
	// setup returns the branch to switch to and the exact refusal text.
	tests := []struct {
		name  string
		setup func(t *testing.T, f *File) (branch, want string)
	}{
		{"already current", func(t *testing.T, f *File) (string, string) {
			return "you/email", "already on you/email"
		}},
		{"dirty", func(t *testing.T, f *File) (string, string) {
			addBranch(t, f, "feature")
			writeInto(t, f.Repos[1].Worktree, "go.mod", "module changed\n")
			return "feature", "shared has uncommitted changes"
		}},
		{"missing", func(t *testing.T, f *File) (string, string) {
			runGit(t, f.Repos[0].Source, "branch", "feature", "main")
			return "feature", "shared has no local branch feature"
		}},
		{"elsewhere", func(t *testing.T, f *File) (string, string) {
			addBranch(t, f, "feature")
			other := filepath.Join(t.TempDir(), "other")
			runGit(t, f.Repos[0].Source, "worktree", "add", other, "feature")
			return "feature", "feature is checked out in " + other
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d, f, dir := emailTask(t)
			branch, want := tt.setup(t, f)

			_, err := SwitchBranch(context.Background(), d, dir, f, branch)
			if !errors.Is(err, ErrSwitchRefused) {
				t.Fatalf("err = %v, want ErrSwitchRefused", err)
			}
			if err.Error() != want {
				t.Errorf("err = %q, want %q", err, want)
			}
			for i, b := range branchesOf(t, d, f) {
				if b != "you/email" {
					t.Errorf("repo %d on %q, want you/email", i, b)
				}
			}
		})
	}
}

func TestSwitchBranchChecksAllReposFirst(t *testing.T) {
	d, f, dir := emailTask(t)
	addBranch(t, f, "feature")
	writeInto(t, f.Repos[1].Worktree, "go.mod", "module changed\n")

	if _, err := SwitchBranch(context.Background(), d, dir, f, "feature"); !errors.Is(err, ErrSwitchRefused) {
		t.Fatalf("err = %v, want ErrSwitchRefused", err)
	}
	if got := branchesOf(t, d, f)[0]; got != "you/email" {
		t.Errorf("first repo on %q, want it left on you/email", got)
	}
	if readTask(t, dir).Branch != "you/email" {
		t.Error("task.json changed on a refused switch")
	}
}

// failingRunner wraps d's runner, failing any git subcommand fail returns an
// error for, and returns the subcommands that ran.
func failingRunner(d *Deps, fail func(dir, sub string) error) *[]string {
	real := d.Runner
	var ran []string
	d.Runner = func(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
		for _, a := range args {
			if a == "status" || a == "switch" {
				if err := fail(dir, a); err != nil {
					return nil, err
				}
				ran = append(ran, a)
				break
			}
		}
		return real(ctx, dir, name, args...)
	}
	return &ran
}

func TestSwitchBranchRefusesWhenStatusFails(t *testing.T) {
	d, f, dir := emailTask(t)
	addBranch(t, f, "feature")
	statusErr := errors.New("status broke")
	ran := failingRunner(&d, func(_, sub string) error {
		if sub == "status" {
			return statusErr
		}
		return nil
	})

	_, err := SwitchBranch(context.Background(), d, dir, f, "feature")
	if !errors.Is(err, ErrSwitchRefused) || !errors.Is(err, statusErr) {
		t.Fatalf("err = %v, want ErrSwitchRefused wrapping the status error", err)
	}
	if want := "backend: checking for uncommitted changes: status broke"; err.Error() != want {
		t.Errorf("err = %q, want %q", err, want)
	}
	if slices.Contains(*ran, "switch") {
		t.Error("git switch ran after a failed status")
	}
	for i, b := range branchesOf(t, d, f) {
		if b != "you/email" {
			t.Errorf("repo %d on %q, want you/email", i, b)
		}
	}
}

func TestSwitchBranchNamesReposSwitchedBeforeAFailure(t *testing.T) {
	d, f, dir := emailTask(t)
	addBranch(t, f, "feature")
	failingRunner(&d, func(dir, sub string) error {
		if sub == "switch" && dir == f.Repos[1].Worktree {
			return errors.New("boom")
		}
		return nil
	})

	synced, err := SwitchBranch(context.Background(), d, dir, f, "feature")
	if want := "switched backend, failed shared: boom"; err == nil || err.Error() != want {
		t.Errorf("err = %v, want %q", err, want)
	}
	if !errors.Is(err, ErrSwitchPartial) || errors.Is(err, ErrSwitchRefused) {
		t.Errorf("err = %v, want it to match ErrSwitchPartial only", err)
	}
	if synced == nil {
		t.Fatal("a partial switch returned no file, though backend moved")
	}
}

// After a partial switch, switching back moves only the repos that moved.
func TestSwitchBranchBackAfterAPartialSwitch(t *testing.T) {
	d, f, dir := emailTask(t)
	addBranch(t, f, "feature")
	runGit(t, f.Repos[0].Worktree, "switch", "feature")

	synced, err := SwitchBranch(context.Background(), d, dir, f, "you/email")
	if err != nil || synced == nil {
		t.Fatalf("switch back: %v", err)
	}
	if got := branchesOf(t, d, f); !slices.Equal(got, []string{"you/email", "you/email"}) {
		t.Errorf("branches = %v, want both back on you/email", got)
	}
}
