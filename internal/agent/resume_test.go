package agent

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/petersng/bosun/internal/config"
)

// Claude resumes only with a transcript for the
// directory, an agent without a check always resumes, and [] turns it off.
func TestCanResume(t *testing.T) {
	claudeDir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", claudeDir)
	worktree := t.TempDir()

	claude := mustResolve(t, "claude", config.Agent{})
	if claude.CanResume(worktree) {
		t.Error("claude resumes with no transcript, want a fresh start")
	}
	project := ClaudeProjectDir(claudeDir, worktree)
	if err := os.MkdirAll(project, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, "s.jsonl"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if !claude.CanResume(worktree) {
		t.Error("claude does not resume with a transcript present")
	}
	if want := []string{"claude", "--continue"}; !slices.Equal(claude.ResumeArgv(), want) {
		t.Errorf("ResumeArgv = %v, want %v", claude.ResumeArgv(), want)
	}

	off := mustResolve(t, "claude", config.Agent{ResumeArgs: []string{}})
	if off.CanResume(worktree) {
		t.Error("resume_args = [] still resumes")
	}

	custom := mustResolve(t, "mine", config.Agent{ResumeArgs: []string{"--last"}})
	if !custom.CanResume(t.TempDir()) {
		t.Error("an agent with resume_args and no check does not resume")
	}
}
