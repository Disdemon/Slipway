package state

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Disdemon/DokForge/internal/guard"
)

// Services whose number of replicas follows how busy they are. See
// docs/adr/0086-automatic-scaling.md.

// Autoscale is when a service gets more replicas, and how many it may have.
type Autoscale struct {
	Min int `json:"min"`
	Max int `json:"max"`
	// CPUPercent is how busy each replica should be, of its CPU limit or of
	// one core without one; 0 leaves the CPU out of it.
	CPUPercent int `json:"cpu_percent,omitempty"`
	// RequestsPerMinute is how many requests each replica should get; 0
	// leaves them out of it.
	RequestsPerMinute int `json:"requests_per_minute,omitempty"`
}

const (
	// DefaultAutoscaleCPU is the CPUPercent of a service that sets nothing.
	DefaultAutoscaleCPU = 70
	minAutoscaleCPU     = 10
	maxAutoscaleCPU     = 90
	maxAutoscaleRate    = 10_000_000
	// busyNode is the CPU use, in percent, from which a server gets no more
	// replicas by itself.
	busyNode = 90
)

// Check completes the setting and says what is wrong with it.
func (a *Autoscale) Check() error {
	if a.Min == 0 {
		a.Min = 1
	}
	if a.CPUPercent == 0 && a.RequestsPerMinute == 0 {
		a.CPUPercent = DefaultAutoscaleCPU
	}
	switch {
	case a.Min < 1 || a.Max > MaxReplicas:
		return fmt.Errorf("a service has 1 to %d replicas", MaxReplicas)
	case a.Max <= a.Min:
		return fmt.Errorf("the most replicas must be more than the fewest, %d", a.Min)
	case a.CPUPercent != 0 && (a.CPUPercent < minAutoscaleCPU || a.CPUPercent > maxAutoscaleCPU):
		return fmt.Errorf("the CPU use to aim for is %d to %d percent", minAutoscaleCPU, maxAutoscaleCPU)
	case a.RequestsPerMinute < 0 || a.RequestsPerMinute > maxAutoscaleRate:
		return fmt.Errorf("the requests a minute to aim for are 1 to %d", maxAutoscaleRate)
	}
	return nil
}

// Clamp keeps a number of replicas within the setting's limits.
func (a Autoscale) Clamp(n int) int { return min(max(n, a.Min), a.Max) }

func describeAutoscale(a *Autoscale) string {
	if a == nil {
		return "no longer scales automatically"
	}
	var by []string
	if a.CPUPercent > 0 {
		by = append(by, fmt.Sprintf("%d%% CPU", a.CPUPercent))
	}
	if a.RequestsPerMinute > 0 {
		by = append(by, fmt.Sprintf("%d requests a minute", a.RequestsPerMinute))
	}
	return fmt.Sprintf("scales automatically, %d to %d replicas, for %s each", a.Min, a.Max, strings.Join(by, " and "))
}

// Serving is how many replicas get visitors: all but those that are leaving.
func (s Service) Serving() int {
	if s.DrainTo > 0 && s.DrainTo < s.Replicas {
		return s.DrainTo
	}
	return max(s.Replicas, 1)
}

// Leaving reports whether the nth replica gets no more visitors and goes soon.
func (s Service) Leaving(n int) bool { return n > s.Serving() }

// notScaled refuses what an automatically scaled service cannot do.
func notScaled(svc Service) error {
	if svc.Autoscale == nil {
		return nil
	}
	return fmt.Errorf("%s scales automatically between %d and %d replicas; turn that off first", svc.Label(), svc.Autoscale.Min, svc.Autoscale.Max)
}

