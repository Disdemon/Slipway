package state

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// ControlPlaneBackup is whether the control plane is backed up, and how
// its last backup went.
type ControlPlaneBackup struct {
	// RecoveryPublic is the recovery key's public half, which backups are
	// encrypted to.
	RecoveryPublic []byte    `json:"-"`
	KeyID          string    `json:"key_id"`
	KeySetAt       time.Time `json:"key_set_at"`
	KeySetBy       string    `json:"key_set_by,omitempty"`
	// LastRun is the last backup tried; nil before the first.
	LastRun       *ControlPlaneBackupRun `json:"last_run,omitempty"`
	LastSuccessAt *time.Time             `json:"last_success_at,omitempty"`
}

// ControlPlaneBackupRun is one backup of the control plane.
type ControlPlaneBackupRun struct {
	// Trigger is nightly, manual, upgrade or new repository.
	Trigger    string    `json:"trigger"`
	StartedAt  time.Time `json:"started_at"`
	FinishedAt time.Time `json:"finished_at"`
	OK         bool      `json:"ok"`
	// Name is the backup's name in the bucket.
	Name  string `json:"name,omitempty"`
	Size  int64  `json:"size,omitempty"`
	Error string `json:"error,omitempty"`
}

// ControlPlaneBackup implements Store.
func (s *PostgresStore) ControlPlaneBackup(ctx context.Context) (ControlPlaneBackup, error) {
	var b ControlPlaneBackup
	var run ControlPlaneBackupRun
	var started, finished *time.Time
	err := s.pool.QueryRow(ctx, `SELECT recovery_public, key_id, key_set_at, key_set_by, last_trigger, last_started_at,
		last_finished_at, last_ok, last_name, last_size, last_error, last_success_at FROM control_plane_backup`).
		Scan(&b.RecoveryPublic, &b.KeyID, &b.KeySetAt, &b.KeySetBy, &run.Trigger, &started, &finished, &run.OK,
			&run.Name, &run.Size, &run.Error, &b.LastSuccessAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return b, kindError(ErrNotFound, errors.New("control-plane backups are off"))
	}
	if err != nil {
		return b, err
	}
	if started != nil {
		run.StartedAt = *started
		if finished != nil {
			run.FinishedAt = *finished
		}
		b.LastRun = &run
	}
	return b, nil
}

// SetRecoveryKey implements Store. A new key keeps the record of the
// backups made for the old one.
func (s *PostgresStore) SetRecoveryKey(ctx context.Context, public []byte, id, by string, now time.Time) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO control_plane_backup (recovery_public, key_id, key_set_at, key_set_by)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (singleton) DO UPDATE SET recovery_public = $1, key_id = $2, key_set_at = $3, key_set_by = $4`,
		public, id, now, by)
	return err
}

// DeleteControlPlaneBackup implements Store: backups stop. Those already
// made stay in the bucket.
func (s *PostgresStore) DeleteControlPlaneBackup(ctx context.Context) error {
	_, err := s.pool.Exec(ctx, "DELETE FROM control_plane_backup")
	return err
}

// RecordControlPlaneBackup implements Store.
func (s *PostgresStore) RecordControlPlaneBackup(ctx context.Context, r ControlPlaneBackupRun) error {
	_, err := s.pool.Exec(ctx, `UPDATE control_plane_backup SET last_trigger = $1, last_started_at = $2,
		last_finished_at = $3, last_ok = $4, last_name = $5, last_size = $6, last_error = $7,
		last_success_at = CASE WHEN $4 THEN $3 ELSE last_success_at END`,
		r.Trigger, r.StartedAt, r.FinishedAt, r.OK, r.Name, r.Size, r.Error)
	return err
}
