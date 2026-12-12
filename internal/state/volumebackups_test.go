package state

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Disdemon/Slipway/internal/workload"
)

func TestVolumeBackups(t *testing.T) {
	s := openStore(t)
	enroll(t, s, "n1", t0)
	if _, err := s.CreateProject(ctx, "shop", t0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveBackupStorage(ctx, BackupStorage{Endpoint: "https://s3.example.com", Bucket: "b", AccessKey: "a", SecretKey: "s"}, t0); err != nil {
		t.Fatal(err)
	}
	app, _, err := s.PutService(ctx, "shop", "", workload.Spec{Name: "app", Image: "ghost",
		Volumes: []workload.Volume{{Name: "content", Path: "/var/lib/ghost/content"}}}, ServiceOptions{}, t0)
	if err != nil {
		t.Fatal(err)
	}
	put(t, s, "shop", workload.Spec{Name: "web", Image: "nginx"}, "")
	if _, _, err := s.PutService(ctx, "shop", "", workload.Spec{Name: "db"},
		ServiceOptions{Database: &Database{Engine: "postgres"}}, t0); err != nil {
		t.Fatal(err)
	}

	// Settings: only for services with volumes that are not databases.
	if _, err := s.SetVolumeBackup(ctx, "shop", "", "web", VolumeBackup{Schedule: "daily"}, t0); !errors.Is(err, ErrInvalid) {
		t.Fatalf("no volumes: %v", err)
	}
	if _, err := s.SetVolumeBackup(ctx, "shop", "", "db", VolumeBackup{Schedule: "daily"}, t0); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a database: %v", err)
	}
	if _, err := s.SetVolumeBackup(ctx, "shop", "", "app", VolumeBackup{Schedule: "yearly"}, t0); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a bad schedule: %v", err)
	}
	got, err := s.SetVolumeBackup(ctx, "shop", "", "app", VolumeBackup{Schedule: "Daily", Stop: true}, t0)
	if err != nil || got.VolumeBackup == nil || *got.VolumeBackup != (VolumeBackup{Schedule: "daily", Keep: DefaultKeep, Stop: true}) ||
		got.BackupKeep() != DefaultKeep {
		t.Fatalf("set %+v %v", got.VolumeBackup, err)
	}

	// A volume backup is queued like a database's, as a .tar.gz.
	if _, _, err := s.QueueBackup(ctx, "shop", "", "web", BackupRequest{Kind: KindBackup}, t0); !errors.Is(err, ErrInvalid) ||
		!strings.Contains(err.Error(), "no volumes") {
		t.Fatalf("web has no volumes: %v", err)
	}
	b, _, err := s.QueueBackup(ctx, "shop", "", "app", BackupRequest{Kind: KindBackup}, t0)
	if err != nil || b.Engine != EngineVolumes || b.Key != "shop/production/app/20261209T120000Z-1.tar.gz" {
		t.Fatalf("queued %+v %v", b, err)
	}
	jobs, err := s.ActiveBackups(ctx, "n1")
	if err != nil || len(jobs) != 1 || jobs[0] != (BackupJob{Workload: "shop-app", Number: 1, Kind: KindBackup, Engine: EngineVolumes, Stop: true}) {
		t.Fatalf("jobs %+v %v", jobs, err)
	}
	if _, err := s.UpdateBackup(ctx, "n1", "shop-app", 1, BackupUpdate{Status: BackupSucceeded, Size: 10}, t0); err != nil {
		t.Fatal(err)
	}

	// A restore backs up what is there first, and waits for it.
	r, _, err := s.QueueBackup(ctx, "shop", "", "app", BackupRequest{Kind: KindRestore, RestoreOf: 1}, t0)
	if err != nil || r.Number != 3 || r.After != 2 || r.RestoreOf != 1 || r.Key != b.Key {
		t.Fatalf("restore %+v %v", r, err)
	}
	before, err := s.GetBackup(ctx, "shop", "", "app", 2)
	if err != nil || before.Kind != KindBackup || before.Trigger != BackupBeforeRestore || before.Key != "shop/production/app/20261209T120000Z-2.tar.gz" {
		t.Fatalf("before %+v %v", before, err)
	}
	jobs, _ = s.ActiveBackups(ctx, "n1")
	if len(jobs) != 1 || jobs[0].Number != 2 {
		t.Fatalf("only the safety backup runs first: %+v", jobs)
	}
	if _, _, err := s.QueueBackup(ctx, "shop", "", "app", BackupRequest{Kind: KindBackup}, t0); !errors.Is(err, ErrConflict) {
		t.Fatalf("a backup while restoring: %v", err)
	}
	out, err := s.UpdateBackup(ctx, "n1", "shop-app", 2, BackupUpdate{Status: BackupSucceeded}, t0)
	if err != nil || !out.Settled || len(out.Change.Nodes) != 1 {
		t.Fatalf("safety backup settled %+v %v", out, err)
	}
	jobs, _ = s.ActiveBackups(ctx, "n1")
	if len(jobs) != 1 || jobs[0].Number != 3 || jobs[0].Kind != KindRestore {
		t.Fatalf("then the restore: %+v", jobs)
	}
	if _, err := s.UpdateBackup(ctx, "n1", "shop-app", 3, BackupUpdate{Status: BackupSucceeded}, t0); err != nil {
		t.Fatal(err)
	}

	// When the safety backup fails, nothing is restored.
	if _, _, err := s.QueueBackup(ctx, "shop", "", "app", BackupRequest{Kind: KindRestore, RestoreOf: 2}, t0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateBackup(ctx, "n1", "shop-app", 4, BackupUpdate{Status: BackupFailed, Message: "disk"}, t0); err != nil {
		t.Fatal(err)
	}
	r, err = s.GetBackup(ctx, "shop", "", "app", 5)
	if err != nil || r.Status != BackupFailed || !strings.Contains(r.Message, "nothing was restored") || r.FinishedAt == nil {
		t.Fatalf("restore after a failed safety backup %+v %v", r, err)
	}
	if jobs, _ = s.ActiveBackups(ctx, "n1"); len(jobs) != 0 {
		t.Fatalf("nothing left to run: %+v", jobs)
	}

	// Scheduled, and kept like a database's: safety backups are not
	// counted or expired.
	now := t0.Add(time.Hour)
	due, err := s.DueBackups(ctx, now)
	if err != nil || len(due) != 1 || due[0].Name != "app" {
		t.Fatalf("due %+v %v", due, err)
	}
	if _, err := s.SetVolumeBackup(ctx, "shop", "", "app", VolumeBackup{Schedule: "daily", Keep: 1}, now); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		b, _, err := s.QueueBackup(ctx, "shop", "", "app", BackupRequest{Kind: KindBackup, Trigger: BackupSchedule}, now)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.UpdateBackup(ctx, "n1", "shop-app", b.Number, BackupUpdate{Status: BackupSucceeded}, now); err != nil {
			t.Fatal(err)
		}
		now = now.Add(24 * time.Hour)
	}
	expired, err := s.ExpiredBackups(ctx, app.ID, 1)
	if err != nil || len(expired) != 1 || expired[0].Number != 6 {
		t.Fatalf("expired %+v %v", expired, err)
	}

	// Turned off: no schedule, nothing due, and the setting is cleared.
	got, err = s.SetVolumeBackup(ctx, "shop", "", "app", VolumeBackup{}, now)
	if err != nil || got.VolumeBackup != nil || got.BackupKeep() != 0 {
		t.Fatalf("off %+v %v", got.VolumeBackup, err)
	}
	if due, _ := s.DueBackups(ctx, now.Add(48*time.Hour)); len(due) != 0 {
		t.Fatalf("due when off: %+v", due)
	}
}
