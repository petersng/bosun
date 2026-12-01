package command

import (
	"errors"
	"fmt"
	"os/exec"

	"github.com/petersng/bosun/internal/task"
)

// exitFor maps err to its failure class's exit code, else generic failure, nil
// included. Every command reports through here so codes stay consistent.
func exitFor(err error) int {
	_, refused := task.AsRefusal(err)
	switch {
	case toolMissing(err):
		return ExitToolMissing
	case task.IsAny(err, task.NotFoundErrs):
		return ExitNotFound
	case task.IsAny(err, task.NameErrs):
		return ExitUsage
	case task.IsAny(err, task.PreconditionErrs):
		return ExitPrecondFail
	case refused:
		return ExitRefused
	default:
		return ExitFailure
	}
}

// toolMissing reports whether err is a missing tool or agent binary,
// exec.ErrNotFound included.
func toolMissing(err error) bool {
	return task.IsAny(err, task.ToolErrs) || errors.Is(err, exec.ErrNotFound)
}

// missingTool classifies a PATH lookup failure for exitFor. A non-executable
// binary counts as missing.
func missingTool(err error) error {
	return fmt.Errorf("%w: %w", task.ErrToolMissing, err)
}
