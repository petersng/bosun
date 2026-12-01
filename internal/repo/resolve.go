package repo

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/BurntSushi/toml"
	"github.com/petersng/bosun/internal/config"
)

// LocalConfigName is the repo-local config file a declared repo may carry.
const LocalConfigName = ".bosun.toml"

// Settings are the layered per-repo setup and copy lists, with each one's source.
type Settings struct {
	Setup       []string
	SetupSource string
	Copy        []string
	CopySource  string

	// SkippedLocal is set when a .bosun.toml was ignored for an undeclared repo.
	SkippedLocal bool
}

// HasLocalConfig reports whether dir carries a repo-local .bosun.toml.
func HasLocalConfig(dir string) bool {
	_, err := os.Stat(filepath.Join(dir, LocalConfigName))
	return err == nil
}

// local is the shape of a repo-local .bosun.toml.
type local struct {
	Setup []string `toml:"setup"`
	Copy  []string `toml:"copy"`
}

// Resolve layers per-repo settings, first match winning: global config,
// .bosun.toml, then convention. Both the file and an inferred install run the
// repo's own code, so only a declared [[repo]] gets either.
func Resolve(worktree string, cfgRepo config.Repo) (Settings, error) {
	s := Settings{}
	var repoLocal local
	if cfgRepo.Declared {
		path := filepath.Join(worktree, LocalConfigName)
		if _, err := toml.DecodeFile(path, &repoLocal); err != nil {
			if !errors.Is(err, fs.ErrNotExist) {
				return Settings{}, fmt.Errorf("reading %s: %w", path, err)
			}
		}
	} else {
		s.SkippedLocal = HasLocalConfig(worktree)
	}

	switch {
	case cfgRepo.SetupDeclared:
		s.Setup, s.SetupSource = cfgRepo.Setup, "config"
	case repoLocal.Setup != nil:
		s.Setup, s.SetupSource = repoLocal.Setup, "repo"
	case cfgRepo.Declared:
		s.Setup = InferSetup(worktree)
		s.SetupSource = "convention"
		if s.Setup == nil {
			s.SetupSource = "none"
		}
	default:
		s.SetupSource = "none"
	}

	switch {
	case cfgRepo.CopyDeclared:
		s.Copy, s.CopySource = cfgRepo.Copy, "config"
	case repoLocal.Copy != nil:
		s.Copy, s.CopySource = repoLocal.Copy, "repo"
	default:
		s.CopySource = "none"
	}
	return s, nil
}
