package controlplane

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/Disdemon/Slipway/internal/cpbackup"
	"github.com/Disdemon/Slipway/internal/state"
	"github.com/Disdemon/Slipway/internal/upgrade"
	"github.com/Disdemon/Slipway/internal/version"
)

// Control-plane backups: see docs/adr/0030-control-plane-backup.md.

// ControlPlaneBackupConfig is how slipd backs itself up.
type ControlPlaneBackupConfig struct {
	// Blocked says why slipd cannot back itself up here, if it cannot.
	Blocked string
	// Source is what to back up; its DataDir defaults to slipd's.
	Source cpbackup.Source
}

// Backup triggers.
const (
	CPBackupNightly = "nightly"
	CPBackupManual  = "manual"
	CPBackupUpgrade = "upgrade"
	// CPBackupRepository keeps the password of a new backup repository.
	CPBackupRepository = "new repository"
)

var (
	// CPBackupHour is the hour of the night, server time, backups run.
	CPBackupHour = 3
	// CPBackupTimeout bounds one backup.
	CPBackupTimeout = 2 * time.Hour
	// cpBackupRetry is how long after a failed nightly backup the next try is.
	cpBackupRetry = time.Hour
	// cpBackupCheck is how often the schedule is looked at.
	cpBackupCheck = 5 * time.Minute
)

// cpBackupOld is how long the control plane may go without a backup before it
// alerts: two nights.
const cpBackupOld = 48 * time.Hour

type cpBackups struct {
	cfg      ControlPlaneBackupConfig
	hostname string
	mu       sync.Mutex
	// running is the trigger of the backup under way, if one is.
	running string
}

func newCPBackups(cfg ControlPlaneBackupConfig, dataDir string) *cpBackups {
	if cfg.Source.DataDir == "" {
		cfg.Source.DataDir = dataDir
	}
	host, _ := os.Hostname()
	return &cpBackups{cfg: cfg, hostname: host}
}

func (b *cpBackups) start(trigger string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.running != "" {
		return false
	}
	b.running = trigger
	return true
}

func (b *cpBackups) done() {
	b.mu.Lock()
	b.running = ""
	b.mu.Unlock()
}

func (b *cpBackups) runningNow() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.running
}

// ControlPlaneBackupView is the control plane's backups as the API shows
// them.
type ControlPlaneBackupView struct {
	// Available is false when slipd cannot back itself up here; Blocked
	// says why.
	Available         bool   `json:"available"`
	Blocked           string `json:"blocked,omitempty"`
	StorageConfigured bool   `json:"storage_configured"`
	Enabled           bool   `json:"enabled"`
	*state.ControlPlaneBackup
	// Running is the trigger of the backup under way.
	Running string     `json:"running,omitempty"`
	NextAt  *time.Time `json:"next_at,omitempty"`
	// Folder is where the backups are in the bucket.
	Folder    string            `json:"folder,omitempty"`
	Backups   []cpbackup.Backup `json:"backups"`
	ListError string            `json:"list_error,omitempty"`
}

// ControlPlaneBackup returns whether the control plane is backed up, its
// last backup, and the backups in the bucket.
func (cp *ControlPlane) ControlPlaneBackup(ctx context.Context) (ControlPlaneBackupView, error) {
	b := cp.cpBackups
	v := ControlPlaneBackupView{Available: b.cfg.Blocked == "", Blocked: b.cfg.Blocked, Running: b.runningNow(), Backups: []cpbackup.Backup{}}
	storage, err := cp.store.BackupStorage(ctx)
	switch {
	case err == nil:
		v.StorageConfigured = true
		v.Folder = storage.Prefix + cpbackup.Folder
	case !errors.Is(err, state.ErrNotFound):
		return v, err
	}
	set, err := cp.store.ControlPlaneBackup(ctx)
	switch {
	case err == nil:
		v.Enabled, v.ControlPlaneBackup = true, &set
		if v.Available && v.StorageConfigured {
			next := nextCPBackup(cp.now(), set)
			v.NextAt = &next
		}
	case !errors.Is(err, state.ErrNotFound):
		return v, err
	}
	if v.StorageConfigured {
		list, err := cpbackup.List(ctx, cp.bucket(storage), storage.Prefix)
		if err != nil {
			v.ListError = err.Error()
		} else {
			v.Backups = list
		}
	}
	return v, nil
}

// nextCPBackup is when the next nightly backup is due: now, if none has
// worked since the last night's slot, or an hour after a failed try.
func nextCPBackup(now time.Time, set state.ControlPlaneBackup) time.Time {
	slot := time.Date(now.Year(), now.Month(), now.Day(), CPBackupHour, 0, 0, 0, now.Location())
	if slot.After(now) {
		slot = slot.AddDate(0, 0, -1)
	}
	if set.LastSuccessAt != nil && !set.LastSuccessAt.Before(slot) {
		return slot.AddDate(0, 0, 1)
	}
	if last := set.LastRun; last != nil && !last.OK && !last.FinishedAt.Before(slot) {
		if retry := last.FinishedAt.Add(cpBackupRetry); retry.After(now) {
			return retry
		}
	}
	return now
}

