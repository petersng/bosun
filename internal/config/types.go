// Package config decodes and validates the user's config.toml.
package config

import (
	"fmt"
	"strings"
	"time"

	"github.com/petersng/bosun/internal/gh"
	"github.com/petersng/bosun/internal/keymap"
	"github.com/petersng/bosun/internal/tmux"
)

// Duration wraps time.Duration so TOML strings like "2s" decode.
type Duration time.Duration

// UnmarshalText implements encoding.TextUnmarshaler.
func (d *Duration) UnmarshalText(text []byte) error {
	parsed, err := time.ParseDuration(string(text))
	if err != nil {
		return fmt.Errorf("invalid duration %q: %w", text, err)
	}
	*d = Duration(parsed)
	return nil
}

// TmuxKeys is one attached-session action's keys in tmux notation, decoded
// from a string or a list.
type TmuxKeys []string

// UnmarshalTOML decodes a string as one key and an array as several.
func (k *TmuxKeys) UnmarshalTOML(value any) error {
	switch v := value.(type) {
	case string:
		*k = TmuxKeys{v}
	case []any:
		keys := make(TmuxKeys, 0, len(v))
		for _, item := range v {
			key, ok := item.(string)
			if !ok {
				return fmt.Errorf("key %v must be a string", item)
			}
			keys = append(keys, key)
		}
		*k = keys
	default:
		return fmt.Errorf("must be a key or a list of keys, got %v", value)
	}
	return nil
}

// String names the keys for prose, such as "C-] or M-q".
func (k TmuxKeys) String() string { return k.Join(" or ") }

// Join names the keys separated by sep, such as "C-]/M-q" for a menu.
func (k TmuxKeys) Join(sep string) string { return strings.Join(k, sep) }

// First is the first key, or "" when none is bound.
func (k TmuxKeys) First() string {
	if len(k) == 0 {
		return ""
	}
	return k[0]
}

// StringOrNone is String, or "none" when no key is bound.
func (k TmuxKeys) StringOrNone() string {
	if len(k) == 0 {
		return "none"
	}
	return k.String()
}

// AutoName is how a task with no name of its own gets a label.
type AutoName string

const (
	// AutoNameFollow labels from the agent's title and relabels on a
	// definite topic change.
	AutoNameFollow AutoName = "follow"
	// AutoNameSuggest labels like follow but only suggests a topic change.
	AutoNameSuggest AutoName = "suggest"
	// AutoNameTitle labels from the agent's title or prompt, never checking
	// the topic.
	AutoNameTitle AutoName = "title"
	// AutoNameOff leaves an unnamed task on its slug.
	AutoNameOff AutoName = "off"
)

// UnmarshalTOML accepts a mode name, or a bool: true is follow, false off.
func (a *AutoName) UnmarshalTOML(value any) error {
	switch v := value.(type) {
	case bool:
		*a = AutoNameOff
		if v {
			*a = AutoNameFollow
		}
	case string:
		*a = AutoName(v)
	default:
		return fmt.Errorf("must be follow, suggest, title or false, got %v", value)
	}
	return nil
}

// Valid reports whether a is one of the modes.
func (a AutoName) Valid() bool {
	switch a {
	case AutoNameFollow, AutoNameSuggest, AutoNameTitle, AutoNameOff:
		return true
	}
	return false
}

// Labels reports whether a mode labels unnamed tasks; the zero value does not.
func (a AutoName) Labels() bool { return a != AutoNameOff && a != "" }

// ChecksTopic reports whether a mode runs topic checks.
func (a AutoName) ChecksTopic() bool { return a == AutoNameFollow || a == AutoNameSuggest }

// Repo is one git repository Bosun manages.
type Repo struct {
	Name  string   `toml:"name"`
	Path  string   `toml:"path"`
	Setup []string `toml:"setup"`
	Copy  []string `toml:"copy"`

	// SetupDeclared and CopyDeclared record whether the key was present, set
	// from repoPresence, which needs a matching field.
	SetupDeclared bool `toml:"-"`
	CopyDeclared  bool `toml:"-"`

	// Declared marks an explicit [[repo]] entry, the trust gate for .bosun.toml.
	Declared bool `toml:"-"`
}

// Workspace is a named group of declared repos worked on together.
type Workspace struct {
	Name    string   `toml:"name"`
	Repos   []string `toml:"repos"`
	Primary string   `toml:"primary"`
}

// PromptMode is how a prompt reaches a new agent: argv, stdin, or typed.
type PromptMode string

const (
	PromptModeArgv     PromptMode = "argv"
	PromptModeStdin    PromptMode = "stdin"
	PromptModeSendKeys PromptMode = "send_keys"
)

// Valid reports whether m is one of the three modes; the zero value is not.
func (m PromptMode) Valid() bool {
	switch m {
	case PromptModeArgv, PromptModeStdin, PromptModeSendKeys:
		return true
	default:
		return false
	}
}

