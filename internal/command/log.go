package command

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/petersng/bosun/internal/history"
	"github.com/petersng/bosun/internal/render"
)

// Log implements `bosun log`, oldest first, as columns or under --json each
// entry's original line, so unknown fields survive.
func Log(_ context.Context, env Env, args []string) int {
	asJSON, tailSet := false, false
	tail := 0
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--json":
			asJSON = true
		case a == "--tail" || strings.HasPrefix(a, "--tail="):
			v, ok := flagValue(env.Stderr, "log", "--tail", a, args, &i)
			if !ok {
				return ExitUsage
			}
			n, err := strconv.Atoi(v)
			if err != nil {
				fmt.Fprintf(env.Stderr, "bosun log: --tail value must be an integer, got %q\n", v)
				return ExitUsage
			}
			tail, tailSet = n, true
		default:
			fmt.Fprintf(env.Stderr, "bosun log: unknown flag %q\n", a)
			return ExitUsage
		}
	}
	if tail < 0 {
		fmt.Fprintf(env.Stderr, "bosun log: --tail must not be negative, got %d\n", tail)
		return ExitUsage
	}

	readLimit := history.NoLimit
	if tailSet {
		readLimit = tail
	}
	entries, malformed, err := history.Read(env.Paths, readLimit)
	if err != nil {
		fmt.Fprintf(env.Stderr, "bosun log: %v\n", err)
		return ExitFailure
	}

	if asJSON {
		for _, e := range entries {
			if _, err := fmt.Fprintf(env.Stdout, "%s\n", e.Raw); err != nil {
				fmt.Fprintf(env.Stderr, "bosun log: %v\n", err)
				return ExitFailure
			}
		}
	} else if err := render.LogTable(env.Stdout, entries); err != nil {
		fmt.Fprintf(env.Stderr, "bosun log: %v\n", err)
		return ExitFailure
	}

	if malformed > 0 {
		fmt.Fprintf(env.Stderr, "bosun log: skipped %d malformed log line(s)\n", malformed)
	}
	return ExitOK
}
