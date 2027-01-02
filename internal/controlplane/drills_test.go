package controlplane

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/jointoken"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/workload"
)

func TestRestoredName(t *testing.T) {
	at := time.Date(2026, 12, 13, 9, 41, 0, 0, time.UTC)
	if got := restoredName("db", at); got != "db-1213-0941" {
		t.Fatalf("short %q", got)
	}
	if got := restoredName(strings.Repeat("a", 22)+"-"+strings.Repeat("b", 9), at); len(got) > 32 || !strings.HasSuffix(got, "-1213-0941") ||
		strings.Contains(got, "--") {
		t.Fatalf("long %q", got)
	}
}

func TestDrillsAndPITR(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	cp := newControlPlane(t, func() time.Time { return now })
	ctx := context.Background()
	store := cp.store
	bucket := &fakeBucket{objects: map[string]bool{}}
	srv := httptest.NewServer(bucket)
	defer srv.Close()
	if err := store.AddJoinToken(ctx, state.JoinToken{ID: "tok", SecretHash: jointoken.HashSecret("s"), CreatedAt: now,
		ExpiresAt: now.Add(time.Hour), UsesLeft: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.EnrollNode(ctx, "tok", "s", now, state.Node{ID: "n1", EnrolledAt: now}); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.CreateProject(ctx, "shop"); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.PutService(ctx, "shop", "", workload.Spec{Name: "db"},
		state.ServiceOptions{Database: &state.Database{Engine: "postgres", Version: "17"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.PutService(ctx, "shop", "", workload.Spec{Name: "web", Image: "nginx",
		Env: map[string]string{"DATABASE_URL": "${{db.DATABASE_URL}}"}}, state.ServiceOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.SetBackupStorage(ctx, state.BackupStorage{Endpoint: srv.URL, Bucket: "b", PathStyle: true, AccessKey: "AK", SecretKey: "SK"}); err != nil {
		t.Fatal(err)
	}
	svc := &agentService{cp: cp}
	node := context.WithValue(ctx, nodeIDKey{}, "n1")
	report := func(st *agentv1.BackupStatus) {
		t.Helper()
		if st.Workload == "" {
			st.Workload = "shop-db"
		}
		if _, err := svc.ReportStatus(node, &agentv1.ReportStatusRequest{Backups: []*agentv1.BackupStatus{st}}); err != nil {
			t.Fatal(err)
		}
		cp.statusWG.Wait()
	}
	jobs := func() []*agentv1.Backup {
		t.Helper()
		active, err := store.ActiveBackups(ctx, "n1")
		if err != nil {
			t.Fatal(err)
		}
		var services []state.Service
		for _, name := range []string{"db", "db-before"} {
			if s, err := store.GetService(ctx, "shop", "", name); err == nil {
				services = append(services, s)
			}
		}
		return backupJobs(active, services)
	}

	// A backup is counted when it is made; a drill restores it and is told
	// what to expect.
	if _, err := cp.DrillNow(ctx, "shop", "", "db", 0); err == nil {
		t.Fatal("drilled without a backup")
	}
	b, err := cp.BackupNow(ctx, "shop", "", "db")
	if err != nil {
		t.Fatal(err)
	}
	report(&agentv1.BackupStatus{Number: uint64(b.Number), State: agentv1.BackupState_BACKUP_STATE_SUCCEEDED, Size: 10,
		Counts: &agentv1.BackupCounts{Objects: 4, Rows: 200}})
	d, err := cp.DrillNow(ctx, "shop", "", "db", 0)
	if err != nil || d.Kind != state.KindDrill || d.RestoreOf != b.Number {
		t.Fatalf("drill %+v %v", d, err)
	}
	j := jobs()
	if len(j) != 1 || j[0].GetKind() != agentv1.BackupKind_BACKUP_KIND_DRILL || j[0].GetImage() != "postgres:17" ||
		j[0].GetExpect().GetRows() != 200 || len(j[0].GetSecretEnv()) == 0 || j[0].GetEnv()["POSTGRES_DB"] == "" {
		t.Fatalf("drill job %v", j)
	}
	resp, err := svc.GetBackupURL(node, &agentv1.GetBackupURLRequest{Workload: "shop-db", Number: uint64(d.Number)})
	if err != nil || !strings.Contains(resp.GetUrl(), b.Key) {
		t.Fatalf("drill url %v %v", resp, err)
	}
	report(&agentv1.BackupStatus{Number: uint64(d.Number), State: agentv1.BackupState_BACKUP_STATE_FAILED,
		Message: "the restored copy has no rows; the backup had 200", Counts: &agentv1.BackupCounts{Objects: 4}})
	db, _ := store.GetService(ctx, "shop", "", "db")
	list, _ := store.ListBackups(ctx, "shop", "", "db")
	var alerts []string
	if err := cp.drillConditions(ctx, db, list, PITRBehind, func(rule, msg string) { alerts = append(alerts, rule+": "+msg) }); err != nil {
		t.Fatal(err)
	}
	if len(alerts) != 1 || !strings.HasPrefix(alerts[0], RuleDrillFailed+": Restore drill #2 of shop/db, of backup #1, failed: the restored copy has no rows") {
		t.Fatalf("alerts %v", alerts)
	}

	// Point-in-time recovery: on, a base backup, then the log.
	if _, err := cp.SetDrill(ctx, "shop", "", "db", state.DrillSettings{Schedule: "off"}); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.SetPITR(ctx, "shop", "", "db", &state.PITRSettings{Keep: 3}); err != nil {
		t.Fatal(err)
	}
	if err := cp.SweepBackups(ctx); err != nil {
		t.Fatal(err)
	}
	j = jobs()
	if len(j) != 1 || j[0].GetKind() != agentv1.BackupKind_BACKUP_KIND_BASE {
		t.Fatalf("base job %v", j)
	}
	if resp, err = svc.GetBackupURL(node, &agentv1.GetBackupURLRequest{Workload: "shop-db", Number: j[0].GetNumber()}); err != nil ||
		!strings.Contains(resp.GetUrl(), "/shop/production/db/base/") {
		t.Fatalf("base url %v %v", resp, err)
	}
	report(&agentv1.BackupStatus{Number: j[0].GetNumber(), State: agentv1.BackupState_BACKUP_STATE_SUCCEEDED, Size: 100,
		WalStart: "000000010000000000000002"})
	if _, err := svc.ShipWAL(context.WithValue(ctx, nodeIDKey{}, "n2"), &agentv1.ShipWALRequest{Workload: "shop-db"}); err == nil {
		t.Fatal("another node shipped")
	}
	if _, err := svc.ShipWAL(node, &agentv1.ShipWALRequest{Workload: "shop-db", Want: []string{"../x"}}); err == nil {
		t.Fatal("a bad name")
	}
	ship, err := svc.ShipWAL(node, &agentv1.ShipWALRequest{Workload: "shop-db", Want: []string{"000000010000000000000002", "000000010000000000000003"}})
	if err != nil || len(ship.GetUrls()) != 2 || !strings.Contains(ship.GetUrls()[0].GetUrl(), "/shop/production/db/wal/000000010000000000000002.gz") {
		t.Fatalf("ship %v %v", ship, err)
	}
	if _, err := svc.ShipWAL(node, &agentv1.ShipWALRequest{Workload: "shop-db", Shipped: []*agentv1.ShippedWAL{
		{Name: "000000010000000000000002", Size: 10, ArchivedAt: timestamppb.New(now.Add(2 * time.Minute))},
		{Name: "000000010000000000000003", Size: 10, ArchivedAt: timestamppb.New(now.Add(4 * time.Minute))},
	}}); err != nil {
		t.Fatal(err)
	}
	now = now.Add(10 * time.Minute)
	view, err := cp.PITR(ctx, "shop", "", "db")
	if err != nil || !view.On || view.Keep != 3 || view.From == nil || view.Until == nil || view.Segments != 2 {
		t.Fatalf("view %+v %v", view, err)
	}

	// Restore to a time: refused outside the window, then a new database
	// that waits for its volume, filled from the base and the log.
	early := view.From.Add(-time.Hour)
	if _, err := cp.RestoreToTime(ctx, "shop", "", "db", PITRRestoreRequest{Time: &early}); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("too early: %v", err)
	}
	target := now.Add(-7 * time.Minute)
	restored, err := cp.RestoreToTime(ctx, "shop", "", "db", PITRRestoreRequest{Name: "db-before", Time: &target})
	if err != nil || restored.Name != "db-before" || restored.RestoredFrom == nil || restored.RestoredFrom.Ready {
		t.Fatalf("restore %+v %v", restored.RestoredFrom, err)
	}
	var pitr *agentv1.Backup
	for _, b := range jobs() {
		if b.GetKind() == agentv1.BackupKind_BACKUP_KIND_PITR {
			pitr = b
		}
	}
	if pitr == nil || pitr.GetWorkload() != "shop-db-before" || pitr.GetTargetTime() == nil || pitr.GetMountPath() == "" ||
		len(pitr.GetVolumes()) != 1 || pitr.GetVolumes()[0].GetName() != "data" {
		t.Fatalf("pitr job %v", pitr)
	}
	if _, err := cp.SwitchDatabase(ctx, "shop", "", "db-before"); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("switch while restoring: %v", err)
	}
	resp, err = svc.GetBackupURL(node, &agentv1.GetBackupURLRequest{Workload: "shop-db-before", Number: pitr.GetNumber()})
	if err != nil || !strings.Contains(resp.GetUrl(), "/base/") || len(resp.GetWal()) != 2 {
		t.Fatalf("pitr files %v %v", resp, err)
	}
	report(&agentv1.BackupStatus{Workload: "shop-db-before", Number: pitr.GetNumber(), State: agentv1.BackupState_BACKUP_STATE_SUCCEEDED})
	switched, err := cp.SwitchDatabase(ctx, "shop", "", "db-before")
	if err != nil || len(switched) != 1 || switched[0] != "web" {
		t.Fatalf("switch %v %v", switched, err)
	}
	if _, err := cp.SwitchDatabase(ctx, "shop", "", "web"); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("switch to web: %v", err)
	}

	// A segment that never arrived: no time after it can be restored to until
	// the next base backup, which is made at once, and it says so.
	ends := now.Add(-6 * time.Minute)
	shipped := func(name string) {
		t.Helper()
		if _, err := svc.ShipWAL(node, &agentv1.ShipWALRequest{Workload: "shop-db", Shipped: []*agentv1.ShippedWAL{{Name: name, Size: 10, ArchivedAt: timestamppb.New(now)}}}); err != nil {
			t.Fatal(err)
		}
	}
	now = now.Add(20 * time.Minute)
	shipped("000000010000000000000005")
	alerts = nil
	db, _ = store.GetService(ctx, "shop", "", "db")
	if err := cp.drillConditions(ctx, db, nil, PITRBehind, func(rule, msg string) { alerts = append(alerts, rule+": "+msg) }); err != nil {
		t.Fatal(err)
	}
	if len(alerts) != 1 || !strings.HasPrefix(alerts[0], RulePITRBehind+": Part of shop/db's write-ahead log is missing") {
		t.Fatalf("alerts %v", alerts)
	}
	if err := cp.SweepBackups(ctx); err != nil {
		t.Fatal(err)
	}
	if j = jobs(); len(j) != 1 || j[0].GetKind() != agentv1.BackupKind_BACKUP_KIND_BASE {
		t.Fatalf("no new base backup: %v", j)
	}
	now = now.Add(time.Minute)
	report(&agentv1.BackupStatus{Number: j[0].GetNumber(), State: agentv1.BackupState_BACKUP_STATE_SUCCEEDED, WalStart: "000000010000000000000006"})
	now = now.Add(time.Minute)
	shipped("000000010000000000000006")
	between := now.Add(-5 * time.Minute)
	if _, err := cp.RestoreToTime(ctx, "shop", "", "db", PITRRestoreRequest{Time: &between}); !errors.Is(err, ErrInvalidArgument) || !strings.Contains(err.Error(), "is missing") {
		t.Fatalf("in the gap: %v", err)
	}
	// The last time before it replays all there is, and not past it.
	if restored, err = cp.RestoreToTime(ctx, "shop", "", "db", PITRRestoreRequest{Name: "db-early", Time: &ends}); err != nil || restored.RestoredFrom.Base == int(j[0].GetNumber()) {
		t.Fatalf("before the gap: %+v %v", restored.RestoredFrom, err)
	}
	early2, err := store.ListBackups(ctx, "shop", "", "db-early")
	if err != nil || len(early2) != 1 || early2[0].TargetTime != nil {
		t.Fatalf("job %+v %v", early2, err)
	}
}

// A backlog of log segments is removed bit by bit, and a storage that takes
// its time does not keep a pass going.
func TestPrunePITRIsBounded(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	cp := newControlPlane(t, func() time.Time { return now })
	ctx := context.Background()
	var mu sync.Mutex
	deleted, slow := 0, false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if r.Method != http.MethodDelete || !strings.Contains(r.URL.Path, "/wal/") {
			return
		}
		mu.Lock()
		wait := slow && deleted > 0
		mu.Unlock()
		if wait {
			<-r.Context().Done()
			return
		}
		mu.Lock()
		deleted++
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	if err := cp.store.AddJoinToken(ctx, state.JoinToken{ID: "tok", SecretHash: jointoken.HashSecret("s"), CreatedAt: now,
		ExpiresAt: now.Add(time.Hour), UsesLeft: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.store.EnrollNode(ctx, "tok", "s", now, state.Node{ID: "n1", EnrolledAt: now}); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.CreateProject(ctx, "shop"); err != nil {
		t.Fatal(err)
	}
	db, err := cp.PutService(ctx, "shop", "", workload.Spec{Name: "db"}, state.ServiceOptions{Database: &state.Database{Engine: "postgres", Version: "17"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cp.SetBackupStorage(ctx, state.BackupStorage{Endpoint: srv.URL, Bucket: "b", PathStyle: true, AccessKey: "AK", SecretKey: "SK"}); err != nil {
		t.Fatal(err)
	}
	// Recovery was on and is off: all of the log is old.
	var report state.WALReport
	for i := range 10 {
		name := fmt.Sprintf("0000000100000000000000%02X", i+1)
		report.Shipped = append(report.Shipped, state.WALSegment{Name: name, Key: state.WALKey(db.Service, name), Size: 1, ArchivedAt: now})
	}
	if err := cp.store.RecordWAL(ctx, db.ID, report, now); err != nil {
		t.Fatal(err)
	}
	now = now.Add(365 * 24 * time.Hour)
	defer func(n int, d time.Duration) { pitrPruneSegments, pitrPruneTime = n, d }(pitrPruneSegments, pitrPruneTime)
	left := func() int {
		t.Helper()
		_, segs, err := cp.store.ExpiredPITR(ctx, db.Service, now)
		if err != nil {
			t.Fatal(err)
		}
		return len(segs)
	}
	pitrPruneSegments = 4
	if err := cp.prunePITR(ctx); err != nil || left() != 6 || deleted != 4 {
		t.Fatalf("first pass: %v, %d left, %d deleted", err, left(), deleted)
	}
	// Out of time, it keeps what it did and is no error.
	pitrPruneTime, slow, deleted = 2*time.Second, true, 0
	if err := cp.prunePITR(ctx); err != nil || left() != 5 {
		t.Fatalf("a slow storage: %v, %d left", err, left())
	}
}
