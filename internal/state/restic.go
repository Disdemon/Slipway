package state

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

// Volume backups made with restic: each service has a repository of its own
// in the backup storage. See docs/adr/0090-restic-volume-backups.md.

// FormatRestic is the format of a backup that is a snapshot in the
// service's repository.
const FormatRestic = "restic"

// CheckEvery is how often a backup checks its repository too.
const CheckEvery = 7 * 24 * time.Hour

// BackupRepository is a service's restic repository. It outlives the
// service, as its objects do.
type BackupRepository struct {
	ServiceID   string     `json:"id"`
	Project     string     `json:"project"`
	Environment string     `json:"environment"`
	Service     string     `json:"service"`
	CheckedAt   *time.Time `json:"checked_at,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
	// Key is where it is, under the storage's prefix.
	Key string `json:"-"`
}

// SetNodeRestic records whether a node's agent backs up with restic.
func (s *PostgresStore) SetNodeRestic(ctx context.Context, nodeID string, ok bool) error {
	_, err := s.pool.Exec(ctx, "UPDATE nodes SET restic = $2 WHERE id = $1", nodeID, ok)
	return err
}

func nodeRestic(ctx context.Context, tx pgx.Tx, nodeID string) (bool, error) {
	var ok bool
	err := tx.QueryRow(ctx, "SELECT restic FROM nodes WHERE id = $1", nodeID).Scan(&ok)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return ok, err
}

// ensureRepository returns where the service's repository is, and makes it
// one, with a password of its own, unless it has one. The place goes by the
// service's ID, so a rename does not move it, and by a random part: a slipd
// restored from before the repository was made would find it with a password
// it does not know, and starts another beside it instead.
func (s *PostgresStore) ensureRepository(ctx context.Context, tx pgx.Tx, svc Service, now time.Time) (string, error) {
	raw := make([]byte, 36)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	sealed, err := s.keys.sealString(settingsScope, labelRepositoryPassword, hex.EncodeToString(raw[:32]))
	if err != nil {
		return "", err
	}
	var key string
	err = tx.QueryRow(ctx,
		`INSERT INTO backup_repositories (service_id, project, environment, service, password, object_key, created_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7)
		 ON CONFLICT (service_id) DO UPDATE SET project = EXCLUDED.project, environment = EXCLUDED.environment, service = EXCLUDED.service
		 RETURNING object_key`,
		svc.ID, svc.Project, environmentName(svc.Environment), svc.Name, sealed,
		"restic/"+svc.ID+"-"+hex.EncodeToString(raw[32:]), now).Scan(&key)
	return key, err
}

// forgettable is the snapshots a new scheduled backup makes too many: those
// of scheduled backups beyond the newest keep-1, as it will be one more.
func forgettable(ctx context.Context, tx pgx.Tx, serviceID string, keep int) ([]string, error) {
	rows, err := tx.Query(ctx,
		`SELECT snapshot FROM backups WHERE service_id = $1 AND kind = 'backup' AND trigger = 'schedule'
		   AND status = 'succeeded' AND format = 'restic' AND snapshot <> '' ORDER BY number DESC OFFSET $2`,
		serviceID, keep-1)
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	slices.Reverse(out)
	return out, err
}

// BackupRepositories lists the repositories, without their passwords.
func (s *PostgresStore) BackupRepositories(ctx context.Context) ([]BackupRepository, error) {
	rows, err := s.pool.Query(ctx, `SELECT service_id, project, environment, service, checked_at, created_at, object_key
		FROM backup_repositories ORDER BY project, environment, service, created_at`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[BackupRepository])
}

// RepositoryPassword returns a repository and its password.
func (s *PostgresStore) RepositoryPassword(ctx context.Context, serviceID string) (BackupRepository, string, error) {
	var r BackupRepository
	var sealed string
	err := s.pool.QueryRow(ctx, `SELECT service_id, project, environment, service, checked_at, created_at, object_key, password
		FROM backup_repositories WHERE service_id = $1`, serviceID).
		Scan(&r.ServiceID, &r.Project, &r.Environment, &r.Service, &r.CheckedAt, &r.CreatedAt, &r.Key, &sealed)
	if errors.Is(err, pgx.ErrNoRows) {
		return r, "", kindError(ErrNotFound, errors.New("there is no such backup repository"))
	}
	if err != nil {
		return r, "", err
	}
	password, err := s.keys.openString(settingsScope, labelRepositoryPassword, sealed)
	return r, password, err
}