// SetAutoscale implements Store.
func (s *PostgresStore) SetAutoscale(ctx context.Context, project, env, name string, a *Autoscale, offline []string, now time.Time) (Service, Change, error) {
	var svc Service
	var change Change
	if a != nil {
		c := *a
		if err := c.Check(); err != nil {
			return svc, change, kindError(ErrInvalid, err)
		}
		a = &c
	}
	err := s.placementTx(ctx, func(tx pgx.Tx) error {
		cur, err := s.getService(ctx, tx, project, env, name, true)
		if err != nil {
			return err
		}
		if a != nil {
			if err := steady(cur); err != nil {
				return err
			}
			if err := replicable(cur); err != nil {
				return kindError(ErrInvalid, err)
			}
			if cur.Spec.Site != nil {
				return kindError(ErrInvalid, fmt.Errorf("%s is a website without a container, which uses nothing to scale by", cur.Label()))
			}
		}
		if cur.Autoscale == nil && a == nil || cur.Autoscale != nil && a != nil && *cur.Autoscale == *a {
			svc = cur
			return nil
		}
		var raw []byte
		if a != nil {
			if raw, err = json.Marshal(a); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, "UPDATE services SET autoscale = $2, autoscaled_at = $3 WHERE id = $1", cur.ID, raw, now); err != nil {
			return err
		}
		cur.Autoscale = a
		changes := []string{describeAutoscale(a)}
		if a != nil {
			if was, n := cur.Serving(), a.Clamp(cur.Serving()); n != was {
				if err := s.resize(ctx, tx, &cur, n, offline, now, &change); err != nil {
					return err
				}
				changes = append(changes, replicaChange(was, n))
			}
		}
		if err := recordConfigChange(ctx, tx, cur.ID, changes, now); err != nil {
			return err
		}
		if svc, err = s.getService(ctx, tx, project, env, name, false); err != nil {
			return err
		}
		// Whether it may sleep and where its domains point depend on it.
		for _, id := range nodesOf(svc.Placements()) {
			change.Nodes = appendNode(change.Nodes, id)
		}
		return bumpNodes(ctx, tx, change.Nodes)
	})
	return svc, change, err
}

func replicaChange(was, is int) string { return fmt.Sprintf("replicas %d → %d", was, is) }

// Autoscaled implements Store.
func (s *PostgresStore) Autoscaled(ctx context.Context) ([]Service, error) {
	return s.listServices(ctx, s.pool, "s.autoscale IS NOT NULL")
}

// ScaleTo implements Store.
func (s *PostgresStore) ScaleTo(ctx context.Context, id string, n int, why string, offline []string, now time.Time) (Service, Change, error) {
	var svc Service
	var change Change
	err := s.placementTx(ctx, func(tx pgx.Tx) error {
		cur, err := s.scanService(tx.QueryRow(ctx, serviceSelect+" WHERE s.id = $1 FOR UPDATE OF s", id))
		if errors.Is(err, pgx.ErrNoRows) {
			return kindError(ErrNotFound, errors.New("the service is gone"))
		}
		if err != nil {
			return err
		}
		svc = cur
		if cur.Autoscale == nil || cur.Deploy.Status == DeployPending || steady(cur) != nil {
			return nil // changed meanwhile
		}
		was := cur.Serving()
		if n = cur.Autoscale.Clamp(n); n == was {
			return nil
		}
		if err := s.resize(ctx, tx, &cur, n, offline, now, &change); err != nil {
			return err
		}
		if cur.Serving() == was {
			return nil // no server has room
		}
		if _, err := tx.Exec(ctx, "UPDATE services SET autoscaled_at = $2 WHERE id = $1", cur.ID, now); err != nil {
			return err
		}
		if err := recordConfigChange(ctx, tx, cur.ID, []string{replicaChange(was, cur.Serving()) + ", " + why}, now); err != nil {
			return err
		}
		if svc, err = s.getServiceByID(ctx, tx, cur.ID); err != nil {
			return err
		}
		return bumpNodes(ctx, tx, change.Nodes)
	})
	return svc, change, err
}

