package git

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// gitLiteralExemptions are the non-invocation uses of the literal "git"
// outside this package, by module-relative path and count: doctor's name for
// the tool it reports on, xexec's env scrub, and render's JSON field name.
var gitLiteralExemptions = map[string]int{
	filepath.Join("internal", "command", "doctor.go"): 1,
	filepath.Join("internal", "xexec", "runner.go"):   1,
	filepath.Join("internal", "render", "json.go"):    2,
}

// Only this package invokes git, so the "--" separators and env scrub hold everywhere.
func TestOnlyThisPackageInvokesGit(t *testing.T) {
	root := filepath.Join("..", "..")
	thisPackage := filepath.Join(root, "internal", "git")
	testutilPackage := filepath.Join(root, "internal", "testutil")

	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case d.IsDir() && (d.Name() == ".git" || d.Name() == ".claude"):
			return fs.SkipDir
		case d.IsDir(), !strings.HasSuffix(path, ".go"), strings.HasSuffix(path, "_test.go"):
			return nil
		}
		if strings.HasPrefix(path, thisPackage+string(filepath.Separator)) {
			return nil
		}
		// testutil is test-only fixture code that never reaches the binary, exempt like a
		// _test.go file.
		if strings.HasPrefix(path, testutilPackage+string(filepath.Separator)) {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if got := strings.Count(string(data), `"git"`); got > gitLiteralExemptions[rel] {
			t.Errorf("%s runs git directly (%d literal %q, allowed %d); route it through internal/git",
				rel, got, "git", gitLiteralExemptions[rel])
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
