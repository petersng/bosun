package agent

import (
	"testing"
	"time"

	"github.com/petersng/bosun/internal/config"
)

func TestResolveKnownAgentNeedsNoConfig(t *testing.T) {
	d, err := Resolve("claude", config.Agent{})
	if err != nil {
		t.Fatal(err)
	}
	if d.Cmd != "claude" || d.PromptMode == "" || len(d.Waiting) == 0 {
		t.Errorf("definition = %+v, want the preset to supply cmd, mode, and patterns", d)
	}
}

func TestResolveOverridesPerField(t *testing.T) {
	d, err := Resolve("claude", config.Agent{Args: []string{"--permission-mode", "acceptEdits"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Args) != 2 {
		t.Errorf("Args = %v, want the config value", d.Args)
	}
	if d.Cmd != "claude" {
		t.Errorf("Cmd = %q, want the preset value to survive an Args override", d.Cmd)
	}
	if len(d.Overridden) != 1 || d.Overridden[0] != "args" {
		t.Errorf("Overridden = %v, want [args]", d.Overridden)
	}
}

func TestResolveUnknownAgentDefaultsToSendKeys(t *testing.T) {
	d, err := Resolve("mytool", config.Agent{Cmd: "mytool"})
	if err != nil {
		t.Fatal(err)
	}
	if d.PromptMode != "send_keys" {
		t.Errorf("PromptMode = %q, want send_keys", d.PromptMode)
	}
	if d.ReadyTimeout != 20*time.Second {
		t.Errorf("ReadyTimeout = %v, want the 20s default", d.ReadyTimeout)
	}
	if d.FromPreset {
		t.Error("FromPreset = true for an unknown agent")
	}
}

func TestKnownSeparatesAPresetAndConfigFromATypo(t *testing.T) {
	cfg := &config.Config{Agents: map[string]config.Agent{"mytool": {PromptMode: "send_keys"}}}
	for name, want := range map[string]bool{"claude": true, "mytool": true, "clade": false} {
		if got := Known(name, cfg); got != want {
			t.Errorf("Known(%q) = %v, want %v", name, got, want)
		}
	}
}

func TestResolveCompilesPatterns(t *testing.T) {
	d, err := Resolve("mytool", config.Agent{
		Cmd:             "mytool",
		WaitingPatterns: []string{"^ready> $"},
		BusyPatterns:    []string{"thinking"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !d.Waiting[0].MatchString("ready> ") || !d.Busy[0].MatchString("still thinking") {
		t.Error("patterns did not compile to matching regexps")
	}
}

// presetsSnapshot returns a deep copy of the presets with names filled in.
func presetsSnapshot() map[string]Definition {
	out := make(map[string]Definition, len(presets))
	for name, p := range presets {
		p = p.clone()
		p.Name = name
		p.FromPreset = true
		out[name] = p
	}
	return out
}

func TestPresetsAreSelfConsistent(t *testing.T) {
	for name, p := range presetsSnapshot() {
		if p.Cmd == "" {
			t.Errorf("preset %q has no cmd", name)
		}
		if !p.PromptMode.Valid() {
			t.Errorf("preset %q has prompt_mode %q", name, p.PromptMode)
		}
		if p.PromptMode == "argv" && len(p.PromptArgs) == 0 {
			t.Errorf("preset %q uses argv mode with no prompt_args", name)
		}
		if p.PromptMode == "send_keys" && p.ReadyRaw == "" {
			t.Errorf("preset %q uses send_keys mode with no ready pattern", name)
		}
		if _, err := Resolve(name, config.Agent{}); err != nil {
			t.Errorf("preset %q does not resolve: %v", name, err)
		}
	}
}

func TestPresetsDoesNotShareMutableStorage(t *testing.T) {
	first := presetsSnapshot()
	d1, ok := first["claude"]
	if !ok {
		t.Fatal("claude preset not found")
	}
	if len(d1.WaitingRaw) == 0 {
		t.Fatal("claude preset has no waiting patterns")
	}
	orig := d1.WaitingRaw[0]
	d1.WaitingRaw[0] = "mutated"
	first["claude"] = d1

	second := presetsSnapshot()
	d2, ok := second["claude"]
	if !ok {
		t.Fatal("claude preset not found in second call")
	}
	if d2.WaitingRaw[0] != orig {
		t.Errorf("WaitingRaw[0] = %q, want %q; mutation in one presetsSnapshot() call affected the next", d2.WaitingRaw[0], orig)
	}
}

func TestResolveDoesNotShareMutableStorage(t *testing.T) {
	d1, err := Resolve("claude", config.Agent{})
	if err != nil {
		t.Fatal(err)
	}
	if len(d1.WaitingRaw) == 0 {
		t.Fatal("claude resolve returned no waiting patterns")
	}
	orig := d1.WaitingRaw[0]
	d1.WaitingRaw[0] = "mutated"

	d2, err := Resolve("claude", config.Agent{})
	if err != nil {
		t.Fatal(err)
	}
	if d2.WaitingRaw[0] != orig {
		t.Errorf("WaitingRaw[0] = %q, want %q; mutation in one Resolve() call affected the next", d2.WaitingRaw[0], orig)
	}
}

func TestClonePreservesNilVsEmptySlice(t *testing.T) {
	var nilDef Definition
	if nilDef.Args != nil {
		t.Fatal("baseline: expected Args to be nil")
	}
	cloned := nilDef.clone()
	if cloned.Args != nil {
		t.Error("clone of nil Args is non-nil")
	}
}

func TestClonePreservesNilVsEmptyMap(t *testing.T) {
	nilDef := Definition{Env: nil}
	cloned := nilDef.clone()
	if cloned.Env != nil {
		t.Error("clone of nil Env is non-nil")
	}

	nonNilDef := Definition{Env: map[string]string{"key": "value"}}
	cloned = nonNilDef.clone()
	cloned.Env["key"] = "mutated"
	cloned.Env["newkey"] = "added"
	if nonNilDef.Env["key"] != "value" {
		t.Errorf("Env[key] = %q, want value; mutation in clone affected original", nonNilDef.Env["key"])
	}
	if _, ok := nonNilDef.Env["newkey"]; ok {
		t.Error("mutation in cloned map affected the original map")
	}
}

func TestResolveDefaultsCmdToTheAgentName(t *testing.T) {
	d, err := Resolve("mytool", config.Agent{PromptMode: "send_keys"})
	if err != nil {
		t.Fatal(err)
	}
	if d.Cmd != "mytool" {
		t.Errorf("Cmd = %q, want the agent name as the default", d.Cmd)
	}
}

func TestResolveDoesNotAliasOverriddenFields(t *testing.T) {
	o := config.Agent{
		Cmd:  "x",
		Args: []string{"--flag"},
		Env:  map[string]string{"KEY": "value"},
	}
	d, err := Resolve("x", o)
	if err != nil {
		t.Fatal(err)
	}
	d.Args[0] = "mutated"
	d.Env["KEY"] = "mutated"
	if o.Args[0] != "--flag" {
		t.Errorf("config Args[0] = %q, want --flag; the resolved definition aliases config", o.Args[0])
	}
	if o.Env["KEY"] != "value" {
		t.Errorf("config Env[KEY] = %q, want value; the resolved definition aliases config", o.Env["KEY"])
	}
}

func TestCompileCachesOnlyGoodPatterns(t *testing.T) {
	const good = `^compile cache test \d+$`
	first, err := compile(good)
	if err != nil {
		t.Fatal(err)
	}
	if second, err := compile(good); err != nil || second != first {
		t.Errorf("second compile = %p, %v, want the cached %p", second, err, first)
	}

	const bad = `compile cache test (`
	if _, err := compile(bad); err == nil {
		t.Fatalf("compile(%q) succeeded, want an error", bad)
	}
	if _, cached := compiled.Load(bad); cached {
		t.Errorf("compile(%q) cached a failed pattern", bad)
	}
}
