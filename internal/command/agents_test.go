package command

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestAgentsListsPresetsAndAvailability(t *testing.T) {
	env, stdout, _ := testEnv(t, "")
	if code := Agents(context.Background(), env, nil); code != 0 {
		t.Fatalf("exit = %d, want 0", code)
	}
	out := stdout.String()
	if !strings.Contains(out, "claude") {
		t.Errorf("output does not list the claude preset:\n%s", out)
	}
	if !strings.Contains(out, "not found") {
		t.Errorf("output does not flag an agent missing from PATH:\n%s", out)
	}
}

func TestAgentsJSON(t *testing.T) {
	env, stdout, _ := testEnv(t, "[agent.claude]\nargs = [\"--verbose\"]\n")
	if code := Agents(context.Background(), env, []string{"--json"}); code != 0 {
		t.Fatalf("exit = %d", code)
	}
	var got []struct {
		Name       string   `json:"name"`
		OnPath     bool     `json:"on_path"`
		Overridden []string `json:"overridden"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
		t.Fatalf("stdout is not valid JSON: %v\n%s", err, stdout)
	}
	for _, a := range got {
		if a.Name == "claude" {
			if !a.OnPath {
				t.Error("claude should be on PATH in the fake LookPath")
			}
			if len(a.Overridden) != 1 || a.Overridden[0] != "args" {
				t.Errorf("Overridden = %v, want [args]", a.Overridden)
			}
			return
		}
	}
	t.Error("claude missing from JSON output")
}
