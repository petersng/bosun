package tmux

import (
	"slices"
	"strings"
	"testing"
)

func flagOptions() ConfOptions {
	return ConfOptions{DetachKey: []string{"C-]"}, FlagKey: []string{"M-x"},
		FlagCommand: []string{"/usr/local/bin/bosun", FlagSubcommand}, UserConfPath: "/u/tmux.conf"}
}

func TestFlagBindingFlagsThenLeavesTheSession(t *testing.T) {
	conf := renderConf(flagOptions())
	want := `bind -n 'M-x' if -F '#{m:bosun/*,#{session_name}}' { if-shell '"/usr/local/bin/bosun" "flag" #{q:session_name} >/dev/null 2>&1' { ` +
		leaveSession + ` } { display-message "bosun: could not flag this task" } }`
	if !slices.Contains(strings.Split(conf, "\n"), want) {
		t.Errorf("conf is missing the line %q\ngot:\n%s", want, conf)
	}
}

func TestFlagBindingNeedsBothKeyAndCommand(t *testing.T) {
	assertBindingNeedsBothKeyAndCommand(t, flagOptions(), FlagSubcommand,
		func(o *ConfOptions) (*[]string, *[]string) { return &o.FlagKey, &o.FlagCommand })
}

// A path a run-shell word cannot hold drops the binding rather than voiding the conf.
func TestFlagBindingSkipsAnUnquotableCommand(t *testing.T) {
	opts := flagOptions()
	opts.FlagCommand = []string{"/home/o'brien/bosun", FlagSubcommand}
	if conf := renderConf(opts); strings.Contains(conf, "'M-x'") {
		t.Errorf("conf binds the flag key with an unquotable command:\n%s", conf)
	}
}

func TestConfBindingsClaimsTheFlagKey(t *testing.T) {
	want := []ownedBinding{{key: "C-]", marker: detachMarker}, {key: "M-x", marker: flagMarker}}
	if got := confBindings(renderConf(flagOptions())); !slices.Equal(got, want) {
		t.Errorf("confBindings(rendered conf) = %+v, want %+v", got, want)
	}
}
