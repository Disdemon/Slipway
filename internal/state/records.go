package state

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Deploys and backups of several projects together. See
// docs/adr/0099-everything.md.

// RecordFilter narrows the deploys or backups of several projects. Projects
// is required; what else is empty narrows nothing.
type RecordFilter struct {
	Projects []string
	// Environment is one environment by its name, or "other" for all but
	// production.
	Environment string
	Status      string
	// Kind keeps one kind of backup.
	Kind BackupKind
	// Query keeps those whose service, project, environment or commit has it.
	Query string
	// Before keeps those made before it.
	Before time.Time
	Limit  int
}

// MaxRecords is the most deploys or backups one page has.
const MaxRecords = 200

// RecordOf says whose a deploy or backup is.
type RecordOf struct {
	ServiceID   string `json:"service_id"`
	Project     string `json:"project"`
	Environment string `json:"environment"`
	Service     string `json:"service"`
}

// DeployRecord is a deploy in a list of several services', or a build that
// made none: then its number is 0, and its status the deploy's that is
// closest.
type DeployRecord struct {
	RecordOf
	DeploySummary
	CreatedAt  time.Time  `json:"created_at"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
	Changes    []string   `json:"changes,omitempty"`
	// Commit is what it was built from, and CommitTitle the first line of
	// its message.
	Commit      string `json:"commit,omitempty"`
	CommitTitle string `json:"commit_title,omitempty"`
	// Build is the build that made no deploy, and BuildStatus how far it got.
	Build       int         `json:"build,omitempty"`
	BuildStatus BuildStatus `json:"build_status,omitempty"`
	// Actor is who made it; the API shows it to admins only.
	Actor string `json:"actor,omitempty"`
}

// BackupRecord is a backup, restore or drill in a list of several services'.
type BackupRecord struct {
	RecordOf
	Backup
}

const recordOf = "s.id, p.name, e.name, s.name"

func (f RecordFilter) query(selectFrom string, search ...string) (string, []any) {
	q := &timelineQuery{}
	q.add("p.name = ANY(?)", f.Projects)
	switch f.Environment {
	case "":
	case "other":
		q.add("e.name <> ?", DefaultEnvironment)
	default:
		q.add("e.name = ?", f.Environment)
	}
	if f.Status != "" {
		q.add("x.status = ?", f.Status)
	}
	if f.Kind != "" {
		q.add("x.kind = ?", f.Kind)
	}
	if f.Query != "" {
		var any []string
		for _, column := range append(search, "s.name", "p.name", "e.name") {
			any = append(any, "position(lower(?) in lower("+column+")) > 0")
		}
		q.add("("+strings.Join(any, " OR ")+")", f.Query)
	}
	if f.Limit <= 0 || f.Limit > MaxRecords {
		f.Limit = MaxRecords
	}
	if f.Before.IsZero() {
		f.Before = time.Now().Add(time.Hour)
	}
	q.add("x.created_at < ?", f.Before)
	q.args = append(q.args, f.Limit)
	return fmt.Sprintf("%s WHERE %s ORDER BY x.created_at DESC, s.name LIMIT $%d", selectFrom, strings.Join(q.where, " AND "), len(q.args)), q.args
}

// DeployRecords implements Store.
func (s *PostgresStore) DeployRecords(ctx context.Context, f RecordFilter) ([]DeployRecord, error) {
	sql, args := f.query(`SELECT `+recordOf+`, x.number, x.status, x.message, coalesce(x.rollback_of, 0), x.automatic, x.pre_deploy, x.scan,
		x.created_at, x.finished_at, x.changes, x.commit, x.title, x.actor, x.build, x.build_status
		FROM (SELECT d.service_id, d.number, d.status, d.message, d.rollback_of, d.automatic, d.pre_deploy, d.scan, d.created_at, d.finished_at, d.changes,
			coalesce(b.commit, '') AS commit, coalesce(b.title, '') AS title, d.actor, 0 AS build, '' AS build_status
			FROM deploys d LEFT JOIN builds b ON b.service_id = d.service_id AND b.deploy = d.number
			UNION ALL
			SELECT service_id, 0, CASE status WHEN 'failed' THEN 'failed' WHEN 'ci_failed' THEN 'failed' WHEN 'canceled' THEN 'superseded' ELSE 'pending' END,
			message, NULL, false, '', '', created_at, finished_at, '[]', commit, title, '', number, status
			FROM builds WHERE deploy IS NULL AND status <> 'succeeded') x`+serviceJoin,
		"x.title", "x.commit")
	rows, err := s.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (DeployRecord, error) {
		var d DeployRecord
		var changes []byte
		err := row.Scan(&d.ServiceID, &d.Project, &d.Environment, &d.Service, &d.Number, &d.Status, &d.Message, &d.RollbackOf, &d.Automatic, &d.PreDeploy, &d.Scan,
			&d.CreatedAt, &d.FinishedAt, &changes, &d.Commit, &d.CommitTitle, &d.Actor, &d.Build, &d.BuildStatus)
		_ = json.Unmarshal(changes, &d.Changes)
		return d, err
	})
}

// BackupRecords implements Store.
func (s *PostgresStore) BackupRecords(ctx context.Context, f RecordFilter) ([]BackupRecord, error) {
	sql, args := f.query("SELECT " + recordOf + ", " + strings.ReplaceAll(backupCols, "b.", "x.") + " FROM backups x" + serviceJoin)
	return s.backupRecords(ctx, sql, args)
}

// NewestBackups implements Store.
func (s *PostgresStore) NewestBackups(ctx context.Context, projects []string) ([]BackupRecord, error) {
	return s.backupRecords(ctx, `SELECT DISTINCT ON (x.service_id, x.status) `+recordOf+", "+strings.ReplaceAll(backupCols, "b.", "x.")+
		" FROM backups x"+serviceJoin+` WHERE p.name = ANY($1) AND x.kind = 'backup' AND x.status IN ('succeeded', 'failed')
		ORDER BY x.service_id, x.status, x.created_at DESC`, []any{projects})
}

func (s *PostgresStore) backupRecords(ctx context.Context, sql string, args []any) ([]BackupRecord, error) {
	rows, err := s.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (BackupRecord, error) {
		var r BackupRecord
		var err error
		r.Backup, err = scanBackup(after{row, []any{&r.RecordOf.ServiceID, &r.Project, &r.Environment, &r.Service}})
		return r, err
	})
}

// after scans a row's first columns into dest, and the rest as asked.
type after struct {
	pgx.Row
	dest []any
}

func (a after) Scan(dest ...any) error { return a.Row.Scan(append(a.dest, dest...)...) }
