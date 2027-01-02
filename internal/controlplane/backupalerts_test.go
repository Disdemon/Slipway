package controlplane

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/workload"
)

// firingNow is the message of the alert of a rule that fires, or nothing.
func firingNow(t *testing.T, cp *ControlPlane, rule string) string {
	t.Helper()
	if err := cp.CheckAlerts(context.Background()); err != nil {
		t.Fatal(err)
	}
	list, err := cp.ListAlerts(context.Background(), true, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range list {
		if a.Rule == rule {
			return a.Message
		}
	}
	return ""
}

func saveStorage(t *testing.T, cp *ControlPlane, now time.Time) {
	t.Helper()
	if _, err := cp.store.SaveBackupStorage(context.Background(), state.BackupStorage{Endpoint: "https://s3.example.com", Bucket: "b",
		AccessKey: "a", SecretKey: "s"}, now); err != nil {
		t.Fatal(err)
	}
}

func TestVolumeBackupAlert(t *testing.T) {
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	cp, _ := observeSetup(t, &now)
	ctx := context.Background()
	saveStorage(t, cp, now)
	if _, err := cp.PutService(ctx, "shop", "", workload.Spec{Name: "web", Image: "web:1",
		Volumes: []workload.Volume{{Name: "files", Path: "/files"}}}, state.ServiceOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.store.SetVolumeBackup(ctx, "shop", "", "web", state.VolumeBackup{Schedule: "daily"}, now); err != nil {
		t.Fatal(err)
	}
	run := func(st state.BackupStatus, msg string) {
		t.Helper()
		b, err := cp.BackupNow(ctx, "shop", "", "web")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := cp.store.UpdateBackup(ctx, "n1", "shop-web", b.Number, state.BackupUpdate{Status: st, Message: msg}, now); err != nil {
			t.Fatal(err)
		}
	}
	run(state.BackupFailed, "the disk is full")
	if got := firingNow(t, cp, RuleBackupFailed); !strings.Contains(got, "Backup #1 of shop/web failed: the disk is full") {
		t.Fatalf("alert %q", got)
	}
	run(state.BackupSucceeded, "")
	if got := firingNow(t, cp, RuleBackupFailed); got != "" {
		t.Fatalf("still firing: %q", got)
	}
}

func TestControlPlaneBackupAlert(t *testing.T) {
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	cp, _ := observeSetup(t, &now)
	ctx := context.Background()
	if got := firingNow(t, cp, RuleCPBackup); got != "" {
		t.Fatalf("while they are off: %q", got)
	}
	if err := cp.store.SetRecoveryKey(ctx, bytes.Repeat([]byte{1}, 32), "id", "me", now); err != nil {
		t.Fatal(err)
	}
	record := func(ok bool, msg string) {
		t.Helper()
		if err := cp.store.RecordControlPlaneBackup(ctx, state.ControlPlaneBackupRun{Trigger: CPBackupNightly, StartedAt: now, FinishedAt: now, OK: ok, Error: msg}); err != nil {
			t.Fatal(err)
		}
	}
	record(false, "the bucket said no")
	if got := firingNow(t, cp, RuleCPBackup); got != "The backup of DokForge itself failed: the bucket said no." {
		t.Fatalf("failed: %q", got)
	}
	if got := cp.alertPath(state.Alert{Rule: RuleCPBackup}); got != "/settings#backups" {
		t.Fatalf("leads to %q", got)
	}
	record(true, "")
	if got := firingNow(t, cp, RuleCPBackup); got != "" {
		t.Fatalf("after one worked: %q", got)
	}
	// None is made at all, which leaves no run that failed. DokForge gets the
	// time to make up for it first.
	now = now.Add(cpBackupOld + time.Hour)
	if got := firingNow(t, cp, RuleCPBackup); got != "" {
		t.Fatalf("at once: %q", got)
	}
	now = now.Add(CPBackupTimeout)
	if got := firingNow(t, cp, RuleCPBackup); !strings.Contains(got, "has not been backed up since 2026-12-13T12:00:00Z") {
		t.Fatalf("old: %q", got)
	}
}

// An agent that knows only the app's database is not given a backup of
// several, which it would load wrongly or count wrongly.
func TestBackupOfSeveralNeedsNewAgent(t *testing.T) {
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	cp, _ := observeSetup(t, &now)
	ctx := context.Background()
	saveStorage(t, cp, now)
	svc := &agentService{cp: cp}
	node := context.WithValue(ctx, nodeIDKey{}, "n1")
	for _, c := range []struct {
		engine          string
		databases       []string
		restore, drills bool // whether an older agent may
	}{
		{"postgres", []string{"app", "stats"}, false, false},
		{"mysql", []string{"app", "stats"}, true, false},
		{"mariadb", []string{"app"}, true, true},
		{"redis", nil, true, true},
	} {
		if _, err := cp.PutService(ctx, "shop", "", workload.Spec{Name: c.engine}, state.ServiceOptions{Database: &state.Database{Engine: c.engine}}); err != nil {
			t.Fatal(err)
		}
		report := func(b state.Backup, databases []string) {
			t.Helper()
			if _, err := svc.ReportStatus(node, &agentv1.ReportStatusRequest{Backups: []*agentv1.BackupStatus{{Workload: "shop-" + c.engine,
				Number: uint64(b.Number), State: agentv1.BackupState_BACKUP_STATE_SUCCEEDED, Databases: databases}}}); err != nil {
				t.Fatal(err)
			}
			cp.statusWG.Wait()
		}
		b, err := cp.BackupNow(ctx, "shop", "", c.engine)
		if err != nil {
			t.Fatal(err)
		}
		report(b, c.databases)
		for _, kind := range []state.BackupKind{state.KindRestore, state.KindDrill} {
			queue, old := cp.Restore, c.restore
			if kind == state.KindDrill {
				queue, old = cp.DrillNow, c.drills
			}
			job, err := queue(ctx, "shop", "", c.engine, b.Number)
			if err != nil {
				t.Fatal(err)
			}
			for _, every := range []bool{true, false} {
				_, err := svc.GetBackupURL(node, &agentv1.GetBackupURLRequest{Workload: "shop-" + c.engine, Number: uint64(job.Number), EveryDatabase: every})
				if want := every || old; (err == nil) != want || !want && status.Code(err) != codes.FailedPrecondition {
					t.Errorf("%s %s, every database %v: %v", c.engine, kind, every, err)
				}
			}
			report(job, nil)
		}
	}
}
