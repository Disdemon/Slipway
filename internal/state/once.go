package state

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/Disdemon/DokForge/internal/workload"
)

// Services that run once per deploy, and services whose deploys wait for
// those of others: see docs/adr/0078-services-that-run-once.md.

// What another service's deploy is doing that one waits for.
const (
	WaitDeploying = "deploying"
	WaitBuilding  = "building"
	WaitFailed    = "failed"
	WaitNew       = "new" // not deployed yet
)

// Wait is a service whose deploy the latest one of another waits for.
type Wait struct {
	Service string `json:"service"`
	State   string `json:"state"`
}

// waitsColumn lists what a service's pending deploy waits for: the services
// it names, still there, whose latest deploy has not ended well or which are
// being built. A rollback DokForge made waits for nothing: what it brings back
// ran before.
const waitsColumn = `CASE WHEN s.spec ? 'wait_for' AND dl.status = 'pending' AND NOT dl.automatic THEN
	(SELECT jsonb_agg(jsonb_build_object('service', o.name, 'state', CASE
	          WHEN ob.status IN ('queued', 'running', 'waiting') THEN 'building'
	          WHEN od.status IS NULL THEN 'new'
	          WHEN od.status = 'failed' THEN 'failed' ELSE 'deploying' END) ORDER BY o.name)
	 FROM services o
	 LEFT JOIN LATERAL (SELECT status FROM deploys WHERE service_id = o.id ORDER BY number DESC LIMIT 1) od ON true
	 LEFT JOIN LATERAL (SELECT status FROM builds WHERE service_id = o.id ORDER BY number DESC LIMIT 1) ob ON true
	 WHERE o.environment_id = s.environment_id AND o.id <> s.id AND s.spec->'wait_for' ? o.name
	   AND (od.status IS DISTINCT FROM 'succeeded' OR ob.status IN ('queued', 'running', 'waiting'))) END`

// WaitingFor says what the service's pending deploy waits for, or nothing.
func (s Service) WaitingFor() string {
	if s.Deploy.Status != DeployPending {
		return ""
	}
	if len(s.Waits) == 0 {
		switch s.Deploy.Scan {
		case ScanWaiting:
			return "looking for known holes in its image"
		case ScanStopped:
			return "stopped by the image scan"
		}
		return ""
	}
	parts := make([]string, 0, len(s.Waits))
	for _, w := range s.Waits {
		switch w.State {
		case WaitFailed:
			parts = append(parts, w.Service+", which failed")
		case WaitBuilding:
			parts = append(parts, w.Service+", which is being built")
		case WaitNew:
			parts = append(parts, w.Service+", which is not deployed yet")
		default:
			parts = append(parts, w.Service)
		}
	}
	return "waiting for " + strings.Join(parts, "; and for ")
}

// WaitingDeploys implements Store: the services with a pending deploy that
// names others to wait for, whether or not it still waits.
func (s *PostgresStore) WaitingDeploys(ctx context.Context) ([]Service, error) {
	return s.listServices(ctx, s.pool, "dl.status = 'pending' AND s.spec ? 'wait_for'")
}

// canRunOnce refuses to run a service once that others use while it runs.
func canRunOnce(svc Service) error {
	switch {
	case svc.Database != nil:
		return errors.New("a database keeps running: it cannot run once")
	case len(svc.Domains) > 0:
		return fmt.Errorf("a service that runs once stops before anyone can visit it, so %s cannot have a domain", svc.Label())
	case len(svc.PathOf) > 0:
		return fmt.Errorf("%s%s leads to %s, and a service that runs once stops before anyone can visit it", svc.PathOf[0].Host, svc.PathOf[0].Path, svc.Label())
	case svc.Autoscale != nil:
		return fmt.Errorf("%s scales automatically, and a service that runs once has one replica; turn that off first", svc.Label())
	case svc.Replicas > 1:
		return fmt.Errorf("%s has %d replicas, and a service that runs once has one; scale it to 1 first", svc.Label(), svc.Replicas)
	}
	return nil
}

// checkWaits refuses a service that would wait for itself, directly or by
// way of others: none of them would ever start.
func checkWaits(ctx context.Context, tx pgx.Tx, envID, name string, waitFor []string) error {
	rows, err := tx.Query(ctx, `SELECT name, spec->'wait_for' FROM services
		WHERE environment_id = $1 AND spec ? 'wait_for' AND name <> $2`, envID, name)
	if err != nil {
		return err
	}
	needs := map[string][]string{name: waitFor}
	var other string
	var its []string
	if _, err := pgx.ForEachRow(rows, []any{&other, &its}, func() error {
		needs[other] = slices.Clone(its)
		return nil
	}); err != nil {
		return err
	}
	seen := map[string]bool{}
	var back func(at string, path []string) []string
	back = func(at string, path []string) []string {
		for _, n := range needs[at] {
			if n == name {
				return append(path, n)
			}
			if !seen[n] {
				seen[n] = true
				if p := back(n, append(path, n)); p != nil {
					return p
				}
			}
		}
		return nil
	}
	if p := back(name, []string{name}); p != nil {
		return kindError(ErrInvalid, fmt.Errorf("services cannot wait for each other: %s", strings.Join(p, " waits for ")))
	}
	return nil
}

// onceLabel describes how a service that runs once does, or is "".
func onceLabel(s workload.Spec) string {
	if s.Once == nil {
		return ""
	}
	out := fmt.Sprintf("runs once, for at most %s", s.OnceTimeout())
	switch s.Once.Retries {
	case 0:
	case 1:
		out += ", tried again once"
	default:
		out += fmt.Sprintf(", tried again %d times", s.Once.Retries)
	}
	return out
}
