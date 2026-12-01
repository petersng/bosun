// Package agent resolves agent definitions and builds the argv to launch one.
package agent

import (
	"time"

	"github.com/petersng/bosun/internal/config"
)

// presets are built-in, config-overridable agent definitions. capture-pane
// strips trailing spaces, so no pattern may depend on one.
var presets = map[string]Definition{
	"claude": {
		Cmd:             "claude",
		PromptMode:      config.PromptModeArgv,
		PromptArgs:      []string{promptPlaceholder},
		WaitingRaw:      []string{`\(y/n\)`, `Do you want`, `❯ 1\.`},
		BusyRaw:         []string{`esc to interrupt`},
		AddDirArgs:      []string{"--allowedTools", claudeRule("Read"), claudeRule("Edit")},
		ResumeArgs:      []string{"--continue"},
		hasConversation: claudeHasConversation,
		// A persisted check would become the next check's newest transcript.
		LabelModel: "haiku",
		LabelCmd: []string{
			"claude", "-p", "--no-session-persistence", "--model", modelPlaceholder,
			"--tools=", promptPlaceholder,
		},
	},
	// codex swallows a typed prompt's Enter as a paste burst, so the prompt goes
	// in argv. The bell condition is always since bosun's tmux sends no focus events.
	"codex": {
		Cmd: "codex",
		Args: []string{
			"-c", "tui.notifications=true",
			"-c", "tui.notification_method=bel",
			"-c", "tui.notification_condition=always",
		},
		PromptMode: config.PromptModeArgv,
		PromptArgs: []string{promptPlaceholder},
		WaitingRaw: []string{`Trust and continue`, `Press enter to confirm or esc to cancel`},
		BusyRaw:    []string{`esc to interrupt`},
		// --ephemeral keeps topic checks out of codex's session history.
		LabelModel: "gpt-6-luna",
		LabelCmd: []string{
			"codex", "exec", "-m", modelPlaceholder,
			"--ephemeral", "--skip-git-repo-check", "-s", "read-only", promptPlaceholder,
		},
	},
	"gemini": {
		Cmd:        "gemini",
		PromptMode: config.PromptModeSendKeys,
		ReadyRaw:   `>\s*$`,
		WaitingRaw: []string{`\(y/n\)`, `Apply this change\?`},
		// No LabelModel: set one to turn its topic checks on.
		LabelCmd: []string{"gemini", "-m", modelPlaceholder, "-p", promptPlaceholder},
	},
	"aider": {
		Cmd:        "aider",
		PromptMode: config.PromptModeSendKeys,
		ReadyRaw:   `>\s*$`,
		WaitingRaw: []string{`\(Y\)es/\(N\)o`, `Add .* to the chat\?`},
	},
	"opencode": {
		Cmd:        "opencode",
		PromptMode: config.PromptModeSendKeys,
		ReadyRaw:   `>\s*$`,
		WaitingRaw: []string{`\(y/n\)`},
	},
}

// modelPlaceholder in a LabelCmd is replaced with the agent's LabelModel.
const modelPlaceholder = "{model}"

// dirPlaceholder in AddDirArgs is replaced with the task's uploads directory.
const dirPlaceholder = "{dir}"

// claudeRule is a claude permission rule allowing tool on everything in the
// uploads directory. Rules stand in for --add-dir, which asks to trust each
// new folder. The leading slash matters: "//path" is absolute in a rule, while
// "/path" is relative to the project.
func claudeRule(tool string) string {
	return tool + "(/" + dirPlaceholder + "/**)"
}

// defaultReadyTimeout bounds the wait for a send_keys agent to draw its
// prompt before Bosun types into it.
const defaultReadyTimeout = 20 * time.Second
