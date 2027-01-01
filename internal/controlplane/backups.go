package controlplane

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/s3"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/workload"
)

// EventBackup is published when a backup or restore changes.
const EventBackup = "backup"

// Backups: see docs/adr/0012-databases.md.
const (
	// BackupSweepInterval is how often due backups are queued.
	BackupSweepInterval = time.Minute
	// BackupURLExpiry is how long the URL a node uploads to or downloads
	// from works.
	BackupURLExpiry = time.Hour
	// partedAbove is the size from which a node uploads a backup in parts: a
	// lost connection then costs one part. A single upload stops at s3.MaxPut.
	partedAbove = 1 << 30
	// minPart is the size of a part. A larger backup than maxParts of them has
	// larger parts instead: storage takes ten thousand, but the node gets a URL
	// for each in one answer.
	minPart  = 64 << 20
	maxParts = 1000
	// DownloadURLExpiry is how long a download link from the dashboard
	// works.
	DownloadURLExpiry = 15 * time.Minute
	// BackupTimeout is how long a node has to finish a backup or restore.
	BackupTimeout = 6 * time.Hour
)

// BackupStorageView is the backup storage as the API shows it.
type BackupStorageView struct {
	Configured bool `json:"configured"`
	*state.BackupStorage
	SecretKeySet bool `json:"secret_key_set,omitempty"`
}

// BackupStorage returns where backups go, without the secret key.
func (cp *ControlPlane) BackupStorage(ctx context.Context) (BackupStorageView, error) {
	b, err := cp.store.BackupStorage(ctx)
	if errors.Is(err, state.ErrNotFound) {
		return BackupStorageView{}, nil
	}
	if err != nil {
		return BackupStorageView{}, err
	}
	return BackupStorageView{Configured: true, BackupStorage: &b, SecretKeySet: b.SecretKey != ""}, nil
}

// SetBackupStorage checks that dokd can write to the bucket, then saves
// it. An empty secret key keeps the stored one.
func (cp *ControlPlane) SetBackupStorage(ctx context.Context, b state.BackupStorage) (BackupStorageView, error) {
	if b.SecretKey == "" {
		if have, err := cp.store.BackupStorage(ctx); err == nil {
			b.SecretKey = have.SecretKey
		}
	}
	b, err := b.Normalized()
	if err != nil {
		return BackupStorageView{}, &invalidArgError{err}
	}
	checkCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if err := cp.bucket(b).Check(checkCtx, b.Prefix+".dokforge-check"); err != nil {
		return BackupStorageView{}, &invalidArgError{fmt.Errorf("could not write to the bucket: %w", err)}
	}
	if _, err := cp.store.SaveBackupStorage(ctx, b, cp.now()); err != nil {
		return BackupStorageView{}, storeErr(err)
	}
	cp.events.Publish(Event{Kind: EventSettings})
	cp.log.Info("backup storage set", "endpoint", b.Endpoint, "bucket", b.Bucket)
	return cp.BackupStorage(ctx)
}

// DeleteBackupStorage forgets where backups go. The backups stay in the
// bucket.
func (cp *ControlPlane) DeleteBackupStorage(ctx context.Context) error {
	if err := cp.store.DeleteBackupStorage(ctx); err != nil {
		return err
	}
	cp.events.Publish(Event{Kind: EventSettings})
	return nil
}

func (cp *ControlPlane) bucket(b state.BackupStorage) *s3.Client {
	return &s3.Client{Endpoint: b.Endpoint, Region: b.Region, Bucket: b.Bucket, PathStyle: b.PathStyle,
		AccessKey: b.AccessKey, SecretKey: b.SecretKey, HTTP: cp.s3HTTP, Now: cp.now}
}

// presign returns a URL for an object of a backup.
func (cp *ControlPlane) presign(ctx context.Context, method, key string, expires time.Duration) (string, error) {
	b, err := cp.store.BackupStorage(ctx)
	if err != nil {
		return "", err
	}
	return cp.bucket(b).Presign(method, b.Prefix+key, expires)
}

// ListBackups returns a database's backups and restores, newest first.
func (cp *ControlPlane) ListBackups(ctx context.Context, project, env, name string) ([]state.Backup, error) {
	return cp.store.ListBackups(ctx, project, env, name)
}

