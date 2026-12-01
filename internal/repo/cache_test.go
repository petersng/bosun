package repo

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
)

const testKey = "k"

func TestCachedReturnsFreshCacheWithoutScanning(t *testing.T) {
	cachePath := filepath.Join(t.TempDir(), "cache.json")
	clock := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	now := func() time.Time { return clock }

	first := []Found{{Name: "a", Path: "/a"}}
	calls := 0
	found, errs := Cached(cachePath, testKey, time.Hour, now, func() ([]Found, []error) {
		calls++
		return first, nil
	})
	if errs != nil {
		t.Fatalf("errs = %v", errs)
	}
	if calls != 1 {
		t.Fatalf("calls = %d, want 1", calls)
	}
	if diff := cmp.Diff(first, found); diff != "" {
		t.Fatalf("mismatch (-want +got):\n%s", diff)
	}

	// Still within ttl: a second call must reuse the cache and never scan.
	clock = clock.Add(10 * time.Minute)
	found2, errs2 := Cached(cachePath, testKey, time.Hour, now, func() ([]Found, []error) {
		t.Fatal("scan should not be called for a fresh cache")
		return nil, nil
	})
	if errs2 != nil {
		t.Fatalf("errs = %v", errs2)
	}
	if diff := cmp.Diff(first, found2); diff != "" {
		t.Fatalf("mismatch (-want +got):\n%s", diff)
	}
}

func TestCachedRescansWhenExpired(t *testing.T) {
	cachePath := filepath.Join(t.TempDir(), "cache.json")
	clock := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	now := func() time.Time { return clock }

	first := []Found{{Name: "a", Path: "/a"}}
	Cached(cachePath, testKey, time.Hour, now, func() ([]Found, []error) { return first, nil })

	// Past ttl: the next call must scan again and rewrite the cache.
	clock = clock.Add(2 * time.Hour)
	second := []Found{{Name: "b", Path: "/b"}}
	calls := 0
	found, errs := Cached(cachePath, testKey, time.Hour, now, func() ([]Found, []error) {
		calls++
		return second, nil
	})
	if errs != nil {
		t.Fatalf("errs = %v", errs)
	}
	if calls != 1 {
		t.Fatalf("calls = %d, want 1", calls)
	}
	if diff := cmp.Diff(second, found); diff != "" {
		t.Fatalf("mismatch (-want +got):\n%s", diff)
	}

	// The rewritten cache should now serve the rescanned result.
	clock = clock.Add(time.Minute)
	found2, _ := Cached(cachePath, testKey, time.Hour, now, func() ([]Found, []error) {
		t.Fatal("scan should not be called; the rewritten cache is still fresh")
		return nil, nil
	})
	if diff := cmp.Diff(second, found2); diff != "" {
		t.Fatalf("mismatch (-want +got):\n%s", diff)
	}
}

func TestCachedRescansWhenKeyChanges(t *testing.T) {
	cachePath := filepath.Join(t.TempDir(), "cache.json")
	Cached(cachePath, "old", time.Hour, time.Now, func() ([]Found, []error) {
		return []Found{{Name: "a", Path: "/a"}}, nil
	})

	want := []Found{{Name: "b", Path: "/b"}}
	calls := 0
	found, errs := Cached(cachePath, "new", time.Hour, time.Now, func() ([]Found, []error) {
		calls++
		return want, nil
	})
	if errs != nil {
		t.Fatalf("errs = %v", errs)
	}
	if calls != 1 {
		t.Fatalf("calls = %d, want 1 (a different key must not reuse the cache)", calls)
	}
	if diff := cmp.Diff(want, found); diff != "" {
		t.Fatalf("mismatch (-want +got):\n%s", diff)
	}
}

func TestCachedFallsBackToScanOnCorruptCache(t *testing.T) {
	cachePath := filepath.Join(t.TempDir(), "cache.json")
	// Genuinely malformed JSON, not just the wrong shape.
	if err := os.WriteFile(cachePath, []byte("{not valid json"), 0o600); err != nil {
		t.Fatal(err)
	}

	want := []Found{{Name: "a", Path: "/a"}}
	wantErrs := []error{errors.New("boom")}
	calls := 0
	found, errs := Cached(cachePath, testKey, time.Hour, time.Now, func() ([]Found, []error) {
		calls++
		return want, wantErrs
	})
	if calls != 1 {
		t.Fatalf("calls = %d, want 1", calls)
	}
	if diff := cmp.Diff(want, found); diff != "" {
		t.Fatalf("mismatch (-want +got):\n%s", diff)
	}
	if len(errs) != 1 {
		t.Fatalf("errs = %v, want the scan error", errs)
	}
}

func TestCachedReturnsScanResultWhenCacheUnwritable(t *testing.T) {
	dir := t.TempDir()
	// A regular file where the cache directory goes, so MkdirAll always fails.
	blocker := filepath.Join(dir, "notadir")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	cachePath := filepath.Join(blocker, "cache.json")

	want := []Found{{Name: "a", Path: "/a"}}
	found, errs := Cached(cachePath, testKey, time.Hour, time.Now, func() ([]Found, []error) {
		return want, nil
	})
	if errs != nil {
		t.Fatalf("errs = %v", errs)
	}
	if diff := cmp.Diff(want, found); diff != "" {
		t.Fatalf("mismatch (-want +got):\n%s", diff)
	}
}

