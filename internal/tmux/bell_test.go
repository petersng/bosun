package tmux

import (
	"strings"
	"testing"
)

func notifyConf(argv ...string) string {
	return renderConf(ConfOptions{DetachKey: []string{"C-]"}, NotifyCommand: argv,
		UserConfPath: "/home/user/.config/bosun/tmux.conf"})
}

// alert-bell fires only under bell-action any and monitor-bell on; the q: modifier
// escapes the session name for the shell.
func TestConfMonitorsBellsWhenGivenANotifyCommand(t *testing.T) {
	conf := notifyConf("/home/user/bin/bosun", "notify")
	for _, want := range []string{
		"set -g monitor-bell on",
		"set -g bell-action any",
		`set-hook -g alert-bell "run-shell -b '\"/home/user/bin/bosun\" \"notify\" #{q:hook_session_name}'"`,
	} {
		if !strings.Contains(conf, want) {
			t.Errorf("renderConf() missing the line %q\ngot:\n%s", want, conf)
		}
	}
}

// With notification off, tmux defaults and the user's conf keep the last word.
func TestConfOmitsEveryBellSettingWithoutANotifyCommand(t *testing.T) {
	conf := notifyConf()
	for _, unwanted := range []string{"monitor-bell", "bell-action", "alert-bell"} {
		if strings.Contains(conf, unwanted) {
			t.Errorf("renderConf() with no notify command contains %q\ngot:\n%s", unwanted, conf)
		}
	}
	if strings.Contains(conf, "\n\n") {
		t.Errorf("renderConf() with no notify command left a blank line:\n%s", conf)
	}
}

// A # or % in the path would otherwise reach tmux as a format or strftime sequence.
func TestHookEscapesFormatCharactersInThePath(t *testing.T) {
	conf := notifyConf("/home/user/c#/bin/50%/bosun", "notify")
	if !strings.Contains(conf, `\"/home/user/c##/bin/50%%/bosun\"`) {
		t.Errorf("renderConf() did not double the # and %% in the path:\n%s", conf)
	}
}

// No quote survives both the conf string and the single-quoted run-shell argument,
// so the hook is dropped rather than voiding the conf.
func TestHookIsLeftOutForAPathNoQuotingSurvives(t *testing.T) {
	for _, path := range []string{`/home/user/it's/bosun`, `/home/user/"q"/bosun`, `/home/user/$HOME/bosun`, `/home/user/back\slash/bosun`, ""} {
		conf := notifyConf(path, "notify")
		if strings.Contains(conf, "alert-bell") {
			t.Errorf("renderConf() with path %q still wrote a hook:\n%s", path, conf)
		}
		if strings.Contains(conf, "monitor-bell") {
			t.Errorf("renderConf() with path %q monitors bells with no hook to call:\n%s", path, conf)
		}
	}
}

func TestHookWordsQuotesEachWordForTheShell(t *testing.T) {
	got, ok := hookWords([]string{"/opt/my bosun/bosun", "notify"})
	if !ok {
		t.Fatal("hookWords = false, want a rendered command line")
	}
	if want := `"/opt/my bosun/bosun" "notify"`; got != want {
		t.Errorf("hookWords = %q, want %q", got, want)
	}
}