// BackupNow queues a backup of a database.
func (cp *ControlPlane) BackupNow(ctx context.Context, project, env, name string) (state.Backup, error) {
	return cp.queueBackup(ctx, project, env, name, state.BackupRequest{Kind: state.KindBackup, Trigger: state.BackupManual})
}

// Restore queues a restore of one of a database's backups into it.
func (cp *ControlPlane) Restore(ctx context.Context, project, env, name string, number int) (state.Backup, error) {
	return cp.queueBackup(ctx, project, env, name, state.BackupRequest{Kind: state.KindRestore, Trigger: state.BackupManual, RestoreOf: number})
}

func (cp *ControlPlane) queueBackup(ctx context.Context, project, env, name string, req state.BackupRequest) (state.Backup, error) {
	b, change, err := cp.store.QueueBackup(ctx, project, env, name, req, cp.now())
	if err != nil {
		return b, storeErr(err)
	}
	cp.notify(change)
	cp.emit(EventBackup, project, env, name)
	cp.log.Info(string(b.Kind)+" queued", "service", project+"/"+env+"/"+name, "number", b.Number,
		"trigger", b.Trigger, "restore_of", b.RestoreOf)
	return b, nil
}

// BackupDownloadURL returns a link to download a finished backup, which
// works for DownloadURLExpiry.
func (cp *ControlPlane) BackupDownloadURL(ctx context.Context, project, env, name string, number int) (string, error) {
	b, err := cp.store.GetBackup(ctx, project, env, name, number)
	if err != nil {
		return "", err
	}
	if b.Kind != state.KindBackup || b.Status != state.BackupSucceeded {
		return "", &invalidArgError{fmt.Errorf("#%d is not a finished backup", number)}
	}
	if b.Format == state.FormatRestic {
		return "", ErrBackupStreamed
	}
	return cp.presign(ctx, http.MethodGet, b.Key, DownloadURLExpiry)
}

// SweepBackups fails backups their node never finished and queues the
// scheduled backups that are due.
func (cp *ControlPlane) SweepBackups(ctx context.Context) error {
	now := cp.now()
	// Diagnoses that outlived their timeout were cut off by a restart.
	if n, err := cp.store.FailStaleDiagnoses(ctx, now.Add(-DiagnosisTimeout-time.Minute), now); err != nil {
		return err
	} else if n > 0 {
		cp.events.Publish(Event{Kind: EventDiagnosis})
	}
	// Plans no one approved expire; plans a restart cut off fail.
	if err := cp.store.ExpirePlans(ctx, now.Add(-PlanExpiry), now.Add(-PlanStale), now); err != nil {
		return err
	}
	change, err := cp.store.FailStaleBackups(ctx, now.Add(-BackupTimeout), now)
	if err != nil {
		return err
	}
	if len(change.Nodes) > 0 {
		cp.notify(change)
		cp.events.Publish(Event{Kind: EventBackup})
	}
	due, err := cp.store.DueBackups(ctx, now)
	if err != nil {
		return err
	}
	errs := []error{cp.sweepDrills(ctx, now)}
	for _, svc := range due {
		b, err := cp.queueBackup(ctx, svc.Project, svc.Environment, svc.Name,
			state.BackupRequest{Kind: state.KindBackup, Trigger: state.BackupSchedule})
		if err != nil && !errors.Is(err, state.ErrConflict) {
			errs = append(errs, fmt.Errorf("back up %s: %w", svc.Label(), err))
		}
		if err == nil {
			cp.auditSystem(ctx, "backup.scheduled", svc.Project, svc.Environment, svc.Name, map[string]any{"backup": b.Number})
		}
	}
	return errors.Join(errs...)
}

