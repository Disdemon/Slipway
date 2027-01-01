package state

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Disdemon/DokForge/internal/workload"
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
		if cur.Database != nil && !cur.Database.KeepsFiles() {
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
			return kindError(ErrInvalid, fmt.Errorf("%s is a database: DokForge picks its image", cur.Label()))
		}
		spec.Image = image
		return nil
	})
}

// SettingsChange is a change to how a service's container runs. Nil fields
// stay as they are; a zero value takes the setting away.
type SettingsChange struct {
	Command     *[]string
	Entrypoint  *[]string
	User        *string
	Container   *workload.Container
	Health      *workload.HealthCheck
	MemoryBytes *int64
	CPUMillis   *int64
	// MemoryReserved and CPUReserved are what its server keeps for it.
	MemoryReserved *int64
	CPUReserved    *int64
	Volumes        *[]workload.Volume
	Ports          *[]workload.Port
	// Once has it run once per deploy and stop; KeepRunning undoes that.
	Once        *workload.Once
	KeepRunning bool
	// Site has the edge proxy serve it as a website, without a container;
	// RunContainer undoes that.
	Site         *workload.Site
	RunContainer bool
	// Trace has its requests recorded; NoTrace undoes that.
	Trace   *workload.Trace
	NoTrace bool
	// WaitFor names the services whose deploys its own wait for.
	WaitFor *[]string
	// StopFirst has the old container stop before the new one starts.
	StopFirst *bool
}

// ChangeSettings implements Store.
func (s *PostgresStore) ChangeSettings(ctx context.Context, project, env, name string, ch SettingsChange, now time.Time) (Service, Change, error) {
	return s.changeService(ctx, project, env, name, now, deployMeta{}, func(cur Service, spec *workload.Spec, _ *serviceSettings) error {
		if cur.Database != nil && (ch.Command != nil || ch.Entrypoint != nil || ch.User != nil || ch.Container != nil || ch.Health != nil || ch.Volumes != nil || ch.Ports != nil || ch.Once != nil || ch.Site != nil || ch.Trace != nil || ch.WaitFor != nil || ch.StopFirst != nil) {
			return kindError(ErrInvalid, fmt.Errorf("%s is a database: only its memory and CPU limits can be changed", cur.Label()))
		}
		if ch.Command != nil {
			spec.Command = slices.Clone(*ch.Command)
		}
		if ch.Entrypoint != nil {
			spec.Entrypoint = slices.Clone(*ch.Entrypoint)
		}
		if ch.User != nil {
			spec.User = *ch.User
		}
		if ch.Container != nil {
			spec.Container = ch.Container.Clone()
		}
		if ch.Once != nil {
			o := *ch.Once
			spec.Once = &o
		}
		if ch.KeepRunning {
			spec.Once = nil
		}
		if ch.Site != nil {
			spec.Site = &workload.Site{Folder: strings.TrimSpace(ch.Site.Folder), Fallback: ch.Site.Fallback}
		}
		if ch.RunContainer {
			spec.Site = nil
		}
		if ch.Trace != nil {
			trace := *ch.Trace
			spec.Trace = &trace
		}
		if ch.NoTrace {
			spec.Trace = nil
		}
		if ch.WaitFor != nil {
			spec.WaitFor = slices.Clone(*ch.WaitFor)
		}
		if ch.StopFirst != nil {
			spec.StopFirst = *ch.StopFirst
		}
		if ch.Health != nil {
			h := *ch.Health
			spec.Health = &h
			if h == (workload.HealthCheck{}) {
				spec.Health = nil
			}
		}
		if ch.MemoryBytes != nil {
			spec.MemoryBytes = *ch.MemoryBytes
		}
		if ch.CPUMillis != nil {
			spec.CPUMillis = *ch.CPUMillis
		}
		if ch.MemoryReserved != nil {
			spec.MemoryReserved = *ch.MemoryReserved
		}
		if ch.CPUReserved != nil {
			spec.CPUReserved = *ch.CPUReserved
		}
		if ch.Volumes != nil {
			spec.Volumes = slices.Clone(*ch.Volumes)
		}
		if ch.Ports != nil {
			spec.Ports = slices.Clone(*ch.Ports)
			if err := checkReservedPorts(*spec); err != nil {
				return kindError(ErrInvalid, err)
			}
		}
		return nil
	})
}
