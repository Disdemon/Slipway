package state

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

// The WireGuard mesh between nodes. See docs/adr/0016-mesh.md.

// meshLock serializes changes to mesh blocks and slots.
const meshLock = 0x736c6d657368 // "slmesh"

// MeshDomain is an environment's DNS domain in the mesh.
func MeshDomain(project, env string) string {
	if environmentName(env) == DefaultEnvironment {
		return project + ".internal"
	}
	return env + "." + project + ".internal"
}

// PrivateHost is the name the service is reached at from its environment,
// on any node.
func (s Service) PrivateHost() string {
	return s.Name + "." + MeshDomain(s.Project, s.Environment)
}

// MeshNode is a node's place in the mesh.
type MeshNode struct {
	ID string
	// Index is the node's block of the mesh, or -1 before it has one.
	Index    int
	Key      string
	Endpoint string
}

// MeshPeerSlot is an environment's subnet on another node.
type MeshPeerSlot struct {
	NodeID string
	Index  int
	Slot   int
}

// MeshService is a service of an environment on another node.
type MeshService struct {
	Name     string
	Workload string
	NodeID   string
	// Subdomains is set when any name before the service's leads to it too.
	Subdomains bool
}

// MeshEnvironment is the private network of an environment on a node.
type MeshEnvironment struct {
	ID          string
	Project     string
	Environment string
	Slot        int
	Peers       []MeshPeerSlot
	Remote      []MeshService
}

// MeshView is what a node needs to know of the mesh.
type MeshView struct {
	Self MeshNode
	// Nodes are the other nodes in the mesh.
	Nodes        []MeshNode
	Environments []MeshEnvironment
}

// SetNodeMesh records a node's WireGuard key and endpoint and gives it a
// block of the mesh if it has none. When anything changed, every node's
// desired state changes: they are returned.
func (s *PostgresStore) SetNodeMesh(ctx context.Context, id, key, endpoint string, maxNodes int) ([]string, error) {
	var bumped []string
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", meshLock); err != nil {
			return err
		}
		var index *int
		var oldKey, oldEndpoint string
		err := tx.QueryRow(ctx, "SELECT mesh_index, mesh_key, mesh_endpoint FROM nodes WHERE id = $1 FOR UPDATE", id).
			Scan(&index, &oldKey, &oldEndpoint)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if index != nil && key == oldKey && endpoint == oldEndpoint {
			return nil
		}
		if index == nil {
			var free *int
			if err := tx.QueryRow(ctx,
				`SELECT min(i) FROM generate_series(0, $1 - 1) AS i
				 WHERE NOT EXISTS (SELECT 1 FROM nodes WHERE mesh_index = i)`, maxNodes).Scan(&free); err != nil {
				return err
			}
			if free == nil {
				return kindError(ErrInvalid, fmt.Errorf("the mesh has room for %d servers, and all are taken; give dokd a larger --mesh-cidr", maxNodes))
			}
			index = free
		}
		if _, err := tx.Exec(ctx, "UPDATE nodes SET mesh_index = $2, mesh_key = $3, mesh_endpoint = $4 WHERE id = $1",
			id, *index, key, endpoint); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, "UPDATE nodes SET generation = generation + 1 RETURNING id")
		if err != nil {
			return err
		}
		bumped, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	})
	return bumped, err
}

