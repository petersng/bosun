package agent

import (
	"os"
	"path/filepath"
	"regexp"
)

// projectDirChars are what Claude Code replaces with "-" when it names a
// working directory's transcript folder.
var projectDirChars = regexp.MustCompile(`[^a-zA-Z0-9]`)

// ClaudeDir is Claude Code's config directory: $CLAUDE_CONFIG_DIR, else
// ~/.claude, both read through getenv.
func ClaudeDir(getenv func(string) string) string {
	if dir := getenv("CLAUDE_CONFIG_DIR"); dir != "" {
		return dir
	}
	return filepath.Join(getenv("HOME"), ".claude")
}

// ClaudeProjectDir is the folder holding Claude Code's transcripts for
// conversations started in dir.
func ClaudeProjectDir(claudeDir, dir string) string {
	return filepath.Join(claudeDir, "projects", projectDirChars.ReplaceAllString(dir, "-"))
}

// ClaudeTranscripts lists Claude Code's transcript files for conversations
// started in dir.
func ClaudeTranscripts(claudeDir, dir string) []string {
	matches, _ := filepath.Glob(filepath.Join(ClaudeProjectDir(claudeDir, dir), "*.jsonl"))
	return matches
}

// claudeHasConversation reports whether claude has a conversation in dir for
// --continue to pick up, since --continue with none exits at once.
func claudeHasConversation(getenv func(string) string, dir string) bool {
	return len(ClaudeTranscripts(ClaudeDir(getenv), dir)) > 0
}

// CanResume reports whether d has resume_args and, if it checks, a
// conversation in dir to resume.
func (d Definition) CanResume(dir string) bool {
	if len(d.ResumeArgs) == 0 {
		return false
	}
	return d.hasConversation == nil || d.hasConversation(os.Getenv, dir)
}

// ResumeArgv is the argv that continues d's last conversation, with no prompt.
func (d Definition) ResumeArgv() []string {
	return append(d.baseArgv(), d.ResumeArgs...)
}