func TestCachedServesConflictsFromTheCache(t *testing.T) {
	cachePath := filepath.Join(t.TempDir(), "cache.json")
	want := []Found{{Name: "a", Path: "/a"}}
	found, errs := Cached(cachePath, testKey, time.Hour, time.Now, func() ([]Found, []error) {
		return want, []error{errors.New("duplicate basename")}
	})
	if len(errs) != 1 {
		t.Fatalf("errs = %v, want the scan error", errs)
	}
	if diff := cmp.Diff(want, found); diff != "" {
		t.Fatalf("mismatch (-want +got):\n%s", diff)
	}

	found2, errs2 := Cached(cachePath, testKey, time.Hour, time.Now, func() ([]Found, []error) {
		t.Fatal("scan should not be called for a fresh cache")
		return nil, nil
	})
	if len(errs2) != 1 || errs2[0].Error() != "duplicate basename" {
		t.Fatalf("errs = %v, want the cached conflict message", errs2)
	}
	if diff := cmp.Diff(want, found2); diff != "" {
		t.Fatalf("mismatch (-want +got):\n%s", diff)
	}
}

// A cache written without a conflicts field loads as clean.
func TestCachedLoadsACacheWrittenWithoutConflicts(t *testing.T) {
	cachePath := filepath.Join(t.TempDir(), "cache.json")
	old := `{"version":1,"key":"` + testKey + `","scanned_at":"2024-01-01T00:00:00Z","repos":[{"name":"old","path":"/old"}]}`
	if err := os.WriteFile(cachePath, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	now := func() time.Time { return time.Date(2024, 1, 1, 0, 1, 0, 0, time.UTC) }

	found, errs := Cached(cachePath, testKey, time.Hour, now, func() ([]Found, []error) {
		t.Fatal("scan should not be called for a fresh cache")
		return nil, nil
	})
	if errs != nil {
		t.Fatalf("errs = %v", errs)
	}
	if diff := cmp.Diff([]Found{{Name: "old", Path: "/old"}}, found); diff != "" {
		t.Fatalf("mismatch (-want +got):\n%s", diff)
	}
}

func TestCachedStillWritesCacheOnSuccessfulScan(t *testing.T) {
	cachePath := filepath.Join(t.TempDir(), "cache.json")
	calls := 0
	want := []Found{{Name: "a", Path: "/a"}}
	scan := func() ([]Found, []error) {
		calls++
		return want, nil
	}

	found, errs := Cached(cachePath, testKey, time.Hour, time.Now, scan)
	if errs != nil {
		t.Fatalf("errs = %v", errs)
	}
	if diff := cmp.Diff(want, found); diff != "" {
		t.Fatalf("mismatch (-want +got):\n%s", diff)
	}
	if _, err := os.Stat(cachePath); err != nil {
		t.Fatalf("cache file missing after a successful scan: %v", err)
	}

	found2, errs2 := Cached(cachePath, testKey, time.Hour, time.Now, func() ([]Found, []error) {
		t.Fatal("scan should not be called within ttl of a successful scan")
		return nil, nil
	})
	if calls != 1 {
		t.Fatalf("calls = %d, want 1 (second call must use the cache)", calls)
	}
	if errs2 != nil {
		t.Fatalf("errs = %v", errs2)
	}
	if diff := cmp.Diff(want, found2); diff != "" {
		t.Fatalf("mismatch (-want +got):\n%s", diff)
	}
}

// A cache from an incompatible version is a miss, neither trusted nor fatal.
func TestCachedIgnoresCacheFromAnIncompatibleVersion(t *testing.T) {
	cachePath := filepath.Join(t.TempDir(), "cache.json")
	// Matching key and a fresh ScannedAt, so only the version can force the rescan.
	stale := `{"version":999,"key":"` + testKey + `","scanned_at":"2099-01-01T00:00:00Z","repos":[{"name":"old","path":"/old"}]}`
	if err := os.WriteFile(cachePath, []byte(stale), 0o600); err != nil {
		t.Fatal(err)
	}

	want := []Found{{Name: "fresh", Path: "/fresh"}}
	calls := 0
	found, errs := Cached(cachePath, testKey, time.Hour, time.Now, func() ([]Found, []error) {
		calls++
		return want, nil
	})
	if calls != 1 {
		t.Fatalf("calls = %d, want 1 (an unrecognized version must not be trusted)", calls)
	}
	if errs != nil {
		t.Fatalf("errs = %v", errs)
	}
	if diff := cmp.Diff(want, found); diff != "" {
		t.Fatalf("mismatch (-want +got):\n%s", diff)
	}
}

func TestCachedClearsConflictsOnACleanRescan(t *testing.T) {
	cachePath := filepath.Join(t.TempDir(), "cache.json")
	clock := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	now := func() time.Time { return clock }

	Cached(cachePath, testKey, time.Hour, now, func() ([]Found, []error) {
		return nil, []error{errors.New("duplicate basename")}
	})

	clock = clock.Add(2 * time.Hour) // past ttl, so the fixed tree is rescanned
	fixed := []Found{{Name: "a", Path: "/a"}}
	if _, errs := Cached(cachePath, testKey, time.Hour, now, func() ([]Found, []error) {
		return fixed, nil
	}); errs != nil {
		t.Fatalf("errs = %v", errs)
	}

	clock = clock.Add(time.Minute)
	found, errs := Cached(cachePath, testKey, time.Hour, now, func() ([]Found, []error) {
		t.Fatal("scan should not be called; the rewritten cache is still fresh")
		return nil, nil
	})
	if errs != nil {
		t.Fatalf("errs = %v, want the conflict gone from the cache", errs)
	}
	if diff := cmp.Diff(fixed, found); diff != "" {
		t.Fatalf("mismatch (-want +got):\n%s", diff)
	}
}
