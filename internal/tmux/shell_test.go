package tmux

import (
	"os/exec"
	"slices"
	"strings"
	"testing"
)

// Each chained command follows a lone ";" argument, tmux's command separator.
func TestShellSessionArgsCreatesOrAttachesWithTheShellOptions(t *testing.T) {
	got := ShellSessionArgs("bosun/x/shell", "/work/x")
	exists := func(tool string) string { return "#{W:#{?#{==:#{window_name}," + tool + "},1,}}" }
	want := []string{
		"new-session", "-A", "-s", "bosun/x/shell", "-n", "shell", "-c", "/work/x",
		";", "if-shell", "-F", "-t", "=bosun/x/shell:", loneShell, `rename-window -t "=bosun/x/shell:" shell`,
		";", "new-window", "-S", "-t", "=bosun/x/shell:", "-n", "shell", "-c", "/work/x",
		";", "set-option", "-w", "-t", "=bosun/x/shell:", "remain-on-exit", "off",
		";", "set-hook", "-w", "-t", "=bosun/x/shell:", "pane-exited", "detach-client -s :",
		";", "set-option", "-t", "=bosun/x/shell:", "detach-on-destroy", "on",
		";", "if-shell", "-F", "-t", "=bosun/x/shell:", exists("files"), `kill-window -t "=bosun/x/shell:=files"`,
		";", "if-shell", "-F", "-t", "=bosun/x/shell:", exists("lazygit"), `kill-window -t "=bosun/x/shell:=lazygit"`,
	}
	if !slices.Equal(got, want) {
		t.Errorf("ShellSessionArgs = %q, want %q", got, want)
	}
}

func TestToolSessionArgsRunsTheToolInBothOpenings(t *testing.T) {
	got := ToolSessionArgs("bosun/x/shell", "/work/x", ToolFiles, "/bin/bosun", "files")
	if n := strings.Count(strings.Join(got, " "), "-n files -c /work/x /bin/bosun files"); n != 2 {
		t.Errorf("ToolSessionArgs runs the files argv %d times, want 2: %q", n, got)
	}
}

func TestWithHintChainsADisplayMessageAfterTheCommand(t *testing.T) {
	got := WithHint([]string{"attach", "-t", "=bosun/x"}, `C-] returns to bosun, C-\ opens a shell`)
	want := []string{"attach", "-t", "=bosun/x", ";", "display-message", "-d", "2000", `C-] returns to bosun, C-\ opens a shell`}
	if !slices.Equal(got, want) {
		t.Errorf("WithHint = %q, want %q", got, want)
	}
}

// The shell binding is spelled out by hand so any change to its parts shows as a diff.
func TestShellBindingRendersTheDefaultKeyExactly(t *testing.T) {
	lone := "#{?#{==:#{session_windows},1},#{?#{||:#{==:#{window_name},shell},#{||:#{==:#{window_name},files},#{==:#{window_name},lazygit}}},0,1},0}"
	snippet := strings.Join([]string{
		`cd /`,
		`s=${TMUX%,*,*}`,
		`id=\$${TMUX##*,}`,
		`n=$(tmux -S "$s" display -p -t "$id" "#{session_name}") && [ -n "$n" ] || exit 1`,
		`d=$(tmux -S "$s" display -p -t "$id" "#{session_path}")`,
		`case $n$d in *\#*) echo "unsupported # in $n or $d"; exit 1;; esac`,
		`[ -d "$d" ] || { echo "worktree missing: $d"; exit 1; }`,
		`exec tmux -S "$s" "new-session" "-A" "-s" "$n/shell" "-n" "shell" "-c" "$d" "$@" \; "if-shell" "-F" "-t" "=$n/shell:" "` + lone + `" "rename-window -t \"=$n/shell:\" shell" \; "new-window" "-S" "-t" "=$n/shell:" "-n" "shell" "-c" "$d" "$@" \; "set-option" "-w" "-t" "=$n/shell:" "remain-on-exit" "off" \; "set-hook" "-w" "-t" "=$n/shell:" "pane-exited" "detach-client -s :" \; "set-option" "-t" "=$n/shell:" "detach-on-destroy" "on" \; "if-shell" "-F" "-t" "=$n/shell:" "#{W:#{?#{==:#{window_name},files},1,}}" "kill-window -t \"=$n/shell:=files\"" \; "if-shell" "-F" "-t" "=$n/shell:" "#{W:#{?#{==:#{window_name},lazygit},1,}}" "kill-window -t \"=$n/shell:=lazygit\""`,
	}, "; ")
	full := `display-popup -EE -w 100% -h 100% /bin/sh -c '` + snippet + `' sh`
	sized := `display-popup -EE -w 90% -h 90% /bin/sh -c '` + snippet + `' sh`
	exists := func(test string) string { return "#{W:" + test + "}" }
	kill := func(tool string) string {
		return "if -F '" + exists("#{?#{==:#{window_name},"+tool+"},1,}") + "' { kill-window -t :=" + tool + " }"
	}
	closing := "if -F '" + exists("#{?#{||:#{==:#{window_name},files},#{==:#{window_name},lazygit}},,1}") + "' { " +
		kill("files") + " ; " + kill("lazygit") + " ; detach-client } { kill-session }"
	open := "if -F '" + lone + "' { rename-window shell } ; new-window -S -n shell -c '#{session_path}' ; set-option -w remain-on-exit off ; set-hook -w pane-exited 'detach-client -s :' ; " + kill("files") + " ; " + kill("lazygit")
	want := `bind -n 'C-\' if -F '#{m:bosun/*/shell,#{session_name}}' { if -F '#{==:#{window_name},shell}' { ` + closing + ` } { ` + open + ` } } ` +
		`{ if -F '#{m:bosun/*,#{session_name}}' { if -F '#{e|<:#{client_width},100}' { ` + full + ` } { ` + sized + ` } } }`

	if got := toolBinding("C-\\", ToolShell, DefaultPopupSize, nil); got != want {
		t.Errorf("toolBinding(%q) =\n%s\nwant\n%s", "C-\\", got, want)
	}
}

