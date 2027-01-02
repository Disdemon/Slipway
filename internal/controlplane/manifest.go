package controlplane

import (
	"cmp"
	"context"

	"github.com/Disdemon/DokForge/internal/eject"
	"github.com/Disdemon/DokForge/internal/manifest"
	"github.com/Disdemon/DokForge/internal/state"
)

// environmentServices returns the services of one environment of a
// project; "" is production.
func (cp *ControlPlane) environmentServices(ctx context.Context, project, env string) ([]state.Service, error) {
	return cp.store.ListServices(ctx, project, cmp.Or(env, state.DefaultEnvironment))
}

// ExportManifest writes an environment's services as a dokforge.toml. See
// docs/adr/0020-dokforge-toml.md.
func (cp *ControlPlane) ExportManifest(ctx context.Context, project, env string) (string, error) {
	services, err := cp.environmentServices(ctx, project, env)
	if err != nil {
		return "", err
	}
	return string(manifest.Export(project, env, services)), nil
}

// Eject writes what runs an environment's services without DokForge: a
// Compose file, a Caddyfile, a .env and backup scripts. Secrets' values are
// in the .env only when withSecrets is set.
func (cp *ControlPlane) Eject(ctx context.Context, project, env string, withSecrets bool) (eject.Output, error) {
	services, err := cp.environmentServices(ctx, project, env)
	if err != nil {
		return eject.Output{}, err
	}
	shared, err := cp.store.SharedService(ctx, project, env)
	if err != nil {
		return eject.Output{}, storeErr(err)
	}
	out, err := eject.Eject(eject.Input{Project: project, Environment: env, Services: services, Shared: shared, WithSecrets: withSecrets})
	if err != nil {
		return out, err
	}
	cp.log.Info("environment ejected", "project", project, "environment", env, "services", len(services),
		"with_secrets", withSecrets)
	return out, nil
}
