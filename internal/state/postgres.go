package state

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Disdemon/DokForge/internal/jointoken"
	"github.com/Disdemon/DokForge/internal/workload"
)

// placementLockID is the advisory lock held by every transaction that
// places services, so no two see the cluster in different states.
const placementLockID = 0x5117_0002

// PostgresStore is the Store backed by Postgres.
type PostgresStore struct {
	pool *pgxpool.Pool
	// keys seals secrets; nil until UnlockSecrets.
	keys *keyring
}

var _ Store = (*PostgresStore)(nil)

// minConns is how many connections a store may open at the least, unless its
// URL says pool_max_conns. Left alone it is one for each core and at least
// four, of which the serving lock holds one.
const minConns = 10

// Open connects to the database at url. It does not migrate; see Migrator.
func Open(ctx context.Context, url string) (*PostgresStore, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, fmt.Errorf("database URL: %w", err)
	}
	if !strings.Contains(url, "pool_max_conns") {
		cfg.MaxConns = max(cfg.MaxConns, minConns)
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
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
		if err := linkCloudServer(ctx, tx, tokenID, n.ID, now); err != nil {
			return err
		}
		change, err = s.placeWaiting(ctx, tx)
		return err
	})
	return change, err
}

const nodeCols = "id, hostname, os, arch, agent_version, enrolled_at, generation, builder, build_cpu_millis, build_memory_bytes, switched"

func scanNode(row pgx.Row) (Node, error) {
	var n Node
	var gen int64
	var builder bool
	var settings BuilderSettings
	err := row.Scan(&n.ID, &n.Hostname, &n.OS, &n.Arch, &n.AgentVersion, &n.EnrolledAt, &gen,
		&builder, &settings.CPUMillis, &settings.MemoryBytes, &n.Switched)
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
func (s *PostgresStore) DeleteNode(ctx context.Context, id string, how NodeRemoval) (Change, error) {
	var change Change
	err := s.placementTx(ctx, func(tx pgx.Tx) error {
		var main string
		err := tx.QueryRow(ctx, "SELECT s.name FROM services s JOIN failovers f ON f.service_id = s.id WHERE s.node_id = $1 AND f.stage <> 'off' LIMIT 1", id).Scan(&main)
		if err == nil {
			return kindError(ErrConflict, fmt.Errorf("the server runs the main copy of the database %s; make its other copy the main one first, or turn the second copy off", main))
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		files := s.checkFilesStay(ctx, tx, id, how) // before leaveMoves forgets copies
		left, err := s.leaveMoves(ctx, tx, id, time.Now())
		if err := cmp.Or(err, files); err != nil {
			return err
		}
		if err := leaveUpgrades(ctx, tx, id, time.Now()); err != nil {
			return err
		}
		if how.Destroyed {
			if _, err := tx.Exec(ctx, "DELETE FROM left_databases WHERE node_id = $1", id); err != nil {
				return err
			}
		}
		tag, err := tx.Exec(ctx, "DELETE FROM nodes WHERE id = $1", id)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return kindError(ErrNotFound, fmt.Errorf("server %s does not exist", id))
		}
		// The foreign key left the node's services unplaced.
		change, err = s.placeWaiting(ctx, tx)
		for _, n := range left.Nodes {
			if n != id {
				change.Nodes = appendNode(change.Nodes, n)
			}
		}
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
		services, err = s.placedOn(ctx, tx, id)
		return err
	})
	return node, services, err
}

// UseNodeCertificate implements Store.
func (s *PostgresStore) UseNodeCertificate(ctx context.Context, nodeID string, expires time.Time) error {
	_, err := s.pool.Exec(ctx,
		`UPDATE nodes SET certificate_expires_at = $2
		 WHERE id = $1 AND (certificate_expires_at IS NULL OR certificate_expires_at < $2)`, nodeID, expires)
	return err
}

// NodeCertificateExpiry implements Store.
func (s *PostgresStore) NodeCertificateExpiry(ctx context.Context, nodeID string) (time.Time, error) {
	var at *time.Time
	err := s.pool.QueryRow(ctx, "SELECT certificate_expires_at FROM nodes WHERE id = $1", nodeID).Scan(&at)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, ErrNotFound
	}
	if err != nil || at == nil {
		return time.Time{}, err
	}
	return *at, nil
}

// ---- Projects ----

// CreateProject implements Store.
func (s *PostgresStore) CreateProject(ctx context.Context, name string, now time.Time) (Project, error) {
	if !ValidProjectName(name) {
		return Project{}, kindError(ErrInvalid, fmt.Errorf("project name %q must be lowercase letters, digits and dashes, at most 30 characters", name))
	}
	p := Project{ID: newID("prj"), Name: name, CreatedAt: now,
		Environments: []Environment{{Name: DefaultEnvironment, CreatedAt: now}}}
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "INSERT INTO projects (id, name, created_at) VALUES ($1, $2, $3)", p.ID, p.Name, p.CreatedAt); err != nil {
			return err
		}
		if err := s.keys.newKey(ctx, tx, projectScope(p.ID), p.ID, now); err != nil {
			return err
		}
		_, err := insertEnvironment(ctx, tx, p.ID, DefaultEnvironment, now)
		return err
	})
	if isUniqueViolation(err) {
		return Project{}, kindError(ErrConflict, fmt.Errorf("project %s already exists", name))
	}
	return p, err
}

// ListProjects implements Store.
func (s *PostgresStore) ListProjects(ctx context.Context) ([]Project, error) {
	return listProjects(ctx, s.pool, "")
}

// getProject returns one project with its environments.
func getProject(ctx context.Context, q querier, name string) (Project, error) {
	projects, err := listProjects(ctx, q, "p.name = $1", name)
	if err != nil {
		return Project{}, err
	}
	if len(projects) == 0 {
		return Project{}, kindError(ErrNotFound, fmt.Errorf("project %s does not exist", name))
	}
	return projects[0], nil
}

func listProjects(ctx context.Context, q querier, where string, args ...any) ([]Project, error) {
	sql := "SELECT p.id, p.name, p.created_at, p.preview_settings FROM projects p"
	if where != "" {
		sql += " WHERE " + where
	}
	rows, err := q.Query(ctx, sql+" ORDER BY p.name", args...)
	if err != nil {
		return nil, err
	}
	projects, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Project, error) {
		var p Project
		var raw []byte
		if err := row.Scan(&p.ID, &p.Name, &p.CreatedAt, &raw); err != nil {
			return p, err
		}
		if raw != nil {
			p.Previews = &PreviewSettings{}
			if err := json.Unmarshal(raw, p.Previews); err != nil {
				return p, fmt.Errorf("project %s preview settings: %w", p.Name, err)
			}
		}
		return p, nil
	})
	if err != nil || len(projects) == 0 {
		return projects, err
	}
	envs, err := listEnvironments(ctx, q)
	if err != nil {
		return nil, err
	}
	for i := range projects {
		projects[i].Environments = envs[projects[i].Name]
		if projects[i].Environments == nil {
			projects[i].Environments = []Environment{}
		}
	}
	return projects, nil
}

