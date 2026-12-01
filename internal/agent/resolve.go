package agent

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/petersng/bosun/internal/config"
)

// Definition is a fully resolved agent, ready to launch. Raw pattern strings
// are kept alongside the compiled forms so they can be displayed.
type Definition struct {
	Name         string
	Cmd          string
	Args         []string
	Env          map[string]string
	PromptMode   config.PromptMode
	PromptArgs   []string
	ReadyRaw     string
	ReadyTimeout time.Duration
	BusyRaw      []string
	WaitingRaw   []string
	// LabelModel and LabelCmd run a topic check; see LabelArgv.
	LabelModel string
	LabelCmd   []string
	// AddDirArgs let the agent read one more directory; see AddDirArgv.
	AddDirArgs []string
	// ResumeArgs continue the agent's last conversation on restart; see
	// CanResume. hasConversation, when set, says whether there is one.
	ResumeArgs      []string
	hasConversation func(getenv func(string) string, dir string) bool

	Ready   *regexp.Regexp
	Busy    []*regexp.Regexp
	Waiting []*regexp.Regexp

	// Overridden lists the fields config replaced, for bosun agents.
	Overridden []string
	// FromPreset is true when a built-in preset supplied the base.
	FromPreset bool
}

// clone deep-copies d, keeping nil slices and maps nil. Compiled regexps are
// not cloned since Resolve rebuilds them.
func (d Definition) clone() Definition {
	d.Args = slices.Clone(d.Args)
	d.Env = maps.Clone(d.Env)
	d.PromptArgs = slices.Clone(d.PromptArgs)
	d.BusyRaw = slices.Clone(d.BusyRaw)
	d.WaitingRaw = slices.Clone(d.WaitingRaw)
	d.LabelCmd = slices.Clone(d.LabelCmd)
	d.AddDirArgs = slices.Clone(d.AddDirArgs)
	d.ResumeArgs = slices.Clone(d.ResumeArgs)
	d.Overridden = slices.Clone(d.Overridden)
	return d
}

// Resolve layers a config override over a built-in preset, per field, copying
// every override so a Definition never aliases its config. An unknown name
// resolves to itself as cmd rather than failing; Known is what rejects a typo.
func Resolve(name string, o config.Agent) (Definition, error) {
	d, ok := presets[name]
	d = d.clone()
	d.Name = name
	d.FromPreset = ok

	set := func(field string, override bool, apply func()) {
		if override {
			apply()
			d.Overridden = append(d.Overridden, field)
		}
	}
	set("cmd", o.Cmd != "", func() { d.Cmd = o.Cmd })
	set("args", o.Args != nil, func() { d.Args = slices.Clone(o.Args) })
	set("env", o.Env != nil, func() { d.Env = maps.Clone(o.Env) })
	set("prompt_mode", o.PromptMode != "", func() { d.PromptMode = o.PromptMode })
	set("prompt_args", o.PromptArgs != nil, func() { d.PromptArgs = slices.Clone(o.PromptArgs) })
	set("ready_pattern", o.ReadyPattern != "", func() { d.ReadyRaw = o.ReadyPattern })
	set("ready_timeout", time.Duration(o.ReadyTimeout) > 0, func() {
		d.ReadyTimeout = time.Duration(o.ReadyTimeout)
	})
	set("busy_patterns", o.BusyPatterns != nil, func() { d.BusyRaw = slices.Clone(o.BusyPatterns) })
	set("waiting_patterns", o.WaitingPatterns != nil, func() { d.WaitingRaw = slices.Clone(o.WaitingPatterns) })
	set("label_model", o.LabelModel != nil, func() { d.LabelModel = *o.LabelModel })
	set("label_cmd", o.LabelCmd != nil, func() { d.LabelCmd = slices.Clone(o.LabelCmd) })
	set("add_dir_args", o.AddDirArgs != nil, func() { d.AddDirArgs = slices.Clone(o.AddDirArgs) })
	set("resume_args", o.ResumeArgs != nil, func() { d.ResumeArgs = slices.Clone(o.ResumeArgs) })
	sort.Strings(d.Overridden)

	if d.Cmd == "" {
		d.Cmd = name
	}
	if d.PromptMode == "" {
		d.PromptMode = config.PromptModeSendKeys
	}
	if !d.PromptMode.Valid() {
		return Definition{}, fmt.Errorf("agent %q: prompt_mode %q must be argv, stdin, or send_keys", name, d.PromptMode)
	}
	if d.PromptMode.NeedsPromptArgs() && len(d.PromptArgs) == 0 {
		return Definition{}, fmt.Errorf("agent %q: prompt_mode argv needs prompt_args containing {prompt}", name)
	}
	if d.LabelModel != "" && !hasPlaceholder(d.LabelCmd, promptPlaceholder) {
		return Definition{}, fmt.Errorf("agent %q: label_model needs label_cmd containing %s", name, promptPlaceholder)
	}
	if err := d.checkAddDirArgs(); err != nil {
		return Definition{}, err
	}
	if d.ReadyTimeout == 0 {
		d.ReadyTimeout = defaultReadyTimeout
	}

	var err error
	if d.ReadyRaw != "" {
		if d.Ready, err = compile(d.ReadyRaw); err != nil {
			return Definition{}, fmt.Errorf("agent %q ready pattern: %w", name, err)
		}
	}
	if d.Busy, err = compileAll(d.BusyRaw); err != nil {
		return Definition{}, fmt.Errorf("agent %q busy_patterns: %w", name, err)
	}
	if d.Waiting, err = compileAll(d.WaitingRaw); err != nil {
		return Definition{}, fmt.Errorf("agent %q waiting_patterns: %w", name, err)
	}
	return d, nil
}

