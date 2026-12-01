package testutil

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Under HermeticGitEnv a commit detaches no `git maintenance run --auto`.
func TestHermeticGitEnvRunsNoBackgroundMaintenance(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	HermeticGitEnv(t)
	dir := t.TempDir()
	RunGit(t, dir, "init", "-b", "main")
	RunGit(t, dir, "config", "user.email", "test@example.com")
	RunGit(t, dir, "config", "user.name", "Test")

	trace := filepath.Join(t.TempDir(), "trace.json")
	t.Setenv("GIT_TRACE2_EVENT", trace)
	RunGit(t, dir, "commit", "--allow-empty", "-m", "init")

	data, err := os.ReadFile(trace)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), `"maintenance","run"`) {
		t.Errorf("commit started background maintenance:\n%s", data)
	}
}

func TestHermeticGitEnvironMatchesHermeticGitEnv(t *testing.T) {
	HermeticGitEnv(t)
	for _, kv := range HermeticGitEnviron() {
		key, value, _ := strings.Cut(kv, "=")
		if got := os.Getenv(key); got != value {
			t.Errorf("%s = %q under HermeticGitEnv, want %q as HermeticGitEnviron has it", key, got, value)
		}
	}
}