// NeedsPromptArgs reports whether m requires {prompt} in prompt_args, which
// only argv mode does.
func (m PromptMode) NeedsPromptArgs() bool {
	return m == PromptModeArgv
}

// Agent overrides a built-in preset; an empty field falls through to it.
type Agent struct {
	Cmd             string            `toml:"cmd"`
	Args            []string          `toml:"args"`
	Env             map[string]string `toml:"env"`
	PromptMode      PromptMode        `toml:"prompt_mode"`
	PromptArgs      []string          `toml:"prompt_args"`
	ReadyPattern    string            `toml:"ready_pattern"`
	ReadyTimeout    Duration          `toml:"ready_timeout"`
	BusyPatterns    []string          `toml:"busy_patterns"`
	WaitingPatterns []string          `toml:"waiting_patterns"`

	// LabelModel is the model a topic check runs on, "" turning checks off;
	// nil keeps the preset's. LabelCmd runs the check, {model} in it
	// replaced with LabelModel.
	LabelModel *string  `toml:"label_model"`
	LabelCmd   []string `toml:"label_cmd"`

	// AddDirArgs grant the agent access to the task's uploads, {dir} in
	// them replaced with that directory; nil keeps the preset's, [] drops it.
	AddDirArgs []string `toml:"add_dir_args"`

	// ResumeArgs replace the prompt on a restart to continue the agent's
	// last conversation; nil keeps the preset's, [] always starts fresh.
	ResumeArgs []string `toml:"resume_args"`
}

// PR holds what the pr command needs.
type PR struct {
	BodyTemplate string   `toml:"body_template"`
	Labels       []string `toml:"labels"`
}

// Config is the whole file after decoding. Paths are expanded in validation,
// so diagnostics quote what the user wrote.
type Config struct {
	WorktreeRoot      string `toml:"worktree_root"`
	BranchPrefix      string `toml:"branch_prefix"`
	DefaultAgent      string `toml:"default_agent"`
	DefaultBase       string `toml:"default_base"`
	FetchBeforeCreate bool   `toml:"fetch_before_create"`

	PollInterval Duration `toml:"poll_interval"`
	GitInterval  Duration `toml:"git_interval"`
	IdleAfter    Duration `toml:"idle_after"`
	SetupTimeout Duration `toml:"setup_timeout"`

	// Notify turns on bell monitoring and the notify hook. NotifyCommand is the
	// user's own notifier; NotifyCooldown collapses a burst of bells into one.
	Notify         bool     `toml:"notify"`
	NotifyCommand  []string `toml:"notify_command"`
	NotifyCooldown Duration `toml:"notify_cooldown"`

	// AutoName labels an unnamed task from its agent's title or prompt, and in
	// follow or suggest mode checks for a topic change every TopicInterval.
	AutoName      AutoName `toml:"auto_name"`
	TopicInterval Duration `toml:"topic_interval"`

	// PRStatus turns the PR bar's GitHub fetching on; PRInterval paces it.
	PRStatus   bool     `toml:"pr_status"`
	PRInterval Duration `toml:"pr_interval"`

	TmuxSocket  string   `toml:"tmux_socket"`
	DetachKey   TmuxKeys `toml:"detach_key"`
	TerminalKey TmuxKeys `toml:"terminal_key"`

	// NextKey and PrevKey cycle an attached client through task sessions.
	NextKey TmuxKeys `toml:"next_key"`
	PrevKey TmuxKeys `toml:"prev_key"`

	// PRKey opens a popup of the attached task's branches and their pull requests.
	PRKey TmuxKeys `toml:"pr_key"`

	// RenameKey opens a popup naming the attached task.
	RenameKey TmuxKeys `toml:"rename_key"`

	// FilesKey opens the attached task's changed-files popup.
	FilesKey TmuxKeys `toml:"files_key"`

	// LazygitKey opens lazygit in the attached task's primary worktree.
	LazygitKey TmuxKeys `toml:"lazygit_key"`

	// UploadKey shows and copies the attached task's upload link.
	UploadKey TmuxKeys `toml:"upload_key"`

	// ActKey opens a popup of the actions the attached task's PR state calls for.
	ActKey TmuxKeys `toml:"act_key"`

	// HelpKey opens a popup listing every key bound while attached.
	HelpKey TmuxKeys `toml:"help_key"`

	// FlagKey flags the attached task for later and leaves the session.
	FlagKey TmuxKeys `toml:"flag_key"`

	// PRRefreshKey fetches the attached task's pull requests from GitHub now.
	PRRefreshKey TmuxKeys `toml:"pr_refresh_key"`

	// MergeMethod is one of gh.MergeMethods.
	MergeMethod string `toml:"merge_method"`

	// UploadURLBase is the laptop side of the upload server's ssh forward.
	UploadURLBase string `toml:"upload_url_base"`

	// Keys is [keys] as decoded, any shape, so validation can name a malformed
	// entry. Bindings is its resolution, nil (the defaults) before validation.
	Keys     any             `toml:"keys"`
	Bindings keymap.Bindings `toml:"-"`

	// TerminalWidth and TerminalHeight size the shell popup in percent.
	// TerminalFullBelow goes full screen below that many columns, 0 never.
	TerminalWidth     int `toml:"terminal_width"`
	TerminalHeight    int `toml:"terminal_height"`
	TerminalFullBelow int `toml:"terminal_full_below"`

	// FilesWidth, FilesHeight and FilesFullBelow size the files popup the same way.
	FilesWidth     int `toml:"files_width"`
	FilesHeight    int `toml:"files_height"`
	FilesFullBelow int `toml:"files_full_below"`

	// LazygitWidth, LazygitHeight and LazygitFullBelow size lazygit the same way.
	LazygitWidth     int `toml:"lazygit_width"`
	LazygitHeight    int `toml:"lazygit_height"`
	LazygitFullBelow int `toml:"lazygit_full_below"`

	// Editor opens a file from the files popup via "sh -c" with the path as
	// "$1". Empty falls back to $VISUAL, then $EDITOR, then vi.
	Editor string `toml:"editor"`

	// declared holds every dotted key path the file set, so a colliding
	// default only warns while a declared collision errors. Set by Decode.
	declared map[string]bool

	PreviewRatio   float64 `toml:"preview_ratio"`
	PreviewMinRows int     `toml:"preview_min_rows"`
	ListMinRows    int     `toml:"list_min_rows"`
	PreviewMaxFPS  int     `toml:"preview_max_fps"`

	// SelectedRowColor fills the selected row: an ANSI code 0-255, #rgb or
	// #rrggbb, or "none". The default is dark since text keeps its color.
	SelectedRowColor string `toml:"selected_row_color"`

	ScanRoots  []string `toml:"scan_roots"`
	ScanDepth  int      `toml:"scan_depth"`
	ScanIgnore []string `toml:"scan_ignore"`

	Repos      []Repo           `toml:"repo"`
	Workspaces []Workspace      `toml:"workspace"`
	Agents     map[string]Agent `toml:"agent"`
	PR         PR               `toml:"pr"`
}

