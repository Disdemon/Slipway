package state

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// BackupStorage is the S3-compatible bucket database backups go to. See
// docs/adr/0012-databases.md. The secret key never leaves slipd.
type BackupStorage struct {
	// Endpoint is the bucket's service, such as https://s3.us-east-1.amazonaws.com.
	Endpoint string `json:"endpoint"`
	Region   string `json:"region"`
	Bucket   string `json:"bucket"`
	// Prefix goes before every object's key, such as slipway/.
	Prefix string `json:"prefix,omitempty"`
	// PathStyle puts the bucket in the path rather than the host name, as
	// MinIO and some others need.
	PathStyle bool      `json:"path_style,omitempty"`
	AccessKey string    `json:"access_key"`
	SecretKey string    `json:"-"`
	UpdatedAt time.Time `json:"updated_at"`
}

// Normalized checks the storage settings.
func (b BackupStorage) Normalized() (BackupStorage, error) {
	b.Endpoint = strings.TrimRight(strings.TrimSpace(b.Endpoint), "/")
	b.Region = strings.TrimSpace(b.Region)
	b.Bucket = strings.TrimSpace(b.Bucket)
	b.Prefix = strings.Trim(strings.TrimSpace(b.Prefix), "/")
	if b.Prefix != "" {
		b.Prefix += "/"
	}
	b.AccessKey = strings.TrimSpace(b.AccessKey)
	b.SecretKey = strings.TrimSpace(b.SecretKey)
	u, err := url.Parse(b.Endpoint)
	switch {
	case err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || (u.Path != "" && u.Path != "/") || u.RawQuery != "":
		return b, errors.New("endpoint must be the storage's URL, such as https://s3.us-east-1.amazonaws.com")
	case b.Bucket == "" || len(b.Bucket) > 63 || strings.ContainsAny(b.Bucket, "/ "):
		return b, errors.New("bucket must be a bucket name")
	case b.AccessKey == "" || b.SecretKey == "":
		return b, errors.New("give an access key and a secret key")
	}
	if b.Region == "" {
		b.Region = "us-east-1"
	}
	return b, nil
}

// BackupKind is a backup or a restore.
type BackupKind string

// Backup kinds. See docs/adr/0042-restore-drills-and-pitr.md for drills,
// base backups and point-in-time restores.
const (
	KindBackup  BackupKind = "backup"
	KindRestore BackupKind = "restore"
	// KindDrill restores a backup into a throwaway database and checks it.
	KindDrill BackupKind = "drill"
	// KindBase is a Postgres database's files, where point-in-time
	// recovery starts.
	KindBase BackupKind = "base"
	// KindPITR fills a new database from another's base backup and
	// write-ahead log before it first starts.
	KindPITR BackupKind = "pitr"
)

// Backup triggers.
const (
	BackupManual   = "manual"
	BackupSchedule = "schedule"
)

// BackupStatus is how far a backup or restore has got.
type BackupStatus string

// Backup statuses.
const (
	BackupQueued    BackupStatus = "queued"
	BackupRunning   BackupStatus = "running"
	BackupSucceeded BackupStatus = "succeeded"
	BackupFailed    BackupStatus = "failed"
)

// Done reports whether the backup has finished.
func (s BackupStatus) Done() bool { return s == BackupSucceeded || s == BackupFailed }