// expireBackups removes a service's scheduled backups beyond the number it
// keeps, from the bucket and then the records.
func (cp *ControlPlane) expireBackups(ctx context.Context, svc state.Service) error {
	keep := svc.BackupKeep()
	if keep <= 0 {
		return nil
	}
	old, err := cp.store.ExpiredBackups(ctx, svc.ID, keep)
	if err != nil || len(old) == 0 {
		return err
	}
	storage, err := cp.store.BackupStorage(ctx)
	if err != nil {
		return err
	}
	client := cp.bucket(storage)
	var errs []error
	removed := 0
	for _, b := range old {
		if b.Status == state.BackupSucceeded && b.Format == state.FormatRestic {
			// The node forgets its snapshot with a later backup, and its
			// record goes then.
			continue
		}
		if b.Status == state.BackupSucceeded {
			if err := client.Delete(ctx, storage.Prefix+b.Key); err != nil {
				errs = append(errs, fmt.Errorf("delete %s: %w", b.Key, err))
				continue
			}
		}
		if err := cp.store.DeleteBackupRecord(ctx, svc.ID, b.Number); err != nil {
			errs = append(errs, err)
			continue
		}
		removed++
	}
	cp.log.Info("old backups removed", "service", svc.Label(), "count", removed)
	return errors.Join(errs...)
}

func backupState(s agentv1.BackupState) (state.BackupStatus, bool) {
	switch s {
	case agentv1.BackupState_BACKUP_STATE_RUNNING:
		return state.BackupRunning, true
	case agentv1.BackupState_BACKUP_STATE_SUCCEEDED:
		return state.BackupSucceeded, true
	case agentv1.BackupState_BACKUP_STATE_FAILED:
		return state.BackupFailed, true
	}
	return "", false
}

// maxDatabases bounds how many databases a backup is said to hold.
const maxDatabases = 1000

func backupKey(b *agentv1.BackupStatus) string {
	return fmt.Sprintf("%s#%d", b.GetWorkload(), b.GetNumber())
}

// settleBackups records what a node reported about its backups, skipping
// statuses it already reported.
func (cp *ControlPlane) settleBackups(ctx context.Context, nodeID string, prev map[string]*agentv1.BackupStatus, req *agentv1.ReportStatusRequest) error {
	var errs []error
	for _, b := range req.GetBackups() {
		if p, ok := prev[backupKey(b)]; ok && proto.Equal(p, b) {
			continue
		}
		st, ok := backupState(b.GetState())
		if !ok {
			continue
		}
		upd := state.BackupUpdate{Status: st, Message: b.GetMessage(), Size: int64(b.GetSize()), WALStart: b.GetWalStart(),
			Snapshot: b.GetSnapshot(), Added: int64(b.GetAdded()), Forgotten: b.GetForgotten(), Checked: b.GetChecked()}
		for _, name := range b.GetDatabases() {
			if name = clean(name); name != "" && len(upd.Databases) < maxDatabases {
				upd.Databases = append(upd.Databases, name)
			}
		}
		if c := b.GetCounts(); c != nil && st == state.BackupSucceeded {
			upd.Counts = &state.Counts{Objects: int64(c.GetObjects()), Rows: int64(c.GetRows())}
		}
		if upd.WALStart != "" && !state.ValidSegment(upd.WALStart) {
			upd.WALStart = ""
		}
		out, err := cp.store.UpdateBackup(ctx, nodeID, b.GetWorkload(), int(b.GetNumber()), upd, cp.now())
		if errors.Is(err, state.ErrNotFound) {
			continue // the database is gone
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("record backup %s: %w", backupKey(b), err))
			continue
		}
		svc, backup := out.Service, out.Backup
		if svc.ID != "" {
			cp.emit(EventBackup, svc.Project, svc.Environment, svc.Name)
		}
		if !out.Settled {
			continue
		}
		cp.notify(out.Change)
		cp.restics.finished(jobID(backup.ServiceID, backup.Number))
		if backup.Status == state.BackupFailed {
			cp.log.Warn(string(backup.Kind)+" failed", "service", svc.Label(), "number", backup.Number, "reason", backup.Message)
			continue
		}
		cp.log.Info(string(backup.Kind)+" succeeded", "service", svc.Label(), "number", backup.Number, "size", backup.Size)
		if backup.Kind == state.KindBackup && backup.Format == state.FormatRestic {
			cp.keepPassword(ctx, backup.ServiceID)
		}
		if backup.Kind == state.KindPITR {
			cp.emit(EventService, svc.Project, svc.Environment, svc.Name)
		}
		if backup.Kind == state.KindBackup && backup.Trigger == state.BackupSchedule {
			cp.statusWG.Add(1)
			go cp.pass(func() {
				defer cp.statusWG.Done()
				ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
				defer cancel()
				if err := cp.expireBackups(ctx, svc); err != nil {
					cp.log.Warn("remove old backups", "service", svc.Label(), "err", err)
				}
			})
		}
	}
	return errors.Join(errs...)
}