// DeleteProject implements Store.
func (s *PostgresStore) DeleteProject(ctx context.Context, name string, services int) (Change, error) {
	var change Change
	err := s.placementTx(ctx, func(tx pgx.Tx) error {
		var id string
		var found, previews int
		err := tx.QueryRow(ctx,
			`SELECT p.id, (SELECT count(*) FROM services s WHERE s.project_id = p.id),
			        (SELECT count(*) FROM previews pv WHERE pv.project_id = p.id)
			 FROM projects p WHERE p.name = $1 FOR UPDATE`, name).Scan(&id, &found, &previews)
		if errors.Is(err, pgx.ErrNoRows) {
			return kindError(ErrNotFound, fmt.Errorf("project %s does not exist", name))
		}
		if err != nil {
			return err
		}
		if previews > 0 {
			return kindError(ErrConflict, fmt.Errorf("project %s still has %d preview(s); turn them off with: dok previews disable --project %s", name, previews, name))
		}
		if found != services {
			if services == 0 {
				return kindError(ErrConflict, fmt.Errorf("project %s still has %d service(s); to delete them too: dok projects rm --services %d %s", name, found, found, name))
			}
			return kindError(ErrConflict, fmt.Errorf("project %s has %d service(s) now, not %d: nothing was deleted", name, found, services))
		}
		if found > 0 {
			moving, err := s.listServices(ctx, tx, "s.project_id = $1 AND s.id IN (SELECT service_id FROM service_moves WHERE "+activeMoves+")", id)
			if err != nil {
				return err
			}
			if len(moving) > 0 {
				return steady(moving[0])
			}
			// Every replica's node, before the services go.
			rows, err := tx.Query(ctx, "SELECT node_id FROM environment_nodes WHERE environment_id IN (SELECT id FROM environments WHERE project_id = $1)", id)
			if err != nil {
				return err
			}
			nodes, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				return err
			}
			if err := keepSharedImages(ctx, tx, "b.service_id IN (SELECT id FROM services WHERE project_id = $1)", id); err != nil {
				return err
			}
			if err := s.leaveVolumes(ctx, tx, "s.project_id = $1", id); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, "DELETE FROM services WHERE project_id = $1", id); err != nil {
				return err
			}
			nodes = slices.DeleteFunc(nodes, func(n string) bool { return n == "" })
			slices.Sort(nodes)
			change.Nodes = slices.Compact(nodes)
		}
		_, err = tx.Exec(ctx, "DELETE FROM projects WHERE id = $1", id)
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23503" {
			// A service was added while we checked.
			return kindError(ErrConflict, fmt.Errorf("project %s still has services", name))
		}
		if err != nil {
			return err
		}
		return bumpNodes(ctx, tx, change.Nodes)
	})
	return change, err
}

// ---- Services ----

const serviceSelect = `SELECT s.id, p.name, e.name, s.name, s.spec, coalesce(s.pinned_node_id, ''),
	coalesce(s.node_id, ''), s.was_placed, s.created_at, s.updated_at,
	coalesce((SELECT jsonb_agg(jsonb_strip_nulls(jsonb_build_object('host', d.host, 'port', d.port, 'proxied', nullif(d.proxied, false), 'no_cache', nullif(d.no_cache, false), 'rules', d.rules, 'auth', d.auth)) ORDER BY d.host)
	          FROM service_domains d WHERE d.service_id = s.id), '[]'::jsonb),
	coalesce(dl.number, 0), coalesce(dl.status, ''), coalesce(dl.message, ''),
	coalesce(dl.rollback_of, 0), coalesce(dl.automatic, false), coalesce(dl.pre_deploy, ''), coalesce(dl.scan, ''),
	coalesce(dl.pre_deploy_node, ''), coalesce(dl.pre_deploy_replica, 0), coalesce(dl.created_at, s.created_at),
	s.git, s.git_token IS NOT NULL,
	coalesce(bl.number, 0), coalesce(bl.status, ''), coalesce(bl.commit, ''), coalesce(bl.message, ''), coalesce(bl.ci_url, ''),
	CASE WHEN bl.status = 'running' THEN bl.started_at END, coalesce(bl.tail, ''), bl.site,
	EXISTS (SELECT 1 FROM previews pv WHERE pv.environment_id = s.environment_id),
	s.secrets, s.resolved_env, s.database, coalesce((SELECT name FROM stacks WHERE id = s.stack_id), ''),
	s.project_id, s.replicas,
	coalesce((SELECT jsonb_agg(jsonb_build_object('ordinal', r.ordinal, 'node_id', coalesce(r.node_id, '')) ORDER BY r.ordinal)
	          FROM service_replicas r WHERE r.service_id = s.id), '[]'::jsonb),
	s.public_port, s.public_allow, s.public_cert, s.public_key,
	CASE WHEN s.public_port IS NULL THEN '' ELSE coalesce((SELECT n.mesh_endpoint FROM nodes n WHERE n.id = s.node_id), '') END,
	s.volume_backup, s.drill, s.pitr, s.restored_from, ` + movesColumn + `,
	coalesce(dr.number, 0), coalesce(dr.status, ''), dr.finished_at, coalesce(dr.restore_of, 0), coalesce(dr.message, ''),
	CASE WHEN s.database IS NULL THEN NULL ELSE (SELECT max(v.finished_at) FROM backups v
	     WHERE v.service_id = s.id AND v.kind = 'drill' AND v.status = 'succeeded') END,
	s.build_vars, s.maintenance, s.sleep_after, s.held,
	e.review_changes AND NOT EXISTS (SELECT 1 FROM previews pv WHERE pv.environment_id = s.environment_id),
	` + waitsColumn + `,
	` + pathOfColumn + `,
	s.autoscale, coalesce(s.drain_to, 0), s.drain_at, s.query_stats,
	` + holesColumn + `, ` + failoverColumn + `, ` + upgradesColumn + `, s.password_changed_at,
	s.needs_data, s.pending_passwords
	FROM services s JOIN environments e ON e.id = s.environment_id JOIN projects p ON p.id = s.project_id
	LEFT JOIN LATERAL (SELECT number, status, finished_at, restore_of, message FROM backups
	                   WHERE service_id = s.id AND kind = 'drill' AND status IN ('succeeded', 'failed')
	                   ORDER BY number DESC LIMIT 1) dr ON s.database IS NOT NULL
	LEFT JOIN LATERAL (SELECT number, status, message, rollback_of, automatic, pre_deploy, scan,
	                   pre_deploy_node, pre_deploy_replica, created_at FROM deploys
	                   WHERE service_id = s.id ORDER BY number DESC LIMIT 1) dl ON true
	LEFT JOIN LATERAL (SELECT number, status, commit, message, ci_url, started_at, site,
	                   CASE WHEN status = 'running' THEN right(log, 32768) END AS tail FROM builds
	                   WHERE service_id = s.id ORDER BY number DESC LIMIT 1) bl ON true`

// whereService selects a service by project, environment and name.
const whereService = " WHERE p.name = $1 AND e.name = $2 AND s.name = $3"