// resize has n replicas of an automatically scaled service serve. Those it
// has too many of leave: they get no more visitors, and FinishDrains removes
// them. New ones after the fewest it may have are only made where there is
// room, so there may be fewer than n after it. The caller bumps the nodes.
func (s *PostgresStore) resize(ctx context.Context, tx pgx.Tx, svc *Service, n int, offline []string, now time.Time, change *Change) error {
	defer func() {
		for _, id := range nodesOf(svc.Placements()) {
			change.Nodes = appendNode(change.Nodes, id)
		}
	}()
	if n < svc.Replicas {
		// More of those that were leaving stay, or more leave.
		if n < svc.Serving() {
			svc.DrainAt = &now
		}
		svc.DrainTo = n
		_, err := tx.Exec(ctx, "UPDATE services SET drain_to = $2, drain_at = $3 WHERE id = $1", svc.ID, n, svc.DrainAt)
		return err
	}
	had := svc.Replicas
	if err := addReplicas(ctx, tx, *svc, n); err != nil {
		return err
	}
	svc.Replicas, svc.DrainTo, svc.DrainAt = n, 0, nil
	nodes, err := s.placeReplicas(ctx, tx, *svc, nil, offline...)
	if err != nil {
		return err
	}
	for _, id := range nodes {
		change.Nodes = appendNode(change.Nodes, id)
	}
	placed, err := s.getServiceByID(ctx, tx, svc.ID)
	if err != nil {
		return err
	}
	svc.ReplicaNodes = placed.ReplicaNodes
	// The new ones no server has room for are not kept waiting.
	for svc.Replicas > max(had, svc.Autoscale.Min) && !slices.ContainsFunc(svc.ReplicaNodes, func(r ReplicaNode) bool {
		return r.Ordinal == svc.Replicas && r.NodeID != ""
	}) {
		svc.Replicas--
	}
	if _, err := tx.Exec(ctx, "DELETE FROM service_replicas WHERE service_id = $1 AND ordinal > $2", svc.ID, svc.Replicas); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, "UPDATE services SET replicas = $2, drain_to = NULL, drain_at = NULL WHERE id = $1", svc.ID, svc.Replicas)
	return err
}

// FinishDrains implements Store.
func (s *PostgresStore) FinishDrains(ctx context.Context, before time.Time) ([]Service, Change, error) {
	var out []Service
	var change Change
	err := s.placementTx(ctx, func(tx pgx.Tx) error {
		// A deploy going on counts every replica; they leave after it.
		services, err := s.listServices(ctx, tx, "s.drain_to IS NOT NULL AND s.drain_at <= $1 AND dl.status IS DISTINCT FROM 'pending'", before)
		if err != nil {
			return err
		}
		for _, svc := range services {
			for _, id := range nodesOf(svc.Placements()) {
				change.Nodes = appendNode(change.Nodes, id)
			}
			n := svc.Serving()
			if _, err := tx.Exec(ctx, "DELETE FROM service_replicas WHERE service_id = $1 AND ordinal > $2", svc.ID, n); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, "UPDATE services SET replicas = $2, drain_to = NULL, drain_at = NULL WHERE id = $1", svc.ID, n); err != nil {
				return err
			}
			if svc, err = s.getServiceByID(ctx, tx, svc.ID); err != nil {
				return err
			}
			out = append(out, svc)
		}
		return bumpNodes(ctx, tx, change.Nodes)
	})
	return out, change, err
}

// LoadMinute is what a service's replicas did in one minute, together.
type LoadMinute struct {
	At time.Time
	// Replicas is how many of them were measured.
	Replicas int
	CPU      float64 // percent of one core
	Requests int64
}

// Load is what a service's replicas did lately, since they last changed.
type Load struct {
	Minutes []LoadMinute
	// Since is when its number of replicas, or what they run, last changed.
	Since time.Time
}

