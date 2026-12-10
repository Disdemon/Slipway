package state

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Disdemon/Slipway/internal/jointoken"
	"github.com/Disdemon/Slipway/internal/workload"
)

// placementLockID is the advisory lock held by every transaction that
// places services, so no two see the cluster in different states.
const placementLockID = 0x5117_0002

// PostgresStore is the Store backed by Postgres.
type PostgresStore struct {
	pool *pgxpool.Pool
}

var _ Store = (*PostgresStore)(nil)

// Open connects to the database at url. It does not migrate; see Migrator.
func Open(ctx context.Context, url string) (*PostgresStore, error) {
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		return nil, fmt.Errorf("database URL: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("connect to database: %w", err)
	}
	return &PostgresStore{pool: pool}, nil
}

// Pool returns the connection pool, for the migrator.
func (s *PostgresStore) Pool() *pgxpool.Pool { return s.pool }

// Close closes all connections.
func (s *PostgresStore) Close() { s.pool.Close() }

type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// placementTx runs fn in a transaction that holds the placement lock.
func (s *PostgresStore) placementTx(ctx context.Context, fn func(tx pgx.Tx) error) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", placementLockID); err != nil {
			return err
		}
		return fn(tx)
	})
}

func newID(prefix string) string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return prefix + "_" + hex.EncodeToString(b)
}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

// ---- Join tokens and nodes ----

// AddJoinToken stores a new join token.
func (s *PostgresStore) AddJoinToken(ctx context.Context, t JoinToken) error {
	_, err := s.pool.Exec(ctx,
		"INSERT INTO join_tokens (id, secret_hash, created_at, expires_at, uses_left) VALUES ($1, $2, $3, $4, $5)",
		t.ID, t.SecretHash, t.CreatedAt, t.ExpiresAt, t.UsesLeft)
	return err
}

// EnrollNode implements Store.
func (s *PostgresStore) EnrollNode(ctx context.Context, tokenID, secret string, now time.Time, n Node) (Change, error) {
	var change Change
	err := s.placementTx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "DELETE FROM join_tokens WHERE expires_at <= $1", now); err != nil {
			return err
		}
		var hash string
		var uses int
		err := tx.QueryRow(ctx, "SELECT secret_hash, uses_left FROM join_tokens WHERE id = $1 FOR UPDATE", tokenID).Scan(&hash, &uses)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrTokenRejected
		}
		if err != nil {
			return err
		}
		if !jointoken.SecretMatches(hash, secret) {
			return ErrTokenRejected
		}
		if uses <= 1 {
			_, err = tx.Exec(ctx, "DELETE FROM join_tokens WHERE id = $1", tokenID)
		} else {
			_, err = tx.Exec(ctx, "UPDATE join_tokens SET uses_left = uses_left - 1 WHERE id = $1", tokenID)
		}
		if err != nil {
			return err
		}

		gen := n.Generation
		if gen == 0 {
			gen = 1
		}
		if _, err := tx.Exec(ctx,
			`INSERT INTO nodes (id, hostname, os, arch, agent_version, enrolled_at, generation)
			 VALUES ($1, $2, $3, $4, $5, $6, $7)`,
			n.ID, n.Hostname, n.OS, n.Arch, n.AgentVersion, n.EnrolledAt, gen); err != nil {
			if isUniqueViolation(err) {
				return kindError(ErrConflict, fmt.Errorf("node %s already exists", n.ID))
			}
			return err
		}
		change, err = placeWaiting(ctx, tx)
		return err
	})
	return change, err
}

const nodeCols = "id, hostname, os, arch, agent_version, enrolled_at, generation, builder, build_cpu_millis, build_memory_bytes"

func scanNode(row pgx.Row) (Node, error) {
	var n Node
	var gen int64
	var builder bool
	var settings BuilderSettings
	err := row.Scan(&n.ID, &n.Hostname, &n.OS, &n.Arch, &n.AgentVersion, &n.EnrolledAt, &gen,
		&builder, &settings.CPUMillis, &settings.MemoryBytes)
	if errors.Is(err, pgx.ErrNoRows) {
		return Node{}, ErrNotFound
	}
	n.Generation = uint64(gen)
	if builder {
		n.Builder = &settings
	}
	return n, err
}

