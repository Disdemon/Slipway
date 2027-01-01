package state

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Disdemon/DokForge/internal/guard"
	"github.com/Disdemon/DokForge/internal/workload"
)

// Replicas are copies of a stateless service on several servers. A
// service's first replica is the service itself, placed at
// services.node_id; the others are rows of service_replicas, and each runs
// as its own workload, <workload>-r<n>. See docs/adr/0034-replicas.md.

// MaxReplicas is the most replicas a service may have.
const MaxReplicas = 20

// ReplicaNode is where one replica of a service runs.
type ReplicaNode struct {
	Ordinal int `json:"ordinal"`
	// NodeID is empty while the replica waits for a server.
	NodeID string `json:"node_id,omitempty"`
}

// ReplicaWorkloadName is the workload the nth replica of a service whose
// workload is base runs as.
func ReplicaWorkloadName(base string, n int) string {
	if n <= 1 {
		return base
	}
	return base + "-r" + strconv.Itoa(n)
}

// Placements lists every replica of the service, its first included.
func (s Service) Placements() []ReplicaNode {
	first := s.NodeID
	if s.copied {
		first = s.firstNode
	}
	out := []ReplicaNode{{Ordinal: 1, NodeID: first}}
	for _, r := range s.ReplicaNodes {
		if r.Ordinal <= s.Replicas {
			out = append(out, r)
		}
	}
	return out
}

// AsReplica is the service as its nth replica, on a node. Its Placements
// still say where every replica is.
func (s Service) AsReplica(n int, nodeID string) Service {
	if !s.copied {
		s.firstNode, s.copied = s.NodeID, true
	}
	s.Replica = n
	s.NodeID = nodeID
	return s
}

// replicaPeersSQL selects, for the nodes in $1, the nodes that run
// replicas of the replicated services on them, or have a part in passing
// requests on to a service that moved, or that share an environment where a
// domain has paths that lead to other services.
const replicaPeersSQL = `SELECT b.node_id FROM placements a
	JOIN placements b ON b.service_id = a.service_id JOIN services s ON s.id = a.service_id
	WHERE a.node_id = ANY($1) AND b.node_id IS NOT NULL AND s.replicas > 1
	UNION SELECT b.node_id FROM failover_parts a JOIN failover_parts b ON b.service_id = a.service_id AND b.kind = 'copy'
	WHERE a.kind = 'copy' AND a.node_id = ANY($1) AND b.node_id IS NOT NULL
	UNION SELECT CASE WHEN a.node_id = ANY($1) THEN m.from_node ELSE a.node_id END
	FROM service_moves m JOIN placements a ON a.service_id = m.service_id
	WHERE m.forwarding AND a.node_id IS NOT NULL AND (a.node_id = ANY($1) OR m.from_node = ANY($1))
	UNION SELECT b.node_id FROM environment_nodes a JOIN environment_nodes b ON b.environment_id = a.environment_id
	WHERE a.node_id = ANY($1) AND EXISTS (SELECT 1 FROM services o JOIN service_domains d ON d.service_id = o.id
		WHERE o.environment_id = a.environment_id AND d.rules ? 'paths')`

