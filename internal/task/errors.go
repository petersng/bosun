// Package task owns task directories, their lifecycle, and their status.
package task

import (
	"errors"
	"fmt"
)

// Sentinels, so callers can branch and main can map them to exit codes.
var (
	ErrSlugInUse        = errors.New("slug already in use")
	ErrSessionExists    = errors.New("session already exists")
	ErrInvalidSlug      = errors.New("invalid slug")
	ErrInvalidName      = errors.New("invalid name")
	ErrUnknownWorkspace = errors.New("unknown workspace")
	ErrTaskNotFound     = errors.New("task not found")
	ErrBranchInUse      = errors.New("branch already checked out elsewhere")
	ErrBranchExists     = errors.New("branch already exists")
	ErrUnknownRepo      = errors.New("unknown repo")
	ErrAgentUnavailable = errors.New("agent unavailable")
	ErrSetupRunning     = errors.New("setup is already running")

	// ErrWorktreeUnusable is a primary worktree tmux cannot start a shell in:
	// one that does not exist, or one whose path tmux would expand.
	ErrWorktreeUnusable = errors.New("worktree cannot host a shell")

	// ErrToolMissing is an external binary (git, tmux, gh, an agent cmd) not
	// installed. The exit mapping also accepts exec.ErrNotFound for it.
	ErrToolMissing = errors.New("external tool or agent binary missing")

	// ErrUnsupportedVersion is deliberately in no class below, so it takes
	// the generic failure exit code.
	ErrUnsupportedVersion = errors.New("task.json version is newer than this binary supports")
)

// NotFound wraps ErrTaskNotFound around slug.
func NotFound(slug string) error {
	return fmt.Errorf("%w: %s", ErrTaskNotFound, slug)
}

// The failure classes that get their own exit codes, classified once here.
var (
	// NameErrs are names the user got wrong, which no retry can satisfy.
	NameErrs = []error{ErrInvalidSlug, ErrInvalidName, ErrUnknownWorkspace, ErrUnknownRepo}

	// PreconditionErrs exit 5: states a retry can satisfy once the user
	// clears the obstacle.
	PreconditionErrs = []error{ErrSlugInUse, ErrSessionExists, ErrBranchInUse, ErrBranchExists, ErrWorktreeUnusable, ErrSetupRunning}

	// ToolErrs are an external binary or an agent's own cmd not installed.
	ToolErrs = []error{ErrToolMissing, ErrAgentUnavailable}

	// NotFoundErrs are missing targets, which exit 4.
	NotFoundErrs = []error{ErrTaskNotFound}
)

// IsAny reports whether err wraps any sentinel in set.
func IsAny(err error, set []error) bool {
	for _, sentinel := range set {
		if errors.Is(err, sentinel) {
			return true
		}
	}
	return false
}

// Refused reports whether err is in a name, precondition or tool class,
// i.e. a check made before any action was taken.
func Refused(err error) bool {
	return IsAny(err, NameErrs) || IsAny(err, PreconditionErrs) || IsAny(err, ToolErrs)
}

// NameTaken reports whether Create refused a slug already held by a task
// directory, session or branch, which a generated slug retries past.
func NameTaken(err error) bool {
	return IsAny(err, []error{ErrSlugInUse, ErrSessionExists, ErrBranchExists})
}

// Refusal is work bosun declined to destroy, carrying the --force hint
// that clears it.
type Refusal interface {
	error
	ForceHint() string
}

// AsRefusal returns the refusal err wraps, and false when it wraps none.
func AsRefusal(err error) (Refusal, bool) {
	var r Refusal
	ok := errors.As(err, &r)
	return r, ok
}
