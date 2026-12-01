package tmux

import (
	"slices"
	"strings"
	"testing"
)

func prRefreshOptions() ConfOptions {
	return ConfOptions{DetachKey: []string{"C-]"}, PRRefreshKey: []string{"M-r"},
		PRRefreshCommand: []string{"/usr/local/bin/bosun", PRRefreshSubcommand}, UserConfPath: "/u/tmux.conf"}
}

func TestPRRefreshBindingFetchesThenRedrawsTheStatusLine(t *testing.T) {
	conf := renderConf(prRefreshOptions())
	want := `bind -n 'M-r' if -F '#{m:bosun/*,#{session_name}}' { display-message "bosun: refreshing pull requests" ; ` +
		`if-shell -b '"/usr/local/bin/bosun" "pr-refresh" #{q:session_name} >/dev/null 2>&1' { refresh-client -S } ` +
		`{ display-message "bosun: could not refresh pull requests" } }`
	if !slices.Contains(strings.Split(conf, "\n"), want) {
		t.Errorf("conf is missing the line %q\ngot:\n%s", want, conf)
	}
}

func TestPRRefreshBindingNeedsBothKeyAndCommand(t *testing.T) {
	assertBindingNeedsBothKeyAndCommand(t, prRefreshOptions(), PRRefreshSubcommand,
		func(o *ConfOptions) (*[]string, *[]string) { return &o.PRRefreshKey, &o.PRRefreshCommand })
}

// A path a run-shell word cannot hold drops the binding rather than voiding the conf.
func TestPRRefreshBindingSkipsAnUnquotableCommand(t *testing.T) {
	opts := prRefreshOptions()
	opts.PRRefreshCommand = []string{"/home/o'brien/bosun", PRRefreshSubcommand}
	if conf := renderConf(opts); strings.Contains(conf, "'M-r'") {
		t.Errorf("conf binds the PR refresh key with an unquotable command:\n%s", conf)
	}
}

func TestConfBindingsClaimsThePRRefreshKey(t *testing.T) {
	want := []ownedBinding{{key: "C-]", marker: detachMarker}, {key: "M-r", marker: prRefreshMarker}}
	if got := confBindings(renderConf(prRefreshOptions())); !slices.Equal(got, want) {
		t.Errorf("confBindings(rendered conf) = %+v, want %+v", got, want)
	}
}
