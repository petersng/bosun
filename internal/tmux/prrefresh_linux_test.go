package tmux

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/petersng/bosun/internal/testutil"
)

// TestPRRefreshKeyRerunsTheBarOnceTheFetchLands presses the PR refresh key on a
// real client: a fetch that lands reruns the status job at once, well inside its
// hour-long interval, and one that fails says so. tmux runs a job at most once
// a second, so the fetch outlasts one; it lingers after writing its file, so the
// count taken then precedes the rerun. tmux also reruns the job by itself a few
// seconds after attaching, so the wait for the rerun stays short.
func TestPRRefreshKeyRerunsTheBarOnceTheFetchLands(t *testing.T) {
	for _, tc := range []struct {
		name   string
		code   int
		reruns bool
	}{
		{"fetched", 0, true},
		{"failed", 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newTestClient(t)
			dir := t.TempDir()
			c.ConfPath = filepath.Join(dir, "tmux.conf")
			refresh := writeScript(t, dir, "refresh", fmt.Sprintf("sleep 1.1\necho \"$1\" > %s/refreshed\nsleep 0.3\nexit %d\n", dir, tc.code))
			runs := filepath.Join(dir, "runs")
			bar := writeScript(t, dir, "bar", fmt.Sprintf("echo run >> %s\necho bar\n", runs))
			opts := ConfOptions{
				DetachKey: []string{"C-]"}, PRRefreshKey: []string{"M-r"}, PRRefreshCommand: []string{refresh},
				Status: StatusBar{Command: []string{bar}, Interval: time.Hour}, UserConfPath: filepath.Join(dir, "user.conf"),
			}
			if err := EnsureConf(ctx(t), c, c.ConfPath, opts); err != nil {
				t.Fatalf("EnsureConf: %v", err)
			}
			session := SessionPrefix + "demo"
			newSession(t, c, session, 80, 20, "cat")
			p := testutil.StartPTY(t, []string{"tmux", "-L", c.Socket, "attach", "-t", SessionTarget(session)}, clientEnv(), 100, 30)
			waitForClient(t, c, session)
			testutil.WaitUntil(t, 5*time.Second, "the bar never ran", func() bool { return barRuns(runs) > 0 })

			sendKey(t, c, clientNames(t, c, session)[0], "M-r")
			waitForFile(t, filepath.Join(dir, "refreshed"), session+"\n")
			before := barRuns(runs)
			if tc.reruns {
				testutil.WaitUntil(t, 2*time.Second, "the bar did not rerun after the fetch", func() bool {
					return barRuns(runs) > before
				})
				return
			}
			waitForOutput(t, p, "could not refresh pull requests")
		})
	}
}

// writeScript writes an executable sh script named name into dir.
func writeScript(t *testing.T, dir, name, body string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

// barRuns counts the status job's runs so far.
func barRuns(path string) int {
	got, _ := os.ReadFile(path)
	return strings.Count(string(got), "run\n")
}
