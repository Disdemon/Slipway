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
	"google.golang.org/protobuf/types/known/timestamppb"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/workload"
)

// Restore drills and Postgres point-in-time recovery. See
// docs/adr/0042-restore-drills-and-pitr.md.

// Rules for drills and point-in-time recovery.
const (
	RuleDrillFailed = "drill_failed"
	RulePITRBehind  = "pitr_behind"
)

// PITRBehind is how long a segment may wait in a spool, or a node go
// without reporting on one, before the rule fires.
const PITRBehind = 15 * time.Minute

// maxRestoreWAL bounds the segments one point-in-time restore replays.
const maxRestoreWAL = 4000

// maxShip bounds the segments one ShipWAL call names.
const maxShip = 50

// DrillNow queues a drill of a database's backup: number, or the newest
// that succeeded for 0.
func (cp *ControlPlane) DrillNow(ctx context.Context, project, env, name string, number int) (state.Backup, error) {
	return cp.queueBackup(ctx, project, env, name, state.BackupRequest{Kind: state.KindDrill, Trigger: state.BackupManual, RestoreOf: number})
}

// SetDrill sets how a database's drills run.
func (cp *ControlPlane) SetDrill(ctx context.Context, project, env, name string, d state.DrillSettings) (ServiceView, error) {
	svc, err := cp.store.SetDrill(ctx, project, env, name, d, cp.now())
	if err != nil {
		return ServiceView{}, storeErr(err)
	}
	cp.emit(EventService, project, env, name)
	set := svc.DrillSettings()
	cp.log.Info("drills set", "service", svc.Label(), "schedule", set.Schedule, "at", set.At, "check", set.Check != "")
	return cp.view(svc, cp.reports.workloads(svc.NodeID)), nil
}

// SetPITR turns a Postgres database's point-in-time recovery on, with how
// many days it keeps, or off with nil. The database restarts.
func (cp *ControlPlane) SetPITR(ctx context.Context, project, env, name string, p *state.PITRSettings) (ServiceView, error) {
	svc, change, err := cp.store.SetPITR(ctx, project, env, name, p, cp.now())
	if err != nil {
		return ServiceView{}, storeErr(err)
	}
	cp.notify(change)
	cp.emit(EventService, project, env, name)
	cp.log.Info("point-in-time recovery set", "service", svc.Label(), "on", svc.PITR != nil, "keep_days", svc.PITRKeep())
	return cp.view(svc, cp.reports.workloads(svc.NodeID)), nil
}

// PITRView is how a database's point-in-time recovery stands, for the API.
type PITRView struct {
	On   bool `json:"on"`
	Keep int  `json:"keep"`
	state.PITRStatus
}

// PITR returns how a database's point-in-time recovery stands.
func (cp *ControlPlane) PITR(ctx context.Context, project, env, name string) (PITRView, error) {
	svc, err := cp.store.GetService(ctx, project, env, name)
	if err != nil {
		return PITRView{}, err
	}
	if svc.Database == nil || svc.Database.Engine != state.EnginePostgres {
		return PITRView{}, &invalidArgError{fmt.Errorf("%s is not a Postgres database", svc.Label())}
	}
	st, err := cp.store.GetPITRStatus(ctx, svc.ID)
	if err != nil {
		return PITRView{}, err
	}
	return PITRView{On: svc.PITR != nil, Keep: svc.PITRKeep(), PITRStatus: st}, nil
}

// PITRRestoreRequest asks for a new database restored to a time.
type PITRRestoreRequest struct {
	// Name is the new database's; empty picks <name>-<time>.
	Name string `json:"name,omitempty"`
	// Time is the time to restore to; nil for the newest the log has.
	Time *time.Time `json:"time,omitempty"`
}

// restoredName is the default name of a database restored to t.
func restoredName(source string, t time.Time) string {
	suffix := "-" + t.UTC().Format("0102-1504")
	if len(source)+len(suffix) > 32 {
		source = strings.TrimRight(source[:32-len(suffix)], "-")
	}
	return source + suffix
}