// GetNode returns the node with the given ID.
func (s *PostgresStore) GetNode(ctx context.Context, id string) (Node, error) {
	return scanNode(s.pool.QueryRow(ctx, "SELECT "+nodeCols+" FROM nodes WHERE id = $1", id))
}

// ListNodes returns all nodes, oldest enrollment first.
func (s *PostgresStore) ListNodes(ctx context.Context) ([]Node, error) {
	rows, err := s.pool.Query(ctx, "SELECT "+nodeCols+" FROM nodes ORDER BY enrolled_at, id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	nodes := []Node{}
	for rows.Next() {
		n, err := scanNode(rows)
		if err != nil {
			return nil, err
		}
		nodes = append(nodes, n)
	}
	return nodes, rows.Err()
}

// UpdateNodeInfo records what an agent reported about its machine.
func (s *PostgresStore) UpdateNodeInfo(ctx context.Context, id string, info NodeInfo) error {
	tag, err := s.pool.Exec(ctx,
		"UPDATE nodes SET hostname = $2, os = $3, arch = $4, agent_version = $5 WHERE id = $1",
		id, info.Hostname, info.OS, info.Arch, info.AgentVersion)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// BumpGeneration implements Store.
func (s *PostgresStore) BumpGeneration(ctx context.Context, id string) (uint64, error) {
	var gen int64
	err := s.pool.QueryRow(ctx, "UPDATE nodes SET generation = generation + 1 WHERE id = $1 RETURNING generation", id).Scan(&gen)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrNotFound
	}
	return uint64(gen), err
}

// DeleteNode implements Store.
func (s *PostgresStore) DeleteNode(ctx context.Context, id string) (Change, error) {
	var change Change
	err := s.placementTx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, "DELETE FROM nodes WHERE id = $1", id)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return kindError(ErrNotFound, fmt.Errorf("server %s does not exist", id))
		}
		// The foreign key left the node's services unplaced.
		change, err = placeWaiting(ctx, tx)
		return err
	})
	return change, err
}

// NodeServices implements Store.
func (s *PostgresStore) NodeServices(ctx context.Context, id string) (Node, []Service, error) {
	var node Node
	var services []Service
	err := pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead}, func(tx pgx.Tx) error {
		var err error
		node, err = scanNode(tx.QueryRow(ctx, "SELECT "+nodeCols+" FROM nodes WHERE id = $1", id))
		if err != nil {
			return err
		}
		services, err = listServices(ctx, tx, "s.node_id = $1", id)
		return err
	})
	return node, services, err
}

// ---- Projects ----

// CreateProject implements Store.
func (s *PostgresStore) CreateProject(ctx context.Context, name string, now time.Time) (Project, error) {
	if !ValidProjectName(name) {
		return Project{}, kindError(ErrInvalid, fmt.Errorf("project name %q must be lowercase letters, digits and dashes, at most 30 characters", name))
	}
	if ReservedProjectName(name) {
		return Project{}, kindError(ErrInvalid, fmt.Errorf("project name %q is kept for previews: names ending in -pr<number> are", name))
	}
	p := Project{ID: newID("prj"), Name: name, CreatedAt: now}
	_, err := s.pool.Exec(ctx, "INSERT INTO projects (id, name, created_at) VALUES ($1, $2, $3)", p.ID, p.Name, p.CreatedAt)
	if isUniqueViolation(err) {
		return Project{}, kindError(ErrConflict, fmt.Errorf("project %s already exists", name))
	}
	return p, err
}

// ListProjects implements Store.
func (s *PostgresStore) ListProjects(ctx context.Context) ([]Project, error) {
	return listProjects(ctx, s.pool, "")
}

// DeleteProject implements Store.
func (s *PostgresStore) DeleteProject(ctx context.Context, name string) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var id string
		var services, previews int
		err := tx.QueryRow(ctx,
			`SELECT p.id, (SELECT count(*) FROM services s WHERE s.project_id = p.id),
			        (SELECT count(*) FROM previews pv WHERE pv.parent_id = p.id)
			 FROM projects p WHERE p.name = $1 FOR UPDATE`, name).Scan(&id, &services, &previews)
		if errors.Is(err, pgx.ErrNoRows) {
			return kindError(ErrNotFound, fmt.Errorf("project %s does not exist", name))
		}
		if err != nil {
			return err
		}
		if services > 0 {
			return kindError(ErrConflict, fmt.Errorf("project %s still has %d service(s)", name, services))
		}
		if previews > 0 {
			return kindError(ErrConflict, fmt.Errorf("project %s still has %d preview(s); turn them off with: slip previews disable --project %s", name, previews, name))
		}
		_, err = tx.Exec(ctx, "DELETE FROM projects WHERE id = $1", id)
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23503" {
			// A service was added while we checked.
			return kindError(ErrConflict, fmt.Errorf("project %s still has services", name))
		}
		return err
	})
}

