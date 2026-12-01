package repo

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/google/go-cmp/cmp"
)

func TestInferSetup(t *testing.T) {
	cases := []struct {
		marker string
		want   []string
	}{
		{"pnpm-lock.yaml", []string{"pnpm install --frozen-lockfile"}},
		{"yarn.lock", []string{"yarn install --immutable"}},
		{"package-lock.json", []string{"npm ci"}},
		{"bun.lock", []string{"bun install"}},
		{"bun.lockb", []string{"bun install"}},
		{"go.mod", []string{"go mod download"}},
		{"uv.lock", []string{"uv sync"}},
		{"Cargo.lock", []string{"cargo fetch"}},
		{"requirements.txt", nil},
		{"README.md", nil},
	}
	for _, tc := range cases {
		t.Run(tc.marker, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, tc.marker), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			if diff := cmp.Diff(tc.want, InferSetup(dir)); diff != "" {
				t.Errorf("mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestInferSetupEmptyDir(t *testing.T) {
	if got := InferSetup(t.TempDir()); got != nil {
		t.Errorf("InferSetup = %v, want nil", got)
	}
}

func TestInferSetupPrefersPnpmOverPackageLock(t *testing.T) {
	dir := t.TempDir()
	for _, f := range []string{"pnpm-lock.yaml", "package-lock.json"} {
		if err := os.WriteFile(filepath.Join(dir, f), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if diff := cmp.Diff([]string{"pnpm install --frozen-lockfile"}, InferSetup(dir)); diff != "" {
		t.Errorf("mismatch (-want +got):\n%s", diff)
	}
}