// RestoreToTime makes a new database beside a Postgres database, restored
// from its base backup and log to a time. It runs once its data is in place;
// SwitchDatabase then points the services that use the old one at it.
func (cp *ControlPlane) RestoreToTime(ctx context.Context, project, env, name string, req PITRRestoreRequest) (ServiceView, error) {
	src, err := cp.store.GetService(ctx, project, env, name)
	if err != nil {
		return ServiceView{}, err
	}
	if src.Database == nil || src.Database.Engine != state.EnginePostgres {
		return ServiceView{}, &invalidArgError{fmt.Errorf("%s is not a Postgres database; point-in-time recovery is for Postgres", src.Label())}
	}
	st, err := cp.store.GetPITRStatus(ctx, src.ID)
	if err != nil {
		return ServiceView{}, err
	}
	if st.From == nil || st.Until == nil {
		return ServiceView{}, &invalidArgError{fmt.Errorf("%s cannot be restored to a time yet: it needs a finished base backup and the log after it", src.Label())}
	}
	target := req.Time
	if target != nil {
		t := target.UTC().Truncate(time.Second)
		target = &t
		switch {
		case t.Before(*st.From):
			return ServiceView{}, &invalidArgError{fmt.Errorf("%s can be restored to %s at the earliest", src.Label(), st.From.UTC().Format(time.RFC3339))}
		case t.After(*st.Until):
			return ServiceView{}, &invalidArgError{fmt.Errorf("%s can be restored to %s at the latest; the log after that is not in the bucket yet", src.Label(), st.Until.UTC().Format(time.RFC3339))}
		}
		for _, g := range st.Gaps {
			if g.Until != nil && t.After(g.From) && t.Before(*g.Until) {
				return ServiceView{}, &invalidArgError{fmt.Errorf("%s cannot be restored to a time between %s and %s: part of its log from then is missing",
					src.Label(), g.From.UTC().Format(time.RFC3339), g.Until.UTC().Format(time.RFC3339))}
			}
		}
	}
	base, logEnd, err := cp.store.BaseFor(ctx, src.ID, target)
	if err != nil {
		return ServiceView{}, storeErr(err)
	}
	newName := req.Name
	if newName == "" {
		at := cp.now()
		if target != nil {
			at = *target
		}
		newName = restoredName(src.Name, at)
	}
	// With nothing written between the last segment it can replay and the
	// target, the target is the end of the log: recovery replays it all.
	jobTarget := target
	if target != nil && !target.Before(logEnd.Truncate(time.Second)) {
		jobTarget = nil
	}
	svc, job, change, err := cp.store.CreateRestoredDatabase(ctx, project, env, name,
		state.RestoreRequest{Name: newName, Target: jobTarget, Base: base.Number}, cp.now())
	if err != nil {
		return ServiceView{}, storeErr(err)
	}
	if target != nil && jobTarget == nil {
		// Show the time asked for, though recovery replays to the end.
		svc.RestoredFrom.Target = target
	}
	cp.notify(change)
	cp.emit(EventService, project, env, newName)
	cp.emit(EventBackup, project, env, newName)
	cp.log.Info("point-in-time restore queued", "source", src.Label(), "service", svc.Label(), "base", base.Number,
		"target", target, "job", job.Number)
	return cp.view(svc, cp.reports.workloads(svc.NodeID)), nil
}

// SwitchDatabase points the services that use a restored database's source
// at it, and deploys them. It returns their names.
func (cp *ControlPlane) SwitchDatabase(ctx context.Context, project, env, name string) ([]string, error) {
	svc, err := cp.store.GetService(ctx, project, env, name)
	if err != nil {
		return nil, err
	}
	if svc.RestoredFrom == nil {
		return nil, &invalidArgError{fmt.Errorf("%s was not made by a point-in-time restore", svc.Label())}
	}
	switched, change, err := cp.store.SwitchReferences(ctx, project, env, svc.RestoredFrom.Service, name, cp.now())
	if err != nil {
		return nil, storeErr(err)
	}
	cp.notify(change)
	cp.emit(EventService, project, env, name)
	for _, s := range switched {
		cp.emit(EventService, project, env, s)
	}
	cp.log.Info("services switched to a restored database", "service", svc.Label(), "from", svc.RestoredFrom.Service, "switched", switched)
	if switched == nil {
		switched = []string{}
	}
	return switched, nil
}