// ServiceLoad implements Store.
func (s *PostgresStore) ServiceLoad(ctx context.Context, svc Service, from time.Time) (Load, error) {
	var out Load
	err := s.pool.QueryRow(ctx, `SELECT greatest(s.autoscaled_at, s.created_at, (SELECT max(finished_at) FROM deploys WHERE service_id = s.id))
		FROM services s WHERE s.id = $1`, svc.ID).Scan(&out.Since)
	if err != nil {
		return out, err
	}
	if out.Since.After(from) {
		from = out.Since
	}
	var names []string
	for _, p := range svc.Placements() {
		names = append(names, svc.AsReplica(p.Ordinal, p.NodeID).WorkloadName())
	}
	rows, err := s.pool.Query(ctx, `SELECT m.at, m.n, m.cpu, coalesce(t.requests, 0) FROM
		(SELECT at, count(*) AS n, sum(cpu) AS cpu FROM workload_metrics WHERE workload = ANY($1) AND at >= $2 GROUP BY at) m
		LEFT JOIN (SELECT at, sum(ok + redirects + client_errors + server_errors)::bigint AS requests
			FROM workload_traffic WHERE workload = ANY($1) AND at >= $2 GROUP BY at) t ON t.at = m.at
		ORDER BY m.at`, names, from)
	if err != nil {
		return out, err
	}
	out.Minutes, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (LoadMinute, error) {
		var m LoadMinute
		err := row.Scan(&m.At, &m.Replicas, &m.CPU, &m.Requests)
		m.At = m.At.UTC()
		return m, err
	})
	return out, err
}

// spareRoom is where automatic scaling may start replicas of a service.
type spareRoom struct {
	svc   Service
	nodes map[string]NodeCapacity
	// need is what one replica uses, by what the others use now.
	need int64
}

// replicaNeedSQL is the most memory a replica of service pl.service_id was
// last seen to use.
const replicaNeedSQL = `(SELECT max(l.memory_used) FROM placements o CROSS JOIN LATERAL (SELECT m.memory_used FROM workload_metrics m
	WHERE m.workload = o.workload ORDER BY m.at DESC LIMIT 1) l WHERE o.service_id = pl.service_id)`

func (s *PostgresStore) spareRoomFor(ctx context.Context, tx pgx.Tx, svc Service) (*spareRoom, error) {
	r := &spareRoom{svc: svc}
	var err error
	if r.nodes, err = nodeCapacities(ctx, tx, ""); err != nil {
		return nil, err
	}
	if err := tx.QueryRow(ctx, "SELECT coalesce("+replicaNeedSQL+", 0)::bigint FROM (SELECT $1::text AS service_id) pl", svc.ID).Scan(&r.need); err != nil {
		return nil, err
	}
	// Replicas that started since the servers were last measured use memory
	// that nobody has seen yet.
	rows, err := tx.Query(ctx, `SELECT pl.node_id, sum(coalesce(`+replicaNeedSQL+`, 0))::bigint
		FROM placements pl JOIN services s ON s.id = pl.service_id
		WHERE s.autoscale IS NOT NULL AND pl.node_id IS NOT NULL AND pl.ordinal > 1
		  AND NOT EXISTS (SELECT 1 FROM workload_metrics m WHERE m.workload = pl.workload AND m.at >= s.autoscaled_at)
		GROUP BY pl.node_id`)
	if err != nil {
		return nil, err
	}
	var id string
	var unseen int64
	_, err = pgx.ForEachRow(rows, []any{&id, &unseen}, func() error {
		c := r.nodes[id]
		c.MemoryUsed += unseen
		r.nodes[id] = c
		return nil
	})
	return r, err
}

// at reports whether a node has room for one more replica. One that has not
// said yet how much it has does not.
func (r *spareRoom) at(id string) bool {
	c := r.nodes[id]
	return c.MemoryTotal > 0 && c.hasRoom(r.svc) && c.CPUPercent < busyNode &&
		c.MemoryUsed+max(r.need, r.svc.Spec.MemoryReserved) <= guard.Usable(c.MemoryTotal)
}

// take counts a new replica on a node.
func (r *spareRoom) take(id string) {
	c := r.nodes[id]
	c.MemoryUsed += max(r.need, r.svc.Spec.MemoryReserved)
	c.MemoryReserved += r.svc.Spec.MemoryReserved
	c.CPUReserved += r.svc.Spec.CPUReserved
	r.nodes[id] = c
}
