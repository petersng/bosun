package task

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// scripted returns a generate func that hands out names in order.
func scripted(names ...string) func() string {
	next := 0
	return func() string {
		name := names[next]
		next++
		return name
	}
}

// branchTip returns the commit branch points at in repoPath.
func branchTip(t *testing.T, d Deps, repoPath, branch string) string {
	t.Helper()
	out, err := d.Runner(context.Background(), repoPath, "git", "rev-parse", "--verify", branch)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(out))
}

// A generated slug already claimed on disk retries with the next name.
func TestCreateAutoRetriesPastACollision(t *testing.T) {
	d, _ := fixture(t)
	if err := os.MkdirAll(filepath.Join(d.Paths.Worktrees, "taken"), 0o700); err != nil {
		t.Fatal(err)
	}

	var calls []string
	generate := func() string {
		names := []string{"taken", "free"}
		name := names[len(calls)]
		calls = append(calls, name)
		return name
	}

	f, err := CreateAuto(context.Background(), d, CreateRequest{Workspace: "app"}, generate)
	if err != nil {
		t.Fatalf("CreateAuto: %v", err)
	}
	if f.Slug != "free" {
		t.Errorf("Slug = %q, want the second generated name %q", f.Slug, "free")
	}
	if len(calls) != 2 {
		t.Errorf("generate called %d times, want 2", len(calls))
	}
	if _, err := Read(filepath.Join(d.Paths.Worktrees, "free")); err != nil {
		t.Errorf("task.json for the retried slug unreadable: %v", err)
	}
}

// Exhausting the retries is a named failure, not a hang or a false success.
func TestCreateAutoFailsClearlyWhenEveryGeneratedNameCollides(t *testing.T) {
	d, _ := fixture(t)
	if err := os.MkdirAll(filepath.Join(d.Paths.Worktrees, "stuck"), 0o700); err != nil {
		t.Fatal(err)
	}

	calls := 0
	generate := func() string {
		calls++
		return "stuck"
	}

	_, err := CreateAuto(context.Background(), d, CreateRequest{Workspace: "app"}, generate)
	if err == nil {
		t.Fatal("want an error when every generated slug collides")
	}
	if !errors.Is(err, ErrSlugInUse) {
		t.Errorf("err = %v, want it to still be ErrSlugInUse", err)
	}
	if !strings.Contains(err.Error(), "5 attempts") {
		t.Errorf("err = %v, want it to name how many attempts were made", err)
	}
	if calls != MaxAutoSlugAttempts {
		t.Errorf("generate called %d times, want exactly %d", calls, MaxAutoSlugAttempts)
	}
}

func TestCreateAutoUsesTheGivenSlugWithoutGenerating(t *testing.T) {
	d, _ := fixture(t)
	called := false
	generate := func() string {
		called = true
		return "should-not-be-used"
	}

	f, err := CreateAuto(context.Background(), d, CreateRequest{Workspace: "app", Slug: "email"}, generate)
	if err != nil {
		t.Fatalf("CreateAuto: %v", err)
	}
	if f.Slug != "email" || called {
		t.Errorf("Slug = %q, generate called = %v, want the given slug and no call", f.Slug, called)
	}
}

// A name whose branch exists is skipped, so a kept branch never lands under a new task.
func TestCreateAutoRetriesPastAnExistingBranch(t *testing.T) {
	d, _ := fixture(t)
	shared := d.Cfg.Repos[1].Path
	kept := d.Cfg.BranchPrefix + "taken"
	runGit(t, shared, "branch", kept)
	before := branchTip(t, d, shared, kept)

	f, err := CreateAuto(context.Background(), d, CreateRequest{Workspace: "app"}, scripted("taken", "free"))
	if err != nil {
		t.Fatalf("CreateAuto: %v", err)
	}
	if f.Slug != "free" {
		t.Errorf("Slug = %q, want the second generated name %q", f.Slug, "free")
	}
	if after := branchTip(t, d, shared, kept); after != before {
		t.Errorf("%s moved from %s to %s, want the kept branch untouched", kept, before, after)
	}
	if _, err := os.Stat(filepath.Join(d.Paths.Worktrees, "taken")); !os.IsNotExist(err) {
		t.Error("task directory exists for the taken name, want it never claimed")
	}
}