// NodeMesh gives the node a network for each environment that has services
// on it, frees the others, and returns its view of the mesh. Other nodes
// whose view changed with it have their desired state bumped and are
// returned. A node without a block of the mesh gets a view without
// environments.
func (s *PostgresStore) NodeMesh(ctx context.Context, id string) (MeshView, []string, error) {
	var view MeshView
	var bumped []string
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", meshLock); err != nil {
			return err
		}
		self, err := meshNode(ctx, tx, id)
		if err != nil {
			return err
		}
		view = MeshView{Self: self}
		if self.Index < 0 {
			return nil
		}

		// Allocate and free slots.
		rows, err := tx.Query(ctx, "SELECT environment_id FROM environment_nodes WHERE node_id = $1", id)
		if err != nil {
			return err
		}
		hosted, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		slots := map[string]int{}
		rows, err = tx.Query(ctx, "SELECT environment_id, slot FROM mesh_networks WHERE node_id = $1", id)
		if err != nil {
			return err
		}
		var envID string
		var slot int
		if _, err := pgx.ForEachRow(rows, []any{&envID, &slot}, func() error {
			slots[envID] = slot
			return nil
		}); err != nil {
			return err
		}
		var changed []string
		for env := range slots {
			if !slices.Contains(hosted, env) {
				if _, err := tx.Exec(ctx, "DELETE FROM mesh_networks WHERE node_id = $1 AND environment_id = $2", id, env); err != nil {
					return err
				}
				delete(slots, env)
				changed = append(changed, env)
			}
		}
		for _, env := range hosted {
			if _, ok := slots[env]; ok {
				continue
			}
			free := 0
			for n := 1; n < meshSlots; n++ {
				if !mapHasValue(slots, n) {
					free = n
					break
				}
			}
			if free == 0 {
				return kindError(ErrInvalid, fmt.Errorf("node %s runs services of more than %d environments", id, meshSlots-1))
			}
			if _, err := tx.Exec(ctx, "INSERT INTO mesh_networks (node_id, environment_id, slot) VALUES ($1, $2, $3)", id, env, free); err != nil {
				return err
			}
			slots[env] = free
			changed = append(changed, env)
		}
		if len(changed) > 0 {
			rows, err := tx.Query(ctx,
				"SELECT DISTINCT node_id FROM environment_nodes WHERE environment_id = ANY($1) AND node_id <> $2",
				changed, id)
			if err != nil {
				return err
			}
			if bumped, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
				return err
			}
			if err := bumpNodes(ctx, tx, bumped); err != nil {
				return err
			}
		}

		// The view.
		rows, err = tx.Query(ctx,
			`SELECT e.id, p.name, e.name, m.slot FROM mesh_networks m
			 JOIN environments e ON e.id = m.environment_id JOIN projects p ON p.id = e.project_id
			 WHERE m.node_id = $1 ORDER BY m.slot`, id)
		if err != nil {
			return err
		}
		var env MeshEnvironment
		if _, err := pgx.ForEachRow(rows, []any{&env.ID, &env.Project, &env.Environment, &env.Slot}, func() error {
			view.Environments = append(view.Environments, env)
			return nil
		}); err != nil {
			return err
		}
		ids := make([]string, len(view.Environments))
		byID := map[string]*MeshEnvironment{}
		for i := range view.Environments {
			ids[i] = view.Environments[i].ID
			byID[ids[i]] = &view.Environments[i]
		}
		rows, err = tx.Query(ctx,
			`SELECT m.environment_id, m.node_id, n.mesh_index, m.slot FROM mesh_networks m JOIN nodes n ON n.id = m.node_id
			 WHERE m.environment_id = ANY($1) AND m.node_id <> $2 AND n.mesh_index IS NOT NULL
			 ORDER BY n.mesh_index`, ids, id)
		if err != nil {
			return err
		}
		var peer MeshPeerSlot
		if _, err := pgx.ForEachRow(rows, []any{&envID, &peer.NodeID, &peer.Index, &peer.Slot}, func() error {
			byID[envID].Peers = append(byID[envID].Peers, peer)
			return nil
		}); err != nil {
			return err
		}
		rows, err = tx.Query(ctx,
			`SELECT p.environment_id, p.name, p.workload, p.node_id, coalesce(s.database->>'engine' = $3, false) FROM placements p
			 JOIN services s ON s.id = p.service_id
			 WHERE p.environment_id = ANY($1) AND p.node_id IS NOT NULL AND p.node_id <> $2
			   AND NOT EXISTS (SELECT 1 FROM failovers f WHERE f.service_id = p.service_id AND f.stage NOT IN ('preparing', 'off'))
			 UNION ALL SELECT environment_id, name, workload, node_id, false FROM (`+failoverNames+`) c
			 WHERE environment_id = ANY($1) AND node_id <> $2 ORDER BY 2, 3`, ids, id, EngineGarage)
		if err != nil {
			return err
		}
		var svc MeshService
		if _, err := pgx.ForEachRow(rows, []any{&envID, &svc.Name, &svc.Workload, &svc.NodeID, &svc.Subdomains}, func() error {
			byID[envID].Remote = append(byID[envID].Remote, svc)
			return nil
		}); err != nil {
			return err
		}
		rows, err = tx.Query(ctx,
			`SELECT id, mesh_index, mesh_key, mesh_endpoint FROM nodes
			 WHERE id <> $1 AND mesh_index IS NOT NULL AND mesh_key <> '' ORDER BY mesh_index`, id)
		if err != nil {
			return err
		}
		var n MeshNode
		_, err = pgx.ForEachRow(rows, []any{&n.ID, &n.Index, &n.Key, &n.Endpoint}, func() error {
			view.Nodes = append(view.Nodes, n)
			return nil
		})
		return err
	})
	return view, bumped, err
}