// ReplicaPeers returns the nodes that run replicas of the replicated
// services on the given nodes, which hear of the same changes.
func (s *PostgresStore) ReplicaPeers(ctx context.Context, ids []string) ([]string, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := s.pool.Query(ctx, "SELECT DISTINCT node_id FROM ("+replicaPeersSQL+") p ORDER BY node_id", ids)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// ScaleService implements Store.
func (s *PostgresStore) ScaleService(ctx context.Context, project, env, name string, n int, now time.Time) (Service, Change, error) {
	if n < 1 || n > MaxReplicas {
		return Service{}, Change{}, kindError(ErrInvalid, fmt.Errorf("replicas must be 1 to %d", MaxReplicas))
	}
	env = environmentName(env)
	var svc Service
	var change Change
	err := s.placementTx(ctx, func(tx pgx.Tx) error {
		cur, err := s.getService(ctx, tx, project, env, name, true)
		if err != nil {
			return err
		}
		if err := steady(cur); err != nil {
			return err
		}
		if err := notScaled(cur); err != nil {
			return kindError(ErrInvalid, err)
		}
		if n > 1 {
			if err := replicable(cur); err != nil {
				return kindError(ErrInvalid, err)
			}
		}
		if n == cur.Replicas && cur.DrainTo == 0 {
			svc = cur
			return nil
		}
		rows, err := tx.Query(ctx,
			"DELETE FROM service_replicas WHERE service_id = $1 AND ordinal > $2 RETURNING coalesce(node_id, '')", cur.ID, n)
		if err != nil {
			return err
		}
		gone, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		for _, id := range gone {
			change.Nodes = appendNode(change.Nodes, id)
		}
		if err := addReplicas(ctx, tx, cur, n); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "UPDATE services SET replicas = $2, updated_at = $3, drain_to = NULL, drain_at = NULL WHERE id = $1", cur.ID, n, now); err != nil {
			return err
		}
		if was := cur.Serving(); was != n {
			if err := recordConfigChange(ctx, tx, cur.ID, []string{replicaChange(was, n)}, now); err != nil {
				return err
			}
		}
		cur.Replicas, cur.DrainTo, cur.DrainAt = n, 0, nil
		nodes, err := s.placeReplicas(ctx, tx, cur, nil)
		if err != nil {
			return err
		}
		// The first replica's node routes to all of them.
		change.Nodes = appendNode(change.Nodes, cur.NodeID)
		for _, id := range nodes {
			change.Nodes = appendNode(change.Nodes, id)
		}
		if svc, err = s.getService(ctx, tx, project, env, name, false); err != nil {
			return err
		}
		return bumpNodes(ctx, tx, change.Nodes)
	})
	return svc, change, err
}

// addReplicas makes the rows of a service's replicas up to the nth, on no
// server yet.
func addReplicas(ctx context.Context, tx pgx.Tx, svc Service, n int) error {
	for k := max(svc.Replicas+1, 2); k <= n; k++ {
		workloadName := ReplicaWorkloadName(svc.AsReplica(1, "").WorkloadName(), k)
		var taken bool
		if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM placements WHERE workload = $1)", workloadName).Scan(&taken); err != nil {
			return err
		}
		if taken {
			return kindError(ErrConflict, fmt.Errorf("another service already runs as %s, the name of replica %d; rename one of them", workloadName, k))
		}
		if _, err := tx.Exec(ctx, "INSERT INTO service_replicas (service_id, ordinal) VALUES ($1, $2) ON CONFLICT DO NOTHING", svc.ID, k); err != nil {
			return err
		}
	}
	return nil
}

// replicable says why a service cannot have more than one replica.
func replicable(svc Service) error {
	switch {
	case svc.Database != nil:
		return fmt.Errorf("%s is a database, which runs as one container", svc.Label())
	case len(svc.Spec.Volumes) > 0:
		return fmt.Errorf("%s has volumes, which replicas cannot share; keep its data in a database or S3, and remove the volumes first", svc.Label())
	case svc.Spec.Once != nil:
		return fmt.Errorf("%s runs once per deploy and stops, which one container does", svc.Label())
	}
	return nil
}

// SpreadReplicas implements Store.
func (s *PostgresStore) SpreadReplicas(ctx context.Context, avoid []string) (Change, []ReplicaMove, error) {
	var change Change
	var moves []ReplicaMove
	err := s.placementTx(ctx, func(tx pgx.Tx) error {
		services, err := s.listServices(ctx, tx, "s.replicas > 1")
		if err != nil {
			return err
		}
		for _, svc := range services {
			if svc.NodeID != "" && slices.Contains(avoid, svc.NodeID) && svc.PinnedNode == "" && svc.PreDeployRunner() != 1 {
				id, placed, err := s.chooseNodeAvoiding(ctx, tx, svc, avoid)
				if err == nil && placed && id != svc.NodeID {
					if _, err := tx.Exec(ctx, "UPDATE services SET node_id = $2 WHERE id = $1", svc.ID, id); err != nil {
						return err
					}
					moves = append(moves, ReplicaMove{Service: svc.Label(), Replica: 1, From: svc.NodeID, To: id})
					change.Nodes = appendNode(appendNode(change.Nodes, svc.NodeID), id)
					svc.NodeID = id
				}
			}
			before := svc.Placements()
			nodes, err := s.placeReplicas(ctx, tx, svc, avoid)
			if err != nil {
				return err
			}
			if len(nodes) == 0 {
				continue
			}
			for _, id := range nodes {
				change.Nodes = appendNode(change.Nodes, id)
			}
			after, err := s.getServiceByID(ctx, tx, svc.ID)
			if err != nil {
				return err
			}
			now := after.Placements()
			for i, r := range before {
				if i < len(now) && now[i].NodeID != r.NodeID {
					moves = append(moves, ReplicaMove{Service: svc.Label(), Replica: r.Ordinal, From: r.NodeID, To: now[i].NodeID})
				}
			}
		}
		return bumpNodes(ctx, tx, change.Nodes)
	})
	return change, moves, err
}

