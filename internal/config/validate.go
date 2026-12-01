package config

import (
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"regexp/syntax"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/petersng/bosun/internal/gh"
	"github.com/petersng/bosun/internal/git"
	"github.com/petersng/bosun/internal/keymap"
	"github.com/petersng/bosun/internal/paths"
	"github.com/petersng/bosun/internal/tmux"
)

// Diagnostic is one problem keyed by TOML path, with its 1-based Line or 0.
type Diagnostic struct {
	Key     string
	Message string
	Line    int
}

// Where renders the key, plus ":<line>" when known.
func (d Diagnostic) Where() string {
	if d.Line == 0 {
		return d.Key
	}
	return fmt.Sprintf("%s:%d", d.Key, d.Line)
}

// Diagnostics separates problems that make the config unusable from partial
// ones. lines gives every diagnostic a position without callers passing one.
type Diagnostics struct {
	Errors   []Diagnostic
	Warnings []Diagnostic

	lines map[string]int
}

func (d *Diagnostics) errf(key, format string, a ...any) {
	d.Errors = append(d.Errors, d.at(key, format, a...))
}

func (d *Diagnostics) warnf(key, format string, a ...any) {
	d.Warnings = append(d.Warnings, d.at(key, format, a...))
}

// at builds a diagnostic at key's line, else the innermost enclosing table's,
// since a synthetic key like repo.backend.path may never be spelled out.
func (d *Diagnostics) at(key, format string, a ...any) Diagnostic {
	diag := Diagnostic{Key: key, Message: fmt.Sprintf(format, a...)}
	for path := key; path != ""; path = parentKey(path) {
		if line, ok := d.lines[path]; ok {
			diag.Line = line
			break
		}
	}
	return diag
}

// parentKey drops the last segment of a dotted TOML path.
func parentKey(path string) string {
	if cut := strings.LastIndex(path, "."); cut >= 0 {
		return path[:cut]
	}
	return ""
}

// HasErrors reports whether any diagnostic makes the config unusable.
func (d Diagnostics) HasErrors() bool { return len(d.Errors) > 0 }

// tmuxKeyPattern is the root-table key allowlist. It excludes control letters
// panes need (c d h i j m q s z), C-[ (sent as Escape), and ; and ', which
// would end the conf's quoted binding early.
var tmuxKeyPattern = regexp.MustCompile(`^M-[A-Za-z0-9,./?\[\]-]$|^C-[abefgklnoprtuvwxy\\\]]$|^F([1-9]|1[0-2])$`)

// legacyKeyPattern is a looser rule only detach_key falls back to, with a warning.
var legacyKeyPattern = regexp.MustCompile(`^(C-|M-)[A-Za-z0-9\[\],./-]$|^F([1-9]|1[0-2])$`)

// rootKey is one root-table action: its config key, where its keys live, and
// what it does.
type rootKey struct {
	name        string
	value       *TmuxKeys
	description string
}

// rootKeys lists cfg's root-table actions, detach_key first so it always
// keeps its keys.
func rootKeys(cfg *Config) []rootKey {
	return []rootKey{
		{"detach_key", &cfg.DetachKey, "back to wherever you attached from"},
		{"terminal_key", &cfg.TerminalKey, "the task's shell, in a popup"},
		{"next_key", &cfg.NextKey, "next task"},
		{"prev_key", &cfg.PrevKey, "previous task"},
		{"pr_key", &cfg.PRKey, "the task's branches and pull requests"},
		{"rename_key", &cfg.RenameKey, "name the task"},
		{"files_key", &cfg.FilesKey, "the task's changed files, in a popup"},
		{"lazygit_key", &cfg.LazygitKey, "lazygit in the task's worktree, in a popup"},
		{"upload_key", &cfg.UploadKey, "the task's upload link, copied"},
		{"act_key", &cfg.ActKey, "act on the pull request actions above"},
		{"help_key", &cfg.HelpKey, "this help"},
		{"flag_key", &cfg.FlagKey, "flag the task for later and go back"},
		{"pr_refresh_key", &cfg.PRRefreshKey, "fetch the task's pull requests from GitHub now"},
	}
}

// AttachedKey is one setting bound while attached to a task, its keys, and
// what it does.
type AttachedKey struct {
	Setting     string
	Keys        TmuxKeys
	Description string
}

