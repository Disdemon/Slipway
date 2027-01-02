package state

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Disdemon/DokForge/internal/workload"
)

// Files that outlive what they were made for: of a deleted database, and of a
// server that is removed. See docs/adr/0131-data-outlives-what-it-was-made-for.md.

// LeftDatabase is a deleted database whose files are still on its server.
type LeftDatabase struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	Database Database `json:"database"`
	// NodeID is the server with the files; empty once that was removed.
	NodeID    string    `json:"node_id,omitempty"`
	DeletedAt time.Time `json:"deleted_at"`

	volume  string
	spec    workload.Spec
	secrets map[string]string
}

const labelLeftSecrets = "left_databases.secrets"

// freshVolume is the name of a volume for new data: base, or base with the
// first number from n on, whichever no volume of the environment has or had.
func (s *PostgresStore) freshVolume(ctx context.Context, tx pgx.Tx, project, env, base string, n int) (string, error) {
	rows, err := tx.Query(ctx, `SELECT volume FROM used_volumes WHERE starts_with(volume, $1)
		UNION SELECT p.name || CASE WHEN e.name = $4 THEN '' ELSE '-' || e.name END || '-' || (v ->> 'name')
		FROM services s JOIN environments e ON e.id = s.environment_id JOIN projects p ON p.id = s.project_id
		CROSS JOIN LATERAL jsonb_array_elements(coalesce(nullif(s.spec -> 'volumes', 'null'::jsonb), '[]'::jsonb)) v
		WHERE p.name = $2 AND e.name = $3`,
		environmentPrefix(project, env)+"-"+base, project, environmentName(env), DefaultEnvironment)
	if err != nil {
		return "", err
	}
	used, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return "", err
	}
	name := base
	if n > 0 {
		name = fmt.Sprintf("%s-%d", base, n)
	}
	for n = max(n, 1); slices.Contains(used, environmentPrefix(project, env)+"-"+name); {
		n++
		name = fmt.Sprintf("%s-%d", base, n)
	}
	return name, nil
}

// keepLeft writes down the databases among services, which are about to be
// deleted, whose files stay on a server: where those are and what opens them.
func (s *PostgresStore) keepLeft(ctx context.Context, tx pgx.Tx, services []Service, now time.Time) error {
	for _, svc := range services {
		volume := svc.dataVolume()
		if volume == "" || svc.NodeID == "" || svc.Preview || svc.Restoring() {
			continue
		}
		database, err := json.Marshal(svc.Database)
		if err != nil {
			return err
		}
		spec, err := json.Marshal(svc.Spec)
		if err != nil {
			return err
		}
		secrets, err := s.keys.sealJSON(projectScope(svc.projectID), labelLeftSecrets, nonNil(svc.Secrets))
		if err != nil {
			return err
		}
		// One that never started has no files.
		if _, err := tx.Exec(ctx, `INSERT INTO left_databases (id, project_id, environment, name, database, spec, secrets, node_id, volume, deleted_at)
			SELECT $1, $2, $3, $4, $5, $6, $7, $8, $9, $10
			WHERE EXISTS (SELECT 1 FROM deploys WHERE service_id = $11 AND status = 'succeeded')`,
			newID("left"), svc.projectID, svc.Environment, svc.Name, database, spec, secrets, svc.NodeID, volume, now, svc.ID); err != nil {
			return err
		}
	}
	return nil
}

// LeftDatabases implements Store.
func (s *PostgresStore) LeftDatabases(ctx context.Context, project, env string) ([]LeftDatabase, error) {
	e, err := lookupEnvironment(ctx, s.pool, project, env)
	if err != nil {
		return nil, err
	}
	return s.leftDatabases(ctx, s.pool, "project_id = $1 AND environment = $2", e.projectID, environmentName(env))
}