// sweepDrills queues the drills and base backups that are due.
func (cp *ControlPlane) sweepDrills(ctx context.Context, now time.Time) error {
	var errs []error
	drills, err := cp.store.DueDrills(ctx, now)
	if err != nil {
		return err
	}
	for _, svc := range drills {
		b, err := cp.queueBackup(ctx, svc.Project, svc.Environment, svc.Name,
			state.BackupRequest{Kind: state.KindDrill, Trigger: state.BackupSchedule})
		if err != nil && !errors.Is(err, state.ErrConflict) {
			errs = append(errs, fmt.Errorf("drill %s: %w", svc.Label(), err))
		}
		if err == nil {
			cp.auditSystem(ctx, "drill.scheduled", svc.Project, svc.Environment, svc.Name, map[string]any{"drill": b.Number, "backup": b.RestoreOf})
		}
	}
	bases, err := cp.store.DueBaseBackups(ctx, now)
	if err != nil {
		return errors.Join(append(errs, err)...)
	}
	for _, svc := range bases {
		_, err := cp.queueBackup(ctx, svc.Project, svc.Environment, svc.Name,
			state.BackupRequest{Kind: state.KindBase, Trigger: state.BackupSchedule})
		if err != nil && !errors.Is(err, state.ErrConflict) {
			errs = append(errs, fmt.Errorf("base backup of %s: %w", svc.Label(), err))
		}
	}
	return errors.Join(errs...)
}

// What one pass of prunePITR removes at most: each database's oldest segments,
// for so long in all. At one segment a minute a database makes 60 an hour.
var (
	pitrPruneSegments = 1000
	pitrPruneTime     = 10 * time.Minute
)

// prunePITR removes the base backups and log segments each database no
// longer needs, from the bucket and then the records, and old drills.
func (cp *ControlPlane) prunePITR(ctx context.Context) error {
	errs := []error{cp.store.PruneDrills(ctx)}
	services, err := cp.store.PITRLeftovers(ctx)
	if err != nil || len(services) == 0 {
		return errors.Join(append(errs, err)...)
	}
	storage, err := cp.store.BackupStorage(ctx)
	if errors.Is(err, state.ErrNotFound) {
		return errors.Join(errs...)
	}
	if err != nil {
		return errors.Join(append(errs, err)...)
	}
	client := cp.bucket(storage)
	limited, cancel := context.WithTimeout(ctx, pitrPruneTime)
	defer cancel()
	for _, svc := range services {
		if limited.Err() != nil {
			break // the next pass goes on
		}
		bases, segs, err := cp.store.ExpiredPITR(ctx, svc, cp.now())
		if err != nil {
			errs = append(errs, err)
			continue
		}
		// So that one database's backlog does not take all the time.
		segs = segs[:min(len(segs), pitrPruneSegments)]
		var gone []string
		for _, w := range segs {
			if err := client.Delete(limited, storage.Prefix+w.Key); err != nil {
				if limited.Err() != nil {
					break // out of time, which is no error
				}
				errs = append(errs, fmt.Errorf("delete %s: %w", w.Key, err))
				break
			}
			gone = append(gone, w.Name)
		}
		if len(gone) > 0 {
			if err := cp.store.DeleteWALSegments(ctx, svc.ID, gone); err != nil {
				errs = append(errs, err)
			}
		}
		for _, b := range bases {
			if b.Status == state.BackupSucceeded {
				if err := client.Delete(limited, storage.Prefix+b.Key); err != nil {
					if limited.Err() != nil {
						break
					}
					errs = append(errs, fmt.Errorf("delete %s: %w", b.Key, err))
					continue
				}
			}
			if err := cp.store.DeleteBackupRecord(ctx, svc.ID, b.Number); err != nil {
				errs = append(errs, err)
			}
		}
		if len(gone) > 0 || len(bases) > 0 {
			cp.log.Info("old point-in-time recovery data removed", "service", svc.Label(), "segments", len(gone), "base_backups", len(bases))
		}
	}
	return errors.Join(errs...)
}