// AttachedKeys lists the settings bound while attached, detach_key first.
func (c *Config) AttachedKeys() []AttachedKey {
	var keys []AttachedKey
	for _, k := range rootKeys(c) {
		keys = append(keys, AttachedKey{Setting: k.name, Keys: *k.value, Description: k.description})
	}
	return keys
}

// validateRootKeys checks every root-table key; only detach_key may use the
// legacy rule and must keep a key. The earlier binding wins a collision: a
// declared one errors, a default one only leaves that key unbound.
func validateRootKeys(cfg *Config, diag *Diagnostics) {
	taken := map[string]string{}
	for _, k := range rootKeys(cfg) {
		detach := k.name == "detach_key"
		if detach && len(*k.value) == 0 {
			diag.errf(k.name, "must name at least one key")
		}
		var kept TmuxKeys
		for _, key := range *k.value {
			switch {
			case tmuxKeyPattern.MatchString(key):
			case detach && legacyKeyPattern.MatchString(key):
				diag.warnf(k.name, "%q may not fire in every terminal or takes a key agents need, %s", key, keyRule)
			default:
				diag.errf(k.name, "%q is not a supported key, %s", key, keyRule)
				continue
			}
			switch other, clash := taken[key]; {
			case !clash:
				taken[key] = k.name
				kept = append(kept, key)
			case other == k.name:
				diag.errf(k.name, "lists %q twice", key)
			case cfg.declared[k.name]:
				diag.errf(k.name, "must differ from %s %q", other, key)
			default:
				diag.warnf(k.name, "the default %q is also %s, so nothing is bound to it; set %s to another key", key, other, k.name)
			}
		}
		*k.value = kept
	}
}

// validateKeys resolves [keys.<screen>] into cfg.Bindings. The tool keys and
// detach_key are reserved in the files popup, since tmux answers them first.
func validateKeys(cfg *Config, diag *Diagnostics) {
	// In the order a later one claims a shared Bubble Tea key.
	reserved := []rootKey{
		{name: "files_key", value: &cfg.FilesKey},
		{name: "detach_key", value: &cfg.DetachKey},
		{name: "terminal_key", value: &cfg.TerminalKey},
		{name: "lazygit_key", value: &cfg.LazygitKey},
	}
	files := map[string]string{}
	for _, k := range reserved {
		for _, key := range *k.value {
			files[keymap.FromTmux(key)] = k.name
		}
	}
	bindings, problems := keymap.Resolve(keyTables(cfg.Keys, diag), keymap.Reserved{keymap.ScreenFiles: files})
	cfg.Bindings = bindings
	for _, p := range problems {
		if p.Warning {
			diag.warnf(p.Key, "%s", p.Message)
		} else {
			diag.errf(p.Key, "%s", p.Message)
		}
	}
}

// keyTables reads [keys] into keymap.Tables, reporting and skipping bad shapes.
func keyTables(raw any, diag *Diagnostics) keymap.Tables {
	if raw == nil {
		return nil
	}
	screens, ok := raw.(map[string]any)
	if !ok {
		diag.errf("keys", "must be a table of [keys.<screen>] tables, such as [keys.dashboard]")
		return nil
	}
	out := keymap.Tables{}
	for _, screen := range slices.Sorted(maps.Keys(screens)) {
		actions, ok := screens[screen].(map[string]any)
		if !ok {
			diag.errf("keys."+keymap.Segment(screen), "must be a table of actions, such as [keys.dashboard] with stop = [\"z\"]")
			continue
		}
		table := map[keymap.ActionName][]string{}
		for _, action := range slices.Sorted(maps.Keys(actions)) {
			if keys, ok := stringList(actions[action]); ok {
				table[keymap.ActionName(action)] = keys
			} else {
				diag.errf("keys."+keymap.Segment(screen)+"."+keymap.Segment(action), `must be a list of key names, such as ["z"]`)
			}
		}
		out[keymap.ScreenName(screen)] = table
	}
	return out
}

// stringList reads a decoded TOML array whose every element is a string.
func stringList(v any) ([]string, bool) {
	items, ok := v.([]any)
	if !ok {
		return nil, false
	}
	out := make([]string, len(items))
	for i, item := range items {
		if out[i], ok = item.(string); !ok {
			return nil, false
		}
	}
	return out, true
}

