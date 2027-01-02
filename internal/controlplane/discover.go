package controlplane

import (
	"context"
	"errors"

	"github.com/Disdemon/DokForge/internal/discover"
)

// Found is what a search of GitHub or Docker Hub gave. Unavailable says why
// there is nothing when the site could not be asked: that is no fault of
// DokForge's, and the rest of the Create box works without it.
type Found[T any] struct {
	Results     []T    `json:"results"`
	Unavailable string `json:"unavailable,omitempty"`
}

func found[T any](results []T, err error) (Found[T], error) {
	var u *discover.Unavailable
	switch {
	case errors.As(err, &u):
		return Found[T]{Results: []T{}, Unavailable: u.Reason}, nil
	case errors.Is(err, discover.ErrBadQuery):
		return Found[T]{}, &invalidArgError{err}
	}
	return Found[T]{Results: results}, err
}

// FindRepositories searches GitHub's public repositories.
func (cp *ControlPlane) FindRepositories(ctx context.Context, q string) (Found[discover.Repository], error) {
	return found(cp.discover.Repositories(ctx, q, cp.searchToken(ctx)))
}

// FindImages searches the images on Docker Hub.
func (cp *ControlPlane) FindImages(ctx context.Context, q string) (Found[discover.Image], error) {
	return found(cp.discover.Images(ctx, q))
}

// ImageTags lists versions of an image on Docker Hub.
func (cp *ControlPlane) ImageTags(ctx context.Context, image string) (Found[string], error) {
	return found(cp.discover.Tags(ctx, image))
}

// searchToken is a token of the GitHub App, if it is installed anywhere:
// GitHub allows three times the searches with one.
func (cp *ControlPlane) searchToken(ctx context.Context) string {
	insts, err := cp.store.ListInstallations(ctx)
	if err != nil {
		return ""
	}
	for _, in := range insts {
		if in.Suspended {
			continue
		}
		if token, err := cp.installationToken(ctx, in.ID); err == nil {
			return token
		}
	}
	return ""
}
