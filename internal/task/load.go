package task

import (
	"errors"
	"io/fs"
)

// Load reads slug's task.json through TaskDir, so "../../victim" is refused
// before any path is built. A missing task.json is NotFound, while an
// unparseable one stays a broken task's error. dir is set even on a read error,
// for messages.
func Load(worktrees, slug string) (f *File, dir string, err error) {
	dir, err = TaskDir(worktrees, slug)
	if err != nil {
		return nil, "", err
	}
	f, err = Read(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, dir, NotFound(slug)
	}
	if err != nil {
		return nil, dir, err
	}
	return f, dir, nil
}
