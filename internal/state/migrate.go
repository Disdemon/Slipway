package state

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"sort"
	"strconv"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed migrations/*.sql
var migrationFiles embed.FS

// migrationLockID is the advisory lock key held while migrating. Any constant
// works as long as nothing else uses it.
const migrationLockID = 0x5117_0001

// Migration is one numbered schema change with its rollback.
type Migration struct {
	Version int
	Name    string
	Up      string
	Down    string
}

// MigrationStatus is a known migration and whether it is applied.
type MigrationStatus struct {
	Migration
	Applied bool
}

// ErrSchemaTooNew is returned when the database has migrations this binary
// does not know, because a newer slipd migrated it.
var ErrSchemaTooNew = errors.New("the database was migrated by a newer slipd")

var migrationName = regexp.MustCompile(`^(\d{4})_([a-z0-9_]+)\.(up|down)\.sql$`)

// Migrations returns the embedded migrations in order. It fails if a version
// lacks its up or down script.
func Migrations() ([]Migration, error) {
	entries, err := fs.ReadDir(migrationFiles, "migrations")
	if err != nil {
		return nil, err
	}
	byVersion := map[int]*Migration{}
	for _, e := range entries {
		m := migrationName.FindStringSubmatch(e.Name())
		if m == nil {
			return nil, fmt.Errorf("migration file %q is not named NNNN_name.up.sql or NNNN_name.down.sql", e.Name())
		}
		v, _ := strconv.Atoi(m[1])
		body, err := fs.ReadFile(migrationFiles, "migrations/"+e.Name())
		if err != nil {
			return nil, err
		}
		mig := byVersion[v]
		if mig == nil {
			mig = &Migration{Version: v, Name: m[2]}
			byVersion[v] = mig
		}
		if m[3] == "up" {
			mig.Up = string(body)
		} else {
			mig.Down = string(body)
		}
	}
	var out []Migration
	for _, m := range byVersion {
		if m.Up == "" || m.Down == "" {
			return nil, fmt.Errorf("migration %04d_%s needs both an up and a down script", m.Version, m.Name)
		}
		out = append(out, *m)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Version < out[j].Version })
	return out, nil
}

// Migrator applies and rolls back migrations.
type Migrator struct {
	pool       *pgxpool.Pool
	migrations []Migration
	// OnUp, when set, is called with each migration before Up applies it.
	OnUp func(Migration)
}

// NewMigrator returns a migrator for the embedded migrations.
func NewMigrator(pool *pgxpool.Pool) (*Migrator, error) {
	ms, err := Migrations()
	if err != nil {
		return nil, err
	}
	return &Migrator{pool: pool, migrations: ms}, nil
}

// withLock runs fn on one connection while holding the migration lock.
func (m *Migrator) withLock(ctx context.Context, fn func(conn *pgx.Conn) error) error {
	conn, err := m.pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, "SELECT pg_advisory_lock($1)", migrationLockID); err != nil {
		return fmt.Errorf("take migration lock: %w", err)
	}
	defer func() {
		_, _ = conn.Exec(context.WithoutCancel(ctx), "SELECT pg_advisory_unlock($1)", migrationLockID)
	}()
	if _, err := conn.Exec(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		version    integer PRIMARY KEY,
		name       text NOT NULL,
		applied_at timestamptz NOT NULL DEFAULT now()
	)`); err != nil {
		return err
	}
	return fn(conn.Conn())
}

func applied(ctx context.Context, conn *pgx.Conn) (map[int]bool, error) {
	rows, err := conn.Query(ctx, "SELECT version FROM schema_migrations")
	if err != nil {
		return nil, err
	}
	versions, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil {
		return nil, err
	}
	out := map[int]bool{}
	for _, v := range versions {
		out[v] = true
	}
	return out, nil
}

func (m *Migrator) checkNotTooNew(done map[int]bool) error {
	known := map[int]bool{}
	for _, mig := range m.migrations {
		known[mig.Version] = true
	}
	for v := range done {
		if !known[v] {
			return fmt.Errorf("%w: it has migration %04d, which this version does not know; upgrade slipd", ErrSchemaTooNew, v)
		}
	}
	return nil
}

// Up applies every pending migration, each in its own transaction, and
// returns the ones it applied.
func (m *Migrator) Up(ctx context.Context) ([]Migration, error) {
	var ran []Migration
	err := m.withLock(ctx, func(conn *pgx.Conn) error {
		done, err := applied(ctx, conn)
		if err != nil {
			return err
		}
		if err := m.checkNotTooNew(done); err != nil {
			return err
		}
		for _, mig := range m.migrations {
			if done[mig.Version] {
				continue
			}
			if m.OnUp != nil {
				m.OnUp(mig)
			}
			if err := runInTx(ctx, conn, mig.Up,
				"INSERT INTO schema_migrations (version, name) VALUES ($1, $2)", mig.Version, mig.Name); err != nil {
				return fmt.Errorf("migration %04d_%s up: %w", mig.Version, mig.Name, err)
			}
			ran = append(ran, mig)
		}
		return nil
	})
	return ran, err
}

// Down rolls back the n most recent migrations and returns them.
func (m *Migrator) Down(ctx context.Context, n int) ([]Migration, error) {
	var ran []Migration
	err := m.withLock(ctx, func(conn *pgx.Conn) error {
		done, err := applied(ctx, conn)
		if err != nil {
			return err
		}
		if err := m.checkNotTooNew(done); err != nil {
			return err
		}
		for i := len(m.migrations) - 1; i >= 0 && len(ran) < n; i-- {
			mig := m.migrations[i]
			if !done[mig.Version] {
				continue
			}
			if err := runInTx(ctx, conn, mig.Down,
				"DELETE FROM schema_migrations WHERE version = $1", mig.Version); err != nil {
				return fmt.Errorf("migration %04d_%s down: %w", mig.Version, mig.Name, err)
			}
			ran = append(ran, mig)
		}
		return nil
	})
	return ran, err
}

// Status lists every known migration and whether it is applied.
func (m *Migrator) Status(ctx context.Context) ([]MigrationStatus, error) {
	var out []MigrationStatus
	err := m.withLock(ctx, func(conn *pgx.Conn) error {
		done, err := applied(ctx, conn)
		if err != nil {
			return err
		}
		for _, mig := range m.migrations {
			out = append(out, MigrationStatus{Migration: mig, Applied: done[mig.Version]})
		}
		return m.checkNotTooNew(done)
	})
	return out, err
}

func runInTx(ctx context.Context, conn *pgx.Conn, script, record string, args ...any) error {
	tx, err := conn.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, script); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, record, args...); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