func TestDetachBindingClosesAToolPopup(t *testing.T) {
	want := "bind -n 'C-]' if -F '#{m:bosun/*/shell,#{session_name}}' { " + closeTools + " } { detach-client }"
	if got := detachBinding("C-]"); got != want {
		t.Errorf("detachBinding = %q, want %q", got, want)
	}
}

// display-popup expands no format in its own -w and -h, so a width test picks the size.
func TestToolBindingOpensFullScreenOnANarrowClient(t *testing.T) {
	got := toolBinding("C-t", ToolShell, PopupSize{WidthPercent: 60, HeightPercent: 60, FullBelowCols: 90}, nil)

	for _, want := range []string{
		`if -F '#{e|<:#{client_width},90}' {`,
		"display-popup -EE -w 100% -h 100% ",
		"display-popup -EE -w 60% -h 60% ",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("toolBinding with a 90 column threshold is missing %q:\n%s", want, got)
		}
	}
}

func TestToolBindingWithoutAThresholdOpensOnePopup(t *testing.T) {
	got := toolBinding("C-t", ToolShell, PopupSize{WidthPercent: 60, HeightPercent: 60}, nil)

	if strings.Contains(got, "client_width") {
		t.Errorf("toolBinding with no threshold still tests the client width:\n%s", got)
	}
	if n := strings.Count(got, "display-popup"); n != 1 {
		t.Errorf("toolBinding with no threshold holds %d display-popup commands, want 1:\n%s", n, got)
	}
}

func TestToolBindingSizesThePopup(t *testing.T) {
	got := toolBinding("C-t", ToolShell, PopupSize{WidthPercent: 45, HeightPercent: 30}, nil)
	if !strings.Contains(got, "display-popup -EE -w 45% -h 30% ") {
		t.Errorf("toolBinding with a 45x30 popup =\n%s", got)
	}
}

func TestPopupSizeFallsBackToTheDefault(t *testing.T) {
	want := PopupSize{}.flags(closeOnSuccess)
	for _, size := range []PopupSize{
		{},
		{WidthPercent: DefaultPopupSize.WidthPercent},
		{HeightPercent: DefaultPopupSize.HeightPercent},
		{WidthPercent: MinPopupPercent - 1, HeightPercent: MinPopupPercent - 1},
		{WidthPercent: MaxPopupPercent + 1, HeightPercent: MaxPopupPercent + 1},
		{WidthPercent: -5, HeightPercent: -5},
	} {
		if got := size.flags(closeOnSuccess); got != want {
			t.Errorf("PopupSize%+v.flags(closeOnSuccess) = %q, want the default %q", size, got, want)
		}
	}
}

// The snippet rides in a single-quoted tmux string, which cannot escape a quote.
func TestToolSnippetHoldsNoSingleQuote(t *testing.T) {
	for _, tool := range []Tool{ToolShell, ToolFiles, ToolLazygit} {
		if s := toolSnippet(tool); strings.Contains(s, "'") {
			t.Errorf("toolSnippet(%s) contains a single quote:\n%s", tool, s)
		}
	}
}

func TestToolSnippetParsesAsPOSIXShell(t *testing.T) {
	s := toolSnippet(ToolFiles)
	if out, err := exec.Command("/bin/sh", "-n", "-c", s).CombinedOutput(); err != nil {
		t.Errorf("sh -n rejected the snippet: %v\n%s\nsnippet:\n%s", err, out, s)
	}
}

// The shell popup holds a failed command on screen; the PR popup waits for a key itself.
func TestCloseModeSelectsTheFlag(t *testing.T) {
	size := PopupSize{WidthPercent: 50, HeightPercent: 50}

	if got, want := size.flags(closeOnSuccess), "-EE -w 50% -h 50%"; got != want {
		t.Errorf("flags(closeOnSuccess) = %q, want %q", got, want)
	}
	if got, want := size.flags(closeAlways), "-E -w 50% -h 50%"; got != want {
		t.Errorf("flags(closeAlways) = %q, want %q", got, want)
	}
}