// defaultUploadURLBase is the default ssh forward's address on the laptop.
const defaultUploadURLBase = "http://localhost:7780"

// Defaults returns a Config with every defaultable field populated, for
// decoding on top of and for callers without a loaded config.
func Defaults() Config {
	return Config{
		DefaultAgent:      "claude",
		DefaultBase:       "main",
		PollInterval:      Duration(2 * time.Second),
		GitInterval:       Duration(10 * time.Second),
		IdleAfter:         Duration(30 * time.Second),
		Notify:            true,
		NotifyCooldown:    Duration(5 * time.Second),
		AutoName:          AutoNameFollow,
		TopicInterval:     Duration(30 * time.Minute),
		PRStatus:          true,
		PRInterval:        Duration(10 * time.Second),
		TmuxSocket:        "bosun",
		DetachKey:         TmuxKeys{"C-]"},
		TerminalKey:       TmuxKeys{"C-\\"},
		NextKey:           TmuxKeys{"M-."},
		PrevKey:           TmuxKeys{"M-,"},
		PRKey:             TmuxKeys{"M-g"},
		RenameKey:         TmuxKeys{"M-n"},
		FilesKey:          TmuxKeys{"M-e"},
		LazygitKey:        TmuxKeys{"M-l"},
		UploadKey:         TmuxKeys{"M-u"},
		ActKey:            TmuxKeys{"M-a"},
		HelpKey:           TmuxKeys{"M-?"},
		FlagKey:           TmuxKeys{"M-x"},
		PRRefreshKey:      TmuxKeys{"M-r"},
		MergeMethod:       gh.MergeSquash,
		UploadURLBase:     defaultUploadURLBase,
		TerminalWidth:     tmux.DefaultPopupSize.WidthPercent,
		TerminalHeight:    tmux.DefaultPopupSize.HeightPercent,
		TerminalFullBelow: tmux.DefaultPopupSize.FullBelowCols,
		FilesWidth:        tmux.DefaultPopupSize.WidthPercent,
		FilesHeight:       tmux.DefaultPopupSize.HeightPercent,
		FilesFullBelow:    tmux.DefaultPopupSize.FullBelowCols,
		LazygitWidth:      tmux.DefaultPopupSize.WidthPercent,
		LazygitHeight:     tmux.DefaultPopupSize.HeightPercent,
		LazygitFullBelow:  tmux.DefaultPopupSize.FullBelowCols,
		PreviewRatio:      0.6,
		PreviewMinRows:    6,
		ListMinRows:       5,
		PreviewMaxFPS:     30,
		SelectedRowColor:  "54",
		ScanDepth:         2,
		Agents:            map[string]Agent{},
	}
}