// ReplicaMove is a replica SpreadReplicas moved. From or To is empty for
// a replica that waited for a server, or now waits for one.
type ReplicaMove struct {
	Service string
	Replica int
	From    string
	To      string
}

func (s *PostgresStore) getServiceByID(ctx context.Context, q querier, id string) (Service, error) {
	return s.scanService(q.QueryRow(ctx, serviceSelect+" WHERE s.id = $1", id))
}

// placeReplicas places a service's replicas after its first, one to a node
// where it can. A replica stays where it is unless its node is to be
// avoided or can no longer run it, or the node also runs another replica of
// the service while a node that runs none could take it. The replica that may
// be running a pre-deploy command stays too, unless the service is pinned
// elsewhere. The replicas an automatically scaled service has beyond its
// fewest come and go: they only go where there is room, not to the nodes in
// shy, and are not moved to spread them. It returns the nodes whose
// workloads changed.
func (s *PostgresStore) placeReplicas(ctx context.Context, tx pgx.Tx, svc Service, avoid []string, shy ...string) ([]string, error) {
	if svc.Replicas <= 1 {
		return nil, nil
	}
	rows, err := tx.Query(ctx,
		"SELECT ordinal, coalesce(node_id, '') FROM service_replicas WHERE service_id = $1 AND ordinal <= $2 ORDER BY ordinal",
		svc.ID, svc.Replicas)
	if err != nil {
		return nil, err
	}
	reps, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (ReplicaNode, error) {
		var r ReplicaNode
		err := row.Scan(&r.Ordinal, &r.NodeID)
		return r, err
	})
	if err != nil {
		return nil, err
	}
	nodes, err := nodesByLoad(ctx, tx, svc)
	if err != nil {
		return nil, err
	}
	builders := 0
	for _, n := range nodes {
		if n.builder {
			builders++
		}
	}
	usable := func(id string) bool {
		return slices.ContainsFunc(nodes, func(n nodeRow) bool { return n.id == id }) &&
			!slices.Contains(avoid, id) && (svc.PinnedNode == "" || id == svc.PinnedNode) &&
			(svc.Git == nil || builders > 0)
	}
	count := map[string]int{} // the service's replicas on each node
	if svc.NodeID != "" {
		count[svc.NodeID]++
	}
	for _, r := range reps {
		if r.NodeID != "" {
			count[r.NodeID]++
		}
	}
	var changed []string
	var room *spareRoom
	for i := range reps {
		r := &reps[i]
		cur := r.NodeID
		extra := svc.Autoscale != nil && r.Ordinal > svc.Autoscale.Min
		fits := func(id string) bool { return s.fits(ctx, tx, svc.AsReplica(r.Ordinal, id)) == nil }
		if cur != "" && r.Ordinal == svc.PreDeployRunner() && (svc.PinnedNode == "" || cur == svc.PinnedNode) {
			continue
		}
		if cur != "" {
			keep := usable(cur) && fits(cur)
			if keep && count[cur] > 1 && !extra {
				for _, n := range nodes {
					if count[n.id] == 0 && usable(n.id) && fits(n.id) {
						keep = false
						break
					}
				}
			}
			if keep {
				continue
			}
			count[cur]--
		}
		// The nodes that run fewest of its replicas first, then by load.
		candidates := slices.Clone(nodes)
		slices.SortStableFunc(candidates, func(a, b nodeRow) int { return count[a.id] - count[b.id] })
		if extra && room == nil {
			if room, err = s.spareRoomFor(ctx, tx, svc); err != nil {
				return nil, err
			}
		}
		next := ""
		for _, n := range candidates {
			if usable(n.id) && (!extra || !slices.Contains(shy, n.id) && room.at(n.id)) && fits(n.id) {
				next = n.id
				break
			}
		}
		if next != "" {
			count[next]++
			if extra {
				room.take(next)
			}
		}
		if next == cur {
			continue
		}
		r.NodeID = next
		if _, err := tx.Exec(ctx, "UPDATE service_replicas SET node_id = nullif($3, '') WHERE service_id = $1 AND ordinal = $2",
			svc.ID, r.Ordinal, next); err != nil {
			return nil, err
		}
		changed = appendNode(appendNode(changed, cur), next)
	}
	return changed, nil
}

