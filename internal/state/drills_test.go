package state

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Disdemon/DokForge/internal/workload"
)

func TestDrillSettings(t *testing.T) {
	d, err := DrillSettings{}.Normalized()
	if err != nil || d != (DrillSettings{Schedule: DrillDaily, At: DefaultDrillAt}) {
		t.Fatalf("defaults %+v %v", d, err)
	}
	if d, err = (DrillSettings{Schedule: " Weekly ", At: "3:05", Check: " SELECT 1 "}).Normalized(); err != nil ||
		d != (DrillSettings{Schedule: DrillWeekly, At: "03:05", Check: "SELECT 1"}) {
		t.Fatalf("normalized %+v %v", d, err)
	}
	for _, bad := range []DrillSettings{{Schedule: "hourly"}, {At: "25:00"}, {At: "noon"}, {Check: strings.Repeat("x", maxCheck+1)}, {Check: "a\x00b"}} {
		if _, err := bad.Normalized(); err == nil {
			t.Errorf("%+v passed", bad)
		}
	}
}

func TestDrillDue(t *testing.T) {
	d := DrillSettings{Schedule: DrillDaily, At: "04:00"}
	at := func(h, m int) time.Time { return time.Date(2026, 12, 13, h, m, 0, 0, time.UTC) }
	ago := func(t time.Time, d time.Duration) *time.Time { x := t.Add(-d); return &x }
	cases := []struct {
		name string
		d    DrillSettings
		last *time.Time
		now  time.Time
		want bool
	}{
		{"never, in the hour", d, nil, at(4, 10), true},
		{"never, before the hour", d, nil, at(3, 59), false},
		{"never, after the hour", d, nil, at(5, 0), false},
		{"yesterday", d, ago(at(4, 1), 24*time.Hour), at(4, 1), true},
		{"earlier in the hour", d, ago(at(4, 30), 20*time.Minute), at(4, 30), false},
		{"off", DrillSettings{Schedule: DrillOff, At: "04:00"}, nil, at(4, 10), false},
		{"weekly, 3 days ago", DrillSettings{Schedule: DrillWeekly, At: "04:00"}, ago(at(4, 5), 72*time.Hour), at(4, 5), false},
		{"weekly, 7 days ago", DrillSettings{Schedule: DrillWeekly, At: "04:00"}, ago(at(4, 5), 7*24*time.Hour), at(4, 5), true},
		{"just after midnight", DrillSettings{Schedule: DrillDaily, At: "23:30"}, nil, at(0, 10), true},
	}
	for _, c := range cases {
		if got := drillDue(c.d, c.last, c.now); got != c.want {
			t.Errorf("%s: due %v, want %v", c.name, got, c.want)
		}
	}
}

