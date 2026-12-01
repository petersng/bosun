package repo

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/petersng/bosun/internal/paths"
)

// cacheVersion gates the cache format; Cached treats a mismatch as corrupt
// JSON and rescans.
const cacheVersion = 1

type cacheFile struct {
	Version   int       `json:"version"`
	Key       string    `json:"key"`
	ScannedAt time.Time `json:"scanned_at"`
	Repos     []Found   `json:"repos"`

	// Conflicts is stored because the losing entry is absent from Repos, so a
	// hit has nothing to recompute it from.
	Conflicts []string `json:"conflicts,omitempty"`
}

// CacheTTL is how long a discovery scan is trusted before it is repeated.
const CacheTTL = 10 * time.Minute

// CachePath returns the discovery cache file under p, or "" when p.Cache is
// empty rather than a guessed relative path.
func CachePath(p paths.Paths) string {
	if p.Cache == "" {
		return ""
	}
	return filepath.Join(p.Cache, "repos.json")
}

// Cached returns results cached under key and younger than ttl, otherwise it
// runs scan and rewrites the cache (ttl 0 forces a rescan). Every failure falls
// through to scan, and conflicts are cached so a hit reports them too.
func Cached(cachePath, key string, ttl time.Duration, now func() time.Time, scan func() ([]Found, []error)) ([]Found, []error) {
	if ttl > 0 {
		if data, err := os.ReadFile(cachePath); err == nil {
			var cf cacheFile
			if json.Unmarshal(data, &cf) == nil && cf.Version == cacheVersion && cf.Key == key && now().Sub(cf.ScannedAt) < ttl {
				return cf.Repos, conflictErrors(cf.Conflicts)
			}
		}
	}

	found, errs := scan()
	cf := cacheFile{Version: cacheVersion, Key: key, ScannedAt: now(), Repos: found, Conflicts: conflictMessages(errs)}
	if data, err := json.Marshal(cf); err == nil {
		if os.MkdirAll(filepath.Dir(cachePath), 0o700) == nil {
			// The cache is only a speed-up, so a write failure is not reported.
			_ = paths.WriteAtomic(cachePath, data, 0o600)
		}
	}
	return found, errs
}

// conflictMessages flattens a scan's errors to their text for storage.
func conflictMessages(errs []error) []string {
	if len(errs) == 0 {
		return nil
	}
	msgs := make([]string, len(errs))
	for i, err := range errs {
		msgs[i] = err.Error()
	}
	return msgs
}

// conflictErrors rebuilds stored messages so a cache hit and a cold scan
// return the same shape.
func conflictErrors(msgs []string) []error {
	if len(msgs) == 0 {
		return nil
	}
	errs := make([]error, len(msgs))
	for i, msg := range msgs {
		errs[i] = errors.New(msg)
	}
	return errs
}
