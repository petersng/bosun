package repo

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"time"

	"github.com/petersng/bosun/internal/config"
	"github.com/petersng/bosun/internal/paths"
)

// Found is a repository located by scanning, named after its directory.
type Found struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

// Discover walks each root to depth for .git entries, skipping ignored path
// components, anything under worktrees, and declared names. Results are
// sorted by name.
func Discover(roots []string, depth int, ignore []string, worktrees string, declared map[string]bool) ([]Found, []error) {
	skip := make(map[string]bool, len(ignore))
	for _, name := range ignore {
		skip[name] = true
	}
	worktrees = clean(worktrees)

	byName := map[string]Found{}
	var errs []error

	for _, root := range roots {
		root = clean(root)
		walk(root, root, depth, skip, worktrees, func(dir string) {
			name := filepath.Base(dir)
			if declared[name] {
				return
			}
			if prev, dup := byName[name]; dup {
				errs = append(errs, fmt.Errorf(
					"two discovered repos are both named %q (%s and %s), declare one of them in config",
					name, prev.Path, dir))
				return
			}
			byName[name] = Found{Name: name, Path: dir}
		})
	}

	out := make([]Found, 0, len(byName))
	for _, f := range byName {
		out = append(out, f)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, errs
}

// workspaceNames is the set of names declared by a [[workspace]] entry.
func workspaceNames(cfg *config.Config) map[string]bool {
	names := make(map[string]bool, len(cfg.Workspaces))
	for _, w := range cfg.Workspaces {
		names[w.Name] = true
	}
	return names
}

// dropWorkspaceCollisions reports and removes discovered repos named like a
// workspace, so a name never resolves to both.
func dropWorkspaceCollisions(workspaces map[string]bool, found []Found, errs []error) ([]Found, []error) {
	kept := make([]Found, 0, len(found))
	for _, f := range found {
		if workspaces[f.Name] {
			errs = append(errs, fmt.Errorf(
				"discovered repo %s is named %q, which is already a workspace name, rename one of them",
				f.Path, f.Name))
			continue
		}
		kept = append(kept, f)
	}
	return kept, errs
}

// foundToRepos converts scan results to config.Repo with Declared false, so a
// discovered repo never passes the .bosun.toml trust rule.
func foundToRepos(found []Found) []config.Repo {
	repos := make([]config.Repo, len(found))
	for i, f := range found {
		repos[i] = config.Repo{Name: f.Name, Path: f.Path}
	}
	return repos
}

// DiscoveredCached returns every discoverable repo not already a [[repo]],
// cached under p.Cache for CacheTTL per scan settings. p.Worktrees is never
// scanned. refresh, or no cache directory, forces a fresh walk.
func DiscoveredCached(cfg *config.Config, p paths.Paths, refresh bool, now func() time.Time) ([]config.Repo, []error) {
	declared := make(map[string]bool, len(cfg.Repos))
	for _, r := range cfg.Repos {
		declared[r.Name] = true
	}
	workspaces := workspaceNames(cfg)
	scan := func() ([]Found, []error) {
		found, errs := Discover(cfg.ScanRoots, cfg.ScanDepth, cfg.ScanIgnore, p.Worktrees, declared)
		return dropWorkspaceCollisions(workspaces, found, errs)
	}
	cachePath := CachePath(p)
	if cachePath == "" {
		found, errs := scan()
		return foundToRepos(found), errs
	}
	ttl := CacheTTL
	if refresh {
		ttl = 0
	}
	// The key must cover every scan input, workspace names included, or a
	// config edit gets a stale scan. Names are sorted since map order is random.
	key := fmt.Sprintf("roots=%q depth=%d ignore=%q worktrees=%q declared=%q workspaces=%q",
		cfg.ScanRoots, cfg.ScanDepth, cfg.ScanIgnore, p.Worktrees,
		slices.Sorted(maps.Keys(declared)), slices.Sorted(maps.Keys(workspaces)))
	found, errs := Cached(cachePath, key, ttl, now, scan)
	return foundToRepos(found), errs
}

// walk calls found for each directory under dir holding a .git entry, never
// descending into one, to depth levels. worktrees is skipped: task checkouts
// are named by slug, so no declared-name filter could exclude them.
func walk(root, dir string, depth int, skip map[string]bool, worktrees string, found func(string)) {
	if depth < 0 || (worktrees != "" && paths.Within(worktrees, dir, true)) {
		return
	}
	if dir != root {
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
			found(dir)
			return
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.IsDir() || skip[e.Name()] {
			continue
		}
		walk(root, filepath.Join(dir, e.Name()), depth-1, skip, worktrees, found)
	}
}

// clean normalizes a path, leaving "" empty rather than "." (a relative root).
func clean(path string) string {
	if path == "" {
		return ""
	}
	return filepath.Clean(path)
}
