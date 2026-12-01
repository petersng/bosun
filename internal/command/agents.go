package command

import (
	"context"
	"fmt"

	"github.com/petersng/bosun/internal/agent"
)

type agentDTO struct {
	Name       string   `json:"name"`
	Cmd        string   `json:"cmd"`
	OnPath     bool     `json:"on_path"`
	PromptMode string   `json:"prompt_mode"`
	FromPreset bool     `json:"from_preset"`
	Overridden []string `json:"overridden"`
}

// Agents lists every agent known from a preset or from config, whether its
// binary is on PATH, and which fields config overrode.
func Agents(ctx context.Context, env Env, args []string) int {
	asJSON := false
	for _, a := range args {
		switch a {
		case "--json":
			asJSON = true
		default:
			fmt.Fprintf(env.Stderr, "bosun agents: unknown flag %q\n", a)
			return ExitUsage
		}
	}

	out := []agentDTO{}
	for _, name := range agent.Names(env.Cfg) {
		d, err := agent.Resolve(name, env.Cfg.Agents[name])
		if err != nil {
			fmt.Fprintf(env.Stderr, "agent %s: %v\n", name, err)
			continue
		}
		_, lookErr := env.LookPath(d.Cmd)
		out = append(out, agentDTO{
			Name: name, Cmd: d.Cmd, OnPath: lookErr == nil,
			PromptMode: string(d.PromptMode), FromPreset: d.FromPreset, Overridden: d.Overridden,
		})
	}

	if asJSON {
		return writeJSON(env, out)
	}
	fmt.Fprintf(env.Stdout, "%-14s %-12s %-10s %s\n", "AGENT", "CMD", "PROMPT", "STATUS")
	for _, a := range out {
		status := "ok"
		if !a.OnPath {
			status = "not found on PATH"
		}
		if len(a.Overridden) > 0 {
			status += fmt.Sprintf(", config overrides %v", a.Overridden)
		}
		fmt.Fprintf(env.Stdout, "%-14s %-12s %-10s %s\n", a.Name, a.Cmd, a.PromptMode, status)
	}
	return ExitOK
}