func TestCreateAutoRetriesPastARunningSession(t *testing.T) {
	d, _ := fixture(t)
	d.HasSession = func(_ context.Context, name string) (bool, error) {
		return name == SessionName("busy"), nil
	}

	f, err := CreateAuto(context.Background(), d, CreateRequest{Workspace: "app"}, scripted("busy", "free"))
	if err != nil {
		t.Fatalf("CreateAuto: %v", err)
	}
	if f.Slug != "free" {
		t.Errorf("Slug = %q, want the second generated name %q", f.Slug, "free")
	}
}

// Only a derived branch must be new; an explicit Branch is still attached to.
func TestCreateAutoAttachesToAnExplicitBranch(t *testing.T) {
	d, _ := fixture(t)
	runGit(t, d.Cfg.Repos[0].Path, "branch", "existing-feature")

	f, err := CreateAuto(context.Background(), d, CreateRequest{Workspace: "app", Branch: "existing-feature"}, scripted("fresh"))
	if err != nil {
		t.Fatalf("CreateAuto: %v", err)
	}
	if f.Branch != "existing-feature" || f.Repos[0].BranchCreated {
		t.Errorf("Branch = %q, BranchCreated = %v, want attached to the existing branch", f.Branch, f.Repos[0].BranchCreated)
	}
}

// A branch check git could not answer fails outright rather than counting as taken.
func TestCreateAutoSurfacesAGitFailureWithoutRetrying(t *testing.T) {
	d, _ := fixture(t)
	if err := os.MkdirAll(filepath.Join(d.Paths.Worktrees, "taken"), 0o700); err != nil {
		t.Fatal(err)
	}
	gitFailure := errors.New("git: repository is corrupt")
	brokenRef := "refs/heads/" + d.Cfg.BranchPrefix + "broken"
	runner := d.Runner
	d.Runner = func(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
		if len(args) > 0 && args[0] == "show-ref" && args[len(args)-1] == brokenRef {
			return nil, gitFailure
		}
		return runner(ctx, dir, name, args...)
	}
	next, calls := scripted("taken", "broken"), 0
	generate := func() string {
		calls++
		return next()
	}

	_, err := CreateAuto(context.Background(), d, CreateRequest{Workspace: "app"}, generate)
	if !errors.Is(err, gitFailure) {
		t.Fatalf("err = %v, want the git failure surfaced", err)
	}
	if errors.Is(err, ErrBranchExists) || NameTaken(err) {
		t.Errorf("err = %v, want it not counted as a taken name", err)
	}
	if calls != 2 {
		t.Errorf("generate called %d times, want 2: no retry past the git failure", calls)
	}
	if _, err := os.Stat(filepath.Join(d.Paths.Worktrees, "broken")); !os.IsNotExist(err) {
		t.Error("task directory exists for the name whose branch check failed, want it never claimed")
	}
}

// Only the refusals a generated slug should retry past count as taken.
func TestNameTaken(t *testing.T) {
	cases := []struct {
		err  error
		want bool
	}{
		{fmt.Errorf("x: %w", ErrSlugInUse), true},
		{fmt.Errorf("x: %w", ErrSessionExists), true},
		{fmt.Errorf("x: %w", ErrBranchExists), true},
		{fmt.Errorf("x: %w", ErrBranchInUse), false},
		{fmt.Errorf("x: %w", ErrUnknownWorkspace), false},
	}
	for _, c := range cases {
		if got := NameTaken(c.err); got != c.want {
			t.Errorf("NameTaken(%v) = %v, want %v", c.err, got, c.want)
		}
	}
}
