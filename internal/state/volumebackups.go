package state

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Volume backups: a copy of the files in a service's volumes, kept in the
// same bucket and the same list as a database's backups. See
// docs/adr/0037-volume-backups.md.

// EngineVolumes is the engine of a volume backup.
const EngineVolumes = "volumes"

// BackupBeforeRestore is the trigger of the backup a volume restore makes
// of what is there first.
const BackupBeforeRestore = "before-restore"

// VolumeBackup is how a service's volumes are backed up.
type VolumeBackup struct {
	// Schedule is hourly, daily, weekly, or empty for only when asked.
	Schedule string `json:"schedule,omitempty"`
	// Keep is how many scheduled backups are kept; 0 means DefaultKeep.
	Keep int `json:"keep,omitempty"`
	// Stop stops the service while its volumes are copied, for files that
	// must not change mid-copy, such as SQLite databases.
	Stop bool `json:"stop,omitempty"`
}

// Normalized checks the settings and fills in the default keep.
func (v VolumeBackup) Normalized() (VolumeBackup, error) {
	v.Schedule = strings.ToLower(strings.TrimSpace(v.Schedule))
	if _, ok := BackupEvery[v.Schedule]; !ok && v.Schedule != "" {
		return v, fmt.Errorf("backup schedule %q is not hourly, daily or weekly", v.Schedule)
	}
	switch {
	case v.Keep < 0 || v.Keep > maxKeep:
		return v, fmt.Errorf("keep must be between 1 and %d backups", maxKeep)
	case v.Keep == 0 && v.Schedule != "":
		v.Keep = DefaultKeep
	case v.Schedule == "":
		v.Keep = 0
	}
	return v, nil
}

// backupEngine is what a service's backups are of: its database's engine,
// or its volumes.
func backupEngine(svc Service) (string, error) {
	switch {
	case svc.Database.KeepsFiles():
		return EngineVolumes, nil
	case svc.Database != nil:
		return svc.Database.Engine, nil
	case len(svc.Spec.Volumes) > 0:
		return EngineVolumes, nil
	}
	return "", fmt.Errorf("%s has no volumes to back up and is not a database", svc.Label())
}

// backupSchedule is how often a service is backed up and how many
// scheduled backups it keeps, if it has a schedule.
func backupSchedule(svc Service) (every time.Duration, keep int, ok bool) {
	switch {
	case svc.Database != nil:
		every, ok = BackupEvery[svc.Database.Backup]
		keep = svc.Database.Keep
	case svc.VolumeBackup != nil && len(svc.Spec.Volumes) > 0:
		every, ok = BackupEvery[svc.VolumeBackup.Schedule]
		keep = svc.VolumeBackup.Keep
	}
	return every, keep, ok
}

// BackupKeep is how many scheduled backups a service keeps; 0 for none.
func (svc Service) BackupKeep() int {
	_, keep, ok := backupSchedule(svc)
	if !ok {
		return 0
	}
	return keep
}

// SetVolumeBackup sets how a service's volumes are backed up.
func (s *PostgresStore) SetVolumeBackup(ctx context.Context, project, env, name string, v VolumeBackup, now time.Time) (Service, error) {
	var svc Service
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		cur, err := s.getService(ctx, tx, project, environmentName(env), name, true)
		if err != nil {
			return err
		}
		svc, err = s.setVolumeBackupTx(ctx, tx, cur, v, now)
		return err
	})
	return svc, err
}

func (s *PostgresStore) setVolumeBackupTx(ctx context.Context, tx pgx.Tx, cur Service, v VolumeBackup, now time.Time) (Service, error) {
	v, err := v.Normalized()
	switch {
	case err != nil:
		return Service{}, kindError(ErrInvalid, err)
	case cur.Database != nil:
		return Service{}, kindError(ErrInvalid, fmt.Errorf("%s is a database: its backups are set with its database settings", cur.Label()))
	case len(cur.Spec.Volumes) == 0:
		return Service{}, kindError(ErrInvalid, fmt.Errorf("%s has no volumes to back up", cur.Label()))
	case v.Schedule != "" && cur.Preview:
		return Service{}, kindError(ErrInvalid, errors.New("a preview's volumes are not backed up on a schedule"))
	}
	var raw []byte
	if v != (VolumeBackup{}) {
		if raw, err = json.Marshal(v); err != nil {
			return Service{}, err
		}
	}
	if _, err := tx.Exec(ctx, "UPDATE services SET volume_backup = $2, updated_at = $3 WHERE id = $1", cur.ID, raw, now); err != nil {
		return Service{}, err
	}
	return s.getService(ctx, tx, cur.Project, cur.Environment, cur.Name, false)
}

// BackupScheduleChange changes how a service is backed up; what is nil stays
// as it is.
type BackupScheduleChange struct {
	Schedule *string
	Keep     *int
	// Stop is for volumes only.
	Stop *bool
}

// ChangeBackupSchedule implements Store. It touches the schedule alone: no
// deploy, and its domains and server stay.
func (s *PostgresStore) ChangeBackupSchedule(ctx context.Context, project, env, name string, ch BackupScheduleChange, now time.Time) (Service, error) {
	var svc Service
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		cur, err := s.getService(ctx, tx, project, environmentName(env), name, true)
		if err != nil {
			return err
		}
		if cur.Database == nil {
			v := VolumeBackup{}
			if cur.VolumeBackup != nil {
				v = *cur.VolumeBackup
			}
			v.Schedule, v.Keep, v.Stop = given(ch.Schedule, v.Schedule), given(ch.Keep, v.Keep), given(ch.Stop, v.Stop)
			svc, err = s.setVolumeBackupTx(ctx, tx, cur, v, now)
			return err
		}
		d := *cur.Database
		d.Backup, d.Keep = given(ch.Schedule, d.Backup), given(ch.Keep, d.Keep)
		if d, err = d.Normalized(); err != nil {
			return kindError(ErrInvalid, err)
		}
		switch {
		case given(ch.Stop, false):
			return kindError(ErrInvalid, fmt.Errorf("%s is backed up while it runs; stop is for volumes", cur.Label()))
		case d.Backup != "" && cur.Preview:
			return kindError(ErrInvalid, errors.New("a preview's databases are not backed up on a schedule"))
		}
		raw, err := json.Marshal(d)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "UPDATE services SET database = $2, updated_at = $3 WHERE id = $1", cur.ID, raw, now); err != nil {
			return err
		}
		svc, err = s.getService(ctx, tx, project, environmentName(env), name, false)
		return err
	})
	return svc, err
}

// given is what a change gives, or what is there when it gives nothing.
func given[T any](v *T, have T) T {
	if v != nil {
		return *v
	}
	return have
}