// ChecksTopic reports whether the agent can run topic checks.
func (d Definition) ChecksTopic() bool { return d.LabelModel != "" && len(d.LabelCmd) > 0 }

// LabelArgv is the command a topic check runs for prompt, or nil when the
// agent runs none. The prompt is filled in last so placeholder text in it stays.
func (d Definition) LabelArgv(prompt string) []string {
	if !d.ChecksTopic() {
		return nil
	}
	argv := slices.Clone(d.LabelCmd)
	for i, word := range argv {
		word = strings.ReplaceAll(word, modelPlaceholder, d.LabelModel)
		argv[i] = strings.ReplaceAll(word, promptPlaceholder, prompt)
	}
	return argv
}

// AddDirArgv is the argv that lets the agent use dir without asking, or nil
// when the agent has no such flag. It goes last on the command line, since
// claude's --allowedTools takes every word after it. A word that holds more
// than {dir} is taken for a glob pattern, such as a permission rule, so the
// path's own glob characters are escaped there.
func (d Definition) AddDirArgv(dir string) []string {
	if len(d.AddDirArgs) == 0 {
		return nil
	}
	argv := slices.Clone(d.AddDirArgs)
	for i, word := range argv {
		if word == dirPlaceholder {
			argv[i] = dir
			continue
		}
		argv[i] = strings.ReplaceAll(word, dirPlaceholder, globEscaper.Replace(dir))
	}
	return argv
}

// globEscaper makes a path match only itself inside a glob pattern.
var globEscaper = strings.NewReplacer(`\`, `\\`, `*`, `\*`, `?`, `\?`, `[`, `\[`, `]`, `\]`)

// checkAddDirArgs refuses an empty word or no {dir}. After a "--" the words
// would become prompt text, so it drops the preset's and refuses a user's own.
func (d *Definition) checkAddDirArgs() error {
	if len(d.AddDirArgs) == 0 {
		return nil
	}
	if slices.Contains(d.AddDirArgs, "") || !hasPlaceholder(d.AddDirArgs, dirPlaceholder) {
		return fmt.Errorf("agent %q: add_dir_args needs %s in a word and no empty words", d.Name, dirPlaceholder)
	}
	if !d.hasSeparator() {
		return nil
	}
	if !slices.Contains(d.Overridden, "add_dir_args") {
		d.AddDirArgs = nil
		return nil
	}
	return fmt.Errorf(`agent %q: add_dir_args goes after the prompt, where a "--" in args or prompt_args would make it prompt words; set add_dir_args = [] or drop the "--"`, d.Name)
}

// hasSeparator reports whether a bare "--" reaches the command line, in
// args or in prompt_args when the prompt goes in argv.
func (d Definition) hasSeparator() bool {
	return slices.Contains(d.Args, "--") || d.PromptMode.NeedsPromptArgs() && slices.Contains(d.PromptArgs, "--")
}

func hasPlaceholder(words []string, placeholder string) bool {
	return slices.ContainsFunc(words, func(w string) bool { return strings.Contains(w, placeholder) })
}

// compiled caches every pattern compile has built, keyed by its source, so a
// Resolve on each status poll costs no recompiles. Patterns come from presets
// and config, a small bounded set.
var compiled sync.Map

// compile returns pattern's compiled form, building it once per process.
// A pattern that fails to compile is not cached.
func compile(pattern string) (*regexp.Regexp, error) {
	if re, ok := compiled.Load(pattern); ok {
		return re.(*regexp.Regexp), nil
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		return nil, err
	}
	compiled.Store(pattern, re)
	return re, nil
}

func compileAll(raw []string) ([]*regexp.Regexp, error) {
	out := make([]*regexp.Regexp, 0, len(raw))
	for _, p := range raw {
		re, err := compile(p)
		if err != nil {
			return nil, err
		}
		out = append(out, re)
	}
	return out, nil
}

// Known reports whether name ships as a preset or is declared in config, so
// a caller can reject a typo that Resolve would accept.
func Known(name string, cfg *config.Config) bool {
	if _, ok := presets[name]; ok {
		return true
	}
	_, ok := cfg.Agents[name]
	return ok
}

// Names returns every agent name known from presets or config, sorted.
func Names(cfg *config.Config) []string {
	names := slices.AppendSeq(slices.Collect(maps.Keys(presets)), maps.Keys(cfg.Agents))
	slices.Sort(names)
	return slices.Compact(names)
}
