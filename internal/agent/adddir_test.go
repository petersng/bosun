package agent

import (
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/petersng/bosun/internal/config"
)

func TestAddDirArgvFillsTheDirectory(t *testing.T) {
	d := mustResolve(t, "claude", config.Agent{})
	got := d.AddDirArgv("/t/.uploads")
	if want := []string{"--allowedTools", "Read(//t/.uploads/**)", "Edit(//t/.uploads/**)"}; !cmp.Equal(got, want) {
		t.Errorf("AddDirArgv = %q, want %q", got, want)
	}
	if want := []string{"--allowedTools", "Read(/{dir}/**)", "Edit(/{dir}/**)"}; !cmp.Equal(d.AddDirArgs, want) {
		t.Errorf("AddDirArgs = %q, want AddDirArgv to leave the template alone", d.AddDirArgs)
	}
	if argv := mustResolve(t, "aider", config.Agent{}).AddDirArgv("/t/.uploads"); argv != nil {
		t.Errorf("AddDirArgv = %q, want nil for an agent with no uploads arguments", argv)
	}
}

// Inside a rule the path is a glob pattern, so its glob characters are escaped;
// a word that is only {dir} gets the path as it is.
func TestAddDirArgvEscapesGlobCharactersInsideAPattern(t *testing.T) {
	const dir = `/w[1]/a*b?c\d (x), y/.uploads`
	rule := mustResolve(t, "claude", config.Agent{}).AddDirArgv(dir)
	want := []string{
		"--allowedTools",
		`Read(//w\[1\]/a\*b\?c\\d (x), y/.uploads/**)`,
		`Edit(//w\[1\]/a\*b\?c\\d (x), y/.uploads/**)`,
	}
	if !cmp.Equal(rule, want) {
		t.Errorf("AddDirArgv = %q, want %q", rule, want)
	}
	plain := mustResolve(t, "claude", config.Agent{AddDirArgs: []string{"--add-dir", "{dir}"}}).AddDirArgv(dir)
	if want := []string{"--add-dir", dir}; !cmp.Equal(plain, want) {
		t.Errorf("AddDirArgv = %q, want %q", plain, want)
	}
}

// An add_dir_args setting replaces the preset's, and an empty list drops them.
func TestResolveOverridesTheAddDirArgs(t *testing.T) {
	custom := mustResolve(t, "claude", config.Agent{AddDirArgs: []string{"--read={dir}"}})
	if got, want := custom.AddDirArgv("/u"), []string{"--read=/u"}; !cmp.Equal(got, want) {
		t.Errorf("AddDirArgv = %q, want %q", got, want)
	}
	if argv := mustResolve(t, "claude", config.Agent{AddDirArgs: []string{}}).AddDirArgv("/u"); argv != nil {
		t.Errorf("AddDirArgv = %q, want nil once add_dir_args is emptied", argv)
	}
}

// Resolve refuses add_dir_args that lack a {dir} word or hold an empty one.
func TestResolveRefusesAddDirArgsWithoutADirectory(t *testing.T) {
	for name, args := range map[string][]string{
		"bare flag":  {"--add-dir"},
		"empty word": {"--add-dir", "{dir}", ""},
	} {
		_, err := Resolve("claude", config.Agent{AddDirArgs: args})
		if err == nil || !strings.Contains(err.Error(), `agent "claude": add_dir_args`) {
			t.Errorf("%s: err = %v, want add_dir_args refused", name, err)
		}
	}
}

// With a "--" in prompt_args or args, the preset's add_dir_args are dropped rather than
// failing, so an older config still launches.
func TestResolveDropsThePresetAddDirArgsAfterASeparator(t *testing.T) {
	for name, o := range map[string]config.Agent{
		"prompt_args": {PromptArgs: []string{"--", "{prompt}"}},
		"args":        {Args: []string{"--"}},
	} {
		d, err := Resolve("claude", o)
		if err != nil {
			t.Fatalf("%s: err = %v, want the preset's add_dir_args dropped", name, err)
		}
		if d.AddDirArgs != nil || d.AddDirArgv("/u") != nil {
			t.Errorf("%s: AddDirArgs = %q, want none after a --", name, d.AddDirArgs)
		}
	}
}

// Configured add_dir_args after a "--" are refused, since the flag would reach the agent
// as prompt words.
func TestResolveRefusesAddDirArgsAfterASeparator(t *testing.T) {
	for name, o := range map[string]config.Agent{
		"prompt_args": {PromptArgs: []string{"--", "{prompt}"}},
		"args":        {Args: []string{"--"}},
	} {
		o.AddDirArgs = []string{"--add-dir", "{dir}"}
		if _, err := Resolve("claude", o); err == nil || !strings.Contains(err.Error(), "add_dir_args = []") {
			t.Errorf("%s: err = %v, want the -- refused beside add_dir_args", name, err)
		}
		o.AddDirArgs = []string{}
		if _, err := Resolve("claude", o); err != nil {
			t.Errorf("%s: err = %v, want -- accepted once add_dir_args is emptied", name, err)
		}
	}
}

func TestResolveKeepsAddDirArgsWhenPromptArgsStayOffArgv(t *testing.T) {
	o := config.Agent{PromptMode: config.PromptModeSendKeys, PromptArgs: []string{"--", "{prompt}"}}
	d := mustResolve(t, "claude", o)
	if got, want := d.AddDirArgv("/u"), []string{"--allowedTools", "Read(//u/**)", "Edit(//u/**)"}; !cmp.Equal(got, want) {
		t.Errorf("AddDirArgv = %q, want %q under send_keys", got, want)
	}
	o.AddDirArgs = []string{"--add-dir", "{dir}"}
	mustResolve(t, "claude", o)
}
