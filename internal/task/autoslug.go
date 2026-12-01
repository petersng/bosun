package task

import (
	"context"
	"fmt"
)

// MaxAutoSlugAttempts bounds how many generated slugs a creation tries.
const MaxAutoSlugAttempts = 5

// CreateAuto is Create, except an empty req.Slug is generated, retrying with
// a fresh one when the directory, session, or derived branch is taken.
func CreateAuto(ctx context.Context, d Deps, req CreateRequest, generate func() string) (*File, error) {
	if req.Slug != "" {
		return Create(ctx, d, req)
	}
	req.NewBranch = req.Branch == ""
	var f *File
	var err error
	for range MaxAutoSlugAttempts {
		req.Slug = generate()
		f, err = Create(ctx, d, req)
		if err == nil || !NameTaken(err) {
			return f, err
		}
	}
	return nil, fmt.Errorf("could not find a free generated slug after %d attempts: %w", MaxAutoSlugAttempts, err)
}