// Backup is one backup or restore of a database, or of a service's
// volumes.
type Backup struct {
	ServiceID string       `json:"-"`
	Number    int          `json:"number"`
	Kind      BackupKind   `json:"kind"`
	Trigger   string       `json:"trigger"`
	Status    BackupStatus `json:"status"`
	Engine    string       `json:"engine"`
	// Key is the object's key in the bucket, under the storage's prefix.
	Key string `json:"key"`
	// RestoreOf is the backup a restore restores.
	RestoreOf int `json:"restore_of,omitempty"`
	// After is the backup a restore of volumes waits for: the one it makes
	// of what is there first.
	After int `json:"after,omitempty"`
	// Counts is what a database backup counted right after it was made, or
	// what a drill's copy held; nil when not counted.
	Counts *Counts `json:"counts,omitempty"`
	// Databases are the databases in a backup of a PostgreSQL, MySQL or
	// MariaDB server, or in the one a restore or drill restores. Empty for one
	// that has only the app's.
	Databases []string `json:"databases,omitempty"`
	// WALStart is the first write-ahead log segment a base backup needs.
	WALStart string `json:"-"`
	// TargetTime is the time a point-in-time restore recovers to; nil for
	// all of the log that was shipped.
	TargetTime *time.Time `json:"target_time,omitempty"`
	// SourceID is the database a point-in-time restore restores from.
	SourceID string `json:"-"`
	// Format is restic for a volume backup that is a snapshot in the
	// service's repository, and empty for a whole archive.
	Format   string `json:"format,omitempty"`
	Snapshot string `json:"snapshot,omitempty"`
	// Added is how many bytes a restic backup added to the repository.
	Added int64 `json:"added,omitempty"`
	// Forget are the snapshots a scheduled backup forgets.
	Forget     []string   `json:"-"`
	Size       int64      `json:"size,omitempty"`
	Message    string     `json:"message,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
}

// BackupJob is a backup or restore a node is to run.
type BackupJob struct {
	Workload string
	Number   int
	Kind     BackupKind
	Engine   string
	// Stop is set for a volume backup that stops the service meanwhile.
	Stop bool
	// RestoreOf is the backup a restore or drill restores; for a
	// point-in-time restore, the source's base backup.
	RestoreOf int
	// Expect is what the backup a drill restores counted, if it did.
	Expect *Counts
	// TargetTime is where a point-in-time restore stops.
	TargetTime *time.Time
	// Restic is set for a volume backup, or restore, that uses the
	// service's restic repository.
	Restic bool
}

// Counts is how much a database holds: its tables or collections, and their
// rows, documents or keys, each table counted to at most 1000001.
type Counts struct {
	Objects int64 `json:"objects"`
	Rows    int64 `json:"rows"`
}

// BackupRequest asks for a backup, or for a restore of one.
type BackupRequest struct {
	Kind    BackupKind
	Trigger string
	// RestoreOf is the backup to restore, for a restore; for a drill, 0
	// means the newest that succeeded; for a point-in-time restore, the
	// source's base backup.
	RestoreOf int
	// SourceID and TargetTime are a point-in-time restore's source and
	// where it stops.
	SourceID   string
	TargetTime *time.Time
}

// BackupOutcome is what recording a node's report of a backup did.
type BackupOutcome struct {
	Service Service
	Backup  Backup
	// Settled is true when the backup has just finished; Change then names
	// the node, which no longer has to run it.
	Settled bool
	Change  Change
}

const backupCols = `b.service_id, b.number, b.kind, b.trigger, b.status, b.engine, b.object_key,
	coalesce(b.restore_of, 0), coalesce(b.after_number, 0), b.size, b.message, b.created_at, b.finished_at,
	b.objects, b.rows, b.wal_start, b.target_time, coalesce(b.source_service_id, ''), b.format, b.snapshot, b.added, b.forget,
	b.databases`

func scanBackup(row pgx.Row) (Backup, error) {
	var b Backup
	var kind, status string
	var objects, rows *int64
	err := row.Scan(&b.ServiceID, &b.Number, &kind, &b.Trigger, &status, &b.Engine, &b.Key,
		&b.RestoreOf, &b.After, &b.Size, &b.Message, &b.CreatedAt, &b.FinishedAt,
		&objects, &rows, &b.WALStart, &b.TargetTime, &b.SourceID, &b.Format, &b.Snapshot, &b.Added, &b.Forget,
		&b.Databases)
	b.Kind, b.Status = BackupKind(kind), BackupStatus(status)
	if objects != nil && rows != nil {
		b.Counts = &Counts{Objects: *objects, Rows: *rows}
	}
	return b, err
}

// backupExt is the file name ending of an engine's backups, gzipped.
func backupExt(engine string) string {
	switch engine {
	case EnginePostgres:
		return ".dump.gz"
	case EngineMySQL, EngineMariaDB:
		return ".sql.gz"
	case EngineMongoDB:
		return ".archive.gz"
	case EngineVolumes:
		return ".tar.gz"
	}
	return ".rdb.gz"
}

// BackupStorage implements Store.
func (s *PostgresStore) BackupStorage(ctx context.Context) (BackupStorage, error) {
	var b BackupStorage
	err := s.pool.QueryRow(ctx,
		`SELECT endpoint, region, bucket, prefix, path_style, access_key, secret_key, updated_at FROM backup_storage`).
		Scan(&b.Endpoint, &b.Region, &b.Bucket, &b.Prefix, &b.PathStyle, &b.AccessKey, &b.SecretKey, &b.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return b, kindError(ErrNotFound, errors.New("no backup storage is set; set it in Settings or with slip backups storage"))
	}
	if err != nil {
		return b, err
	}
	b.SecretKey, err = s.keys.openString(settingsScope, labelS3SecretKey, b.SecretKey)
	return b, err
}

// SaveBackupStorage implements Store. An empty secret key keeps the one
// stored.
func (s *PostgresStore) SaveBackupStorage(ctx context.Context, b BackupStorage, now time.Time) (BackupStorage, error) {
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if strings.TrimSpace(b.SecretKey) == "" {
			err := tx.QueryRow(ctx, "SELECT secret_key FROM backup_storage").Scan(&b.SecretKey)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			if b.SecretKey, err = s.keys.openString(settingsScope, labelS3SecretKey, b.SecretKey); err != nil {
				return err
			}
		}
		var err error
		if b, err = b.Normalized(); err != nil {
			return kindError(ErrInvalid, err)
		}
		b.UpdatedAt = now
		sealed, err := s.keys.sealString(settingsScope, labelS3SecretKey, b.SecretKey)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx,
			`INSERT INTO backup_storage (endpoint, region, bucket, prefix, path_style, access_key, secret_key, updated_at)
			 VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
			 ON CONFLICT (singleton) DO UPDATE SET endpoint = EXCLUDED.endpoint, region = EXCLUDED.region,
			   bucket = EXCLUDED.bucket, prefix = EXCLUDED.prefix, path_style = EXCLUDED.path_style,
			   access_key = EXCLUDED.access_key, secret_key = EXCLUDED.secret_key, updated_at = EXCLUDED.updated_at`,
			b.Endpoint, b.Region, b.Bucket, b.Prefix, b.PathStyle, b.AccessKey, sealed, now)
		return err
	})
	return b, err
}

// DeleteBackupStorage implements Store.
func (s *PostgresStore) DeleteBackupStorage(ctx context.Context) error {
	_, err := s.pool.Exec(ctx, "DELETE FROM backup_storage")
	return err
}

// QueueBackup implements Store.
func (s *PostgresStore) QueueBackup(ctx context.Context, project, env, name string, req BackupRequest, now time.Time) (Backup, Change, error) {
	var b Backup
	var change Change
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var err error
		b, change, err = s.queueBackupTx(ctx, tx, project, env, name, req, now)
		return err
	})
	return b, change, err
}

func (s *PostgresStore) queueBackupTx(ctx context.Context, tx pgx.Tx, project, env, name string, req BackupRequest, now time.Time) (Backup, Change, error) {
	var b Backup
	var change Change
	svc, err := s.getService(ctx, tx, project, environmentName(env), name, true)
	if err != nil {
		return b, change, err
	}
	engine, err := backupEngine(svc)
	if err != nil {
		return b, change, kindError(ErrInvalid, err)
	}
	if err := steady(svc); err != nil {
		return b, change, err
	}
	if svc.NodeID == "" {
		return b, change, kindError(ErrInvalid, fmt.Errorf("%s is not running on a node yet", svc.Label()))
	}
	var storage bool
	if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM backup_storage)").Scan(&storage); err != nil {
		return b, change, err
	}
	if !storage {
		return b, change, kindError(ErrInvalid, errors.New("no backup storage is set; set it in Settings or with slip backups storage"))
	}
	var active int
	err = tx.QueryRow(ctx,
		"SELECT number FROM backups WHERE service_id = $1 AND status IN ('queued', 'running') ORDER BY number LIMIT 1",
		svc.ID).Scan(&active)
	if err == nil {
		return b, change, kindError(ErrConflict, fmt.Errorf("%s is already running #%d; wait for it to finish", svc.Label(), active))
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return b, change, err
	}
	b = Backup{ServiceID: svc.ID, Kind: req.Kind, Trigger: req.Trigger, Status: BackupQueued,
		Engine: engine, CreatedAt: now}
	if b.Trigger == "" {
		b.Trigger = BackupManual
	}
	if err := tx.QueryRow(ctx, "SELECT coalesce(max(number), 0) + 1 FROM backups WHERE service_id = $1", svc.ID).
		Scan(&b.Number); err != nil {
		return b, change, err
	}
	key := func(number int) string {
		return fmt.Sprintf("%s/%s/%s/%s-%d%s", svc.Project, environmentName(svc.Environment), svc.Name,
			now.UTC().Format("20060102T150405Z"), number, backupExt(b.Engine))
	}
	// Volumes are backed up with restic where the node's agent can, and as
	// a whole archive where it cannot.
	restic, err := nodeRestic(ctx, tx, svc.NodeID)
	if err != nil {
		return b, change, err
	}
	// store says where a new backup goes.
	store := func(b *Backup) (err error) {
		if b.Engine != EngineVolumes || !restic {
			b.Key = key(b.Number)
			return nil
		}
		b.Format = FormatRestic
		b.Key, err = s.ensureRepository(ctx, tx, svc, now)
		return err
	}
	switch req.Kind {
	case KindBackup:
		if err := store(&b); err != nil {
			return b, change, err
		}
		if _, keep, ok := backupSchedule(svc); ok && keep > 0 && b.Format == FormatRestic && b.Trigger == BackupSchedule {
			if b.Forget, err = forgettable(ctx, tx, svc.ID, keep); err != nil {
				return b, change, err
			}
		}
	case KindDrill:
		if b.Engine == EngineVolumes {
			return b, change, kindError(ErrInvalid, errors.New("drills restore databases; volume backups are not drilled"))
		}
		q := "SELECT " + backupCols + " FROM backups b WHERE b.service_id = $1 AND b.kind = 'backup' AND b.status = 'succeeded'"
		args := []any{svc.ID}
		if req.RestoreOf > 0 {
			q += " AND b.number = $2"
			args = append(args, req.RestoreOf)
		}
		from, err := scanBackup(tx.QueryRow(ctx, q+" ORDER BY b.number DESC LIMIT 1", args...))
		if errors.Is(err, pgx.ErrNoRows) {
			if req.RestoreOf > 0 {
				return b, change, kindError(ErrInvalid, fmt.Errorf("%s has no finished backup #%d", svc.Label(), req.RestoreOf))
			}
			return b, change, kindError(ErrInvalid, fmt.Errorf("%s has no finished backup to drill yet", svc.Label()))
		}
		if err != nil {
			return b, change, err
		}
		b.Key, b.RestoreOf, b.Databases = from.Key, from.Number, from.Databases
	case KindBase:
		if svc.Database == nil || svc.Database.Engine != EnginePostgres || svc.PITR == nil {
			return b, change, kindError(ErrInvalid, fmt.Errorf("%s does not have point-in-time recovery on", svc.Label()))
		}
		b.Key = fmt.Sprintf("%s/%s/%s/base/%s-%d.tar.gz", svc.Project, environmentName(svc.Environment), svc.Name,
			now.UTC().Format("20060102T150405Z"), b.Number)
	case KindPITR:
		base, err := scanBackup(tx.QueryRow(ctx, "SELECT "+backupCols+" FROM backups b WHERE b.service_id = $1 AND b.number = $2",
			req.SourceID, req.RestoreOf))
		if errors.Is(err, pgx.ErrNoRows) {
			return b, change, kindError(ErrNotFound, fmt.Errorf("base backup #%d is gone", req.RestoreOf))
		}
		if err != nil {
			return b, change, err
		}
		if base.Kind != KindBase || base.Status != BackupSucceeded {
			return b, change, kindError(ErrInvalid, fmt.Errorf("#%d is not a finished base backup", base.Number))
		}
		b.Key, b.RestoreOf, b.SourceID, b.TargetTime = base.Key, base.Number, req.SourceID, req.TargetTime
	case KindRestore:
		from, err := scanBackup(tx.QueryRow(ctx, "SELECT "+backupCols+" FROM backups b WHERE b.service_id = $1 AND b.number = $2",
			svc.ID, req.RestoreOf))
		if errors.Is(err, pgx.ErrNoRows) {
			return b, change, kindError(ErrNotFound, fmt.Errorf("%s has no backup #%d", svc.Label(), req.RestoreOf))
		}
		if err != nil {
			return b, change, err
		}
		switch {
		case from.Kind != KindBackup || from.Status != BackupSucceeded:
			return b, change, kindError(ErrInvalid, fmt.Errorf("#%d is not a finished backup", from.Number))
		case from.Engine != b.Engine:
			return b, change, kindError(ErrInvalid, fmt.Errorf("#%d is a %s backup", from.Number, from.Engine))
		}
		if from.Format == FormatRestic && !restic {
			return b, change, kindError(ErrInvalid, fmt.Errorf("the agent on %s's server is too old to restore backup #%d; upgrade it first", svc.Label(), from.Number))
		}
		b.Key, b.RestoreOf, b.Format, b.Snapshot, b.Databases = from.Key, from.Number, from.Format, from.Snapshot, from.Databases
		if b.Engine == EngineVolumes {
			// What is in the volumes now is backed up first, so a restore
			// can be undone; the restore waits for that backup.
			before := Backup{ServiceID: svc.ID, Number: b.Number, Kind: KindBackup, Trigger: BackupBeforeRestore,
				Status: BackupQueued, Engine: b.Engine, CreatedAt: now}
			if err := store(&before); err != nil {
				return b, change, err
			}
			if err := insertBackup(ctx, tx, before); err != nil {
				return b, change, err
			}
			b.Number++
			b.After = before.Number
		}
	default:
		return b, change, kindError(ErrInvalid, fmt.Errorf("unknown kind %q", req.Kind))
	}
	if err := insertBackup(ctx, tx, b); err != nil {
		return b, change, err
	}
	change.Nodes = []string{svc.NodeID}
	return b, change, bumpNodes(ctx, tx, change.Nodes)
}

func insertBackup(ctx context.Context, tx pgx.Tx, b Backup) error {
	_, err := tx.Exec(ctx,
		`INSERT INTO backups (service_id, number, kind, trigger, status, engine, object_key, restore_of, after_number, created_at,
		                      target_time, source_service_id, format, snapshot, forget, databases)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, nullif($8, 0), nullif($9, 0), $10, $11, nullif($12, ''), $13, $14, coalesce($15::text[], '{}'), coalesce($16::text[], '{}'))`,
		b.ServiceID, b.Number, b.Kind, b.Trigger, b.Status, b.Engine, b.Key, b.RestoreOf, b.After, b.CreatedAt,
		b.TargetTime, b.SourceID, b.Format, b.Snapshot, b.Forget, b.Databases)
	return err
}

// ListBackups implements Store. Newest first.
func (s *PostgresStore) ListBackups(ctx context.Context, project, env, name string) ([]Backup, error) {
	svc, err := s.getService(ctx, s.pool, project, environmentName(env), name, false)
	if err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, "SELECT "+backupCols+" FROM backups b WHERE b.service_id = $1 ORDER BY b.number DESC LIMIT 200", svc.ID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Backup, error) { return scanBackup(row) })
}

// GetBackup implements Store.
func (s *PostgresStore) GetBackup(ctx context.Context, project, env, name string, number int) (Backup, error) {
	svc, err := s.getService(ctx, s.pool, project, environmentName(env), name, false)
	if err != nil {
		return Backup{}, err
	}
	b, err := scanBackup(s.pool.QueryRow(ctx, "SELECT "+backupCols+" FROM backups b WHERE b.service_id = $1 AND b.number = $2", svc.ID, number))
	if errors.Is(err, pgx.ErrNoRows) {
		return b, kindError(ErrNotFound, fmt.Errorf("%s has no backup #%d", svc.Label(), number))
	}
	return b, err
}

// ActiveBackups implements Store. A restore that waits for a backup is
// left out until that backup has succeeded.
func (s *PostgresStore) ActiveBackups(ctx context.Context, nodeID string) ([]BackupJob, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT s.workload, b.number, b.kind, b.engine, coalesce((s.volume_backup->>'stop')::boolean, coalesce(s.database->>'engine' = '`+EngineGarage+`', false)),
		   coalesce(b.restore_of, 0), r.objects, r.rows, b.target_time, b.format = 'restic'
		 FROM backups b JOIN services s ON s.id = b.service_id
		 LEFT JOIN backups r ON b.kind = 'drill' AND r.service_id = b.service_id AND r.number = b.restore_of
		 WHERE s.node_id = $1 AND b.status IN ('queued', 'running')
		   AND (b.after_number IS NULL OR EXISTS (SELECT 1 FROM backups a
		        WHERE a.service_id = b.service_id AND a.number = b.after_number AND a.status = 'succeeded'))
		 ORDER BY b.status <> 'running', b.created_at, b.service_id, b.number LIMIT $2`, nodeID, MaxJobsSent)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (BackupJob, error) {
		var j BackupJob
		var kind string
		var objects, rows *int64
		err := row.Scan(&j.Workload, &j.Number, &kind, &j.Engine, &j.Stop, &j.RestoreOf, &objects, &rows, &j.TargetTime, &j.Restic)
		j.Kind = BackupKind(kind)
		if objects != nil && rows != nil {
			j.Expect = &Counts{Objects: *objects, Rows: *rows}
		}
		return j, err
	})
}