// keyRule states tmuxKeyPattern in prose for a refused key.
const keyRule = `use M- with a letter, a digit or one of , . / ? [ ] -, C- with a letter other than c d h i j m q s z, C-\, C-] or F1 to F12`

// ColorNone is the color value meaning no color. It lives here since config
// cannot import the packages that render.
const ColorNone = "none"

// maxColorCode is the highest ANSI code the 256-color palette holds.
const maxColorCode = 255

// hexColorPattern is the other spelling a color may take.
var hexColorPattern = regexp.MustCompile(`^#[0-9a-fA-F]{3}([0-9a-fA-F]{3})?$`)

// colorRule states validColor in prose, for the same reason keyRule does.
const colorRule = `use an ANSI code 0 to 255, a #rgb or #rrggbb hex, or "none"`

// validColor reports whether v is an ANSI code 0-255, #rgb, #rrggbb or ColorNone.
func validColor(v string) bool {
	if n, err := strconv.Atoi(v); err == nil {
		return n >= 0 && n <= maxColorCode
	}
	return v == ColorNone || hexColorPattern.MatchString(v)
}

// Load decodes, expands and validates the config, returning it even with
// errors so doctor can report; a non-nil error means it could not be parsed.
func Load(configPath, home string) (*Config, Diagnostics, error) {
	cfg, src, err := Decode(configPath)
	if err != nil {
		return nil, Diagnostics{}, err
	}
	diag := Diagnostics{lines: src.Lines}
	for _, key := range src.Undecoded {
		// [keys] decodes as any, which the TOML decoder never marks decoded;
		// keyTables names its unknown entries instead.
		if key == "keys" || strings.HasPrefix(key, "keys.") {
			continue
		}
		diag.errf(key, "unknown key, check the spelling")
	}
	validateScalars(cfg, home, &diag)
	declared, dropped := validateRepos(cfg, home, &diag)
	validateWorkspaces(cfg, declared, dropped, &diag)
	validateAgents(cfg, &diag)

	if cfg.PR.BodyTemplate != "" {
		cfg.PR.BodyTemplate = paths.Expand(cfg.PR.BodyTemplate, home)
	}
	// Only the program word: a ~ in an argument may be text the notifier shows.
	if len(cfg.NotifyCommand) > 0 {
		cfg.NotifyCommand[0] = paths.Expand(cfg.NotifyCommand[0], home)
	}
	return cfg, diag, nil
}