// MeshNeighbours returns the other nodes that run services of an
// environment that also has services on the node.
func (s *PostgresStore) MeshNeighbours(ctx context.Context, id string) ([]string, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT DISTINCT b.node_id FROM environment_nodes a JOIN environment_nodes b ON b.environment_id = a.environment_id
		 WHERE a.node_id = $1 AND b.node_id <> $1 ORDER BY b.node_id`, id)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// meshSlots is mesh.Slots; state does not import the mesh package.
const meshSlots = 64

func meshNode(ctx context.Context, q querier, id string) (MeshNode, error) {
	n := MeshNode{ID: id}
	var index *int
	err := q.QueryRow(ctx, "SELECT mesh_index, mesh_key, mesh_endpoint FROM nodes WHERE id = $1", id).Scan(&index, &n.Key, &n.Endpoint)
	if errors.Is(err, pgx.ErrNoRows) {
		return n, ErrNotFound
	}
	n.Index = -1
	if index != nil {
		n.Index = *index
	}
	return n, err
}

func mapHasValue(m map[string]int, v int) bool {
	for _, x := range m {
		if x == v {
			return true
		}
	}
	return false
}

// RefreshResolved resolves every environment's variables again and deploys
// the services whose values changed, such as when DokForge's own variables
// change with an upgrade. It returns the nodes to tell.
func (s *PostgresStore) RefreshResolved(ctx context.Context, reason string, now time.Time) (Change, error) {
	var change Change
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx,
			`SELECT e.id, p.name, e.name FROM environments e JOIN projects p ON p.id = e.project_id ORDER BY p.name, e.name`)
		if err != nil {
			return err
		}
		type env struct{ id, project, name string }
		var envs []env
		var e env
		if _, err := pgx.ForEachRow(rows, []any{&e.id, &e.project, &e.name}, func() error {
			envs = append(envs, e)
			return nil
		}); err != nil {
			return err
		}
		for _, e := range envs {
			services, err := s.listServices(ctx, tx, "s.environment_id = $1", e.id)
			if err != nil {
				return err
			}
			if services, err = s.withShared(ctx, tx, e.id, services); err != nil {
				return err
			}
			all, _, err := resolveVariables(scopeLabel(e.project, e.name), services, false)
			if err != nil {
				return err
			}
			for _, svc := range services {
				if svc.Resolved == nil || maps.Equal(svc.Resolved, all[svc.Name]) {
					continue
				}
				if err := s.redeployResolved(ctx, tx, svc, all[svc.Name], reason, now, &change); err != nil {
					return err
				}
			}
		}
		return bumpNodes(ctx, tx, change.Nodes)
	})
	return change, err
}

// SaveAddresses implements Store.
func (s *PostgresStore) SaveAddresses(ctx context.Context, nodeID string, addresses map[string]string) error {
	names := slices.Sorted(maps.Keys(addresses))
	values := make([]string, len(names))
	for i, n := range names {
		values[i] = addresses[n]
	}
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "DELETE FROM workload_addresses WHERE node_id = $1", nodeID); err != nil {
			return err
		}
		// A node that was removed just now has none to keep.
		_, err := tx.Exec(ctx, `INSERT INTO workload_addresses (node_id, workload, address)
			SELECT n.id, a.workload, a.address FROM nodes n, unnest($2::text[], $3::text[]) AS a (workload, address) WHERE n.id = $1`,
			nodeID, names, values)
		return err
	})
}

// Addresses implements Store.
func (s *PostgresStore) Addresses(ctx context.Context) (map[string]map[string]string, error) {
	rows, err := s.pool.Query(ctx, "SELECT node_id, workload, address FROM workload_addresses")
	if err != nil {
		return nil, err
	}
	out := map[string]map[string]string{}
	var node, workload, address string
	_, err = pgx.ForEachRow(rows, []any{&node, &workload, &address}, func() error {
		if out[node] == nil {
			out[node] = map[string]string{}
		}
		out[node][workload] = address
		return nil
	})
	return out, err
}