// BackupFor implements Store: an active backup or restore the node runs.
func (s *PostgresStore) BackupFor(ctx context.Context, nodeID, workloadName string, number int) (Backup, error) {
	b, err := scanBackup(s.pool.QueryRow(ctx,
		"SELECT "+backupCols+` FROM backups b JOIN services s ON s.id = b.service_id
		 WHERE `+workloadMatch+` AND b.number = $3 AND b.status IN ('queued', 'running')`, nodeID, workloadName, number))
	if errors.Is(err, pgx.ErrNoRows) {
		return b, ErrNotFound
	}
	return b, err
}

// BackupUpdate is what a node reports about a backup.
type BackupUpdate struct {
	Status  BackupStatus
	Message string
	Size    int64
	// Counts is what a backup counted, or a drill's copy held.
	Counts *Counts
	// Databases are those a backup holds.
	Databases []string
	// WALStart is the first log segment a base backup needs.
	WALStart string
	// Snapshot and Added are a restic backup's; Forgotten are the snapshots
	// it was to forget that are gone, and Checked says it found the
	// repository sound.
	Snapshot  string
	Added     int64
	Forgotten []string
	Checked   bool
}

// UpdateBackup implements Store. A finished backup is not changed again.
func (s *PostgresStore) UpdateBackup(ctx context.Context, nodeID, workloadName string, number int, upd BackupUpdate, now time.Time) (BackupOutcome, error) {
	var out BackupOutcome
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var serviceID string
		err := tx.QueryRow(ctx, "SELECT s.id FROM services s WHERE "+workloadMatch, nodeID, workloadName).Scan(&serviceID)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		b, err := scanBackup(tx.QueryRow(ctx, "SELECT "+backupCols+" FROM backups b WHERE b.service_id = $1 AND b.number = $2 FOR UPDATE",
			serviceID, number))
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil || b.Status.Done() {
			out.Backup = b
			return err
		}
		b.Status, b.Message = upd.Status, upd.Message
		if upd.Size > 0 {
			b.Size = upd.Size
		}
		if upd.Counts != nil {
			b.Counts = upd.Counts
		}
		if upd.WALStart != "" {
			b.WALStart = upd.WALStart
		}
		if b.Kind == KindBackup && len(upd.Databases) > 0 {
			b.Databases = upd.Databases
		}
		if b.Format == FormatRestic && b.Kind == KindBackup {
			b.Snapshot, b.Added = upd.Snapshot, upd.Added
		}
		if b.Status.Done() {
			b.FinishedAt = &now
			out.Settled = true
			out.Change.Nodes = []string{nodeID}
		}
		var objects, rows *int64
		if b.Counts != nil {
			objects, rows = &b.Counts.Objects, &b.Counts.Rows
		}
		if _, err := tx.Exec(ctx,
			`UPDATE backups SET status = $3, message = $4, size = $5, finished_at = $6, objects = $7, rows = $8, wal_start = $9,
			   snapshot = $10, added = $11, databases = coalesce($12::text[], '{}'),
			   started_at = coalesce(started_at, $13) WHERE service_id = $1 AND number = $2`,
			serviceID, number, b.Status, b.Message, b.Size, b.FinishedAt, objects, rows, b.WALStart, b.Snapshot, b.Added,
			b.Databases, now); err != nil {
			return err
		}
		// A record goes once its snapshot is gone, and only then. Only the
		// snapshots this backup was given to forget count.
		var gone []string
		for _, id := range upd.Forgotten {
			if slices.Contains(b.Forget, id) {
				gone = append(gone, id)
			}
		}
		if len(gone) > 0 && b.Status.Done() {
			if _, err := tx.Exec(ctx,
				`DELETE FROM backups WHERE service_id = $1 AND (snapshot = ANY($2) AND kind IN ('backup', 'restore'))`,
				serviceID, gone); err != nil {
				return err
			}
		}
		if upd.Checked {
			if _, err := tx.Exec(ctx, "UPDATE backup_repositories SET checked_at = $2 WHERE service_id = $1", serviceID, now); err != nil {
				return err
			}
		}
		if b.Kind == KindPITR && b.Status == BackupSucceeded {
			// The new database's data is in place: it starts now.
			if _, err := tx.Exec(ctx,
				`UPDATE services SET restored_from = jsonb_set(restored_from, '{ready}', 'true'), updated_at = $2 WHERE id = $1`,
				serviceID, now); err != nil {
				return err
			}
		}
		if b.Status == BackupFailed {
			// A restore waiting for this backup does not run.
			if _, err := tx.Exec(ctx,
				`UPDATE backups SET status = 'failed', finished_at = $3,
				   message = 'the backup of what was there first, #' || $2::text || ', failed, so nothing was restored'
				 WHERE service_id = $1 AND after_number = $2 AND status = 'queued'`,
				serviceID, number, now); err != nil {
				return err
			}
		}
		out.Backup = b
		if out.Service, err = s.scanService(tx.QueryRow(ctx, serviceSelect+" WHERE s.id = $1", serviceID)); err != nil {
			return err
		}
		return bumpNodes(ctx, tx, out.Change.Nodes)
	})
	return out, err
}