// ShipWAL gives a node URLs to upload a database's log segments to, and
// records the ones it uploaded.
func (s *agentService) ShipWAL(ctx context.Context, req *agentv1.ShipWALRequest) (*agentv1.ShipWALResponse, error) {
	if len(req.GetWant()) > maxShip || len(req.GetShipped()) > maxShip {
		return nil, status.Errorf(codes.InvalidArgument, "name at most %d segments a call", maxShip)
	}
	nodeID := nodeIDFrom(ctx)
	svc, err := s.cp.store.PITRService(ctx, nodeID, req.GetWorkload())
	if errors.Is(err, state.ErrNotFound) {
		return nil, status.Error(codes.NotFound, "this node runs no such database with point-in-time recovery on")
	}
	if err != nil {
		return nil, status.Error(codes.Internal, "look up the database")
	}
	report := state.WALReport{Pending: int(req.GetPending()), Error: cleanMessage(req.GetError())}
	if t := req.GetOldestPending(); t != nil {
		at := t.AsTime()
		report.OldestPending = &at
	}
	for _, w := range req.GetShipped() {
		if !state.ValidSegment(w.GetName()) || w.GetArchivedAt() == nil {
			return nil, status.Errorf(codes.InvalidArgument, "%q is not a log segment", clean(w.GetName()))
		}
		report.Shipped = append(report.Shipped, state.WALSegment{Name: w.GetName(), Key: state.WALKey(svc, w.GetName()),
			Size: int64(w.GetSize()), ArchivedAt: w.GetArchivedAt().AsTime()})
	}
	resp := &agentv1.ShipWALResponse{}
	for _, name := range req.GetWant() {
		if !state.ValidSegment(name) {
			return nil, status.Errorf(codes.InvalidArgument, "%q is not a log segment", clean(name))
		}
		url, err := s.cp.presign(ctx, http.MethodPut, state.WALKey(svc, name), BackupURLExpiry)
		if errors.Is(err, state.ErrNotFound) {
			return nil, status.Error(codes.FailedPrecondition, "no backup storage is set")
		}
		if err != nil {
			return nil, status.Error(codes.Internal, "sign the segment's URL")
		}
		resp.Urls = append(resp.Urls, &agentv1.WALFile{Name: name, Url: url})
	}
	if err := s.cp.store.RecordWAL(ctx, svc.ID, report, s.cp.now()); err != nil {
		s.cp.log.Warn("record shipped log", "service", svc.Label(), "err", err)
		return nil, status.Error(codes.Unavailable, "could not record the shipped log; send it again")
	}
	if len(report.Shipped) > 0 {
		s.cp.emit(EventBackup, svc.Project, svc.Environment, svc.Name)
	}
	return resp, nil
}

// restoreWAL lists the segments a point-in-time restore replays, with URLs
// to download them.
func (cp *ControlPlane) restoreWAL(ctx context.Context, b state.Backup) ([]*agentv1.WALFile, error) {
	segs, err := cp.store.WALForRestore(ctx, b.SourceID, b.RestoreOf, b.TargetTime)
	if err != nil {
		return nil, err
	}
	if len(segs) > maxRestoreWAL {
		return nil, fmt.Errorf("the restore would replay %d log segments, more than %d; restore to a time closer to a base backup", len(segs), maxRestoreWAL)
	}
	out := make([]*agentv1.WALFile, 0, len(segs))
	for _, w := range segs {
		url, err := cp.presign(ctx, http.MethodGet, w.Key, BackupURLExpiry)
		if err != nil {
			return nil, err
		}
		out = append(out, &agentv1.WALFile{Name: w.Name, Url: url})
	}
	return out, nil
}

