// Package repo discovers repositories and resolves their per-repo settings.
package repo

import (
	"os"
	"path/filepath"
)

// markers maps a lockfile to its frozen install command, in priority order.
// requirements.txt is absent: it needs a virtualenv decision.
var markers = []struct {
	file    string
	command string
}{
	{"pnpm-lock.yaml", "pnpm install --frozen-lockfile"},
	{"yarn.lock", "yarn install --immutable"},
	{"package-lock.json", "npm ci"},
	{"bun.lock", "bun install"},
	{"bun.lockb", "bun install"},
	{"uv.lock", "uv sync"},
	{"Cargo.lock", "cargo fetch"},
	{"go.mod", "go mod download"},
}

// InferSetup returns the setup commands implied by dir's lockfiles, or nil.
// The first marker in priority order wins.
func InferSetup(dir string) []string {
	for _, m := range markers {
		if _, err := os.Stat(filepath.Join(dir, m.file)); err == nil {
			return []string{m.command}
		}
	}
	return nil
}