func (s *PostgresStore) leftDatabases(ctx context.Context, q querier, where string, args ...any) ([]LeftDatabase, error) {
	rows, err := q.Query(ctx, `SELECT id, name, database, coalesce(node_id, ''), deleted_at, volume, spec, secrets, project_id
		FROM left_databases WHERE `+where+" ORDER BY deleted_at DESC, id", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []LeftDatabase{}
	for rows.Next() {
		var l LeftDatabase
		var database, spec, secrets []byte
		var projectID string
		if err := rows.Scan(&l.ID, &l.Name, &database, &l.NodeID, &l.DeletedAt, &l.volume, &spec, &secrets, &projectID); err != nil {
			return nil, err
		}
		if err := errors.Join(json.Unmarshal(database, &l.Database), json.Unmarshal(spec, &l.spec),
			s.keys.openJSON(projectScope(projectID), labelLeftSecrets, secrets, &l.secrets)); err != nil {
			return nil, fmt.Errorf("deleted database %s: %w", l.ID, err)
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// UseLeftDatabase implements Store: a new database named name runs on the
// files a deleted one left, with its version, variables and passwords.
func (s *PostgresStore) UseLeftDatabase(ctx context.Context, project, env, id, name, nodeID string, now time.Time) (Service, Change, error) {
	env = environmentName(env)
	var svc Service
	var change Change
	err := s.placementTx(ctx, func(tx pgx.Tx) error {
		e, err := lookupEnvironment(ctx, tx, project, env)
		if err != nil {
			return err
		}
		list, err := s.leftDatabases(ctx, tx, "project_id = $1 AND environment = $2 AND id = $3", e.projectID, env, id)
		if err != nil {
			return err
		}
		if len(list) == 0 {
			return kindError(ErrNotFound, fmt.Errorf("%s has no deleted database %s", scopeLabel(project, env), id))
		}
		left := list[0]
		if name == "" {
			name = left.Name
		}
		if !ValidServiceName(name) {
			return kindError(ErrInvalid, fmt.Errorf("service name %q must be lowercase letters, digits and dashes, at most 32 characters", name))
		}
		if _, err := s.getService(ctx, tx, project, env, name, true); err == nil {
			return kindError(ErrConflict, fmt.Errorf("%s exists already; pick another name", serviceLabel(project, env, name)))
		} else if !errors.Is(err, ErrNotFound) {
			return err
		}
		switch {
		case left.NodeID == "" && nodeID == "":
			return kindError(ErrInvalid, fmt.Errorf("the server with the files of %s was removed from DokForge; join it again, and say that they are on it", left.Name))
		case left.NodeID != "" && nodeID != "" && nodeID != left.NodeID:
			return kindError(ErrInvalid, fmt.Errorf("the files of %s are on another server; start it there, and move it afterwards", left.Name))
		case nodeID == "":
			nodeID = left.NodeID
		}
		spec := left.spec
		spec.Name, spec.Image, spec.Digest = name, "", ""
		spec.Env = map[string]string{}
		for k, v := range left.spec.Env {
			spec.Env[k] = strings.ReplaceAll(v, "${{"+left.Name+".", "${{"+name+".")
		}
		spec.Volumes = slices.DeleteFunc(slices.Clone(spec.Volumes), func(v workload.Volume) bool { return v.Name == left.volume })
		if svc, change, err = s.putServiceTx(ctx, tx, project, env, spec, serviceSettings{database: &left.Database, pinnedNode: nodeID,
			initialSecrets: maps.Clone(left.secrets), dataVolume: left.volume}, now, deployMeta{message: "on the files that " + left.Name + " left"}); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "UPDATE services SET needs_data = true WHERE id = $1", svc.ID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "DELETE FROM left_databases WHERE id = $1", id); err != nil {
			return err
		}
		svc, err = s.getServiceByID(ctx, tx, svc.ID)
		return err
	})
	return svc, change, err
}

// StayingFiles is a service with files on a server, which do not go with it
// when the server is removed.
type StayingFiles struct {
	// Label names the service, as people see it.
	Label       string `json:"label"`
	Project     string `json:"project"`
	Environment string `json:"environment"`
	Service     string `json:"service"`
	Database    bool   `json:"database,omitempty"`
	// OldCopy is set when the service runs elsewhere, and a move left a copy
	// here that may be the only one with what is in it.
	OldCopy bool `json:"old_copy,omitempty"`
	// BackedUpAt is when it was last backed up, if it was.
	BackedUpAt *time.Time `json:"backed_up_at,omitempty"`
}

// NodeFiles implements Store.
func (s *PostgresStore) NodeFiles(ctx context.Context, nodeID string) ([]StayingFiles, error) {
	return s.nodeFiles(ctx, s.pool, nodeID)
}

func (s *PostgresStore) nodeFiles(ctx context.Context, q querier, nodeID string) ([]StayingFiles, error) {
	// The helper of an upgrade has only a copy of its database's data.
	services, err := s.listServices(ctx, q, `(s.node_id = $1 OR s.id IN (SELECT service_id FROM service_moves WHERE stray AND cleanup = 'kept'))
		AND jsonb_array_length(coalesce(nullif(s.spec -> 'volumes', 'null'::jsonb), '[]'::jsonb)) > 0
		AND NOT EXISTS (SELECT 1 FROM database_upgrades u WHERE u.helper_id = s.id AND u.finished_at IS NULL)`, nodeID)
	if err != nil {
		return nil, err
	}
	out := []StayingFiles{}
	for _, svc := range services {
		f := StayingFiles{Label: svc.Label(), Project: svc.Project, Environment: svc.Environment, Service: svc.Name, Database: svc.Database != nil,
			OldCopy: svc.NodeID != nodeID}
		if f.OldCopy && !svc.strayOn(nodeID) {
			continue
		}
		if err := q.QueryRow(ctx, "SELECT max(finished_at) FROM backups WHERE service_id = $1 AND status = 'succeeded' AND kind IN ('backup', 'base')", svc.ID).
			Scan(&f.BackedUpAt); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, nil
}

// NodeRemoval says what removing a server may do.
type NodeRemoval struct {
	// Losing are the labels of the services whose files on it somebody agreed
	// to do without.
	Losing []string
	// Destroyed is set when the server and its disk go too.
	Destroyed bool
}

// checkFilesStay refuses to remove a server with files that nobody agreed to
// do without.
func (s *PostgresStore) checkFilesStay(ctx context.Context, tx pgx.Tx, nodeID string, how NodeRemoval) error {
	files, err := s.nodeFiles(ctx, tx, nodeID)
	if err != nil {
		return err
	}
	var names []string
	for _, f := range files {
		if !slices.Contains(how.Losing, f.Label) {
			names = append(names, f.Label)
		}
	}
	if len(names) == 0 {
		return nil
	}
	then := "they stay on its disk, where DokForge no longer reaches them"
	if how.Destroyed {
		then = "they are deleted with it"
	}
	return kindError(ErrConflict, fmt.Errorf("the files of %s are only on this server, and do not move by themselves: %s. Move or delete them first, or say that you can do without them",
		strings.Join(names, ", "), then))
}

// leaveUpgrades ends what was being done on a server with the versions of
// databases, as it is being removed.
func leaveUpgrades(ctx context.Context, tx pgx.Tx, nodeID string, now time.Time) error {
	for _, q := range []string{
		"DELETE FROM services WHERE id IN (SELECT helper_id FROM database_upgrades WHERE node_id = $1 AND finished_at IS NULL)",
		"UPDATE database_upgrades SET cleanup = '', cleanup_error = '' WHERE node_id = $1 AND cleanup <> ''",
		// Wherever they are put now, they start with no files.
		"UPDATE services SET needs_data = false, pending_passwords = NULL WHERE node_id = $1",
	} {
		if _, err := tx.Exec(ctx, q, nodeID); err != nil {
			return err
		}
	}
	_, err := tx.Exec(ctx, `UPDATE database_upgrades SET status = 'failed', message = 'Its server was removed.', finished_at = $2
		WHERE node_id = $1 AND finished_at IS NULL`, nodeID, now)
	return err
}