func (s *agentService) GetBackupURL(ctx context.Context, req *agentv1.GetBackupURLRequest) (*agentv1.GetBackupURLResponse, error) {
	nodeID := nodeIDFrom(ctx)
	b, err := s.cp.store.BackupFor(ctx, nodeID, req.GetWorkload(), int(req.GetNumber()))
	if errors.Is(err, state.ErrNotFound) {
		return nil, status.Error(codes.NotFound, "this node has no such backup to run")
	}
	if err != nil {
		return nil, status.Error(codes.Internal, "look up backup")
	}
	if b.Format == state.FormatRestic {
		return nil, status.Error(codes.FailedPrecondition, "this backup needs a newer agent: upgrade the server")
	}
	// An older agent would load an archive of several PostgreSQL databases as
	// one, and count only the app's database in a drill.
	if len(b.Databases) > 1 && !req.GetEveryDatabase() && (b.Kind == state.KindDrill || b.Kind == state.KindRestore && b.Engine == state.EnginePostgres) {
		return nil, status.Error(codes.FailedPrecondition, "this backup holds several databases and needs a newer agent: upgrade the server")
	}
	if size := int64(req.GetSize()); b.Kind == state.KindBackup || b.Kind == state.KindBase {
		if size < 0 || size > maxParts*s3.MaxPut {
			return nil, status.Error(codes.InvalidArgument, "the backup is larger than storage takes")
		}
		if size > partedAbove {
			parts, err := s.cp.startParts(ctx, b.Key, size)
			switch {
			case err == nil:
				s.cp.log.Info("backup URLs sent", "node_id", nodeID, "workload", req.GetWorkload(), "number", req.GetNumber(), "kind", b.Kind,
					"size", size, "parts", len(parts.GetPartUrls()))
				return &agentv1.GetBackupURLResponse{Multipart: parts}, nil
			case errors.Is(err, state.ErrNotFound):
				return nil, status.Error(codes.FailedPrecondition, "no backup storage is set")
			case size > s3.MaxPut:
				s.cp.log.Warn("start an upload in parts", "workload", req.GetWorkload(), "number", req.GetNumber(), "err", err)
				return nil, status.Error(codes.FailedPrecondition, "the backup is too large for one upload, and the storage did not start one in parts: "+err.Error())
			}
			// It still fits in one.
			s.cp.log.Warn("start an upload in parts; sending it in one", "workload", req.GetWorkload(), "number", req.GetNumber(), "err", err)
		}
	}
	method := http.MethodPut
	if b.Kind == state.KindRestore || b.Kind == state.KindDrill || b.Kind == state.KindPITR {
		method = http.MethodGet
	}
	url, err := s.cp.presign(ctx, method, b.Key, BackupURLExpiry)
	if errors.Is(err, state.ErrNotFound) {
		return nil, status.Error(codes.FailedPrecondition, "no backup storage is set")
	}
	if err != nil {
		return nil, status.Error(codes.Internal, "sign the backup's URL")
	}
	resp := &agentv1.GetBackupURLResponse{Url: url}
	if b.Kind == state.KindPITR {
		if resp.Wal, err = s.cp.restoreWAL(ctx, b); err != nil {
			s.cp.log.Warn("list the log to restore", "workload", req.GetWorkload(), "err", err)
			return nil, status.Error(codes.FailedPrecondition, err.Error())
		}
	}
	s.cp.log.Info("backup URL sent", "node_id", nodeID, "workload", req.GetWorkload(), "number", req.GetNumber(), "kind", b.Kind,
		"segments", len(resp.Wal))
	return resp, nil
}

// partSize is how large the parts of an upload are: all the same, as R2 asks
// for, and few enough.
func partSize(size int64) int64 {
	const mib = 1 << 20
	least := (size + maxParts - 1) / maxParts
	return max(minPart, (least+mib-1)/mib*mib)
}