// ---- Services ----

const serviceSelect = `SELECT s.id, p.name, s.name, s.spec, coalesce(s.pinned_node_id, ''),
	coalesce(s.node_id, ''), s.was_placed, s.created_at, s.updated_at,
	coalesce((SELECT jsonb_agg(jsonb_build_object('host', d.host, 'port', d.port) ORDER BY d.host)
	          FROM service_domains d WHERE d.service_id = s.id), '[]'::jsonb),
	coalesce(dl.number, 0), coalesce(dl.status, ''), coalesce(dl.message, ''),
	coalesce(dl.rollback_of, 0), coalesce(dl.automatic, false),
	s.git, s.git_token IS NOT NULL,
	coalesce(bl.number, 0), coalesce(bl.status, ''), coalesce(bl.commit, ''), coalesce(bl.message, ''),
	EXISTS (SELECT 1 FROM previews pv WHERE pv.project_id = s.project_id)
	FROM services s JOIN projects p ON p.id = s.project_id
	LEFT JOIN LATERAL (SELECT number, status, message, rollback_of, automatic FROM deploys
	                   WHERE service_id = s.id ORDER BY number DESC LIMIT 1) dl ON true
	LEFT JOIN LATERAL (SELECT number, status, commit, message FROM builds
	                   WHERE service_id = s.id ORDER BY number DESC LIMIT 1) bl ON true`

func scanService(row pgx.Row) (Service, error) {
	var svc Service
	var spec, domains, git []byte
	var status, buildStatus string
	err := row.Scan(&svc.ID, &svc.Project, &svc.Name, &spec, &svc.PinnedNode,
		&svc.NodeID, &svc.WasPlaced, &svc.CreatedAt, &svc.UpdatedAt, &domains,
		&svc.Deploy.Number, &status, &svc.Deploy.Message, &svc.Deploy.RollbackOf, &svc.Deploy.Automatic,
		&git, &svc.GitTokenSet,
		&svc.Build.Number, &buildStatus, &svc.Build.Commit, &svc.Build.Message, &svc.Preview)
	svc.Deploy.Status = DeployStatus(status)
	svc.Build.Status = BuildStatus(buildStatus)
	if err != nil {
		return Service{}, err
	}
	if git != nil {
		svc.Git = &GitSource{}
		if err := json.Unmarshal(git, svc.Git); err != nil {
			return Service{}, fmt.Errorf("service %s git source: %w", svc.ID, err)
		}
	}
	if err := json.Unmarshal(spec, &svc.Spec); err != nil {
		return Service{}, fmt.Errorf("service %s spec: %w", svc.ID, err)
	}
	if err := json.Unmarshal(domains, &svc.Domains); err != nil {
		return Service{}, fmt.Errorf("service %s domains: %w", svc.ID, err)
	}
	svc.Spec.Name = svc.Name
	return svc, nil
}

// listServices returns services matching where, ordered by project and name.
func listServices(ctx context.Context, q querier, where string, args ...any) ([]Service, error) {
	sql := serviceSelect
	if where != "" {
		sql += " WHERE " + where
	}
	rows, err := q.Query(ctx, sql+" ORDER BY p.name, s.name", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Service{}
	for rows.Next() {
		svc, err := scanService(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, svc)
	}
	return out, rows.Err()
}

// ListServices implements Store.
func (s *PostgresStore) ListServices(ctx context.Context, project string) ([]Service, error) {
	if project == "" {
		return listServices(ctx, s.pool, "")
	}
	var exists bool
	if err := s.pool.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM projects WHERE name = $1)", project).Scan(&exists); err != nil {
		return nil, err
	}
	if !exists {
		return nil, kindError(ErrNotFound, fmt.Errorf("project %s does not exist", project))
	}
	return listServices(ctx, s.pool, "p.name = $1", project)
}