// cpBackupConditions adds the alert for the control plane's own backups.
func (cp *ControlPlane) cpBackupConditions(ctx context.Context, now time.Time, lasted func(rule, key string, d time.Duration) bool, add func(state.Alert)) error {
	set, err := cp.store.ControlPlaneBackup(ctx)
	if errors.Is(err, state.ErrNotFound) {
		return nil // they are off
	}
	if err != nil {
		return err
	}
	const key = "control-plane"
	alert := func(msg string) {
		add(state.Alert{Rule: RuleCPBackup, Key: key, Subject: "control plane", Message: msg})
	}
	if run := set.LastRun; run != nil && !run.OK {
		msg := "The backup of Slipway itself failed"
		if run.Error != "" {
			msg += ": " + strings.TrimSuffix(run.Error, ".")
		}
		alert(msg + ".")
		return nil
	}
	newest := set.KeySetAt
	if set.LastSuccessAt != nil && set.LastSuccessAt.After(newest) {
		newest = *set.LastSuccessAt
	}
	// Slipway makes up for the nights it was off once it is back: it gets the
	// time for that.
	if now.Sub(newest) < cpBackupOld || !lasted(RuleCPBackup, key, CPBackupTimeout) {
		return nil
	}
	msg := fmt.Sprintf("Slipway itself has not been backed up since %s", newest.UTC().Format(time.RFC3339))
	if why := cp.cpBackups.cfg.Blocked; why != "" {
		msg += ": " + strings.TrimSuffix(why, ".")
	} else if _, err := cp.store.BackupStorage(ctx); errors.Is(err, state.ErrNotFound) {
		msg += ": no backup storage is set"
	}
	alert(msg + ".")
	return nil
}

// EnableControlPlaneBackup makes a new recovery key and backs the control
// plane up to it from now on, starting with a backup now. It returns the
// key, which slipd does not keep: backups made for an earlier key still
// need that key.
func (cp *ControlPlane) EnableControlPlaneBackup(ctx context.Context, by string) (string, error) {
	b := cp.cpBackups
	if b.cfg.Blocked != "" {
		return "", unavailableError{b.cfg.Blocked}
	}
	if _, err := cp.store.BackupStorage(ctx); errors.Is(err, state.ErrNotFound) {
		return "", fmt.Errorf("%w: set the backup storage first: control-plane backups go to the same bucket", ErrInvalidArgument)
	} else if err != nil {
		return "", err
	}
	key, err := cpbackup.NewRecoveryKey()
	if err != nil {
		return "", err
	}
	if err := cp.store.SetRecoveryKey(ctx, key.Public(), key.ID(), by, cp.now()); err != nil {
		return "", err
	}
	cp.emit(EventSettings, "", "", "")
	cp.startCPBackup(ctx, CPBackupManual)
	return key.String(), nil
}

// DisableControlPlaneBackup stops backing up the control plane. Backups
// already made stay in the bucket.
func (cp *ControlPlane) DisableControlPlaneBackup(ctx context.Context) error {
	if err := cp.store.DeleteControlPlaneBackup(ctx); err != nil {
		return err
	}
	cp.emit(EventSettings, "", "", "")
	return nil
}

// StartControlPlaneBackup starts a backup of the control plane and returns
// without waiting for it.
func (cp *ControlPlane) StartControlPlaneBackup(ctx context.Context) error {
	b := cp.cpBackups
	if b.cfg.Blocked != "" {
		return unavailableError{b.cfg.Blocked}
	}
	if _, err := cp.store.ControlPlaneBackup(ctx); errors.Is(err, state.ErrNotFound) {
		return fmt.Errorf("%w: turn control-plane backups on first", ErrInvalidArgument)
	} else if err != nil {
		return err
	}
	if b.runningNow() != "" {
		return fmt.Errorf("%w: a backup of the control plane is already running", ErrConflict)
	}
	cp.startCPBackup(ctx, CPBackupManual)
	return nil
}

func (cp *ControlPlane) startCPBackup(ctx context.Context, trigger string) {
	go cp.pass(func() {
		if _, err := cp.BackUpControlPlane(context.WithoutCancel(ctx), trigger); err != nil && !errors.Is(err, ErrConflict) {
			cp.log.Error("control-plane backup", "trigger", trigger, "err", err)
		}
	})
}

