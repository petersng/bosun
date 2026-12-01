package command

import (
	"context"
	"fmt"
	"strings"

	"github.com/petersng/bosun/internal/config"
	"github.com/petersng/bosun/internal/preview"
	"github.com/petersng/bosun/internal/prstatus"
	"github.com/petersng/bosun/internal/render"
	"github.com/petersng/bosun/internal/tmux"
)

// SessionHelpCommand is the hidden subcommand the help key's popup runs.
const SessionHelpCommand = tmux.SessionHelpSubcommand

const sessionHelpUsage = "usage: bosun session-help [<task>]"

// SessionHelp lists the task's PR actions and attached keys in a popup, then
// waits for a key. Failures return at once for dispatch to hold.
func SessionHelp(ctx context.Context, env Env, args []string) int {
	f, dir, code := popupTask(ctx, env, SessionHelpCommand, sessionHelpUsage, args)
	if f == nil {
		return code
	}
	bar, actions := localActions(ctx, env, env.PRStatusDeps(), taskOf(f, dir), false)
	fmt.Fprint(env.Stdout, sessionHelpBody(bar, actions, env.Cfg, ColorEnabled(env)))
	holdForKey(env)
	return ExitOK
}

// sessionHelpBody is the bar's name section, the PR actions, then the keys.
func sessionHelpBody(bar prstatus.Bar, actions []render.Action, cfg *config.Config, color bool) string {
	names := bar
	names.Repos = nil
	lines := []string{render.PRBar(names, render.ANSIBar(color)), "", "PR actions"}
	lines = append(lines, actionLines(actions, cfg.ActKey)...)
	lines = append(lines, "", "Keys")
	return strings.Join(append(lines, keyLines(cfg)...), "\n") + "\n"
}

// actionLines lists each action's popup letter, or "hint" if it cannot run,
// then how the act key reaches them.
func actionLines(actions []render.Action, act config.TmuxKeys) []string {
	if len(actions) == 0 {
		return []string{"  nothing to do right now"}
	}
	rows := make([][]string, len(actions))
	runnable := false
	for i, a := range actions {
		letter := "hint"
		if a.Runnable() {
			letter, runnable = string(a.Letter), true
		}
		rows[i] = []string{letter, a.Label}
	}
	lines := alignRows(rows)
	switch {
	case !runnable:
	case len(act) == 0:
		lines = append(lines, "", "  act_key is unbound, so none of these can be run here")
	default:
		lines = append(lines, "", fmt.Sprintf("  %s opens these; press a letter to run one", act.Join(" / ")))
	}
	return lines
}

// keyLines lists every bound attached key, what it does, and its setting.
func keyLines(cfg *config.Config) []string {
	var rows [][]string
	for _, a := range cfg.AttachedKeys() {
		if len(a.Keys) > 0 {
			rows = append(rows, []string{a.Keys.Join(" / "), a.Description, a.Setting})
		}
	}
	return alignRows(rows)
}

// alignRows indents rows by two and pads every column but the last.
func alignRows(rows [][]string) []string {
	var widths []int
	for _, row := range rows {
		for i, cell := range row[:len(row)-1] {
			if i == len(widths) {
				widths = append(widths, 0)
			}
			widths[i] = max(widths[i], preview.CellWidth(cell))
		}
	}
	lines := make([]string, len(rows))
	for r, row := range rows {
		var b strings.Builder
		b.WriteString("  ")
		for i, cell := range row[:len(row)-1] {
			b.WriteString(preview.PadCells(cell, widths[i]) + "  ")
		}
		b.WriteString(row[len(row)-1])
		lines[r] = b.String()
	}
	return lines
}