func validateScalars(cfg *Config, home string, diag *Diagnostics) {
	// A bad worktree_root is an error since it decides where work lives. A
	// relative one is refused, as the cwd varies by where bosun runs, and "/"
	// since repo discovery skips everything under the worktree root.
	if cfg.WorktreeRoot != "" {
		expanded := paths.Expand(cfg.WorktreeRoot, home)
		switch {
		case !filepath.IsAbs(expanded):
			diag.errf("worktree_root", "must be absolute, got %q", expanded)
		case filepath.Clean(expanded) == "/":
			diag.errf("worktree_root", "must not be the filesystem root, got %q", cfg.WorktreeRoot)
		default:
			cfg.WorktreeRoot = expanded
		}
	}

	// A missing scan root would otherwise silently leave the picker empty.
	for i, root := range cfg.ScanRoots {
		expanded := paths.Expand(root, home)
		if !filepath.IsAbs(expanded) {
			diag.errf("scan_roots", "must be absolute, got %q", root)
			continue
		}
		cfg.ScanRoots[i] = expanded
		info, err := os.Stat(expanded)
		switch {
		case err != nil:
			diag.warnf("scan_roots", "%s is unreachable, nothing will be discovered under it: %v", expanded, err)
		case !info.IsDir():
			diag.warnf("scan_roots", "%s is not a directory, nothing will be discovered under it", expanded)
		}
	}

	if cfg.PreviewRatio <= 0 || cfg.PreviewRatio >= 1 {
		diag.errf("preview_ratio", "must be between 0 and 1 exclusive, got %v", cfg.PreviewRatio)
	}
	for _, f := range []struct {
		key string
		val int
	}{
		{"preview_min_rows", cfg.PreviewMinRows},
		{"list_min_rows", cfg.ListMinRows},
		{"preview_max_fps", cfg.PreviewMaxFPS},
		{"scan_depth", cfg.ScanDepth},
	} {
		if f.val < 1 {
			diag.errf(f.key, "must be at least 1, got %d", f.val)
		}
	}
	for _, f := range []struct {
		key string
		val Duration
	}{
		{"poll_interval", cfg.PollInterval},
		{"git_interval", cfg.GitInterval},
		{"idle_after", cfg.IdleAfter},
		{"pr_interval", cfg.PRInterval},
		{"topic_interval", cfg.TopicInterval},
	} {
		if time.Duration(f.val) <= 0 {
			diag.errf(f.key, "must be positive, got %v", time.Duration(f.val))
		}
	}
	if !cfg.AutoName.Valid() {
		diag.errf("auto_name", "must be follow, suggest, title or false, got %q", cfg.AutoName)
	}
	if !slices.Contains(gh.MergeMethods, cfg.MergeMethod) {
		diag.errf("merge_method", "must be %s, %s or %s, got %q", gh.MergeSquash, gh.MergeMerge, gh.MergeRebase, cfg.MergeMethod)
	}
	// A zero cooldown notifies on every bell, so only negative is refused.
	if time.Duration(cfg.NotifyCooldown) < 0 {
		diag.errf("notify_cooldown", "must not be negative, got %v", time.Duration(cfg.NotifyCooldown))
	}
	if len(cfg.NotifyCommand) > 0 && strings.TrimSpace(cfg.NotifyCommand[0]) == "" {
		diag.errf("notify_command", "first word must name a program to run")
	}
	// An unrenderable color would silently leave the row looking unselected.
	if !validColor(cfg.SelectedRowColor) {
		diag.errf("selected_row_color", "%q is not a color, %s", cfg.SelectedRowColor, colorRule)
	}
	// A base starting with a dash would reach git as a flag.
	if err := git.ValidateRef(cfg.DefaultBase); err != nil {
		diag.errf("default_base", "%v", err)
	}
	// The socket is a -L name under /tmp/tmux-$UID, so nothing path-like.
	if err := tmux.ValidateSocket(cfg.TmuxSocket); err != nil {
		diag.errf("tmux_socket", "%v", err)
	}
	validateUploadURLBase(cfg, diag)
	validateRootKeys(cfg, diag)
	validateKeys(cfg, diag)
	validatePopupSize(diag, "terminal", cfg.TerminalWidth, cfg.TerminalHeight, cfg.TerminalFullBelow)
	validatePopupSize(diag, "files", cfg.FilesWidth, cfg.FilesHeight, cfg.FilesFullBelow)
	validatePopupSize(diag, "lazygit", cfg.LazygitWidth, cfg.LazygitHeight, cfg.LazygitFullBelow)
	cfg.Editor = strings.TrimSpace(cfg.Editor)
}

// validateUploadURLBase checks upload_url_base is a usable base, trimming one
// trailing slash.
func validateUploadURLBase(cfg *Config, diag *Diagnostics) {
	u, err := url.Parse(cfg.UploadURLBase)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || strings.ContainsAny(cfg.UploadURLBase, "?#") {
		diag.errf("upload_url_base", "%q is not a base URL, use http:// or https:// with a host and no query or fragment, such as %q", cfg.UploadURLBase, defaultUploadURLBase)
		return
	}
	cfg.UploadURLBase = strings.TrimSuffix(cfg.UploadURLBase, "/")
}

// validatePopupSize checks one popup's <prefix>_width, <prefix>_height and
// <prefix>_full_below are in range.
func validatePopupSize(diag *Diagnostics, prefix string, width, height, fullBelow int) {
	for _, f := range []struct {
		key string
		val int
	}{{prefix + "_width", width}, {prefix + "_height", height}} {
		if f.val < tmux.MinPopupPercent || f.val > tmux.MaxPopupPercent {
			diag.errf(f.key, "must be between %d and %d percent, got %d", tmux.MinPopupPercent, tmux.MaxPopupPercent, f.val)
		}
	}
	if fullBelow < 0 {
		diag.errf(prefix+"_full_below", "must be a terminal width in columns, or 0 to never open the popup full screen, got %d", fullBelow)
	}
}