// BackUpControlPlane backs the control plane up now, and waits for it.
func (cp *ControlPlane) BackUpControlPlane(ctx context.Context, trigger string) (cpbackup.Result, error) {
	b := cp.cpBackups
	if b.cfg.Blocked != "" {
		return cpbackup.Result{}, unavailableError{b.cfg.Blocked}
	}
	set, err := cp.store.ControlPlaneBackup(ctx)
	if err != nil {
		return cpbackup.Result{}, err
	}
	storage, err := cp.store.BackupStorage(ctx)
	if err != nil {
		return cpbackup.Result{}, fmt.Errorf("the backup storage: %w", err)
	}
	if !b.start(trigger) {
		return cpbackup.Result{}, fmt.Errorf("%w: a backup of the control plane is already running", ErrConflict)
	}
	defer b.done()
	cp.emit(EventSettings, "", "", "")
	defer cp.emit(EventSettings, "", "", "")

	m := cpbackup.Manifest{ID: upgrade.NewID(), CreatedAt: cp.now().UTC(), Trigger: trigger, SlipdVersion: version.Version,
		Hostname: b.hostname, PublicURL: cp.publicURL, AgentAddress: cp.agentEndpoint}
	for _, a := range cp.addressList() {
		m.PanelDomains = append(m.PanelDomains, a.Domain)
	}
	if nodes, err := cp.store.ListNodes(ctx); err == nil {
		for _, n := range nodes {
			m.Nodes = append(m.Nodes, cpbackup.Node{ID: n.ID, Hostname: n.Hostname})
		}
	}
	runCtx, cancel := context.WithTimeout(ctx, CPBackupTimeout)
	defer cancel()
	res, err := cpbackup.Run(runCtx, cpbackup.Job{Source: b.cfg.Source, Manifest: m, Public: set.RecoveryPublic,
		Bucket: cp.bucket(storage), Prefix: storage.Prefix})
	run := state.ControlPlaneBackupRun{Trigger: trigger, StartedAt: m.CreatedAt, FinishedAt: cp.now().UTC(), OK: err == nil}
	ctx = context.WithoutCancel(ctx)
	if err != nil {
		run.Error = err.Error()
		cp.auditSystem(ctx, "control_plane.backup_failed", "", "", "", map[string]any{"trigger": trigger, "reason": err.Error()})
	} else {
		run.Name, run.Size = res.Name, res.Size
		cp.auditSystem(ctx, "control_plane.backup", "", "", res.Name,
			map[string]any{"trigger": trigger, "size": res.Size, "key_id": set.KeyID, "pruned": res.Pruned})
		cp.log.Info("backed up the control plane", "name", res.Name, "size", res.Size, "trigger", trigger, "pruned", res.Pruned)
		if res.PruneErr != nil {
			cp.log.Warn("prune control-plane backups", "err", res.PruneErr)
		}
	}
	if rerr := cp.store.RecordControlPlaneBackup(ctx, run); rerr != nil {
		cp.log.Error("record the control-plane backup", "err", rerr)
	}
	return res, err
}

// backupBeforeUpgrade backs the control plane up before slipd replaces
// itself, if its backups are on.
func (cp *ControlPlane) backupBeforeUpgrade(ctx context.Context) error {
	if cp.cpBackups.cfg.Blocked != "" {
		return nil
	}
	if _, err := cp.store.ControlPlaneBackup(ctx); errors.Is(err, state.ErrNotFound) {
		return nil
	}
	if _, err := cp.BackUpControlPlane(ctx, CPBackupUpgrade); err != nil {
		return fmt.Errorf("back up the control plane before upgrading: %w (turn control-plane backups off in Settings, "+
			"or run sudo slipd upgrade --skip-backup, to upgrade without one)", err)
	}
	return nil
}

// scheduleControlPlaneBackups backs the control plane up every night.
func (cp *ControlPlane) scheduleControlPlaneBackups(ctx context.Context) {
	b := cp.cpBackups
	if b.cfg.Blocked != "" {
		return
	}
	// Left by a backup slipd stopped in the middle of.
	_ = os.RemoveAll(cpbackup.WorkDir(b.cfg.Source.DataDir))
	t := time.NewTicker(cpBackupCheck)
	defer t.Stop()
	for {
		cp.pass(func() { cp.nightlyCPBackup(ctx) })
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (cp *ControlPlane) nightlyCPBackup(ctx context.Context) {
	set, err := cp.store.ControlPlaneBackup(ctx)
	if err != nil {
		return
	}
	if _, err := cp.store.BackupStorage(ctx); err != nil {
		return
	}
	if now := cp.now(); nextCPBackup(now, set).After(now) || cp.cpBackups.runningNow() != "" {
		return
	}
	if _, err := cp.BackUpControlPlane(ctx, CPBackupNightly); err != nil && !errors.Is(err, ErrConflict) {
		cp.log.Error("nightly control-plane backup", "err", err)
	}
}