// A scheduled backup that failed is tried again BackupRetry later, up to
// backupRetries times, and then waits for its next turn.
const (
	BackupRetry   = 30 * time.Minute
	backupRetries = 3
)

// DueBackups implements Store: the databases and services with volumes
// whose schedule says a backup is due, or whose last scheduled one failed a
// while ago, which are running on a node and not backing up already.
func (s *PostgresStore) DueBackups(ctx context.Context, now time.Time) ([]Service, error) {
	rows, err := s.pool.Query(ctx,
		serviceSelect+` WHERE (s.database->>'backup' IS NOT NULL OR s.volume_backup->>'schedule' IS NOT NULL) AND s.node_id IS NOT NULL
		   AND NOT EXISTS (SELECT 1 FROM backups b WHERE b.service_id = s.id AND b.status IN ('queued', 'running'))
		   AND `+notMoving+`
		 ORDER BY s.id`)
	if err != nil {
		return nil, err
	}
	services, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Service, error) { return s.scanService(row) })
	if err != nil {
		return nil, err
	}
	var due []Service
	for _, svc := range services {
		every, _, ok := backupSchedule(svc)
		if !ok {
			continue
		}
		// The newest scheduled one, and how many failed since one worked.
		var last, finished *time.Time
		var failed int
		if err := s.pool.QueryRow(ctx,
			`WITH b AS (SELECT * FROM backups WHERE service_id = $1 AND kind = 'backup' AND trigger = 'schedule')
			 SELECT max(created_at), max(finished_at), (SELECT count(*) FROM b f WHERE f.status = 'failed'
			   AND f.number > coalesce((SELECT max(number) FROM b g WHERE g.status = 'succeeded'), 0)) FROM b`,
			svc.ID).Scan(&last, &finished, &failed); err != nil {
			return nil, err
		}
		retry := failed%(backupRetries+1) != 0 && finished != nil && !finished.Add(BackupRetry).After(now)
		if last == nil || !last.Add(every).After(now) || retry {
			due = append(due, svc)
		}
	}
	return due, nil
}