// startParts starts an upload of size bytes in parts, and signs the URLs for
// it. They work for as long as the backup may take.
func (cp *ControlPlane) startParts(ctx context.Context, key string, size int64) (*agentv1.MultipartUpload, error) {
	storage, err := cp.store.BackupStorage(ctx)
	if err != nil {
		return nil, err
	}
	client := cp.bucket(storage)
	key, part := storage.Prefix+key, partSize(size)
	cp.abortLeftUploads(ctx, client, key)
	id, err := client.StartUpload(ctx, key)
	if err != nil {
		return nil, err
	}
	out := &agentv1.MultipartUpload{PartSize: uint64(part)}
	for n := 1; int64(n-1)*part < size; n++ {
		u, err := client.PresignPart(key, id, n, BackupTimeout)
		if err != nil {
			return nil, err
		}
		out.PartUrls = append(out.PartUrls, u)
	}
	out.CompleteUrl, out.AbortUrl, err = client.PresignFinish(key, id, BackupTimeout)
	return out, err
}

// abortLeftUploads removes the parts of a service's uploads that nothing will
// finish, as when its server went away halfway: nobody sees them in the
// bucket, and they are paid for. It is no reason to keep a backup waiting.
func (cp *ControlPlane) abortLeftUploads(ctx context.Context, client *s3.Client, key string) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	left, err := client.Uploads(ctx, key[:strings.LastIndex(key, "/")+1])
	if err != nil {
		cp.log.Warn("look for unfinished uploads", "err", err)
		return
	}
	for _, u := range left {
		// One of this very backup is from a try that was cut off.
		if u.Key != key && cp.now().Sub(u.Started) < BackupTimeout {
			continue
		}
		if err := client.AbortUpload(ctx, u.Key, u.ID); err != nil {
			cp.log.Warn("remove an unfinished upload", "key", u.Key, "err", err)
			return
		}
		cp.log.Info("unfinished upload removed", "key", u.Key, "started", u.Started)
	}
}

// backupJobs are a node's backups and restores for its desired state. A
// volume backup lists the service's volumes, from the services on the node.
func backupJobs(jobs []state.BackupJob, services []state.Service) []*agentv1.Backup {
	byWorkload := map[string]state.Service{}
	for _, svc := range services {
		byWorkload[svc.WorkloadName()] = svc
	}
	out := make([]*agentv1.Backup, 0, len(jobs))
	for _, j := range jobs {
		b := &agentv1.Backup{Workload: j.Workload, Number: uint64(j.Number), Engine: j.Engine, Kind: backupKind(j.Kind)}
		drillJob(b, j, byWorkload[j.Workload])
		if j.Engine == state.EngineVolumes {
			b.Stop, b.Restic = j.Stop, j.Restic
			svc := byWorkload[j.Workload]
			w := svc.Workload()
			for i, v := range svc.Spec.Volumes {
				b.Volumes = append(b.Volumes, &agentv1.BackupVolume{Name: v.Name, Volume: workload.DockerVolumeName(w.Volumes[i].Name)})
			}
		}
		out = append(out, b)
	}
	return out
}

// ChangeBackupSchedule changes how often a service is backed up and how many
// backups it keeps, and nothing else of it.
func (cp *ControlPlane) ChangeBackupSchedule(ctx context.Context, project, env, name string, ch state.BackupScheduleChange) (ServiceView, error) {
	svc, err := cp.store.ChangeBackupSchedule(ctx, project, env, name, ch, cp.now())
	if err != nil {
		return ServiceView{}, storeErr(err)
	}
	cp.emit(EventService, project, env, name)
	cp.log.Info("backup schedule changed", "service", svc.Label(), "keep", svc.BackupKeep())
	return cp.view(svc, cp.reports.workloads(svc.NodeID)), nil
}

// SetVolumeBackup sets how a service's volumes are backed up.
func (cp *ControlPlane) SetVolumeBackup(ctx context.Context, project, env, name string, v state.VolumeBackup) (ServiceView, error) {
	svc, err := cp.store.SetVolumeBackup(ctx, project, env, name, v, cp.now())
	if err != nil {
		return ServiceView{}, storeErr(err)
	}
	cp.emit(EventService, project, env, name)
	cp.log.Info("volume backups set", "service", svc.Label(), "schedule", v.Schedule, "stop", v.Stop)
	return cp.view(svc, cp.reports.workloads(svc.NodeID)), nil
}
