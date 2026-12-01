package task

import (
	"testing"

	"github.com/petersng/bosun/internal/tmux"
)

// The shell session is named beside the agent's, from the same tmux constants the conf's popup
// binding uses.
func TestShellSessionNameSitsBesideTheAgentSession(t *testing.T) {
	if got, want := SessionName("email"), "bosun/email"; got != want {
		t.Errorf("SessionName(%q) = %q, want %q", "email", got, want)
	}
	if got, want := ShellSessionName("email"), "bosun/email/shell"; got != want {
		t.Errorf("ShellSessionName(%q) = %q, want %q", "email", got, want)
	}
	if got, want := ShellSessionName("email"), tmux.SessionPrefix+"email"+tmux.ShellSuffix; got != want {
		t.Errorf("ShellSessionName(%q) = %q, want it built from the tmux constants as %q", "email", got, want)
	}
}

// Only bosun/<slug>/shell with a slash-free slug counts as a task's shell.
func TestShellSlugRecognizesOnlyAShellSessionName(t *testing.T) {
	cases := []struct {
		session  string
		wantSlug string
		wantOK   bool
	}{
		{"bosun/email/shell", "email", true},
		{"bosun/api-v2/shell", "api-v2", true},
		{"bosun/shell", "", false},
		{"bosun/email", "", false},
		{"bosun//shell", "", false},
		{"bosun/a/b/shell", "", false},
		{"bosun/email/shell/shell", "", false},
		{"bosun/email/shells", "", false},
		{"email/shell", "", false},
		{"other/email/shell", "", false},
		{"", "", false},
	}
	for _, tc := range cases {
		slug, ok := ShellSlug(tc.session)
		if slug != tc.wantSlug || ok != tc.wantOK {
			t.Errorf("ShellSlug(%q) = %q, %v, want %q, %v", tc.session, slug, ok, tc.wantSlug, tc.wantOK)
		}
	}
}

// Only bosun/<slug> is a task's agent session; a shell or foreign name is not.
func TestAgentSlugAcceptsOnlyATasksOwnSession(t *testing.T) {
	cases := []struct {
		session string
		want    string
	}{
		{"bosun/happy-panda-0917", "happy-panda-0917"},
		{"bosun/happy-panda-0917/shell", ""},
		{"bosun/", ""},
		{"happy-panda-0917", ""},
		{"", ""},
		{"other-tool/session", ""},
	}
	for _, tc := range cases {
		got, ok := AgentSlug(tc.session)
		if tc.want == "" {
			if ok {
				t.Errorf("AgentSlug(%q) = %q, true; want a refusal", tc.session, got)
			}
			continue
		}
		if !ok || got != tc.want {
			t.Errorf("AgentSlug(%q) = %q, %v; want %q, true", tc.session, got, ok, tc.want)
		}
	}
}

// Removing bosun/x/shell by name cannot fall through to removing task x.
func TestSlugFromSessionStripsOnlyThePrefix(t *testing.T) {
	cases := map[string]string{
		"bosun/email":       "email",
		"email":             "email",
		"bosun/email/shell": "email/shell",
	}
	for session, want := range cases {
		if got := SlugFromSession(session); got != want {
			t.Errorf("SlugFromSession(%q) = %q, want %q", session, got, want)
		}
	}
}