// ExpiredBackups implements Store: a database's scheduled backups beyond the
// newest keep that succeeded, and those that failed beyond as many.
func (s *PostgresStore) ExpiredBackups(ctx context.Context, serviceID string, keep int) ([]Backup, error) {
	rows, err := s.pool.Query(ctx,
		"SELECT "+backupCols+` FROM (SELECT *, row_number() OVER (PARTITION BY status ORDER BY number DESC) AS n
		   FROM backups WHERE service_id = $1 AND kind = 'backup' AND trigger = 'schedule' AND status IN ('succeeded', 'failed')) b
		 WHERE b.n > $2 ORDER BY b.number`, serviceID, keep)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Backup, error) { return scanBackup(row) })
}

// DeleteBackupRecord implements Store; the object is the caller's to delete.
// Restores of the backup are removed with it.
func (s *PostgresStore) DeleteBackupRecord(ctx context.Context, serviceID string, number int) error {
	_, err := s.pool.Exec(ctx,
		"DELETE FROM backups WHERE service_id = $1 AND (number = $2 OR (kind = 'restore' AND restore_of = $2))", serviceID, number)
	return err
}

// FailStaleBackups implements Store: backups running since before a time,
// whose node never finished them, fail. So do those that waited since before
// then while their node began nothing else: it does one at a time.
func (s *PostgresStore) FailStaleBackups(ctx context.Context, before, now time.Time) (Change, error) {
	var change Change
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx,
			`UPDATE backups b SET status = 'failed', finished_at = $2,
			   message = 'its node did not finish it in time'
			 FROM services s WHERE s.id = b.service_id AND b.status IN ('queued', 'running')
			   AND CASE WHEN b.status = 'running' THEN coalesce(b.started_at, b.created_at)
			     ELSE greatest(b.created_at, (SELECT max(o.started_at) FROM backups o JOIN services t ON t.id = o.service_id
			       WHERE t.node_id = s.node_id)) END < $1
			 RETURNING coalesce(s.node_id, '')`, before, now)
		if err != nil {
			return err
		}
		nodes, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		for _, n := range nodes {
			if n != "" {
				change.Nodes = append(change.Nodes, n)
			}
		}
		return bumpNodes(ctx, tx, change.Nodes)
	})
	return change, err
}
