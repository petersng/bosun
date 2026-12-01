package repo

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/petersng/bosun/internal/config"
	"github.com/petersng/bosun/internal/paths"
)

func mkRepos(t *testing.T, root string, rel ...string) {
	t.Helper()
	for _, r := range rel {
		if err := os.MkdirAll(filepath.Join(root, r, ".git"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

func TestDiscoverFindsReposAtDepth(t *testing.T) {
	root := t.TempDir()
	mkRepos(t, root, "top", "nested/inner", "too/deep/down")

	found, errs := Discover([]string{root}, 2, nil, "", nil)
	if len(errs) != 0 {
		t.Fatalf("errs = %v", errs)
	}
	if diff := cmp.Diff([]string{"inner", "top"}, config.RepoNames(foundToRepos(found))); diff != "" {
		t.Errorf("mismatch (-want +got):\n%s", diff)
	}
}

func TestDiscoverHonorsIgnore(t *testing.T) {
	root := t.TempDir()
	mkRepos(t, root, "keep", "archive/old", "node_modules/dep")

	found, _ := Discover([]string{root}, 2, []string{"archive", "node_modules"}, "", nil)
	if diff := cmp.Diff([]string{"keep"}, config.RepoNames(foundToRepos(found))); diff != "" {
		t.Errorf("mismatch (-want +got):\n%s", diff)
	}
}

func TestDiscoverDoesNotDescendIntoARepo(t *testing.T) {
	root := t.TempDir()
	mkRepos(t, root, "outer", "outer/vendored")

	found, _ := Discover([]string{root}, 3, nil, "", nil)
	if diff := cmp.Diff([]string{"outer"}, config.RepoNames(foundToRepos(found))); diff != "" {
		t.Errorf("mismatch (-want +got):\n%s", diff)
	}
}

func TestDiscoverSkipsDeclared(t *testing.T) {
	root := t.TempDir()
	mkRepos(t, root, "declared", "other")

	found, _ := Discover([]string{root}, 2, nil, "", map[string]bool{"declared": true})
	if diff := cmp.Diff([]string{"other"}, config.RepoNames(foundToRepos(found))); diff != "" {
		t.Errorf("mismatch (-want +got):\n%s", diff)
	}
}

// Discover skips bosun's own worktrees in both the flat and slug-nested layouts.
func TestDiscoverSkipsBosunsOwnWorktrees(t *testing.T) {
	for _, tc := range []struct {
		name   string
		layout []string
	}{
		{"nested <slug>/<repo>/<slug>", []string{
			"brave-otter-0914/app/brave-otter-0914", "brave-otter-0914/lib/brave-otter-0914",
		}},
		{"flat <slug>/<repo>", []string{"brave-otter-0914/app", "brave-otter-0914/lib"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			worktrees := filepath.Join(root, "worktrees")
			mkRepos(t, root, "app", "lib")
			mkRepos(t, worktrees, tc.layout...)

			found, errs := Discover([]string{root}, 4, nil, worktrees, nil)
			if len(errs) != 0 {
				t.Fatalf("errs = %v, want none: Bosun's own worktrees are not discovered repos", errs)
			}
			if diff := cmp.Diff([]string{"app", "lib"}, config.RepoNames(foundToRepos(found))); diff != "" {
				t.Errorf("mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestDiscoverDuplicateBasenameIsAnError(t *testing.T) {
	rootA, rootB := t.TempDir(), t.TempDir()
	mkRepos(t, rootA, "same")
	mkRepos(t, rootB, "same")

	found, errs := Discover([]string{rootA, rootB}, 2, nil, "", nil)
	if len(errs) != 1 {
		t.Fatalf("errs = %v, want exactly one conflict", errs)
	}
	// Roots are walked in config order, so the first root always wins and
	// the message has to name the loser too for either to be fixable.
	wantPaths := []string{filepath.Join(rootA, "same"), filepath.Join(rootB, "same")}
	for _, path := range wantPaths {
		if !strings.Contains(errs[0].Error(), path) {
			t.Errorf("error %q does not name %s", errs[0], path)
		}
	}
	if len(found) != 1 || found[0].Path != wantPaths[0] {
		t.Errorf("found = %v, want only %s", found, wantPaths[0])
	}
}

func TestDiscoverGitFileCountsAsARepo(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "linked")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	// A worktree has a .git file rather than a directory.
	if err := os.WriteFile(filepath.Join(dir, ".git"), []byte("gitdir: /elsewhere"), 0o600); err != nil {
		t.Fatal(err)
	}
	found, _ := Discover([]string{root}, 2, nil, "", nil)
	if diff := cmp.Diff([]string{"linked"}, config.RepoNames(foundToRepos(found))); diff != "" {
		t.Errorf("mismatch (-want +got):\n%s", diff)
	}
}

func TestDiscoverMissingRootIsNotAnError(t *testing.T) {
	found, errs := Discover([]string{"/definitely/not/here"}, 2, nil, "", nil)
	if len(found) != 0 || len(errs) != 0 {
		t.Errorf("found = %v errs = %v, want both empty", found, errs)
	}
}

// DiscoveredCached reuses its result within the TTL; the repo is deleted between calls, so
// only a hit names it.
func TestDiscoveredCachedReusesResultWithinTTL(t *testing.T) {
	scanRoot := t.TempDir()
	mkRepos(t, scanRoot, "widget")
	cfg := &config.Config{ScanRoots: []string{scanRoot}, ScanDepth: 2}
	p := paths.Paths{Cache: t.TempDir()}
	clock := time.Now()
	now := func() time.Time { return clock }

	first, errs := DiscoveredCached(cfg, p, false, now)
	if errs != nil {
		t.Fatalf("errs = %v", errs)
	}
	if diff := cmp.Diff([]string{"widget"}, config.RepoNames(first)); diff != "" {
		t.Fatalf("mismatch (-want +got):\n%s", diff)
	}

	if err := os.RemoveAll(filepath.Join(scanRoot, "widget")); err != nil {
		t.Fatal(err)
	}
	clock = clock.Add(time.Minute) // well within CacheTTL

	second, _ := DiscoveredCached(cfg, p, false, now)
	if diff := cmp.Diff([]string{"widget"}, config.RepoNames(second)); diff != "" {
		t.Fatalf("DiscoveredCached rescanned within the TTL (-want +got):\n%s", diff)
	}
}

// Refresh forces a rescan and returns the rescanned, empty result.
func TestDiscoveredCachedRefreshForcesRescan(t *testing.T) {
	scanRoot := t.TempDir()
	mkRepos(t, scanRoot, "widget")
	cfg := &config.Config{ScanRoots: []string{scanRoot}, ScanDepth: 2}
	p := paths.Paths{Cache: t.TempDir()}

	if _, errs := DiscoveredCached(cfg, p, false, time.Now); errs != nil {
		t.Fatalf("errs = %v", errs)
	}
	if err := os.RemoveAll(filepath.Join(scanRoot, "widget")); err != nil {
		t.Fatal(err)
	}

	refreshed, _ := DiscoveredCached(cfg, p, true, time.Now)
	if len(refreshed) != 0 {
		t.Fatalf("DiscoveredCached with refresh = %v, want a fresh scan finding nothing", config.RepoNames(refreshed))
	}
}

// A workspace collision is an error that reports the repo and drops it.
func TestDiscoveredCachedWorkspaceCollisionIsAnError(t *testing.T) {
	scanRoot := t.TempDir()
	mkRepos(t, scanRoot, "shadow", "other")
	cfg := &config.Config{
		ScanRoots: []string{scanRoot}, ScanDepth: 2,
		Workspaces: []config.Workspace{{Name: "shadow", Repos: []string{"declared"}}},
	}

	repos, errs := DiscoveredCached(cfg, paths.Paths{}, false, nil)
	if len(errs) != 1 {
		t.Fatalf("errs = %v, want exactly one collision", errs)
	}
	for _, want := range []string{"shadow", filepath.Join(scanRoot, "shadow")} {
		if !strings.Contains(errs[0].Error(), want) {
			t.Errorf("error %q does not name %s", errs[0], want)
		}
	}
	if diff := cmp.Diff([]string{"other"}, config.RepoNames(repos)); diff != "" {
		t.Errorf("the shadowed repo is still usable (-want +got):\n%s", diff)
	}
}

// Collisions are reported on a cache hit too; a root is deleted so only the cache can
// report.
func TestDiscoveredCachedReportsCollisionsOnACacheHit(t *testing.T) {
	rootA, rootB := t.TempDir(), t.TempDir()
	mkRepos(t, rootA, "same")
	mkRepos(t, rootB, "same")
	cfg := &config.Config{ScanRoots: []string{rootA, rootB}, ScanDepth: 2}
	p := paths.Paths{Cache: t.TempDir()}
	clock := time.Now()
	now := func() time.Time { return clock }

	if _, errs := DiscoveredCached(cfg, p, false, now); len(errs) != 1 {
		t.Fatalf("cold scan errs = %v, want exactly one conflict", errs)
	}
	if err := os.RemoveAll(filepath.Join(rootB, "same")); err != nil {
		t.Fatal(err)
	}
	clock = clock.Add(time.Minute) // well within CacheTTL

	repos, errs := DiscoveredCached(cfg, p, false, now)
	if len(errs) != 1 {
		t.Fatalf("cache hit errs = %v, want the cold scan's conflict", errs)
	}
	if !strings.Contains(errs[0].Error(), filepath.Join(rootB, "same")) {
		t.Errorf("error %q does not name the losing path", errs[0])
	}
	if diff := cmp.Diff([]string{"same"}, config.RepoNames(repos)); diff != "" {
		t.Errorf("mismatch (-want +got):\n%s", diff)
	}
}

// Changing any one scan input forces a rescan.
func TestDiscoveredCachedRescansWhenScanSettingsChange(t *testing.T) {
	rootA, rootB := t.TempDir(), t.TempDir()
	mkRepos(t, rootA, "alpha", "archive/old")
	mkRepos(t, rootB, "beta")
	base := config.Config{ScanRoots: []string{rootA}, ScanDepth: 1}

	tests := []struct {
		name   string
		change func(*config.Config)
		want   []string
	}{
		{"scan_roots", func(c *config.Config) { c.ScanRoots = []string{rootA, rootB} }, []string{"alpha", "beta"}},
		{"scan_depth", func(c *config.Config) { c.ScanDepth = 2 }, []string{"alpha", "old"}},
		{"scan_ignore", func(c *config.Config) { c.ScanIgnore = []string{"alpha"} }, []string{}},
		{"declared repo", func(c *config.Config) { c.Repos = []config.Repo{{Name: "alpha"}} }, []string{}},
		// A workspace renamed onto a discovered repo's name drops that repo,
		// so the scan's answer changes without any scan setting changing.
		{"workspace name", func(c *config.Config) {
			c.Workspaces = []config.Workspace{{Name: "alpha", Repos: []string{"other"}}}
		}, []string{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := paths.Paths{Cache: t.TempDir()}
			seeded, errs := DiscoveredCached(&base, p, false, time.Now)
			if errs != nil {
				t.Fatalf("errs = %v", errs)
			}
			if diff := cmp.Diff([]string{"alpha"}, config.RepoNames(seeded)); diff != "" {
				t.Fatalf("seed mismatch (-want +got):\n%s", diff)
			}

			changed := base
			tt.change(&changed)
			got, _ := DiscoveredCached(&changed, p, false, time.Now)
			if diff := cmp.Diff(tt.want, config.RepoNames(got)); diff != "" {
				t.Fatalf("DiscoveredCached reused a cache from different scan settings (-want +got):\n%s", diff)
			}
		})
	}
}

// Declared names are keyed unambiguously, keeping "a:true b" apart from "a" and "b".
func TestDiscoveredCachedKeysDeclaredNamesUnambiguously(t *testing.T) {
	root := t.TempDir()
	mkRepos(t, root, "a", "b")
	p := paths.Paths{Cache: t.TempDir()}
	oddName := &config.Config{ScanRoots: []string{root}, ScanDepth: 1, Repos: []config.Repo{{Name: "a:true b"}}}
	twoNames := &config.Config{ScanRoots: []string{root}, ScanDepth: 1, Repos: []config.Repo{{Name: "a"}, {Name: "b"}}}

	if _, errs := DiscoveredCached(oddName, p, false, time.Now); errs != nil {
		t.Fatalf("errs = %v", errs)
	}
	got, _ := DiscoveredCached(twoNames, p, false, time.Now)
	if len(got) != 0 {
		t.Fatalf("DiscoveredCached = %v, want nothing since both repos are declared", config.RepoNames(got))
	}
}

// A task's worktrees are never discovered, even with worktree_root under a scan root.
func TestDiscoveredCachedNeverDiscoversATasksWorktrees(t *testing.T) {
	root := t.TempDir()
	worktrees := filepath.Join(root, "worktrees")
	mkRepos(t, root, "backend", "frontend")
	mkRepos(t, worktrees, "brave-otter-0914/backend/brave-otter-0914", "brave-otter-0914/frontend/brave-otter-0914")
	cfg := &config.Config{ScanRoots: []string{root}, ScanDepth: 4}

	repos, errs := DiscoveredCached(cfg, paths.Paths{Worktrees: worktrees}, false, nil)
	if len(errs) != 0 {
		t.Fatalf("errs = %v, want none", errs)
	}
	if diff := cmp.Diff([]string{"backend", "frontend"}, config.RepoNames(repos)); diff != "" {
		t.Errorf("mismatch (-want +got):\n%s", diff)
	}
}

// Moving the worktree root forces a rescan, since the cache is keyed on the excluded root.
func TestDiscoveredCachedRescansWhenTheWorktreeRootMoves(t *testing.T) {
	root := t.TempDir()
	mkRepos(t, root, "app", "wt/brave-otter-0914/app/brave-otter-0914")
	p := paths.Paths{Cache: t.TempDir(), Worktrees: filepath.Join(root, "wt")}
	cfg := &config.Config{ScanRoots: []string{root}, ScanDepth: 4}

	seeded, errs := DiscoveredCached(cfg, p, false, time.Now)
	if errs != nil {
		t.Fatalf("errs = %v", errs)
	}
	if diff := cmp.Diff([]string{"app"}, config.RepoNames(seeded)); diff != "" {
		t.Fatalf("seed mismatch (-want +got):\n%s", diff)
	}

	p.Worktrees = filepath.Join(root, "moved")
	got, _ := DiscoveredCached(cfg, p, false, time.Now)
	if diff := cmp.Diff([]string{"app", "brave-otter-0914"}, config.RepoNames(got)); diff != "" {
		t.Fatalf("DiscoveredCached reused a cache from another worktree root (-want +got):\n%s", diff)
	}
}

// The cache key is stable across repeated calls, since it sorts map-derived names.
func TestDiscoveredCachedKeyIsStableAcrossRepeatedCalls(t *testing.T) {
	scanRoot := t.TempDir()
	mkRepos(t, scanRoot, "widget")
	cfg := &config.Config{ScanRoots: []string{scanRoot}, ScanDepth: 2}
	for _, name := range []string{"a", "b", "c", "d", "e", "f", "g", "h"} {
		cfg.Repos = append(cfg.Repos, config.Repo{Name: name})
		cfg.Workspaces = append(cfg.Workspaces, config.Workspace{Name: "ws-" + name})
	}
	p := paths.Paths{Cache: t.TempDir()}
	clock := time.Now()
	now := func() time.Time { return clock }

	if _, errs := DiscoveredCached(cfg, p, false, now); errs != nil {
		t.Fatalf("errs = %v", errs)
	}
	if err := os.RemoveAll(filepath.Join(scanRoot, "widget")); err != nil {
		t.Fatal(err)
	}
	// Enough runs that an unsorted key cannot match by chance every time.
	for i := range 20 {
		got, _ := DiscoveredCached(cfg, p, false, now)
		if diff := cmp.Diff([]string{"widget"}, config.RepoNames(got)); diff != "" {
			t.Fatalf("call %d rescanned, so the key is not stable (-want +got):\n%s", i+1, diff)
		}
	}
}

// An empty cache path skips the cache: now is never called and no file is written.
func TestDiscoveredCachedSkipsCacheWhenPathIsEmpty(t *testing.T) {
	scanRoot := t.TempDir()
	mkRepos(t, scanRoot, "widget")
	cfg := &config.Config{ScanRoots: []string{scanRoot}, ScanDepth: 2}

	repos, errs := DiscoveredCached(cfg, paths.Paths{}, false, nil)
	if errs != nil {
		t.Fatalf("errs = %v", errs)
	}
	if diff := cmp.Diff([]string{"widget"}, config.RepoNames(repos)); diff != "" {
		t.Fatalf("mismatch (-want +got):\n%s", diff)
	}
}
