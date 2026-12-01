package agent

import (
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/petersng/bosun/internal/config"
)

func strPtr(s string) *string { return &s }

func TestPresetsChecksTopic(t *testing.T) {
	for name, want := range map[string]bool{
		"claude": true, "codex": true, "gemini": false, "aider": false, "opencode": false,
	} {
		if got := mustResolve(t, name, config.Agent{}).ChecksTopic(); got != want {
			t.Errorf("%s: ChecksTopic = %v, want %v", name, got, want)
		}
	}
}

// Label settings layer over the preset: an unset model keeps the preset's, an empty one
// turns checks off, and a command replaces the preset's whole.
func TestResolveLayersTheLabelSettings(t *testing.T) {
	kept := mustResolve(t, "claude", config.Agent{})
	if kept.LabelModel != "haiku" {
		t.Errorf("claude LabelModel = %q, want the preset's haiku", kept.LabelModel)
	}

	model := mustResolve(t, "claude", config.Agent{LabelModel: strPtr("sonnet")})
	if model.LabelModel != "sonnet" || !cmp.Equal(model.LabelCmd, kept.LabelCmd) {
		t.Errorf("LabelModel, LabelCmd = %q, %q, want sonnet on the preset command", model.LabelModel, model.LabelCmd)
	}
	if !cmp.Equal(model.Overridden, []string{"label_model"}) {
		t.Errorf("Overridden = %v, want [label_model]", model.Overridden)
	}

	off := mustResolve(t, "claude", config.Agent{LabelModel: strPtr("")})
	if off.ChecksTopic() {
		t.Error("ChecksTopic = true, want an empty label_model to turn checks off")
	}

	cmd := []string{"gemini", "--model={model}", "{prompt}"}
	gemini := mustResolve(t, "gemini", config.Agent{LabelModel: strPtr("flash-lite"), LabelCmd: cmd})
	if !gemini.ChecksTopic() || !cmp.Equal(gemini.LabelCmd, cmd) {
		t.Errorf("ChecksTopic, LabelCmd = %v, %q, want the configured command running checks", gemini.ChecksTopic(), gemini.LabelCmd)
	}
	cmd[0] = "mutated"
	if gemini.LabelCmd[0] != "gemini" {
		t.Error("LabelCmd aliases the config's slice")
	}
}

func TestResolveRefusesALabelModelWithNoPromptInTheCommand(t *testing.T) {
	for name, o := range map[string]config.Agent{
		"aider":    {LabelModel: strPtr("gpt-mini")},
		"opencode": {LabelModel: strPtr("m"), LabelCmd: []string{"opencode", "run", "-m", "{model}"}},
	} {
		_, err := Resolve(name, o)
		if err == nil || !strings.Contains(err.Error(), "label_cmd containing {prompt}") {
			t.Errorf("%s: err = %v, want label_cmd to need {prompt}", name, err)
		}
	}
	if _, err := Resolve("opencode", config.Agent{
		LabelModel: strPtr("m"), LabelCmd: []string{"opencode", "run", "--prompt={prompt}"},
	}); err != nil {
		t.Errorf("err = %v, want {prompt} inside a larger word to count", err)
	}
}

// LabelArgv fills the model before the prompt, so a prompt quoting "{model}" stays as
// written.
func TestLabelArgvFillsTheModelThenThePrompt(t *testing.T) {
	d := mustResolve(t, "opencode", config.Agent{
		LabelModel: strPtr("small"),
		LabelCmd:   []string{"opencode", "run", "--model={model}", "{prompt}"},
	})
	got := d.LabelArgv(`is "{model}" still the topic?`)
	want := []string{"opencode", "run", "--model=small", `is "{model}" still the topic?`}
	if !cmp.Equal(got, want) {
		t.Errorf("LabelArgv = %q, want %q", got, want)
	}
	if d.LabelCmd[2] != "--model={model}" {
		t.Errorf("LabelCmd = %q, want LabelArgv to leave the template alone", d.LabelCmd)
	}
	if argv := mustResolve(t, "aider", config.Agent{}).LabelArgv("x"); argv != nil {
		t.Errorf("LabelArgv = %q, want nil for an agent that runs no checks", argv)
	}
}