// drillJob fills in a drill's or point-in-time restore's part of a node's
// job from its service.
func drillJob(b *agentv1.Backup, j state.BackupJob, svc state.Service) {
	if svc.Database == nil {
		return
	}
	switch j.Kind {
	case state.KindDrill:
		b.Image = svc.Database.Image()
		b.Env = svc.DrillEnv()
		b.SecretEnv = svc.Database.Secrets()
		b.Check = svc.DrillSettings().Check
		if j.Expect != nil {
			b.Expect = &agentv1.BackupCounts{Objects: uint64(j.Expect.Objects), Rows: uint64(j.Expect.Rows)}
		}
	case state.KindPITR:
		b.Image = svc.Database.Image()
		b.DataDir = state.PITRDataDir(svc.Database.Version)
		b.MountPath = svc.Database.DataPath()
		if j.TargetTime != nil {
			b.TargetTime = timestamppb.New(*j.TargetTime)
		}
		w := svc.Workload()
		for _, v := range w.Volumes {
			if v.Path == b.MountPath {
				b.Volumes = append(b.Volumes, &agentv1.BackupVolume{Name: "data", Volume: workload.DockerVolumeName(v.Name)})
			}
		}
	}
}

// backupKind is a job's kind as nodes know it.
func backupKind(k state.BackupKind) agentv1.BackupKind {
	switch k {
	case state.KindRestore:
		return agentv1.BackupKind_BACKUP_KIND_RESTORE
	case state.KindDrill:
		return agentv1.BackupKind_BACKUP_KIND_DRILL
	case state.KindBase:
		return agentv1.BackupKind_BACKUP_KIND_BASE
	case state.KindPITR:
		return agentv1.BackupKind_BACKUP_KIND_PITR
	}
	return agentv1.BackupKind_BACKUP_KIND_BACKUP
}

// drillConditions adds the alerts for a database's drills and its
// point-in-time recovery.
func (cp *ControlPlane) drillConditions(ctx context.Context, svc state.Service, backups []state.Backup, behind time.Duration, add func(rule, msg string)) error {
	for _, b := range backups {
		if b.Kind != state.KindDrill || !b.Status.Done() {
			continue
		}
		if b.Status == state.BackupFailed {
			msg := fmt.Sprintf("Restore drill #%d of %s, of backup #%d, failed", b.Number, svc.Label(), b.RestoreOf)
			if b.Message != "" {
				msg += ": " + b.Message
			}
			add(RuleDrillFailed, msg+".")
		}
		break
	}
	if svc.PITR == nil {
		return nil
	}
	for _, b := range backups {
		if b.Kind != state.KindBase || !b.Status.Done() {
			continue
		}
		if b.Status == state.BackupFailed {
			msg := fmt.Sprintf("Base backup #%d of %s failed, so point-in-time recovery cannot start from it", b.Number, svc.Label())
			if b.Message != "" {
				msg += ": " + b.Message
			}
			add(RulePITRBehind, msg+".")
		}
		break
	}
	st, err := cp.store.GetPITRStatus(ctx, svc.ID)
	if err != nil {
		return err
	}
	if n := len(st.Gaps); n > 0 && st.Gaps[n-1].Until == nil {
		add(RulePITRBehind, fmt.Sprintf("Part of %s's write-ahead log is missing, so it cannot be restored to a time after %s until its next base backup, which DokForge makes now.",
			svc.Label(), st.Gaps[n-1].From.UTC().Format(time.RFC3339)))
	}
	now := cp.now()
	switch {
	case st.OldestPending != nil && now.Sub(*st.OldestPending) > behind:
		msg := fmt.Sprintf("%s's write-ahead log has waited %s to reach the bucket (%d segments)",
			svc.Label(), now.Sub(*st.OldestPending).Round(time.Minute), st.Pending)
		if st.Error != "" {
			msg += ": " + st.Error
		}
		add(RulePITRBehind, msg+".")
	case st.Error != "" && st.ReportedAt != nil && now.Sub(*st.ReportedAt) < PITRBehind:
		add(RulePITRBehind, fmt.Sprintf("Shipping %s's write-ahead log failed: %s.", svc.Label(), st.Error))
	}
	return nil
}
