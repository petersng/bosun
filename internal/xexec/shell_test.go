package xexec

import (
	"os/exec"
	"strings"
	"testing"
)

// zsh matters most: it expands a word starting with "=" as a command path.
func TestShellJoinRoundTripsThroughShells(t *testing.T) {
	argv := []string{"tmux", "-L", "bosun", "attach", "-t", "=bosun/api", "~home", "two words", "it's", `a"b$c`}
	line := ShellJoin(argv)
	for _, shell := range []string{"sh", "bash", "zsh"} {
		t.Run(shell, func(t *testing.T) {
			if _, err := exec.LookPath(shell); err != nil {
				t.Skipf("%s not installed", shell)
			}
			out, err := exec.Command(shell, "-c", `printf '%s\n' `+line).CombinedOutput()
			if err != nil {
				t.Fatalf("%s rejected %q: %v\n%s", shell, line, err, out)
			}
			got := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
			if strings.Join(got, "\x00") != strings.Join(argv, "\x00") {
				t.Errorf("%s read %q back as %q, want %q", shell, line, got, argv)
			}
		})
	}
}

func TestShellJoinLeavesPlainWordsBare(t *testing.T) {
	got := ShellJoin([]string{"tmux", "-L", "bosun", "attach", "-t", "=bosun/api"})
	if want := "tmux -L bosun attach -t '=bosun/api'"; got != want {
		t.Errorf("ShellJoin = %q, want %q", got, want)
	}
}