// validateRepos filters cfg.Repos to the usable ones, returning every
// declared name and the dropped ones.
func validateRepos(cfg *Config, home string, diag *Diagnostics) (declared, dropped map[string]bool) {
	declared = map[string]bool{}
	dropped = map[string]bool{}
	kept := make([]Repo, 0, len(cfg.Repos))
	for _, r := range cfg.Repos {
		key := "repo." + r.Name
		switch {
		case r.Name == "":
			diag.errf("repo", "every repo needs a name")
			continue
		case declared[r.Name]:
			diag.errf(key, "duplicate repo name")
			continue
		}
		declared[r.Name] = true

		if problem := repoNameProblem(r.Name); problem != "" {
			diag.errf(key+".name",
				"%s; a repo name must be a single path component: it names the directory <worktree_root>/<slug>/<repo> and the setup-<repo>.log beside it",
				problem)
			dropped[r.Name] = true
			continue
		}

		if r.Path == "" {
			diag.errf(key+".path", "required")
			dropped[r.Name] = true
			continue
		}
		r.Path = paths.Expand(r.Path, home)
		if !filepath.IsAbs(r.Path) {
			diag.errf(key+".path", "must be absolute, got %q", r.Path)
			dropped[r.Name] = true
			continue
		}
		r.Declared = true

		if _, err := os.Stat(r.Path); err != nil {
			diag.warnf(key+".path", "unreachable, dropping this repo: %v", err)
			dropped[r.Name] = true
			continue
		}
		if _, err := os.Stat(filepath.Join(r.Path, ".git")); err != nil {
			diag.warnf(key+".path", "not a git repository, dropping this repo")
			dropped[r.Name] = true
			continue
		}
		kept = append(kept, r)
	}
	cfg.Repos = kept
	return declared, dropped
}

// repoNameProblem reports why name cannot be a repo name, or "". It must be
// one ordinary path component, since worktree and log paths are built from it.
func repoNameProblem(name string) string {
	if err := paths.ValidateComponent(name); err != nil {
		return strings.TrimPrefix(err.Error(), paths.ErrInvalidComponent.Error()+": ")
	}
	if strings.HasPrefix(name, "-") {
		// A leading dash would reach git and the shell as a flag.
		return fmt.Sprintf("%q starts with a dash", name)
	}
	return ""
}

// validateWorkspaces filters cfg.Workspaces to the usable ones. An authoring
// mistake is an error; a member validateRepos dropped is only a warning.
func validateWorkspaces(cfg *Config, declared, dropped map[string]bool, diag *Diagnostics) {
	kept := make([]Workspace, 0, len(cfg.Workspaces))
	for _, w := range cfg.Workspaces {
		key := "workspace." + w.Name
		if w.Name == "" {
			diag.errf("workspace", "every workspace needs a name")
			continue
		}
		if declared[w.Name] {
			diag.errf(key, "collides with a declared repo name")
		}
		if len(w.Repos) == 0 {
			diag.errf(key+".repos", "must list at least one repo")
			continue
		}

		// unavailable is the first member naming a repo validateRepos dropped,
		// as opposed to one never declared.
		unavailable := ""
		for _, name := range w.Repos {
			if _, ok := cfg.Repo(name); ok {
				continue
			}
			if dropped[name] {
				if unavailable == "" {
					unavailable = name
				}
				continue
			}
			diag.errf(key+".repos",
				"%q is not declared as a repo; workspaces may only reference declared repos", name)
		}
		if unavailable != "" {
			diag.warnf(key, "dropping this workspace, repo %q is unavailable", unavailable)
			continue
		}

		switch {
		case len(w.Repos) > 1 && w.Primary == "":
			diag.errf(key+".primary", "required when a workspace has more than one repo")
		case w.Primary != "" && !slices.Contains(w.Repos, w.Primary):
			diag.errf(key+".primary", "%q is not a member of this workspace", w.Primary)
		}
		kept = append(kept, w)
	}
	cfg.Workspaces = kept
}

