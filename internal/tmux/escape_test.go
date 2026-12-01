package tmux

import "testing"

func TestEscapeDoublesFormatAndStrftimeCharacters(t *testing.T) {
	if got, want := Escape("/a/b#c%d/bosun"), "/a/b##c%%d/bosun"; got != want {
		t.Errorf("Escape = %q, want %q", got, want)
	}
}