func TestDrills(t *testing.T) {
	s := openStore(t)
	enroll(t, s, "n1", t0)
	if _, err := s.CreateProject(ctx, "shop", t0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveBackupStorage(ctx, BackupStorage{Endpoint: "https://s3.example.com", Bucket: "b", AccessKey: "a", SecretKey: "s"}, t0); err != nil {
		t.Fatal(err)
	}
	put(t, s, "shop", workload.Spec{Name: "web", Image: "nginx"}, "")
	if _, _, err := s.PutService(ctx, "shop", "", workload.Spec{Name: "db", Env: map[string]string{"POSTGRES_USER": "shop"}},
		ServiceOptions{Database: &Database{Engine: "postgres", Backup: "daily"}}, t0); err != nil {
		t.Fatal(err)
	}

	if _, err := s.SetDrill(ctx, "shop", "", "web", DrillSettings{}, t0); !errors.Is(err, ErrInvalid) {
		t.Fatalf("not a database: %v", err)
	}
	svc, err := s.SetDrill(ctx, "shop", "", "db", DrillSettings{At: "12:00", Check: "SELECT count(*) FROM orders"}, t0)
	if err != nil || svc.Drill == nil || svc.DrillSettings() != (DrillSettings{Schedule: DrillDaily, At: "12:00", Check: "SELECT count(*) FROM orders"}) {
		t.Fatalf("set %+v %v", svc.Drill, err)
	}
	if env := svc.DrillEnv(); env["POSTGRES_USER"] != "shop" || env["POSTGRES_DB"] != "app" || len(env) != 2 {
		t.Fatalf("drill env %v", env)
	}

	// No finished backup: nothing to drill, and none is due.
	if _, _, err := s.QueueBackup(ctx, "shop", "", "db", BackupRequest{Kind: KindDrill}, t0); !errors.Is(err, ErrInvalid) {
		t.Fatalf("drill without a backup: %v", err)
	}
	if due, err := s.DueDrills(ctx, t0); err != nil || len(due) != 0 {
		t.Fatalf("due without a backup %v %v", due, err)
	}
	b, _, err := s.QueueBackup(ctx, "shop", "", "db", BackupRequest{Kind: KindBackup}, t0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateBackup(ctx, "n1", "shop-db", b.Number, BackupUpdate{Status: BackupSucceeded, Size: 10,
		Counts: &Counts{Objects: 3, Rows: 120}}, t0); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetBackup(ctx, "shop", "", "db", b.Number)
	if err != nil || got.Counts == nil || *got.Counts != (Counts{Objects: 3, Rows: 120}) {
		t.Fatalf("backup counts %+v %v", got.Counts, err)
	}

	// Due in the hour after 12:00 UTC; it drills the newest backup and
	// carries what that backup counted.
	due, err := s.DueDrills(ctx, t0.Add(5*time.Minute))
	if err != nil || len(due) != 1 || due[0].Name != "db" {
		t.Fatalf("due %v %v", due, err)
	}
	d, _, err := s.QueueBackup(ctx, "shop", "", "db", BackupRequest{Kind: KindDrill, Trigger: BackupSchedule}, t0.Add(5*time.Minute))
	if err != nil || d.Kind != KindDrill || d.RestoreOf != b.Number || d.Key != b.Key {
		t.Fatalf("drill %+v %v", d, err)
	}
	jobs, err := s.ActiveBackups(ctx, "n1")
	if err != nil || len(jobs) != 1 || jobs[0].Kind != KindDrill || jobs[0].RestoreOf != b.Number ||
		jobs[0].Expect == nil || *jobs[0].Expect != (Counts{Objects: 3, Rows: 120}) {
		t.Fatalf("jobs %+v %v", jobs, err)
	}
	if due, _ := s.DueDrills(ctx, t0.Add(6*time.Minute)); len(due) != 0 {
		t.Fatalf("due while one runs: %v", due)
	}
	if _, err := s.UpdateBackup(ctx, "n1", "shop-db", d.Number, BackupUpdate{Status: BackupFailed,
		Message: "the restored copy has no rows; the backup had 120", Counts: &Counts{Objects: 3}}, t0.Add(10*time.Minute)); err != nil {
		t.Fatal(err)
	}
	svc, _ = s.GetService(ctx, "shop", "", "db")
	if svc.LastDrill == nil || svc.LastDrill.Status != BackupFailed || svc.LastDrill.Backup != b.Number || svc.LastDrill.Verified != nil {
		t.Fatalf("failed drill %+v", svc.LastDrill)
	}
	d2, _, err := s.QueueBackup(ctx, "shop", "", "db", BackupRequest{Kind: KindDrill, RestoreOf: b.Number}, t0.Add(11*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateBackup(ctx, "n1", "shop-db", d2.Number, BackupUpdate{Status: BackupSucceeded, Counts: &Counts{Objects: 3, Rows: 118}}, t0.Add(15*time.Minute)); err != nil {
		t.Fatal(err)
	}
	svc, _ = s.GetService(ctx, "shop", "", "db")
	if svc.LastDrill == nil || svc.LastDrill.Status != BackupSucceeded || svc.LastDrill.Verified == nil ||
		!svc.LastDrill.Verified.Equal(t0.Add(15*time.Minute)) {
		t.Fatalf("passed drill %+v", svc.LastDrill)
	}
	if web, _ := s.GetService(ctx, "shop", "", "web"); web.LastDrill != nil {
		t.Fatalf("web has drills %+v", web.LastDrill)
	}
	// Scheduled drills are not due again the same day; off turns them off.
	if due, _ := s.DueDrills(ctx, t0.Add(30*time.Minute)); len(due) != 0 {
		t.Fatalf("due again %v", due)
	}
	if _, err := s.SetDrill(ctx, "shop", "", "db", DrillSettings{Schedule: DrillOff, At: "12:00"}, t0); err != nil {
		t.Fatal(err)
	}
	if due, _ := s.DueDrills(ctx, t0.Add(24*time.Hour)); len(due) != 0 {
		t.Fatalf("due while off %v", due)
	}
	if err := s.PruneDrills(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestPITR(t *testing.T) {
	s := openStore(t)
	enroll(t, s, "n1", t0)
	if _, err := s.CreateProject(ctx, "shop", t0); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.PutService(ctx, "shop", "", workload.Spec{Name: "db"}, ServiceOptions{Database: &Database{Engine: "postgres"}}, t0); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.PutService(ctx, "shop", "", workload.Spec{Name: "cache"}, ServiceOptions{Database: &Database{Engine: "redis"}}, t0); err != nil {
		t.Fatal(err)
	}
	put(t, s, "shop", workload.Spec{Name: "web", Image: "nginx", Env: map[string]string{"DATABASE_URL": "${{db.DATABASE_URL}}"}}, "")

	if _, _, err := s.SetPITR(ctx, "shop", "", "db", &PITRSettings{}, t0); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "storage") {
		t.Fatalf("without storage: %v", err)
	}
	if _, err := s.SaveBackupStorage(ctx, BackupStorage{Endpoint: "https://s3.example.com", Bucket: "b", AccessKey: "a", SecretKey: "s"}, t0); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.SetPITR(ctx, "shop", "", "cache", &PITRSettings{}, t0); !errors.Is(err, ErrInvalid) {
		t.Fatalf("redis: %v", err)
	}
	if _, _, err := s.SetPITR(ctx, "shop", "", "db", &PITRSettings{Keep: 99}, t0); !errors.Is(err, ErrInvalid) {
		t.Fatalf("keep 99: %v", err)
	}
	if _, _, err := s.QueueBackup(ctx, "shop", "", "db", BackupRequest{Kind: KindBase}, t0); !errors.Is(err, ErrInvalid) {
		t.Fatalf("base while off: %v", err)
	}
	svc, change, err := s.SetPITR(ctx, "shop", "", "db", &PITRSettings{}, t0)
	if err != nil || svc.PITR == nil || svc.PITRKeep() != DefaultPITRKeep || !slices.Contains(change.Nodes, "n1") {
		t.Fatalf("on %+v %+v %v", svc.PITR, change, err)
	}
	// It runs with archiving into its spool volume.
	w := svc.Workload()
	if !slices.ContainsFunc(w.Volumes, func(v workload.Volume) bool { return v.Name == "shop-db-wal" && v.Path == WALSpool }) ||
		len(w.Command) != 3 || !strings.Contains(w.Command[2], "chown postgres:postgres /dokforge-wal") ||
		!strings.Contains(w.Command[2], "exec docker-entrypoint.sh postgres") || !strings.Contains(w.Command[2], "'archive_mode=on'") ||
		!strings.Contains(w.Command[2], "archive_command=if [ -f /dokforge-wal/%f ]") {
		t.Fatalf("workload %+v %q", w.Volumes, w.Command)
	}
	if err := w.Validate(); err != nil {
		t.Fatalf("workload: %v", err)
	}

	// A base backup is due, and then not for a day.
	due, err := s.DueBaseBackups(ctx, t0)
	if err != nil || len(due) != 1 || due[0].Name != "db" {
		t.Fatalf("due %v %v", due, err)
	}
	base, _, err := s.QueueBackup(ctx, "shop", "", "db", BackupRequest{Kind: KindBase, Trigger: BackupSchedule}, t0)
	if err != nil || base.Kind != KindBase || base.Key != "shop/production/db/base/20261209T120000Z-1.tar.gz" {
		t.Fatalf("base %+v %v", base, err)
	}
	if _, err := s.UpdateBackup(ctx, "n1", "shop-db", base.Number, BackupUpdate{Status: BackupSucceeded, Size: 100,
		WALStart: "000000010000000000000002"}, t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if due, _ := s.DueBaseBackups(ctx, t0.Add(time.Hour)); len(due) != 0 {
		t.Fatalf("due again %v", due)
	}
	if due, _ := s.DueBaseBackups(ctx, t0.Add(25*time.Hour)); len(due) != 1 {
		t.Fatalf("not due after a day %v", due)
	}

	// The node ships segments; the window runs from the base backup's end
	// to the newest segment while some wait, and to when the spool was last
	// empty, less a minute, once none do.
	if _, err := s.PITRService(ctx, "n1", "shop-cache"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cache has no PITR: %v", err)
	}
	src, err := s.PITRService(ctx, "n1", "shop-db")
	if err != nil {
		t.Fatal(err)
	}
	seg := func(name string, at time.Time) WALSegment {
		return WALSegment{Name: name, Key: WALKey(src, name), Size: 1000, ArchivedAt: at}
	}
	oldest := t0.Add(9 * time.Minute)
	if err := s.RecordWAL(ctx, src.ID, WALReport{Shipped: []WALSegment{
		seg("000000010000000000000001", t0.Add(-time.Minute)),
		seg("000000010000000000000002", t0.Add(2*time.Minute)),
		seg("000000010000000000000003", t0.Add(5*time.Minute)),
	}, Pending: 1, OldestPending: &oldest}, t0.Add(10*time.Minute)); err != nil {
		t.Fatal(err)
	}
	st, err := s.GetPITRStatus(ctx, src.ID)
	if err != nil || st.From == nil || !st.From.Equal(t0.Add(time.Minute)) || st.Until == nil || !st.Until.Equal(t0.Add(5*time.Minute)) ||
		st.Segments != 3 || st.Pending != 1 || st.LastBase == nil || st.LastBase.Number != base.Number {
		t.Fatalf("status %+v %v", st, err)
	}
	if err := s.RecordWAL(ctx, src.ID, WALReport{Shipped: []WALSegment{seg("000000010000000000000004", oldest)}}, t0.Add(20*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if st, _ = s.GetPITRStatus(ctx, src.ID); st.Pending != 0 || st.Until == nil || !st.Until.Equal(t0.Add(19*time.Minute)) {
		t.Fatalf("caught up %+v", st)
	}
	if _, _, err := s.BaseFor(ctx, src.ID, &t0); !errors.Is(err, ErrInvalid) {
		t.Fatalf("base before any finished: %v", err)
	}
	target := t0.Add(3 * time.Minute)
	if b, end, err := s.BaseFor(ctx, src.ID, &target); err != nil || b.Number != base.Number || !end.Equal(oldest) {
		t.Fatalf("base for %v: %+v %v", target, b, err)
	}
	segs, err := s.WALForRestore(ctx, src.ID, base.Number, nil)
	if err != nil || len(segs) != 3 || segs[0].Name != "000000010000000000000002" {
		t.Fatalf("segments %+v %v", segs, err)
	}

	// A restore makes a new database that does not run until its volume is
	// filled, with the source's passwords.
	restored, job, _, err := s.CreateRestoredDatabase(ctx, "shop", "", "db", RestoreRequest{Name: "db-1203", Target: &target, Base: base.Number}, t0.Add(21*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if !restored.Restoring() || restored.RestoredFrom.Service != "db" || restored.Database == nil ||
		restored.Secrets["POSTGRES_PASSWORD"] != src.Secrets["POSTGRES_PASSWORD"] || restored.Spec.Env["DATABASE_URL"] == "" ||
		!strings.Contains(restored.Spec.Env["DATABASE_URL"], "${{db-1203.") {
		t.Fatalf("restored %+v %v", restored.RestoredFrom, restored.Spec.Env)
	}
	if job.Kind != KindPITR || job.RestoreOf != base.Number || job.SourceID != src.ID || job.TargetTime == nil || job.Key != base.Key {
		t.Fatalf("job %+v", job)
	}
	if _, _, _, err := s.CreateRestoredDatabase(ctx, "shop", "", "db", RestoreRequest{Name: "web", Base: base.Number}, t0); !errors.Is(err, ErrConflict) {
		t.Fatalf("name taken: %v", err)
	}
	if _, _, err := s.SwitchReferences(ctx, "shop", "", "db", "db-1203", t0); !errors.Is(err, ErrInvalid) {
		t.Fatalf("switch while restoring: %v", err)
	}
	jobs, _ := s.ActiveBackups(ctx, "n1")
	if !slices.ContainsFunc(jobs, func(j BackupJob) bool {
		return j.Workload == "shop-db-1203" && j.Kind == KindPITR && j.TargetTime != nil && j.TargetTime.Equal(target)
	}) {
		t.Fatalf("jobs %+v", jobs)
	}
	if segs, err = s.WALForRestore(ctx, src.ID, base.Number, &target); err != nil || len(segs) != 3 {
		t.Fatalf("segments to %v: %+v %v", target, segs, err)
	}
	if _, err := s.UpdateBackup(ctx, "n1", "shop-db-1203", job.Number, BackupUpdate{Status: BackupSucceeded}, t0.Add(25*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if restored, _ = s.GetService(ctx, "shop", "", "db-1203"); restored.Restoring() {
		t.Fatalf("still restoring %+v", restored.RestoredFrom)
	}

	// Through a shared variable too.
	if _, _, err := s.SetShared(ctx, "shop", "", EnvChange{Env: map[string]string{"DB": "${{db.DATABASE_URL}}"}}, t0.Add(29*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.PutService(ctx, "shop", "", workload.Spec{Name: "worker", Image: "x", Env: map[string]string{"URL": "${{shared.DB}}"}}, ServiceOptions{}, t0.Add(29*time.Minute)); err != nil {
		t.Fatal(err)
	}

	// Switching points web at the restored database and deploys it.
	switched, change, err := s.SwitchReferences(ctx, "shop", "", "db", "db-1203", t0.Add(30*time.Minute))
	if err != nil || !slices.Equal(switched, []string{"web", "worker"}) || len(change.Nodes) == 0 {
		t.Fatalf("switch %v %+v %v", switched, change, err)
	}
	web, _ := s.GetService(ctx, "shop", "", "web")
	if web.Spec.Env["DATABASE_URL"] != "${{db-1203.DATABASE_URL}}" || !strings.Contains(web.Resolved["DATABASE_URL"], "db-1203") ||
		web.Deploy.Message != "now uses db-1203 instead of db" {
		t.Fatalf("web %v %q", web.Spec.Env, web.Deploy.Message)
	}
	if worker, _ := s.GetService(ctx, "shop", "", "worker"); !strings.Contains(worker.Resolved["URL"], "db-1203") || worker.Deploy.Number != 2 {
		t.Fatalf("worker %v %+v", worker.Resolved, worker.Deploy)
	}
	if restored, _ = s.GetService(ctx, "shop", "", "db-1203"); restored.RestoredFrom.SwitchedAt == nil {
		t.Fatalf("not marked switched %+v", restored.RestoredFrom)
	}

	// Retention: with a newer base backup past the window, the old one and
	// the segments before the newer one's start go.
	base2, _, err := s.QueueBackup(ctx, "shop", "", "db", BackupRequest{Kind: KindBase}, t0.Add(9*24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateBackup(ctx, "n1", "shop-db", base2.Number, BackupUpdate{Status: BackupSucceeded, WALStart: "000000010000000000000004"},
		t0.Add(9*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	src, _ = s.GetService(ctx, "shop", "", "db")
	old, oldSegs, err := s.ExpiredPITR(ctx, src, t0.Add(9*24*time.Hour))
	if err != nil || len(old) != 0 || len(oldSegs) != 1 || oldSegs[0].Name != "000000010000000000000001" {
		t.Fatalf("the old base covers the window's start; only the segment before it goes: %+v %+v %v", old, oldSegs, err)
	}
	old, oldSegs, err = s.ExpiredPITR(ctx, src, t0.Add(17*24*time.Hour))
	if err != nil || len(old) != 1 || old[0].Number != base.Number || len(oldSegs) != 3 || oldSegs[2].Name != "000000010000000000000003" {
		t.Fatalf("expired %+v %+v %v", old, oldSegs, err)
	}
	if err := s.DeleteWALSegments(ctx, src.ID, []string{oldSegs[0].Name}); err != nil {
		t.Fatal(err)
	}
	if st, _ = s.GetPITRStatus(ctx, src.ID); st.Segments != 3 {
		t.Fatalf("segments after delete %+v", st)
	}

	// Off: the database runs without archiving; what is left expires.
	svc, _, err = s.SetPITR(ctx, "shop", "", "db", nil, t0)
	if err != nil || svc.PITR != nil || strings.Contains(strings.Join(svc.Workload().Command, " "), "archive") {
		t.Fatalf("off %+v %q %v", svc.PITR, svc.Workload().Command, err)
	}
	left, err := s.PITRLeftovers(ctx)
	if err != nil || len(left) != 1 || left[0].Name != "db" {
		t.Fatalf("leftovers %v %v", left, err)
	}
}

// TestPITRGaps checks that a missing segment ends the times a base backup can
// bring a database back to, and that the next one is made at once.
func TestPITRGaps(t *testing.T) {
	s := openStore(t)
	enroll(t, s, "n1", t0)
	if _, err := s.CreateProject(ctx, "shop", t0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveBackupStorage(ctx, BackupStorage{Endpoint: "https://s3.example.com", Bucket: "b", AccessKey: "a", SecretKey: "s"}, t0); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.PutService(ctx, "shop", "", workload.Spec{Name: "db"}, ServiceOptions{Database: &Database{Engine: "postgres"}}, t0); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.SetPITR(ctx, "shop", "", "db", &PITRSettings{}, t0); err != nil {
		t.Fatal(err)
	}
	src, err := s.PITRService(ctx, "n1", "shop-db")
	if err != nil {
		t.Fatal(err)
	}
	min := func(n int) time.Time { return t0.Add(time.Duration(n) * time.Minute) }
	base := func(start string, at int) Backup {
		t.Helper()
		b, _, err := s.QueueBackup(ctx, "shop", "", "db", BackupRequest{Kind: KindBase, Trigger: BackupSchedule}, min(at-1))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.UpdateBackup(ctx, "n1", "shop-db", b.Number, BackupUpdate{Status: BackupSucceeded, WALStart: start}, min(at)); err != nil {
			t.Fatal(err)
		}
		return b
	}
	// ship records segments, a minute apart, and says more wait, so that the
	// newest is where the log ends.
	ship := func(at int, names ...string) {
		t.Helper()
		r := WALReport{Pending: 1}
		for i, n := range names {
			r.Shipped = append(r.Shipped, WALSegment{Name: n, Key: WALKey(src, n), Size: 1, ArchivedAt: min(at + i)})
		}
		if err := s.RecordWAL(ctx, src.ID, r, min(at+len(names))); err != nil {
			t.Fatal(err)
		}
	}
	status := func(from, until int, gaps ...[2]int) {
		t.Helper()
		st, err := s.GetPITRStatus(ctx, src.ID)
		if err != nil || st.From == nil || !st.From.Equal(min(from)) || !st.Until.Equal(min(until)) || len(st.Gaps) != len(gaps) {
			t.Fatalf("status %v to %v, gaps %+v, %v", st.From, st.Until, st.Gaps, err)
		}
		for i, g := range gaps {
			open := g[1] == 0
			if !st.Gaps[i].From.Equal(min(g[0])) || (st.Gaps[i].Until == nil) != open || !open && !st.Gaps[i].Until.Equal(min(g[1])) {
				t.Fatalf("gap %d: %+v, want %v", i, st.Gaps[i], g)
			}
		}
	}
	due := func(at int, want bool) {
		t.Helper()
		if list, err := s.DueBaseBackups(ctx, min(at)); err != nil || (len(list) == 1) != want {
			t.Fatalf("due at %d: %v %v", at, list, err)
		}
	}
	find := func(at int, want int) {
		t.Helper()
		target := min(at)
		b, _, err := s.BaseFor(ctx, src.ID, &target)
		if want == 0 && !errors.Is(err, ErrInvalid) || want != 0 && (err != nil || b.Number != want) {
			t.Fatalf("base for %d: %+v %v", at, b, err)
		}
	}
	replays := func(b Backup, target *time.Time, want ...string) {
		t.Helper()
		segs, err := s.WALForRestore(ctx, src.ID, b.Number, target)
		var names []string
		for _, w := range segs {
			names = append(names, w.Name)
		}
		if err != nil || !slices.Equal(names, want) {
			t.Fatalf("replays %v, want %v (%v)", names, want, err)
		}
	}

	// A log file ends at FF, and the next begins: none is missing.
	first := base("0000000100000000000000FE", 1)
	ship(2, "0000000100000000000000FE", "0000000100000000000000FF", "000000010000000100000000", "0000000100000000000000FE.00000028.backup")
	status(1, 4)
	due(30, false)

	// 01 never arrives.
	ship(40, "000000010000000100000002", "000000010000000100000003")
	status(1, 4, [2]int{4, 0})
	find(3, first.Number)
	find(41, 0)
	replays(first, nil, "0000000100000000000000FE", "0000000100000000000000FF", "000000010000000100000000")
	late := min(41)
	if _, err := s.WALForRestore(ctx, src.ID, first.Number, &late); !errors.Is(err, ErrInvalid) {
		t.Fatalf("across the gap: %v", err)
	}
	due(42, true)

	// The next base backup goes on from there. Until its segments are there
	// it is not due again.
	second := base("000000010000000100000004", 45)
	due(70, false)
	ship(71, "000000010000000100000004", "000000010000000100000005")
	status(1, 72, [2]int{4, 45})
	due(80, false)
	find(3, first.Number)
	find(30, 0)
	find(50, second.Number)
	replays(second, nil, "000000010000000100000004", "000000010000000100000005")

	// A promotion goes on with a new timeline from the same place.
	ship(90, "000000020000000100000005", "000000020000000100000006", "00000002.history")
	status(1, 91, [2]int{4, 45})

	// One that arrives after all closes the gap.
	ship(95, "000000010000000100000001")
	if st, err := s.GetPITRStatus(ctx, src.ID); err != nil || len(st.Gaps) != 0 {
		t.Fatalf("closed: %+v %v", st.Gaps, err)
	}

	// A base backup whose own first segment is missing is of no use.
	ship(100, "000000020000000100000009")
	third := base("000000020000000100000008", 120)
	due(140, true)
	if _, err := s.WALForRestore(ctx, src.ID, third.Number, nil); !errors.Is(err, ErrInvalid) {
		t.Fatalf("without its first: %v", err)
	}
}