func validateAgents(cfg *Config, diag *Diagnostics) {
	for name, a := range cfg.Agents {
		key := "agent." + name
		if a.PromptMode != "" && !a.PromptMode.Valid() {
			diag.errf(key+".prompt_mode", "must be argv, stdin, or send_keys, got %q", a.PromptMode)
		}
		if a.PromptMode.NeedsPromptArgs() && len(a.PromptArgs) == 0 {
			diag.errf(key+".prompt_args", "required when prompt_mode is argv")
		}
		for _, set := range []struct {
			field string
			pats  []string
		}{
			{"waiting_patterns", a.WaitingPatterns},
			{"busy_patterns", a.BusyPatterns},
		} {
			for _, p := range set.pats {
				checkPattern(diag, key+"."+set.field, p)
			}
		}
		if a.ReadyPattern != "" {
			checkPattern(diag, key+".ready_pattern", a.ReadyPattern)
		}
		if a.LabelCmd != nil && (len(a.LabelCmd) == 0 || strings.TrimSpace(a.LabelCmd[0]) == "") {
			diag.errf(key+".label_cmd", "first word must name a program to run")
		}
	}
}

// checkPattern errors on an invalid regexp and warns on one needing a
// trailing space, which tmux strips from captured lines.
func checkPattern(diag *Diagnostics, key, pattern string) {
	if _, err := regexp.Compile(pattern); err != nil {
		diag.errf(key, "invalid regexp %q: %v", pattern, err)
		return
	}
	if hasUnstrippableTrailingSpace(pattern) {
		diag.warnf(key,
			"%q can never match: tmux strips trailing spaces from every captured line, so a literal space or tab required right before the end is never there; use \\s* instead, e.g. \">\\\\s*$\" rather than \"> $\"",
			pattern)
	}
}

// hasUnstrippableTrailingSpace reports whether pattern requires a trailing
// space or tab, parsed so a quantified or classed space is not flagged.
func hasUnstrippableTrailingSpace(pattern string) bool {
	re, err := syntax.Parse(pattern, syntax.Perl)
	if err != nil {
		return false // an invalid pattern is reported separately
	}
	return endsWithMandatorySpace(re) || anchoredOnMandatorySpace(re)
}

// anchoredOnMandatorySpace finds an end-of-line anchor directly preceded by
// an element that endsWithMandatorySpace.
func anchoredOnMandatorySpace(re *syntax.Regexp) bool {
	if re.Op == syntax.OpConcat {
		for i, sub := range re.Sub {
			if isEndAnchor(sub.Op) && i > 0 && endsWithMandatorySpace(re.Sub[i-1]) {
				return true
			}
		}
	}
	for _, sub := range re.Sub {
		if anchoredOnMandatorySpace(sub) {
			return true
		}
	}
	return false
}

// endsWithMandatorySpace reports whether every match of re ends in a literal
// space or tab; a zero-allowing quantifier makes it optional.
func endsWithMandatorySpace(re *syntax.Regexp) bool {
	switch re.Op {
	case syntax.OpLiteral:
		return len(re.Rune) > 0 && isSpaceOrTab(re.Rune[len(re.Rune)-1])
	case syntax.OpCapture:
		return len(re.Sub) == 1 && endsWithMandatorySpace(re.Sub[0])
	case syntax.OpConcat:
		return len(re.Sub) > 0 && endsWithMandatorySpace(re.Sub[len(re.Sub)-1])
	case syntax.OpPlus:
		return len(re.Sub) == 1 && endsWithMandatorySpace(re.Sub[0])
	case syntax.OpRepeat:
		return re.Min >= 1 && len(re.Sub) == 1 && endsWithMandatorySpace(re.Sub[0])
	default:
		return false
	}
}

func isEndAnchor(op syntax.Op) bool {
	return op == syntax.OpEndLine || op == syntax.OpEndText
}

func isSpaceOrTab(r rune) bool {
	return r == ' ' || r == '\t'
}

// Repo returns the declared repo of that name.
func (c *Config) Repo(name string) (Repo, bool) {
	for _, r := range c.Repos {
		if r.Name == name {
			return r, true
		}
	}
	return Repo{}, false
}

// Workspace returns the declared workspace of that name.
func (c *Config) Workspace(name string) (Workspace, bool) {
	for _, w := range c.Workspaces {
		if w.Name == name {
			return w, true
		}
	}
	return Workspace{}, false
}

// RepoNames returns each repo's name, in order.
func RepoNames(repos []Repo) []string {
	names := make([]string, len(repos))
	for i, r := range repos {
		names[i] = r.Name
	}
	return names
}