// nodesOf returns the nodes of placed replicas.
func nodesOf(reps []ReplicaNode) []string {
	var out []string
	for _, r := range reps {
		if r.NodeID != "" {
			out = append(out, r.NodeID)
		}
	}
	return out
}

// nodeRow is a node in placement order.
type nodeRow struct {
	id      string
	builder bool
}

// hasRoom reports whether the node can keep svc's reserved memory and CPU for
// it beside what is reserved already. A node that has not said yet how much it
// has is given the benefit of the doubt.
func (c NodeCapacity) hasRoom(svc Service) bool {
	return (c.MemoryTotal == 0 || c.MemoryReserved+svc.Spec.MemoryReserved <= guard.Usable(c.MemoryTotal)) &&
		(c.CPUs == 0 || c.CPUReserved+svc.Spec.CPUReserved <= int64(c.CPUs)*1000)
}

// nodesByLoad returns the nodes, those with room for what the service
// reserves first, then those running the fewest workloads apart
// from the given service's first, oldest first among equals.
func nodesByLoad(ctx context.Context, tx pgx.Tx, svc Service) ([]nodeRow, error) {
	rows, err := tx.Query(ctx,
		`SELECT n.id, n.builder FROM nodes n LEFT JOIN placements pl ON pl.node_id = n.id AND pl.service_id <> $1
		 GROUP BY n.id, n.enrolled_at ORDER BY count(pl.service_id), n.enrolled_at, n.id`, svc.ID)
	if err != nil {
		return nil, err
	}
	nodes, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (nodeRow, error) {
		var n nodeRow
		err := row.Scan(&n.id, &n.builder)
		return n, err
	})
	if err != nil || len(nodes) < 2 {
		return nodes, err
	}
	capacity, err := nodeCapacities(ctx, tx, svc.ID)
	if err != nil {
		return nil, err
	}
	slices.SortStableFunc(nodes, func(a, b nodeRow) int {
		switch ra, rb := capacity[a.id].hasRoom(svc), capacity[b.id].hasRoom(svc); {
		case ra && !rb:
			return -1
		case rb && !ra:
			return 1
		}
		return 0
	})
	return nodes, nil
}

// fits checks that a node can run a replica of a service, svc as that
// replica on that node, beside everything else placed there.
func (s *PostgresStore) fits(ctx context.Context, q querier, svc Service) error {
	if err := svc.failoverFits(); err != nil {
		return err
	}
	placed, err := s.placedOn(ctx, q, svc.NodeID)
	if err != nil {
		return err
	}
	ordinal := max(svc.Replica, 1)
	set := []workload.Spec{checkWorkload(svc)}
	for _, p := range placed {
		if p.ID == svc.ID && max(p.Replica, 1) == ordinal {
			continue
		}
		set = append(set, checkWorkload(p))
	}
	return workload.ValidateSet(set)
}

// placedOn returns the services placed on a node, with a copy of each for
// every other replica of it there, and the databases whose second copy is
// there.
func (s *PostgresStore) placedOn(ctx context.Context, q querier, nodeID string) ([]Service, error) {
	out, err := s.listServices(ctx, q, "s.node_id = $1", nodeID)
	if err != nil {
		return nil, err
	}
	replicated, err := s.listServices(ctx, q,
		"s.id IN (SELECT service_id FROM service_replicas WHERE node_id = $1)", nodeID)
	if err != nil {
		return nil, err
	}
	for _, svc := range replicated {
		for _, r := range svc.Placements()[1:] {
			if r.NodeID == nodeID {
				out = append(out, svc.AsReplica(r.Ordinal, nodeID))
			}
		}
	}
	copied, err := s.listServices(ctx, q, `s.node_id <> $1 AND s.id IN (SELECT p.service_id FROM failover_parts p JOIN failovers f USING (service_id)
		WHERE p.node_id = $1 AND p.kind = 'copy' AND f.stage IN ('copying', 'on'))`, nodeID)
	if err != nil {
		return nil, err
	}
	for _, svc := range copied {
		out = append(out, svc.asSecond(nodeID))
	}
	return out, nil
}
