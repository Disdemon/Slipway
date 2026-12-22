package state

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Disdemon/Slipway/internal/workload"
)

// The dashboard changes one thing about a service at a time. PutService
// replaces the whole of it, so two people changing different things would
// undo each other's.

// SetServiceDomain implements Store.
func (s *PostgresStore) SetServiceDomain(ctx context.Context, project, env, name string, d Domain, now time.Time) (Service, Change, error) {
	one, err := normalizeDomains([]Domain{{Host: strings.ToLower(strings.TrimSpace(d.Host)), Port: d.Port}})
	if err != nil {
		return Service{}, Change{}, kindError(ErrInvalid, err)
	}
	return s.changeService(ctx, project, env, name, now, deployMeta{}, func(cur Service, _ *workload.Spec, settings *serviceSettings) error {
		if cur.Database != nil {
			return kindError(ErrInvalid, errors.New("a database has no domains; make it public instead"))
		}
		domains := slices.Clone(settings.domains)
		if i := slices.IndexFunc(domains, func(have Domain) bool { return have.Host == one[0].Host }); i >= 0 {
			domains[i].Port = one[0].Port
		} else {
			domains = append(domains, one[0])
		}
		slices.SortFunc(domains, func(a, b Domain) int { return strings.Compare(a.Host, b.Host) })
		settings.domains = domains
		return nil
	})
}

// RemoveServiceDomain implements Store.
func (s *PostgresStore) RemoveServiceDomain(ctx context.Context, project, env, name, host string, now time.Time) (Service, Change, error) {
	host = strings.ToLower(host)
	return s.changeService(ctx, project, env, name, now, deployMeta{}, func(cur Service, _ *workload.Spec, settings *serviceSettings) error {
		i := slices.IndexFunc(settings.domains, func(d Domain) bool { return d.Host == host })
		if i < 0 {
			return kindError(ErrNotFound, fmt.Errorf("%s has no domain %s", cur.Label(), host))
		}
		settings.domains = slices.Delete(slices.Clone(settings.domains), i, i+1)
		return nil
	})
}

// SetImage implements Store.
func (s *PostgresStore) SetImage(ctx context.Context, project, env, name, image string, now time.Time) (Service, Change, error) {
	image = strings.TrimSpace(image)
	return s.changeService(ctx, project, env, name, now, deployMeta{}, func(cur Service, spec *workload.Spec, _ *serviceSettings) error {
		switch {
		case image == "":
			return kindError(ErrInvalid, errors.New("give an image, such as nginx:1.27"))
		case cur.Git != nil:
			return kindError(ErrInvalid, fmt.Errorf("%s runs the images it is built into; push or build it instead", cur.Label()))
		case cur.Database != nil:
			return kindError(ErrInvalid, fmt.Errorf("%s is a database: Slipway picks its image", cur.Label()))
		}
		spec.Image = image
		return nil
	})
}