// PutService implements Store.
func (s *PostgresStore) PutService(ctx context.Context, project string, spec workload.Spec, opts ServiceOptions, now time.Time) (Service, Change, error) {
	if !ValidServiceName(spec.Name) {
		return Service{}, Change{}, kindError(ErrInvalid, fmt.Errorf("service name %q must be lowercase letters, digits and dashes, at most 32 characters", spec.Name))
	}
	if err := checkReservedPorts(spec); err != nil {
		return Service{}, Change{}, kindError(ErrInvalid, err)
	}
	domains, err := normalizeDomains(opts.Domains)
	if err != nil {
		return Service{}, Change{}, kindError(ErrInvalid, err)
	}
	settings := serviceSettings{pinnedNode: opts.PinnedNode, domains: domains}
	if opts.Git != nil {
		if spec.Image != "" {
			return Service{}, Change{}, kindError(ErrInvalid, errors.New("give either an image or a git repository, not both"))
		}
		g, err := opts.Git.Normalized()
		if err != nil {
			return Service{}, Change{}, kindError(ErrInvalid, err)
		}
		settings.git = &g
	}
	var svc Service
	var change Change
	err = s.placementTx(ctx, func(tx pgx.Tx) error {
		var err error
		svc, change, err = putServiceTx(ctx, tx, project, spec, settings, now, deployMeta{})
		if err != nil {
			return err
		}
		return setGitSecrets(ctx, tx, &svc, opts.GitToken)
	})
	return svc, change, err
}

// serviceSettings are the parts of a service beyond its spec that
// putServiceTx writes.
type serviceSettings struct {
	pinnedNode string
	domains    []Domain
	git        *GitSource
}

// settingsOf returns a service's current settings, to change its spec only.
func settingsOf(svc Service) serviceSettings {
	return serviceSettings{pinnedNode: svc.PinnedNode, domains: svc.Domains, git: svc.Git}
}