func (s *PostgresStore) scanService(row pgx.Row) (Service, error) {
	var svc Service
	var spec, domains, git, secrets, resolved, database, replicas, volumeBackup, drill, pitr, restoredFrom, moves, buildVars []byte
	var drillSum DrillSummary
	var drillStatus string
	var status, buildStatus, preDeploy string
	var publicPort *int
	var publicAllow []string
	var publicCert, publicKey, endpoint string
	var maintenance, waiting, waits, pathOf, autoscale []byte
	var holes, secondCopy, upgrades, site, pending []byte
	var buildStarted *time.Time
	var buildLog string
	err := row.Scan(&svc.ID, &svc.Project, &svc.Environment, &svc.Name, &spec, &svc.PinnedNode,
		&svc.NodeID, &svc.WasPlaced, &svc.CreatedAt, &svc.UpdatedAt, &domains,
		&svc.Deploy.Number, &status, &svc.Deploy.Message, &svc.Deploy.RollbackOf, &svc.Deploy.Automatic, &preDeploy, &svc.Deploy.Scan,
		&svc.Deploy.PreDeployNode, &svc.Deploy.PreDeployReplica, &svc.Deploy.MadeAt,
		&git, &svc.GitTokenSet,
		&svc.Build.Number, &buildStatus, &svc.Build.Commit, &svc.Build.Message, &svc.Build.CIURL, &buildStarted, &buildLog, &site, &svc.Preview,
		&secrets, &resolved, &database, &svc.Stack, &svc.projectID, &svc.Replicas, &replicas,
		&publicPort, &publicAllow, &publicCert, &publicKey, &endpoint, &volumeBackup, &drill, &pitr, &restoredFrom, &moves,
		&drillSum.Number, &drillStatus, &drillSum.FinishedAt, &drillSum.Backup, &drillSum.Message, &drillSum.Verified, &buildVars, &maintenance,
		&svc.SleepAfter, &waiting, &svc.ReviewChanges, &waits, &pathOf,
		&autoscale, &svc.DrainTo, &svc.DrainAt, &svc.QueryStats, &holes, &secondCopy, &upgrades, &svc.PasswordChangedAt,
		&svc.NeedsData, &pending)
	svc.Deploy.Status = DeployStatus(status)
	svc.Deploy.PreDeploy = PreDeployStatus(preDeploy)
	svc.Build.Status = BuildStatus(buildStatus)
	if err != nil {
		return Service{}, err
	}
	if buildStarted != nil {
		p := &BuildProgress{StartedAt: *buildStarted}
		p.Doing, p.Step, p.Steps = buildDoing(buildLog)
		svc.Build.Progress = p
	}
	if site != nil {
		if err := json.Unmarshal(site, &svc.Build.Site); err != nil {
			return Service{}, fmt.Errorf("service %s website: %w", svc.ID, err)
		}
	}
	if holes != nil {
		if err := json.Unmarshal(holes, &svc.Holes); err != nil {
			return Service{}, fmt.Errorf("service %s holes: %w", svc.ID, err)
		}
	}
	if database != nil {
		svc.Database = &Database{}
		if err := json.Unmarshal(database, svc.Database); err != nil {
			return Service{}, fmt.Errorf("service %s database: %w", svc.ID, err)
		}
	}
	if volumeBackup != nil {
		svc.VolumeBackup = &VolumeBackup{}
		if err := json.Unmarshal(volumeBackup, svc.VolumeBackup); err != nil {
			return Service{}, fmt.Errorf("service %s volume backup: %w", svc.ID, err)
		}
	}
	if err := scanDrills(&svc, drill, pitr, restoredFrom, drillSum, drillStatus); err != nil {
		return Service{}, fmt.Errorf("service %s: %w", svc.ID, err)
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
	if svc.Domains, err = scanDomains(domains); err != nil {
		return Service{}, fmt.Errorf("service %s domains: %w", svc.ID, err)
	}
	if waits != nil {
		if err := json.Unmarshal(waits, &svc.Waits); err != nil {
			return Service{}, fmt.Errorf("service %s waits: %w", svc.ID, err)
		}
	}
	if pathOf != nil {
		if err := json.Unmarshal(pathOf, &svc.PathOf); err != nil {
			return Service{}, fmt.Errorf("service %s paths: %w", svc.ID, err)
		}
	}
	if autoscale != nil {
		if err := json.Unmarshal(autoscale, &svc.Autoscale); err != nil {
			return Service{}, fmt.Errorf("service %s automatic scaling: %w", svc.ID, err)
		}
	}
	if maintenance != nil {
		svc.Maintenance = &Maintenance{}
		if err := json.Unmarshal(maintenance, svc.Maintenance); err != nil {
			return Service{}, fmt.Errorf("service %s maintenance: %w", svc.ID, err)
		}
	}
	if err := json.Unmarshal(replicas, &svc.ReplicaNodes); err != nil {
		return Service{}, fmt.Errorf("service %s replicas: %w", svc.ID, err)
	}
	if len(svc.ReplicaNodes) == 0 {
		svc.ReplicaNodes = nil
	}
	if err := json.Unmarshal(moves, &svc.Moves); err != nil {
		return Service{}, fmt.Errorf("service %s moves: %w", svc.ID, err)
	}
	svc.Moves = settled(svc.Moves, svc.NodeID)
	if svc.Upgrades, err = scanUpgrades(upgrades); err != nil {
		return Service{}, fmt.Errorf("service %s upgrades: %w", svc.ID, err)
	}
	for i, u := range svc.Upgrades {
		svc.Upgrades[i].Away = u.Status == UpgradeSucceeded && u.Cleanup != "" && u.NodeID != svc.NodeID
	}
	if len(svc.Moves) == 0 {
		svc.Moves = nil
	}
	scope := projectScope(svc.projectID)
	if err := s.keys.openJSON(scope, labelSecrets, secrets, &svc.Secrets); err != nil {
		return Service{}, fmt.Errorf("service %s secrets: %w", svc.ID, err)
	}
	if len(svc.Secrets) == 0 {
		svc.Secrets = nil
	}
	svc.SecretKeys = sortedKeys(svc.Secrets)
	if pending != nil {
		if err := s.keys.openJSON(scope, labelPendingPasswords, pending, &svc.PendingPasswords); err != nil {
			return Service{}, fmt.Errorf("service %s new passwords: %w", svc.ID, err)
		}
	}
	if resolved != nil {
		if err := s.keys.openJSON(scope, labelResolved, resolved, &svc.Resolved); err != nil {
			return Service{}, fmt.Errorf("service %s variables: %w", svc.ID, err)
		}
	}
	svc.Spec.Name = svc.Name
	if err := json.Unmarshal(buildVars, &svc.BuildVars); err != nil {
		return Service{}, fmt.Errorf("service %s build variables: %w", svc.ID, err)
	}
	if len(svc.BuildVars) == 0 {
		svc.BuildVars = nil
	}
	if err := s.openPublic(&svc, publicPort, publicAllow, publicCert, publicKey, endpoint); err != nil {
		return Service{}, fmt.Errorf("service %s public access: %w", svc.ID, err)
	}
	if err := s.openFailover(&svc, secondCopy); err != nil {
		return Service{}, fmt.Errorf("service %s second copy: %w", svc.ID, err)
	}
	if waiting != nil {
		svc.held = &held{}
		if err := s.keys.openJSON(scope, labelHeld, waiting, svc.held); err != nil {
			return Service{}, fmt.Errorf("service %s held changes: %w", svc.ID, err)
		}
		if err := viewHeld(&svc); err != nil {
			return Service{}, fmt.Errorf("service %s held changes: %w", svc.ID, err)
		}
	}
	return svc, nil
}

// listServices returns services matching where, ordered by project,
// environment (production first) and name.
func (s *PostgresStore) listServices(ctx context.Context, q querier, where string, args ...any) ([]Service, error) {
	sql := serviceSelect
	if where != "" {
		sql += " WHERE " + where
	}
	rows, err := q.Query(ctx, sql+" ORDER BY p.name, e.name <> 'production', e.name, s.name", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Service{}
	for rows.Next() {
		svc, err := s.scanService(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, svc)
	}
	return out, rows.Err()
}

// getService locks and returns one service.
func (s *PostgresStore) getService(ctx context.Context, q querier, project, env, name string, lock bool) (Service, error) {
	sql := serviceSelect + whereService
	if lock {
		sql += " FOR UPDATE OF s"
	}
	svc, err := s.scanService(q.QueryRow(ctx, sql, project, environmentName(env), name))
	if errors.Is(err, pgx.ErrNoRows) {
		return svc, kindError(ErrNotFound, fmt.Errorf("service %s does not exist", serviceLabel(project, env, name)))
	}
	return svc, err
}

// ListServices implements Store.
func (s *PostgresStore) ListServices(ctx context.Context, project, env string) ([]Service, error) {
	if project == "" {
		return s.listServices(ctx, s.pool, "")
	}
	if env == "" {
		if _, err := projectIDOf(ctx, s.pool, project); err != nil {
			return nil, err
		}
		return s.listServices(ctx, s.pool, "p.name = $1", project)
	}
	e, err := lookupEnvironment(ctx, s.pool, project, env)
	if err != nil {
		return nil, err
	}
	return s.listServices(ctx, s.pool, "s.environment_id = $1", e.id)
}

// ServicesForPush implements Store.
func (s *PostgresStore) ServicesForPush(ctx context.Context, project, repository, branch string) ([]Service, error) {
	return s.listServices(ctx, s.pool,
		`($1 = '' OR p.name = $1) AND lower(s.git->>'repository') = lower($2) AND s.git->>'branch' = $3
		 AND NOT EXISTS (SELECT 1 FROM previews pv WHERE pv.environment_id = s.environment_id)`,
		project, repository, branch)
}

// PutService implements Store.
func (s *PostgresStore) PutService(ctx context.Context, project, env string, spec workload.Spec, opts ServiceOptions, now time.Time) (Service, Change, error) {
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
	settings := serviceSettings{pinnedNode: opts.PinnedNode, domains: domains, initialSecrets: opts.InitialSecrets,
		buildVars: opts.BuildVars}
	if len(opts.BuildVars) > 0 && opts.Git == nil {
		return Service{}, Change{}, kindError(ErrInvalid, errors.New("only a service built from git or uploaded source has build variables"))
	}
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
	if opts.Database != nil {
		if opts.Git != nil {
			return Service{}, Change{}, kindError(ErrInvalid, errors.New("a database is not built from git"))
		}
		d, err := opts.Database.Normalized()
		if err != nil {
			return Service{}, Change{}, kindError(ErrInvalid, err)
		}
		settings.database = &d
	}
	var svc Service
	var change Change
	err = s.placementTx(ctx, func(tx pgx.Tx) error {
		var had string // the repository its git token was given for
		err := tx.QueryRow(ctx, `SELECT coalesce(s.git->>'repository', '') FROM services s JOIN environments e ON e.id = s.environment_id
			JOIN projects p ON p.id = s.project_id`+whereService+" FOR UPDATE OF s", project, environmentName(env), spec.Name).Scan(&had)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if err == nil && opts.New {
			return kindError(ErrConflict, fmt.Errorf("%s has a service named %s already: pick another name", scopeLabel(project, env), spec.Name))
		}
		svc, change, err = s.putServiceTx(ctx, tx, project, env, spec, settings, now, deployMeta{buildFollows: opts.Build != nil})
		if err != nil {
			return err
		}
		if opts.StackID != "" {
			if err := tx.QueryRow(ctx,
				"UPDATE services SET stack_id = $2 WHERE id = $1 RETURNING (SELECT name FROM stacks WHERE id = $2)",
				svc.ID, opts.StackID).Scan(&svc.Stack); err != nil {
				return err
			}
		}
		return s.sourceSet(ctx, tx, &svc, had, opts.GitToken, opts.Build, now, &change)
	})
	return svc, change, err
}

// sourceSet finishes a change to what a service is built from: its token,
// which goes to no other repository than the one it was given for, and its
// build, if there is to be one.
func (s *PostgresStore) sourceSet(ctx context.Context, tx pgx.Tx, svc *Service, had string, token *string, build *BuildRequest, now time.Time, change *Change) error {
	if token == nil && svc.Git != nil && svc.Git.Repository != had {
		token = new(string)
	}
	if err := s.setGitSecrets(ctx, tx, svc, token); err != nil || build == nil {
		return err
	}
	// The same push can arrive twice: a build of the commit under way is
	// enough.
	if build.Trigger == TriggerPush && svc.Build.Status.Active() && svc.Build.Commit == build.Commit {
		return nil
	}
	var built Change
	b, err := s.queueBuildTx(ctx, tx, *svc, *build, now, &built)
	if err != nil {
		return err
	}
	svc.Build = b.BuildSummary
	built.Rebuilt = []Service{*svc}
	change.merge(built)
	return bumpNodes(ctx, tx, built.Nodes)
}

// SourceChange is what a service is to be built from.
type SourceChange struct {
	Git GitSource
	// Token, if not nil, replaces the service's git token; "" removes it.
	// Nil keeps it, for the same repository.
	Token *string
	// Build, if set, is queued with the change.
	Build *BuildRequest
}

// SetSource implements Store.
func (s *PostgresStore) SetSource(ctx context.Context, project, env, name string, src SourceChange, now time.Time) (Service, Change, error) {
	var svc Service
	var change Change
	err := s.placementTx(ctx, func(tx pgx.Tx) error {
		old, err := s.getService(ctx, tx, project, env, name, true)
		if err != nil {
			return err
		}
		if old.Database != nil {
			return kindError(ErrInvalid, fmt.Errorf("%s is a database, which is not built from git", old.Label()))
		}
		g, err := src.Git.Normalized()
		if err != nil {
			return kindError(ErrInvalid, err)
		}
		had := ""
		if old.Git != nil {
			had = old.Git.Repository
		}
		settings := settingsOf(old)
		settings.git = &g
		if svc, change, err = s.putServiceTx(ctx, tx, old.Project, old.Environment, old.Spec, settings, now, deployMeta{buildFollows: src.Build != nil}); err != nil {
			return err
		}
		return s.sourceSet(ctx, tx, &svc, had, src.Token, src.Build, now, &change)
	})
	return svc, change, err
}

// serviceSettings are the parts of a service beyond its spec that
// putServiceTx writes.
type serviceSettings struct {
	pinnedNode string
	domains    []Domain
	git        *GitSource
	database   *Database
	// secrets replace the service's secrets; nil keeps them.
	secrets map[string]string
	// buildVars replace the service's build variables; nil keeps them.
	buildVars map[string]BuildScope
	// sleepAfter replaces the service's SleepAfter; nil keeps it.
	sleepAfter *int
	// initialSecrets are a new service's secrets: for a database, its
	// passwords instead of generated ones. They are left alone for a
	// service that exists.
	initialSecrets map[string]string
	// dataVolume is the volume a database's data is on, when it is not the
	// one it has.
	dataVolume string
}

// carryDigest keeps the version DokForge looked up with the image it was
// looked up for, whoever saves the service without knowing it.
func carryDigest(from workload.Spec, to *workload.Spec) {
	switch {
	case to.Image == from.Image && to.Digest == "":
		to.Digest = from.Digest
	case to.Image != from.Image && to.Digest == from.Digest:
		to.Digest = ""
	}
}

// settingsOf returns a service's current settings, to change its spec only.
func settingsOf(svc Service) serviceSettings {
	return serviceSettings{pinnedNode: svc.PinnedNode, domains: svc.Domains, git: svc.Git, database: svc.Database, secrets: svc.Secrets,
		buildVars: svc.BuildVars}
}

// setGitSecrets gives a service built from git its webhook, the first time,
// and replaces its token when one is given. A service not built from git
// has no token.
func (s *PostgresStore) setGitSecrets(ctx context.Context, tx pgx.Tx, svc *Service, token *string) error {
	if svc.Git == nil {
		_, err := tx.Exec(ctx, "UPDATE services SET git_token = NULL WHERE id = $1", svc.ID)
		svc.GitTokenSet = false
		return err
	}
	set, value := token != nil, ""
	if set {
		value = strings.TrimSpace(*token)
	}
	scope := projectScope(svc.projectID)
	value, err := s.keys.sealString(scope, labelGitToken, value)
	if err != nil {
		return err
	}
	webhookSecret, err := s.keys.sealString(scope, labelWebhookSecret, randomHex(32))
	if err != nil {
		return err
	}
	err = tx.QueryRow(ctx,
		`UPDATE services SET
		   git_token = CASE WHEN $2 THEN nullif($3, '') ELSE git_token END,
		   webhook_id = coalesce(webhook_id, $4),
		   webhook_secret = coalesce(webhook_secret, $5)
		 WHERE id = $1 RETURNING git_token IS NOT NULL`,
		svc.ID, set, value, randomHex(12), webhookSecret).Scan(&svc.GitTokenSet)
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
	// changes says what the deploy changes, by name; putServiceTx fills it
	// in when it is empty.
	changes []string
	// resolved, when set, are the service's variables already resolved with
	// the rest of a copy; the environment's other services are then left
	// alone.
	resolved map[string]string
	// fromBuild is true for the deploy a build makes, which never queues
	// another build.
	fromBuild bool
	// exactImage is true when the spec's image and digest belong together:
	// they were looked up.
	exactImage bool
	// buildFollows is true when the caller queues a build of the service
	// itself, which takes the changed variables with it.
	buildFollows bool
	// upgrade is true when a database moves to the data of another version.
	upgrade bool
	// restart is true when new containers are the point of the deploy, though
	// nothing else about the service changes.
	restart bool
}

// putServiceTx creates or replaces a service and places it. It makes a new
// deploy when the spec or its resolved variables changed, when the latest
// deploy failed (so running it again retries), or when meta.force is set. A
// service built from git keeps the image of its last build, and makes no
// deploy until it has one. The environment's other services whose variables
// change with it are deployed again too.
func (s *PostgresStore) putServiceTx(ctx context.Context, tx pgx.Tx, project, env string, spec workload.Spec, settings serviceSettings, now time.Time, meta deployMeta) (Service, Change, error) {
	env = environmentName(env)
	pinnedNode, domains := settings.pinnedNode, settings.domains
	var svc Service
	var change Change
	e, err := lookupEnvironment(ctx, tx, project, env)
	if err != nil {
		return svc, change, err
	}

	existing, err := s.getService(ctx, tx, project, env, spec.Name, true)
	found := err == nil
	if err != nil && !errors.Is(err, ErrNotFound) {
		return svc, change, err
	}

	svc = existing
	if !found {
		if err := s.checkNotShared(ctx, tx, e.id, spec.Name); err != nil {
			return svc, change, err
		}
		svc = Service{ID: newID("svc"), Project: project, Environment: env, Name: spec.Name, CreatedAt: now, Replicas: 1}
	}
	// A database stays one; DokForge keeps its image, volume and variables
	// right, and makes its passwords when it is new.
	if found && settings.database == nil && existing.Database != nil && settings.git == nil {
		settings.database = existing.Database
	}
	if settings.database != nil {
		if found && existing.Database == nil {
			return svc, change, kindError(ErrConflict, fmt.Errorf("%s exists and is not a database; remove it or pick another name", existing.Label()))
		}
		if found && !meta.upgrade {
			if err := checkDatabaseChange(existing.Database, settings.database); err != nil {
				return svc, change, kindError(ErrInvalid, err)
			}
		}
		// Its data volume: the one it has, or its own when it is new.
		// Files that a deleted one of the same name left are not its own.
		volume := DatabaseVolumeName(spec.Name)
		switch {
		case settings.dataVolume != "":
			volume = settings.dataVolume
		case found:
			if v := existing.dataVolume(); v != "" {
				volume = v
			}
		default:
			if volume, err = s.freshVolume(ctx, tx, project, env, volume, 0); err != nil {
				return svc, change, err
			}
		}
		if spec, err = databaseSpec(*settings.database, spec, volume); err != nil {
			return svc, change, kindError(ErrInvalid, err)
		}
		// Its passwords are always there: kept when the service has them,
		// made when it is new (a copy too: its data is new).
		switch {
		case settings.secrets == nil && !found:
			settings.secrets = keepDatabaseSecrets(*settings.database, settings.initialSecrets)
		case settings.secrets != nil:
			have := maps.Clone(existing.Secrets)
			if have == nil {
				have = map[string]string{}
			}
			maps.Copy(have, settings.secrets)
			settings.secrets = maps.Clone(settings.secrets)
			maps.Copy(settings.secrets, keepDatabaseSecrets(*settings.database, have))
		}
	}
	if settings.database == nil && settings.secrets == nil && !found && len(settings.initialSecrets) > 0 {
		settings.secrets = maps.Clone(settings.initialSecrets)
	}
	if settings.git != nil && spec.Image == "" && found {
		// The image is DokForge's: the last build's, or until the first build
		// the image the service ran before.
		spec.Image = existing.Spec.Image
	}
	switch {
	case settings.database != nil:
		spec.Digest = ""
	case settings.git != nil && meta.rollbackOf == 0:
		// A build has no digest to look up. Until the first one is done the
		// service runs the image it ran before, in the version it ran.
		if spec.Digest = ""; found && spec.Image == existing.Spec.Image {
			spec.Digest = existing.Spec.Digest
		}
	case found && !meta.exactImage && meta.rollbackOf == 0:
		carryDigest(existing.Spec, &spec)
	}
	if spec.Site, err = withFound(ctx, tx, spec); err != nil {
		return svc, change, err
	}
	// Only a restart makes new containers of the same version. A rollback goes
	// back to the restart of the deploy it restores, whose containers may still
	// run. What runs once runs again with every deploy, and files served without
	// a container have nothing to restart.
	switch {
	case meta.restart && spec.Once == nil && spec.Site == nil:
		spec.Restarted = existing.Deploy.Number + 1
	case meta.rollbackOf == 0:
		spec.Restarted = existing.Spec.Restarted
	}
	svc.Spec = spec
	svc.PinnedNode = pinnedNode
	if settings.database.KeepsFiles() {
		// Nothing listens on the port a domain has when none is given.
		domains = slices.Clone(domains)
		for i := range domains {
			if domains[i].Port == DefaultDomainPort {
				domains[i].Port = settings.database.Port()
			}
		}
	}
	// A domain keeps its rules unless the change gives others.
	domains = carryRules(existing.Domains, domains)
	svc.Domains = domains
	svc.Git = settings.git
	svc.Database = settings.database
	if settings.secrets != nil || !found {
		svc.Secrets = settings.secrets
	}
	if len(svc.Secrets) == 0 {
		svc.Secrets = nil
	}
	svc.SecretKeys = sortedKeys(svc.Secrets)
	// Kept even by a service that no longer builds, so that a variable only
	// builds got does not start reaching its container.
	if settings.buildVars != nil || !found {
		svc.BuildVars = settings.buildVars
	}
	if settings.sleepAfter != nil {
		svc.SleepAfter = *settings.sleepAfter
	}
	if len(svc.BuildVars) == 0 {
		svc.BuildVars = nil
	}
	if err := validateBuildVars(svc.BuildVars); err != nil {
		return svc, change, kindError(ErrInvalid, err)
	}
	if err := validateSecrets(svc.Secrets, spec.Env); err != nil {
		return svc, change, kindError(ErrInvalid, err)
	}

	// Resolve its variables, and those of the services that refer to it.
	var others []Service
	var all map[string]map[string]string
	resolved := meta.resolved
	if resolved == nil {
		if others, err = s.listServices(ctx, tx, "s.environment_id = $1 AND s.id <> $2", e.id, svc.ID); err != nil {
			return svc, change, err
		}
		if others, err = s.withShared(ctx, tx, e.id, others); err != nil {
			return svc, change, err
		}
		if all, _, err = resolveStrictFor(scopeLabel(project, env), append(slices.Clone(others), svc), svc.Name); err != nil {
			return svc, change, err
		}
		resolved = all[svc.Name]
	}
	svc.Resolved = resolved

	// What only builds get does not restart the container: it builds again
	// instead.
	deploy := spec.Image != "" &&
		(!found || runtimeSpec(existing.Spec, existing.BuildVars).Hash() != runtimeSpec(spec, svc.BuildVars).Hash() ||
			!maps.Equal(RuntimeEnv(existing.Resolved, existing.BuildVars), RuntimeEnv(resolved, svc.BuildVars)) ||
			!preDeployEqual(existing.Spec, spec) ||
			existing.Deploy.Status == DeployFailed || meta.force)
	// A rollback keeps the image it restores, a build's own deploy has just
	// built, a copy builds by itself, and a changed source builds anyway.
	rebuild := found && meta.resolved == nil && !meta.fromBuild && !meta.buildFollows && meta.rollbackOf == 0 &&
		svc.Git != nil && gitEqual(existing.Git, svc.Git) &&
		buildInputsChanged(existing, append(slices.Clone(others), existing), svc, append(slices.Clone(others), svc))
	unchanged := !deploy && found && existing.PinnedNode == pinnedNode && domainsEqual(existing.Domains, domains) &&
		existing.Spec.Hash() == spec.Hash() && preDeployEqual(existing.Spec, spec) && existing.Spec.LeftAlone() == spec.LeftAlone() &&
		existing.Spec.StopFirst == spec.StopFirst &&
		slices.Equal(existing.Spec.Normalized().WaitFor, spec.Normalized().WaitFor) &&
		maps.Equal(existing.BuildVars, svc.BuildVars) && existing.SleepAfter == svc.SleepAfter &&
		gitEqual(existing.Git, settings.git) && (spec.Image != "" || existing.Spec.Image == "") &&
		maps.Equal(existing.Secrets, svc.Secrets) && maps.Equal(existing.Resolved, resolved) &&
		databaseEqual(existing.Database, svc.Database)
	if err := checkWorkload(svc).Validate(); err != nil {
		return svc, change, kindError(ErrInvalid, err)
	}
	if spec.PreDeploy != nil && settings.database != nil {
		return svc, change, kindError(ErrInvalid, errors.New("a database DokForge runs takes no pre-deploy command; set it on the service that uses it"))
	}
	if len(spec.Files) > 0 && settings.database != nil && !settings.database.KeepsFiles() {
		return svc, change, kindError(ErrInvalid, errors.New("a database DokForge runs takes no config files"))
	}
	if spec.Site != nil {
		probe := svc
		probe.Database = settings.database
		if err := canBeSite(probe); err != nil {
			return svc, change, kindError(ErrInvalid, err)
		}
	}
	if spec.Trace != nil && settings.database != nil {
		return svc, change, kindError(ErrInvalid, errors.New("a database's requests are followed in the apps that use it"))
	}
	if spec.Once != nil {
		probe := svc
		probe.Spec, probe.Domains, probe.Database = spec, domains, settings.database
		if err := canRunOnce(probe); err != nil {
			return svc, change, kindError(ErrInvalid, err)
		}
	}
	if len(spec.WaitFor) > 0 && !(found && slices.Equal(existing.Spec.WaitFor, spec.WaitFor)) {
		if err := checkWaits(ctx, tx, e.id, svc.Name, spec.WaitFor); err != nil {
			return svc, change, err
		}
	}
	if svc.Replicas > 1 || svc.Autoscale != nil {
		probe := svc
		probe.Spec, probe.Database = spec, settings.database
		if err := replicable(probe); err != nil {
			first := "scale it to 1 replica first"
			if svc.Autoscale != nil {
				first = "turn off its automatic scaling and " + first
			}
			return svc, change, kindError(ErrInvalid, fmt.Errorf("%w; or %s", err, first))
		}
	}
	if unchanged && svc.NodeID != "" {
		return svc, change, nil // nothing to do
	}
	if found && !meta.fromBuild && !meta.automatic && !meta.upgrade {
		if err := changeable(existing); err != nil {
			return svc, change, err
		}
	}
	// Its files stay where they are: it would start there without them.
	if found && len(existing.Spec.Volumes) > 0 && len(spec.Volumes) > 0 && existing.WasPlaced && existing.NodeID != "" &&
		pinnedNode != "" && pinnedNode != existing.NodeID {
		return svc, change, kindError(ErrInvalid, fmt.Errorf(
			"%s keeps files on its server, and would start without them on another; move it with its files with: dok move %s <server>", existing.Label(), svc.Name))
	}
	svc.UpdatedAt = now
	if err := s.checkNamesFree(ctx, tx, e.id, svc); err != nil {
		return svc, change, err
	}
	if workload.IsBuiltImage(spec.Image) && !(found && spec.Image == existing.Spec.Image) {
		if err := ownImage(ctx, tx, e.projectID, spec.Image); err != nil {
			return svc, change, err
		}
	}
	if !found {
		var taken bool
		if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM placements WHERE workload = $1)", svc.WorkloadName()).Scan(&taken); err != nil {
			return svc, change, err
		}
		if taken {
			return svc, change, kindError(ErrConflict, fmt.Errorf("a replica of another service already runs as %s; rename the service or the environment", svc.WorkloadName()))
		}
	}

	oldNode := svc.NodeID
	place := svc
	if found && len(existing.Spec.Volumes) == 0 && len(spec.Volumes) > 0 {
		// It has no files yet, so it can still go to those it will share.
		if sharers, err := s.sharers(ctx, tx, svc, nil); err != nil {
			return svc, change, err
		} else if len(sharers) > 0 {
			place.WasPlaced = false
		}
	}
	nodeID, placed, err := s.chooseNode(ctx, tx, place)
	if err != nil {
		return svc, change, kindError(ErrInvalid, err)
	}
	if found && len(existing.Spec.Volumes) > 0 && nodeID != "" {
		sharers, err := s.sharers(ctx, tx, svc, existing.Spec.Volumes)
		if err != nil {
			return svc, change, err
		}
		if len(sharers) > 0 && !slices.ContainsFunc(sharers, func(o Service) bool { return o.NodeID == nodeID }) {
			return svc, change, kindError(ErrInvalid, fmt.Errorf(
				"%s keeps files on its server, and the files of %s it would share are on another; move one of them first", svc.Label(), sharers[0].Label()))
		}
	}
	// Two servers do not wait for each other here, so it would run on both.
	if found && spec.StopFirst && existing.WasPlaced && existing.NodeID != "" && nodeID != "" && nodeID != existing.NodeID &&
		svc.Replicas <= 1 && svc.Autoscale == nil {
		return svc, change, kindError(ErrInvalid, fmt.Errorf(
			"%s must never run twice, and would for a moment if it changed servers this way; move it with: dok move %s <server>", svc.Label(), svc.Name))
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
	svc.projectID = e.projectID
	secretsJSON, err := s.keys.sealJSON(projectScope(e.projectID), labelSecrets, nonNil(svc.Secrets))
	if err != nil {
		return svc, change, err
	}
	resolvedJSON, err := s.keys.sealJSON(projectScope(e.projectID), labelResolved, resolved)
	if err != nil {
		return svc, change, err
	}
	var databaseJSON []byte
	if svc.Database != nil {
		if databaseJSON, err = json.Marshal(svc.Database); err != nil {
			return svc, change, err
		}
	}
	if !found {
		svc.QueryStats = svc.Database.countsQueries()
	}
	buildVarsJSON, err := json.Marshal(svc.BuildVars)
	if err != nil {
		return svc, change, err
	}
	if svc.BuildVars == nil {
		buildVarsJSON = []byte("{}")
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO services (id, project_id, environment_id, name, workload, spec, pinned_node_id, node_id, was_placed,
		                       created_at, updated_at, git, secrets, resolved_env, database, build_vars, sleep_after, query_stats)
		 VALUES ($1, $2, $3, $4, $5, $6, nullif($7, ''), nullif($8, ''), $9, $10, $11, $12, $13, $14, $15, $16, $17, $18)
		 ON CONFLICT (environment_id, name) DO UPDATE SET
		   spec = EXCLUDED.spec, pinned_node_id = EXCLUDED.pinned_node_id, node_id = EXCLUDED.node_id,
		   was_placed = EXCLUDED.was_placed, updated_at = EXCLUDED.updated_at, git = EXCLUDED.git,
		   secrets = EXCLUDED.secrets, resolved_env = EXCLUDED.resolved_env, database = EXCLUDED.database,
		   build_vars = EXCLUDED.build_vars, sleep_after = EXCLUDED.sleep_after`,
		svc.ID, e.projectID, e.id, svc.Name, svc.WorkloadName(), specJSON, svc.PinnedNode, svc.NodeID, svc.WasPlaced,
		svc.CreatedAt, svc.UpdatedAt, gitJSON, secretsJSON, resolvedJSON, databaseJSON, buildVarsJSON, svc.SleepAfter, svc.QueryStats); err != nil {
		if isUniqueViolation(err) {
			return svc, change, kindError(ErrConflict, fmt.Errorf("another service already runs as %s; rename the service or the environment", svc.WorkloadName()))
		}
		return svc, change, err
	}
	if err := setDomains(ctx, tx, svc.ID, domains); err != nil {
		return svc, change, err
	}
	previewNodes, err := s.syncPreviewRules(ctx, tx, svc.ID, existing.Domains, domains, now)
	if err != nil {
		return svc, change, err
	}
	for _, n := range previewNodes {
		change.Nodes = appendNode(change.Nodes, n)
	}
	// A build of the source it had would put its image over the one it is
	// given now.
	if found && existing.Git != nil && svc.Git == nil {
		if err := cancelBuilds(ctx, tx, existing, active, 0, noLongerBuilt, now, &change); err != nil {
			return svc, change, err
		}
	}
	changes := describeChange(existing, found, svc)
	if deploy {
		if meta.changes == nil {
			meta.changes = changes
			if meta.exactImage && len(changes) == 0 && spec.Digest != "" {
				meta.changes = []string{fmt.Sprintf("no newer %s, so the same version again", spec.Image)}
			}
		}
		if svc.Deploy, err = insertDeploy(ctx, tx, svc.ID, specJSON, meta, now); err != nil {
			return svc, change, err
		}
	} else if found {
		if err := recordConfigChange(ctx, tx, svc.ID, changes, now); err != nil {
			return svc, change, err
		}
	}
	for _, n := range []string{oldNode, nodeID} {
		if n != "" && !slices.Contains(change.Nodes, n) {
			change.Nodes = append(change.Nodes, n)
		}
	}
	// Its other replicas: a changed spec may no longer fit where they are.
	nodes, err := s.placeReplicas(ctx, tx, svc, nil)
	if err != nil {
		return svc, change, err
	}
	for _, n := range append(nodes, nodesOf(svc.Placements()[1:])...) {
		change.Nodes = appendNode(change.Nodes, n)
	}
	// Services that refer to it get its new values, as deploys of their own.
	if err := s.redeployChanged(ctx, tx, others, all, svc.Name+" changed", now, &change); err != nil {
		return svc, change, err
	}
	if rebuild {
		if err := s.rebuild(ctx, tx, existing, now, &change); err != nil {
			return svc, change, err
		}
		if i := slices.IndexFunc(change.Rebuilt, func(r Service) bool { return r.ID == svc.ID }); i >= 0 {
			svc.Build = change.Rebuilt[i].Build
		}
	}
	return svc, change, bumpNodes(ctx, tx, change.Nodes)
}

// rebuild builds a service again, as part of the change that made its image
// out of date; before is the service as it was. A service that cannot build
// just now, for want of a builder, is left as it is.
func (s *PostgresStore) rebuild(ctx context.Context, tx pgx.Tx, before Service, now time.Time, change *Change) error {
	commit, reason, err := rebuildTarget(ctx, tx, before)
	if err != nil {
		return err
	}
	if reason != "" {
		change.NotRebuilt = append(change.NotRebuilt, NotRebuilt{Service: before, Commit: commit, Reason: reason})
		return recordConfigChange(ctx, tx, before.ID, []string{"not built with the new values: " + reason}, now)
	}
	if commit == "" {
		return nil // never built: its first build is still to come
	}
	svc, err := s.scanService(tx.QueryRow(ctx, serviceSelect+" WHERE s.id = $1", before.ID))
	if err != nil {
		return err
	}
	b, err := s.queueBuildTx(ctx, tx, svc, BuildRequest{Commit: commit, Trigger: TriggerChange}, now, change)
	if errors.Is(err, ErrInvalid) {
		return nil
	}
	if err != nil {
		return err
	}
	if before.Build.Status == BuildWaiting {
		if err := requeueWaiting(ctx, tx, svc.ID, before.Build.Number, now); err != nil {
			return err
		}
		// It did not end: it waits on under another number.
		change.Ended = slices.DeleteFunc(change.Ended, func(e EndedBuild) bool {
			return e.Service.ID == svc.ID && e.Build.Number == before.Build.Number
		})
	}
	svc.Build = b.BuildSummary
	change.Rebuilt = append(change.Rebuilt, svc)
	return nil
}

// redeployResolved gives a service new resolved variables and deploys them,
// if it has an image, and builds it again if its builds get any of them. It
// adds what that changed to change.
func (s *PostgresStore) redeployResolved(ctx context.Context, tx pgx.Tx, svc Service, resolved map[string]string, message string, now time.Time, change *Change) error {
	raw, err := s.keys.sealJSON(projectScope(svc.projectID), labelResolved, resolved)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, "UPDATE services SET resolved_env = $2, updated_at = $3 WHERE id = $1", svc.ID, raw, now); err != nil {
		return err
	}
	after := svc
	after.Resolved = resolved
	if svc.Git != nil && buildInputsChanged(svc, nil, after, nil) {
		if err := s.rebuild(ctx, tx, svc, now, change); err != nil {
			return err
		}
	}
	// A change to what only its builds get does not restart it.
	if svc.Spec.Image == "" || len(svc.BuildVars) > 0 && maps.Equal(RuntimeEnv(svc.Resolved, svc.BuildVars), RuntimeEnv(resolved, svc.BuildVars)) {
		return nil
	}
	spec, err := json.Marshal(svc.Spec)
	if err != nil {
		return err
	}
	set, removed := keyChanges(svc.Resolved, resolved)
	changes := []string{"values from " + strings.TrimSuffix(message, " changed") + " changed"}
	if len(set)+len(removed) > 0 {
		changes = append(changes, "new values for "+strings.Join(trimList(append(set, removed...)), ", "))
	}
	if _, err := insertDeploy(ctx, tx, svc.ID, spec, deployMeta{message: message, changes: changes}, now); err != nil {
		return err
	}
	if svc.NodeID != "" {
		change.Nodes = appendNode(change.Nodes, svc.NodeID)
	}
	return nil
}

// scanStrings returns n scan targets that fill *out.
func scanStrings(out *[]string, n int) []any {
	*out = make([]string, n)
	targets := make([]any, n)
	for i := range targets {
		targets[i] = &(*out)[i]
	}
	return targets
}

func nonNil(m map[string]string) map[string]string {
	if m == nil {
		return map[string]string{}
	}
	return m
}

// ownImage refuses an image DokForge built for another project: who may change
// one project may not be allowed to see the other's code.
func ownImage(ctx context.Context, tx pgx.Tx, projectID, image string) error {
	var own bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM builds b JOIN services s ON s.id = b.service_id WHERE s.project_id = $1 AND b.image = $2)
		OR EXISTS (SELECT 1 FROM services WHERE project_id = $1 AND spec->>'image' = $2)`, projectID, image).Scan(&own)
	if err == nil && !own {
		return kindError(ErrInvalid, fmt.Errorf("%s is not an image built for this project", image))
	}
	return err
}

// checkNamesFree refuses a service whose workload or volumes would have the
// name of another's: shop/staging/db and project shop-staging's db would
// both run as shop-staging-db.
func (s *PostgresStore) checkNamesFree(ctx context.Context, tx pgx.Tx, envID string, svc Service) error {
	var taken []string
	err := tx.QueryRow(ctx,
		`SELECT p.name, e.name, s.name FROM services s JOIN environments e ON e.id = s.environment_id
		 JOIN projects p ON p.id = s.project_id WHERE s.workload = $1 AND s.id <> $2`,
		svc.WorkloadName(), svc.ID).Scan(scanStrings(&taken, 3)...)
	if err == nil {
		return kindError(ErrConflict, fmt.Errorf("%s already runs as %s; rename the service or the environment",
			serviceLabel(taken[0], taken[1], taken[2]), svc.WorkloadName()))
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if len(svc.Spec.Volumes) == 0 && svc.PITR == nil {
		return nil
	}
	mine := map[string]bool{}
	for _, v := range svc.Workload().Volumes {
		mine[v.Name] = true
	}
	others, err := s.listServices(ctx, tx,
		"s.environment_id <> $1 AND jsonb_array_length(coalesce(s.spec->'volumes', '[]'::jsonb)) > 0", envID)
	if err != nil {
		return err
	}
	for _, o := range others {
		for _, v := range o.Workload().Volumes {
			if mine[v.Name] {
				return kindError(ErrConflict, fmt.Errorf("volume %s is already %s's; rename the volume or the environment", v.Name, o.Label()))
			}
		}
	}
	// What a deleted project or environment left on a server is not for
	// another whose names happen to join to the same.
	var left []string
	err = tx.QueryRow(ctx, "SELECT volume, project, environment FROM used_volumes WHERE volume = ANY($1) AND (project, environment) <> ($2, $3) LIMIT 1",
		slices.Collect(maps.Keys(mine)), svc.Project, svc.Environment).Scan(scanStrings(&left, 3)...)
	if err == nil {
		return kindError(ErrConflict, fmt.Errorf("the servers may still have files of another project or environment in the volume %s; rename the volume or the environment", left[0]))
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	return useVolumes(ctx, tx, svc)
}

// useVolumes writes down whose volumes svc's are. That outlives the service,
// as its volumes do; a preview's go with it.
func useVolumes(ctx context.Context, tx pgx.Tx, svc Service) error {
	if svc.Preview {
		return nil
	}
	for _, v := range svc.Workload().Volumes {
		if _, err := tx.Exec(ctx, "INSERT INTO used_volumes (volume, project, environment) VALUES ($1, $2, $3) ON CONFLICT DO NOTHING",
			v.Name, svc.Project, svc.Environment); err != nil {
			return err
		}
	}
	return nil
}

// leaveVolumes writes down the volumes of the services cond matches, which
// are about to be deleted, and what opens the databases among them. Those
// saved before DokForge kept this list are not in it yet.
func (s *PostgresStore) leaveVolumes(ctx context.Context, tx pgx.Tx, cond string, args ...any) error {
	services, err := s.listServices(ctx, tx, cond, args...)
	if err != nil {
		return err
	}
	for _, svc := range services {
		if err := useVolumes(ctx, tx, svc); err != nil {
			return err
		}
	}
	return s.keepLeft(ctx, tx, services, time.Now())
}

// DeleteService implements Store.
func (s *PostgresStore) DeleteService(ctx context.Context, project, env, name string) (Change, error) {
	var change Change
	err := s.placementTx(ctx, func(tx pgx.Tx) error {
		svc, err := s.getService(ctx, tx, project, env, name, true)
		if err != nil {
			return err
		}
		if err := changeable(svc); err != nil {
			return err
		}
		others, err := s.listServices(ctx, tx, "e.name = $1 AND p.name = $2 AND s.id <> $3", svc.Environment, project, svc.ID)
		if err != nil {
			return err
		}
		var envID string
		if err := tx.QueryRow(ctx, "SELECT environment_id FROM services WHERE id = $1", svc.ID).Scan(&envID); err != nil {
			return err
		}
		if others, err = s.withShared(ctx, tx, envID, others); err != nil {
			return err
		}
		if users := referrers(others, name); len(users) > 0 {
			if i := slices.Index(users, SharedName); i >= 0 && others[len(others)-1].shared {
				users[i] = "the shared variables"
			}
			return kindError(ErrConflict, fmt.Errorf("%s refer to %s; change them first", strings.Join(users, ", "), name))
		}
		if err := keepSharedImages(ctx, tx, "b.service_id = $1", svc.ID); err != nil {
			return err
		}
		if err := useVolumes(ctx, tx, svc); err != nil {
			return err
		}
		if err := s.keepLeft(ctx, tx, []Service{svc}, time.Now()); err != nil {
			return err
		}
		if svc.Failover.Active() {
			// Each has a proxy for it.
			if change.Nodes, err = environmentNodes(ctx, tx, svc.ID); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, "DELETE FROM services WHERE id = $1", svc.ID); err != nil {
			return err
		}
		for _, r := range svc.Placements() {
			change.Nodes = appendNode(change.Nodes, r.NodeID)
		}
		for _, id := range svc.Forwarders() {
			change.Nodes = appendNode(change.Nodes, id)
		}
		return bumpNodes(ctx, tx, change.Nodes)
	})
	return change, err
}

// ---- Placement ----

// sharers are the placed services of svc's environment that have a volume svc
// has too, leaving out those in had. They see the same files only on the same
// server. A database's volume is its own, whatever its name. See
// docs/adr/0077-entrypoint-user-and-shared-volumes.md.
func (s *PostgresStore) sharers(ctx context.Context, tx pgx.Tx, svc Service, had []workload.Volume) ([]Service, error) {
	mine := map[string]bool{}
	for _, v := range svc.Spec.Volumes {
		mine[v.Name] = !slices.ContainsFunc(had, func(o workload.Volume) bool { return o.Name == v.Name })
	}
	if len(mine) == 0 || svc.Database != nil {
		return nil, nil
	}
	others, err := s.listServices(ctx, tx,
		"p.name = $1 AND e.name = $2 AND s.name <> $3 AND s.node_id IS NOT NULL AND jsonb_array_length(coalesce(s.spec->'volumes', '[]'::jsonb)) > 0",
		svc.Project, environmentName(svc.Environment), svc.Name)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(others, func(o Service) bool {
		return o.Database != nil || !slices.ContainsFunc(o.Spec.Volumes, func(v workload.Volume) bool { return mine[v.Name] })
	}), nil
}

// chooseNode picks the node for a service, following ADR-004. placed is
// false, with no error, when the service should wait unplaced: there are no
// nodes yet, or its data is on a node that is gone.
func (s *PostgresStore) chooseNode(ctx context.Context, tx pgx.Tx, svc Service) (nodeID string, placed bool, err error) {
	return s.chooseNodeAvoiding(ctx, tx, svc, nil)
}

// chooseNodeAvoiding is chooseNode, keeping the service off the avoided
// nodes unless it is pinned to one, and off nodes that run its other
// replicas when it can.
func (s *PostgresStore) chooseNodeAvoiding(ctx context.Context, tx pgx.Tx, svc Service, avoid []string) (nodeID string, placed bool, err error) {
	if svc.Failover.Active() && svc.NodeID != "" {
		// Its data says where it runs, not a pin.
		if svc.PinnedNode != "" && svc.PinnedNode != svc.NodeID {
			return "", false, fmt.Errorf("%s has a second copy on another server; change its main server there, not here", svc.Label())
		}
		return svc.NodeID, true, s.fits(ctx, tx, svc)
	}
	all, err := nodesByLoad(ctx, tx, svc)
	if err != nil {
		return "", false, err
	}
	var byLoad []string
	builders := 0
	for _, n := range all {
		byLoad = append(byLoad, n.id)
		if n.builder {
			builders++
		}
	}
	// A service built from git runs anywhere: its builder's registry serves
	// the image to the other servers. See docs/adr/0017-registry.md.
	if svc.Git != nil && builders == 0 {
		return "", false, errors.New("no server builds images yet; choose one on the Servers page, or with: dok nodes builder <server>")
	}

	var candidates []string
	stateful := len(svc.Spec.Volumes) > 0 && svc.WasPlaced
	// A service that is new to its files goes where others have them.
	var sharers []Service
	if !stateful {
		if sharers, err = s.sharers(ctx, tx, svc, nil); err != nil {
			return "", false, err
		}
	}
	switch {
	case svc.PinnedNode != "":
		if !slices.Contains(byLoad, svc.PinnedNode) {
			return "", false, fmt.Errorf("server %s does not exist", svc.PinnedNode)
		}
		if len(sharers) > 0 && !slices.ContainsFunc(sharers, func(o Service) bool { return o.NodeID == svc.PinnedNode }) {
			return "", false, fmt.Errorf("it shares files with %s, which is on another server; pin it to that one", sharers[0].Label())
		}
		candidates = []string{svc.PinnedNode}
	case len(sharers) > 0:
		for _, o := range sharers {
			candidates = appendNode(candidates, o.NodeID)
		}
	case stateful:
		// Its volumes are on its node. Without that node it waits for the
		// operator to pin it somewhere.
		if svc.NodeID == "" {
			return "", false, nil
		}
		candidates = []string{svc.NodeID}
	default:
		if svc.NodeID != "" && slices.Contains(byLoad, svc.NodeID) && !slices.Contains(avoid, svc.NodeID) {
			candidates = append(candidates, svc.NodeID)
		}
		others := map[string]int{} // the service's other replicas on each node
		for _, r := range svc.ReplicaNodes {
			if r.NodeID != "" && r.Ordinal <= svc.Replicas {
				others[r.NodeID]++
			}
		}
		rest := []string{}
		for _, id := range byLoad {
			if id != svc.NodeID && !slices.Contains(avoid, id) {
				rest = append(rest, id)
			}
		}
		slices.SortStableFunc(rest, func(a, b string) int { return others[a] - others[b] })
		candidates = append(candidates, rest...)
	}
	if len(candidates) == 0 {
		return "", false, nil
	}

	var lastErr error
	for _, id := range candidates {
		if lastErr = s.fits(ctx, tx, svc.AsReplica(1, id)); lastErr == nil {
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
func (s *PostgresStore) placeWaiting(ctx context.Context, tx pgx.Tx) (Change, error) {
	waiting, err := s.listServices(ctx, tx, "s.node_id IS NULL")
	if err != nil {
		return Change{}, err
	}
	var change Change
	for _, svc := range waiting {
		nodeID, placed, err := s.chooseNode(ctx, tx, svc)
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
	// And the replicas that wait.
	waiting, err = s.listServices(ctx, tx,
		"s.replicas > 1 AND EXISTS (SELECT 1 FROM service_replicas r WHERE r.service_id = s.id AND r.node_id IS NULL)")
	if err != nil {
		return Change{}, err
	}
	for _, svc := range waiting {
		nodes, err := s.placeReplicas(ctx, tx, svc, nil)
		if err != nil {
			return Change{}, err
		}
		for _, n := range nodes {
			change.Nodes = appendNode(change.Nodes, n)
		}
	}
	return change, bumpNodes(ctx, tx, change.Nodes)
}

// bumpNodes raises the desired-state generation of the nodes, and of the
// nodes that run replicas of the replicated services on them: those hear
// of the same changes. See docs/adr/0034-replicas.md.
func bumpNodes(ctx context.Context, tx pgx.Tx, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	// Locked in order first: two that lock the same nodes in another order
	// would wait for each other.
	which := " WHERE id = ANY($1) OR id IN (" + replicaPeersSQL + ")"
	if _, err := tx.Exec(ctx, "SELECT 1 FROM nodes"+which+" ORDER BY id FOR NO KEY UPDATE", ids); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, "UPDATE nodes SET generation = generation + 1"+which, ids)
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
