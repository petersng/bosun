package git

import (
	"errors"
	"fmt"
	"strings"
)

// DefaultRemote is where a base naming no remote is fetched from.
const DefaultRemote = "origin"

// ErrInvalidRef is a ref this package refuses to put in a git argv.
var ErrInvalidRef = errors.New("invalid git ref")

// ValidateRef refuses a ref git would read as an option or that cannot name
// anything: "--upload-pack=cmd" arrives as a flag git runs, and an empty
// ref turns "..HEAD" into HEAD..HEAD, counting zero for an unresolved state.
func ValidateRef(ref string) error {
	switch {
	case ref == "":
		return fmt.Errorf("%w: empty", ErrInvalidRef)
	case strings.HasPrefix(ref, "-"):
		return fmt.Errorf("%w: %q begins with a dash, which git reads as an option", ErrInvalidRef, ref)
	case strings.ContainsFunc(ref, isControl):
		return fmt.Errorf("%w: %q contains a control character", ErrInvalidRef, ref)
	}
	return nil
}

func isControl(r rune) bool { return r < 0x20 || r == 0x7f }

// branchSpecialChars are characters git-check-ref-format(1) forbids anywhere in a branch name.
const branchSpecialChars = "~^:?*["

// branchError is a broken branch name rule, worded for the user. It matches ErrInvalidRef.
type branchError string

func (e branchError) Error() string { return string(e) }

func (e branchError) Is(target error) bool { return target == ErrInvalidRef }

// ValidateBranch refuses what ValidateRef does plus the common
// git-check-ref-format(1) rules, naming the broken one, so a bad name fails
// before git worktree add.
func ValidateBranch(name string) error {
	if name == "" {
		return branchError("branch cannot be empty")
	}
	if err := ValidateRef(name); err != nil {
		return fmt.Errorf("branch: %w", err)
	}
	switch {
	case strings.Contains(name, " "):
		return branchError("branch cannot contain a space")
	case strings.Contains(name, ".."):
		return branchError(`branch cannot contain ".."`)
	case strings.HasPrefix(name, "/"):
		return branchError(`branch cannot start with "/"`)
	case strings.HasSuffix(name, "/"):
		return branchError(`branch cannot end with "/"`)
	case strings.HasSuffix(name, ".lock"):
		return branchError(`branch cannot end with ".lock"`)
	}
	if i := strings.IndexAny(name, branchSpecialChars); i >= 0 {
		return branchError(fmt.Sprintf("branch cannot contain %q", rune(name[i])))
	}
	return nil
}

// SplitRemoteRef splits a base such as "origin/main" into the remote it
// names and the ref on that remote, given the repo's own remote names. A
// base naming no remote is a plain ref on DefaultRemote.
func SplitRemoteRef(remotes []string, base string) (remote, ref string) {
	for _, r := range remotes {
		if rest, ok := strings.CutPrefix(base, r+"/"); ok && rest != "" {
			return r, rest
		}
	}
	return DefaultRemote, base
}