// setGitSecrets gives a service built from git its webhook, the first time,
// and replaces its token when one is given. A service not built from git
// has no token.
func setGitSecrets(ctx context.Context, tx pgx.Tx, svc *Service, token *string) error {
	if svc.Git == nil {
		_, err := tx.Exec(ctx, "UPDATE services SET git_token = NULL WHERE id = $1", svc.ID)
		svc.GitTokenSet = false
		return err
	}
	set, value := token != nil, ""
	if set {
		value = strings.TrimSpace(*token)
	}
	err := tx.QueryRow(ctx,
		`UPDATE services SET
		   git_token = CASE WHEN $2 THEN nullif($3, '') ELSE git_token END,
		   webhook_id = coalesce(webhook_id, $4),
		   webhook_secret = coalesce(webhook_secret, $5)
		 WHERE id = $1 RETURNING git_token IS NOT NULL`,
		svc.ID, set, value, randomHex(12), randomHex(32)).Scan(&svc.GitTokenSet)
	return err
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// deployMeta describes the deploy a change to a service makes.
type deployMeta struct {
	// force makes a deploy even if the spec has not changed.
	force      bool
	rollbackOf int
	automatic  bool
	message    string
}

// putServiceTx creates or replaces a service and places it. It makes a new
// deploy when the spec changed, when the latest deploy failed (so running
// it again retries), or when meta.force is set. A service built from git
// keeps the image of its last build, and makes no deploy until it has one.
func putServiceTx(ctx context.Context, tx pgx.Tx, project string, spec workload.Spec, settings serviceSettings, now time.Time, meta deployMeta) (Service, Change, error) {
	pinnedNode, domains := settings.pinnedNode, settings.domains
	var svc Service
	var change Change
	var projectID string
	err := tx.QueryRow(ctx, "SELECT id FROM projects WHERE name = $1", project).Scan(&projectID)
	if errors.Is(err, pgx.ErrNoRows) {
		return svc, change, kindError(ErrNotFound, fmt.Errorf("project %s does not exist", project))
	}
	if err != nil {
		return svc, change, err
	}

	existing, err := scanService(tx.QueryRow(ctx, serviceSelect+" WHERE p.name = $1 AND s.name = $2 FOR UPDATE OF s", project, spec.Name))
	found := err == nil
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return svc, change, err
	}

	svc = existing
	if !found {
		svc = Service{ID: newID("svc"), Project: project, Name: spec.Name, CreatedAt: now}
	}
	if settings.git != nil && spec.Image == "" && found {
		// The image is Slipway's: the last build's, or until the first build
		// the image the service ran before.
		spec.Image = existing.Spec.Image
	}
	deploy := spec.Image != "" &&
		(!found || existing.Spec.Hash() != spec.Hash() || existing.Deploy.Status == DeployFailed || meta.force)
	unchanged := !deploy && existing.PinnedNode == pinnedNode && slices.Equal(existing.Domains, domains) &&
		found && gitEqual(existing.Git, settings.git) && (spec.Image != "" || existing.Spec.Image == "")
	svc.Spec = spec
	svc.PinnedNode = pinnedNode
	svc.Domains = domains
	svc.Git = settings.git
	if err := checkWorkload(svc).Validate(); err != nil {
		return svc, change, kindError(ErrInvalid, err)
	}
	if unchanged && svc.NodeID != "" {
		return svc, change, nil // nothing to do
	}
	svc.UpdatedAt = now

	oldNode := svc.NodeID
	nodeID, placed, err := chooseNode(ctx, tx, svc)
	if err != nil {
		return svc, change, kindError(ErrInvalid, err)
	}
	svc.NodeID = nodeID
	svc.WasPlaced = svc.WasPlaced || placed

	specJSON, err := json.Marshal(spec)
	if err != nil {
		return svc, change, err
	}
	var gitJSON []byte
	if svc.Git != nil {
		if gitJSON, err = json.Marshal(svc.Git); err != nil {
			return svc, change, err
		}
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO services (id, project_id, name, spec, pinned_node_id, node_id, was_placed, created_at, updated_at, git)
		 VALUES ($1, $2, $3, $4, nullif($5, ''), nullif($6, ''), $7, $8, $9, $10)
		 ON CONFLICT (project_id, name) DO UPDATE SET
		   spec = EXCLUDED.spec, pinned_node_id = EXCLUDED.pinned_node_id, node_id = EXCLUDED.node_id,
		   was_placed = EXCLUDED.was_placed, updated_at = EXCLUDED.updated_at, git = EXCLUDED.git`,
		svc.ID, projectID, svc.Name, specJSON, svc.PinnedNode, svc.NodeID, svc.WasPlaced, svc.CreatedAt, svc.UpdatedAt, gitJSON); err != nil {
		return svc, change, err
	}
	if err := setDomains(ctx, tx, svc.ID, domains); err != nil {
		return svc, change, err
	}
	if deploy {
		if svc.Deploy, err = insertDeploy(ctx, tx, svc.ID, specJSON, meta, now); err != nil {
			return svc, change, err
		}
	}
	for _, n := range []string{oldNode, nodeID} {
		if n != "" && !slices.Contains(change.Nodes, n) {
			change.Nodes = append(change.Nodes, n)
		}
	}
	return svc, change, bumpNodes(ctx, tx, change.Nodes)
}

// DeleteService implements Store.
func (s *PostgresStore) DeleteService(ctx context.Context, project, name string) (Change, error) {
	var change Change
	err := s.placementTx(ctx, func(tx pgx.Tx) error {
		var nodeID string
		err := tx.QueryRow(ctx,
			`DELETE FROM services s USING projects p
			 WHERE s.project_id = p.id AND p.name = $1 AND s.name = $2
			 RETURNING coalesce(s.node_id, '')`, project, name).Scan(&nodeID)
		if errors.Is(err, pgx.ErrNoRows) {
			return kindError(ErrNotFound, fmt.Errorf("service %s/%s does not exist", project, name))
		}
		if err != nil {
			return err
		}
		if nodeID != "" {
			change.Nodes = []string{nodeID}
		}
		return bumpNodes(ctx, tx, change.Nodes)
	})
	return change, err
}

// ---- Placement ----

// chooseNode picks the node for a service, following ADR-004. placed is
// false, with no error, when the service should wait unplaced: there are no
// nodes yet, or its data is on a node that is gone.
func chooseNode(ctx context.Context, tx pgx.Tx, svc Service) (nodeID string, placed bool, err error) {
	rows, err := tx.Query(ctx,
		`SELECT n.id, n.builder FROM nodes n LEFT JOIN services s ON s.node_id = n.id AND s.id <> $1
		 GROUP BY n.id, n.enrolled_at ORDER BY count(s.id), n.enrolled_at, n.id`, svc.ID)
	if err != nil {
		return "", false, err
	}
	type nodeRow struct {
		id      string
		builder bool
	}
	all, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (nodeRow, error) {
		var n nodeRow
		err := row.Scan(&n.id, &n.builder)
		return n, err
	})
	if err != nil {
		return "", false, err
	}
	var byLoad []string
	for _, n := range all {
		if svc.Git == nil || n.builder {
			byLoad = append(byLoad, n.id)
		}
	}
	if svc.Git != nil {
		// See docs/adr/0007-builds-from-git.md: it builds where it runs.
		if svc.PinnedNode != "" && !slices.Contains(byLoad, svc.PinnedNode) && slices.ContainsFunc(all, func(n nodeRow) bool { return n.id == svc.PinnedNode }) {
			return "", false, fmt.Errorf("server %s is not a builder, and a service built from git runs where it is built; make it one with: slip nodes builder %s", svc.PinnedNode, svc.PinnedNode)
		}
		if len(byLoad) == 0 {
			return "", false, errors.New("no server builds images yet; make one a builder with: slip nodes builder <server>")
		}
	}

	var candidates []string
	stateful := len(svc.Spec.Volumes) > 0 && svc.WasPlaced
	switch {
	case svc.PinnedNode != "":
		if !slices.Contains(byLoad, svc.PinnedNode) {
			return "", false, fmt.Errorf("server %s does not exist", svc.PinnedNode)
		}
		candidates = []string{svc.PinnedNode}
	case stateful:
		// Its volumes are on its node. Without that node it waits for the
		// operator to pin it somewhere.
		if svc.NodeID == "" {
			return "", false, nil
		}
		if svc.Git != nil && !slices.Contains(byLoad, svc.NodeID) {
			return "", false, fmt.Errorf("its volumes are on server %s, which is not a builder; make it one with: slip nodes builder %s", svc.NodeID, svc.NodeID)
		}
		candidates = []string{svc.NodeID}
	default:
		if svc.NodeID != "" && slices.Contains(byLoad, svc.NodeID) {
			candidates = append(candidates, svc.NodeID)
		}
		for _, id := range byLoad {
			if id != svc.NodeID {
				candidates = append(candidates, id)
			}
		}
	}
	if len(candidates) == 0 {
		return "", false, nil
	}

	var lastErr error
	for _, id := range candidates {
		others, err := listServices(ctx, tx, "s.node_id = $1 AND s.id <> $2", id, svc.ID)
		if err != nil {
			return "", false, err
		}
		set := []workload.Spec{checkWorkload(svc)}
		for _, o := range others {
			set = append(set, checkWorkload(o))
		}
		if lastErr = workload.ValidateSet(set); lastErr == nil {
			return id, true, nil
		}
	}
	if len(candidates) == 1 {
		return "", false, fmt.Errorf("server %s cannot run it alongside its other services: %w", candidates[0], lastErr)
	}
	return "", false, fmt.Errorf("no server can run it alongside its other services: %w", lastErr)
}

// placeWaiting places every unplaced service that can be placed, and bumps
// the nodes it placed them on.
func placeWaiting(ctx context.Context, tx pgx.Tx) (Change, error) {
	waiting, err := listServices(ctx, tx, "s.node_id IS NULL")
	if err != nil {
		return Change{}, err
	}
	var change Change
	for _, svc := range waiting {
		nodeID, placed, err := chooseNode(ctx, tx, svc)
		if err != nil || !placed {
			continue // stays unplaced; ListServices shows why
		}
		if _, err := tx.Exec(ctx, "UPDATE services SET node_id = $2, was_placed = true WHERE id = $1", svc.ID, nodeID); err != nil {
			return Change{}, err
		}
		if !slices.Contains(change.Nodes, nodeID) {
			change.Nodes = append(change.Nodes, nodeID)
		}
	}
	return change, bumpNodes(ctx, tx, change.Nodes)
}

func bumpNodes(ctx context.Context, tx pgx.Tx, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	_, err := tx.Exec(ctx, "UPDATE nodes SET generation = generation + 1 WHERE id = ANY($1)", ids)
	return err
}

// checkWorkload is a service's workload for validation. A service built from
// git that has no image yet gets a stand-in, so the rest is still checked.
func checkWorkload(svc Service) workload.Spec {
	w := svc.Workload()
	if w.Image == "" && svc.Git != nil {
		w.Image = workload.BuiltImage(w.Name, 1, "pending")
	}
	return w
}
