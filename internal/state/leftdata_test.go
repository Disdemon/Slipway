package state

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Disdemon/DokForge/internal/seal"
	"github.com/Disdemon/DokForge/internal/workload"
)

func putDatabase(t *testing.T, s *PostgresStore, env, name string) Service {
	t.Helper()
	svc, _, err := s.PutService(ctx, "shop", env, workload.Spec{Name: name},
		ServiceOptions{PinnedNode: "n1", Database: &Database{Engine: EnginePostgres, Version: "17"}}, t0)
	if err != nil {
		t.Fatal(err)
	}
	return svc
}

func deployed(t *testing.T, s *PostgresStore, svc Service) Service {
	t.Helper()
	if _, err := s.FinishDeploy(ctx, svc.ID, svc.Deploy.Number, DeploySucceeded, "", t0); err != nil {
		t.Fatal(err)
	}
	svc, err := s.getServiceByID(ctx, s.pool, svc.ID)
	if err != nil {
		t.Fatal(err)
	}
	return svc
}

// A server is not removed while the only files of a service are on it, unless
// somebody names that service.
func TestDeleteNodeKeepsFiles(t *testing.T) {
	s := replicaSetup(t, 2)
	db := deployed(t, s, putDatabase(t, s, "", "db"))
	web, _, err := s.PutService(ctx, "shop", "", workload.Spec{Name: "web", Image: "nginx"}, ServiceOptions{}, t0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, "UPDATE services SET node_id = 'n1' WHERE id = $1", web.ID); err != nil {
		t.Fatal(err)
	}
	files, err := s.NodeFiles(ctx, "n1")
	if err != nil || len(files) != 1 || files[0].Label != db.Label() || !files[0].Database || files[0].BackedUpAt != nil {
		t.Fatalf("files %+v, %v", files, err)
	}
	for _, losing := range [][]string{nil, {"shop/other"}} {
		if _, err := s.DeleteNode(ctx, "n1", NodeRemoval{Losing: losing, Destroyed: true}); !errors.Is(err, ErrConflict) ||
			!strings.Contains(err.Error(), db.Label()) || !strings.Contains(err.Error(), "deleted with it") {
			t.Fatalf("losing %v: %v", losing, err)
		}
	}
	// One that came after somebody agreed is not covered by that.
	putDatabase(t, s, "", "later")
	if _, err := s.DeleteNode(ctx, "n1", NodeRemoval{Losing: []string{db.Label()}}); !errors.Is(err, ErrConflict) || strings.Contains(err.Error(), db.Label()) {
		t.Fatalf("with a newer database: %v", err)
	}
	if _, err := s.DeleteService(ctx, "shop", "", "later"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DeleteNode(ctx, "n1", NodeRemoval{Losing: []string{db.Label()}}); err != nil {
		t.Fatal(err)
	}
	if got := reload(t, s, "db"); got.NodeID != "" {
		t.Errorf("the database starts empty on %s", got.NodeID)
	}
	if got := reload(t, s, "web"); got.NodeID != "n2" {
		t.Errorf("web is on %q", got.NodeID)
	}
}

// A move back to older files leaves what was written since in one place only.
func TestDeleteNodeKeepsOldCopies(t *testing.T) {
	s, _ := moveSetup(t)
	svc := finishMove(t, s, "files", "n2")
	if files, err := s.NodeFiles(ctx, "n1"); err != nil || len(files) != 0 {
		t.Fatalf("an old copy counts: %+v, %v", files, err)
	}
	if _, err := s.pool.Exec(ctx, "UPDATE service_moves SET stray = true WHERE service_id = $1", svc.ID); err != nil {
		t.Fatal(err)
	}
	files, err := s.NodeFiles(ctx, "n1")
	if err != nil || len(files) != 1 || !files[0].OldCopy {
		t.Fatalf("files %+v, %v", files, err)
	}
	if _, err := s.DeleteNode(ctx, "n1", NodeRemoval{}); !errors.Is(err, ErrConflict) {
		t.Fatalf("removed: %v", err)
	}
}

// A database made again under the name of a deleted one begins empty, and the
// deleted one's files can be had back with its passwords.
func TestDeletedDatabaseLeavesItsFiles(t *testing.T) {
	s := replicaSetup(t, 2)
	first := deployed(t, s, putDatabase(t, s, "", "db"))
	old := first.Secrets["POSTGRES_PASSWORD"]
	if first.dataVolume() != "db-data" || old == "" {
		t.Fatalf("volume %q", first.dataVolume())
	}
	if _, err := s.DeleteService(ctx, "shop", "", "db"); err != nil {
		t.Fatal(err)
	}
	again := putDatabase(t, s, "", "db")
	if again.dataVolume() != "db-data-2" || again.Secrets["POSTGRES_PASSWORD"] == old {
		t.Fatalf("made again on %q", again.dataVolume())
	}
	// Setting it again, as dok up does, changes nothing about that.
	if same := putDatabase(t, s, "", "db"); same.dataVolume() != "db-data-2" || same.Deploy.Number != again.Deploy.Number {
		t.Fatalf("set again: %q, deploy %d", same.dataVolume(), same.Deploy.Number)
	}
	// It never ran, so it leaves nothing; but its volume may exist.
	if _, err := s.DeleteService(ctx, "shop", "", "db"); err != nil {
		t.Fatal(err)
	}
	list, err := s.LeftDatabases(ctx, "shop", "")
	if err != nil || len(list) != 1 || list[0].Name != "db" || list[0].NodeID != "n1" || list[0].Database.Version != "17" {
		t.Fatalf("left %+v, %v", list, err)
	}
	third := putDatabase(t, s, "", "db")
	if third.dataVolume() != "db-data-3" {
		t.Fatalf("third on %q", third.dataVolume())
	}

	var raw string
	if err := s.pool.QueryRow(ctx, "SELECT secrets::text FROM left_databases").Scan(&raw); err != nil || strings.Contains(raw, old) {
		t.Fatalf("its passwords are kept readable: %v", err)
	}
	id := list[0].ID
	if _, _, err := s.UseLeftDatabase(ctx, "shop", "", id, "", "", t0); !errors.Is(err, ErrConflict) {
		t.Fatalf("over the new one: %v", err)
	}
	if _, _, err := s.UseLeftDatabase(ctx, "shop", "", id, "old", "n2", t0); !errors.Is(err, ErrInvalid) {
		t.Fatalf("on a server without the files: %v", err)
	}
	if _, _, err := s.UseLeftDatabase(ctx, "shop", "", "left_nope", "old", "", t0); !errors.Is(err, ErrNotFound) {
		t.Fatalf("an unknown one: %v", err)
	}
	back, change, err := s.UseLeftDatabase(ctx, "shop", "", id, "old", "", t0)
	if err != nil {
		t.Fatal(err)
	}
	if back.dataVolume() != "db-data" || back.Secrets["POSTGRES_PASSWORD"] != old || back.NodeID != "n1" || !back.NeedsData || !slices.Equal(change.Nodes, []string{"n1"}) {
		t.Fatalf("back on %q of %s, needs its files %v", back.dataVolume(), back.NodeID, back.NeedsData)
	}
	if back = deployed(t, s, back); back.NeedsData {
		t.Error("it runs, and still must find its files")
	}
	if list, err := s.LeftDatabases(ctx, "shop", ""); err != nil || len(list) != 0 {
		t.Fatalf("still offered: %+v, %v", list, err)
	}
}

// Deleting an environment leaves the same as deleting its databases, for one
// made again under its name.
func TestDeletedEnvironmentLeavesItsFiles(t *testing.T) {
	s := replicaSetup(t, 1)
	for i, volume := range []string{"db-data", "db-data-2"} {
		if _, err := s.CreateEnvironment(ctx, "shop", "staging", "", t0); err != nil {
			t.Fatal(err)
		}
		db := deployed(t, s, putDatabase(t, s, "staging", "db"))
		if db.dataVolume() != volume {
			t.Fatalf("on %q, not %q", db.dataVolume(), volume)
		}
		if _, _, err := s.DeleteEnvironment(ctx, "shop", "staging"); err != nil {
			t.Fatal(err)
		}
		var left int
		if err := s.pool.QueryRow(ctx, "SELECT count(*) FROM left_databases WHERE environment = 'staging'").Scan(&left); err != nil || left != i+1 {
			t.Fatalf("%d left, %v", left, err)
		}
	}
}

func TestLeftDatabaseOfARemovedServer(t *testing.T) {
	for _, destroyed := range []bool{false, true} {
		s := replicaSetup(t, 2)
		deployed(t, s, putDatabase(t, s, "", "db"))
		if _, err := s.DeleteService(ctx, "shop", "", "db"); err != nil {
			t.Fatal(err)
		}
		if _, err := s.DeleteNode(ctx, "n1", NodeRemoval{Destroyed: destroyed}); err != nil {
			t.Fatal(err)
		}
		list, err := s.LeftDatabases(ctx, "shop", "")
		if err != nil || (len(list) == 0) != destroyed {
			t.Fatalf("destroyed %v: %+v, %v", destroyed, list, err)
		}
		if destroyed {
			continue
		}
		if _, _, err := s.UseLeftDatabase(ctx, "shop", "", list[0].ID, "", "", t0); !errors.Is(err, ErrInvalid) {
			t.Fatalf("nobody said where: %v", err)
		}
		// The same machine joined again as n3.
		enroll(t, s, "n3", t0)
		if svc, _, err := s.UseLeftDatabase(ctx, "shop", "", list[0].ID, "", "n3", t0); err != nil || svc.NodeID != "n3" || svc.dataVolume() != "db-data" {
			t.Fatalf("%+v, %v", svc.Spec.Volumes, err)
		}
	}
}

// addUpgrade records an upgrade of a database, 16 to 17, on n1.
func addUpgrade(t *testing.T, s *PostgresStore, svc Service, status UpgradeStatus, cleanup string) {
	t.Helper()
	var finished *time.Time
	if !status.Active() {
		finished = &t0
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO database_upgrades (service_id, number, id, node_id, practice, from_version, to_version, status, helper, helper_id,
			old_volume, new_volume, created_at, copying_at, finished_at, cleanup)
		VALUES ($1, 1, 'up1', 'n1', false, '16', '17', $2, 'db-next', 'svc-next', 'db-old', $3, $4, $4, $5, $6)`,
		svc.ID, string(status), svc.dataVolume(), t0, finished, cleanup); err != nil {
		t.Fatal(err)
	}
}

func TestOldVersionStaysOnItsServer(t *testing.T) {
	s := replicaSetup(t, 2)
	db := deployed(t, s, putDatabase(t, s, "", "db"))
	addUpgrade(t, s, db, UpgradeSucceeded, CopyKept)
	if got := reload(t, s, "db"); got.Upgrades[0].Away {
		t.Fatal("away from where it is")
	}
	if _, err := s.pool.Exec(ctx, "UPDATE services SET node_id = 'n2' WHERE id = $1", db.ID); err != nil {
		t.Fatal(err)
	}
	if got := reload(t, s, "db"); !got.Upgrades[0].Away {
		t.Fatal("not away")
	}
	if _, _, err := s.ReturnUpgrade(ctx, "shop", "", "db", t0); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "move it back there first") {
		t.Fatalf("went back to data on another server: %v", err)
	}
	// The data that stayed can still go, and with its server it does.
	if _, _, err := s.CleanUpgrade(ctx, "shop", "", "db", t0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DeleteNode(ctx, "n1", NodeRemoval{}); err != nil {
		t.Fatal(err)
	}
	if got := reload(t, s, "db"); got.Upgrades[0].Cleanup != "" {
		t.Errorf("waits for a server that is gone: %+v", got.Upgrades[0])
	}
}

func TestStuckUpgradeCanBeLeft(t *testing.T) {
	s := replicaSetup(t, 2)
	db := deployed(t, s, putDatabase(t, s, "", "db"))
	addUpgrade(t, s, db, UpgradeUndoing, "")
	if _, err := s.pool.Exec(ctx, "UPDATE database_upgrades SET old_volume = 'db-data', new_volume = 'db-data-2'"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Redeploy(ctx, "shop", "", "db", t0); !errors.Is(err, ErrConflict) {
		t.Fatalf("changed in the middle of it: %v", err)
	}
	if _, err := s.pool.Exec(ctx, "UPDATE deploys SET status = 'failed' WHERE service_id = $1", db.ID); err != nil {
		t.Fatal(err)
	}
	after, change, err := s.RetryUpgrade(ctx, db.ID, 1, t0)
	if err != nil || after.Deploy.Status != DeployPending || after.Deploy.Number != db.Deploy.Number+1 || !slices.Equal(change.Nodes, []string{"n1"}) {
		t.Fatalf("deploy %+v, %v, %v", after.Deploy, change, err)
	}
	if again, _, err := s.RetryUpgrade(ctx, db.ID, 1, t0); err != nil || again.Deploy.Number != after.Deploy.Number {
		t.Fatalf("tried again while it starts: %+v, %v", again.Deploy, err)
	}
	if _, err := s.pool.Exec(ctx, "UPDATE deploys SET status = 'failed' WHERE service_id = $1", db.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Redeploy(ctx, "shop", "", "db", t0); err != nil {
		t.Fatalf("nobody can change it: %v", err)
	}
	if _, err := s.pool.Exec(ctx, "UPDATE deploys SET status = 'failed' WHERE service_id = $1", db.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DeleteService(ctx, "shop", "", "db"); err != nil {
		t.Fatalf("nobody can delete it: %v", err)
	}
}

// Removing the server ends an upgrade on it, rather than leave it for good.
func TestDeleteNodeEndsUpgrades(t *testing.T) {
	s := replicaSetup(t, 2)
	db := deployed(t, s, putDatabase(t, s, "", "db"))
	addUpgrade(t, s, db, UpgradeUndoing, "")
	if _, err := s.DeleteNode(ctx, "n1", NodeRemoval{}); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	if _, err := s.DeleteNode(ctx, "n1", NodeRemoval{Losing: []string{db.Label()}}); err != nil {
		t.Fatal(err)
	}
	got := reload(t, s, "db")
	if got.ActiveUpgrade() != nil || got.Upgrades[0].Message != "Its server was removed." {
		t.Fatalf("%+v", got.Upgrades)
	}
}

// The copy of an upgrade never goes into a volume that was used before.
func TestFreshVolume(t *testing.T) {
	s := replicaSetup(t, 1)
	deployed(t, s, putDatabase(t, s, "", "db"))
	fresh := func(base string, n int) string {
		t.Helper()
		tx, err := s.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		name, err := s.freshVolume(ctx, tx, "shop", "", base, n)
		if err != nil {
			t.Fatal(err)
		}
		return name
	}
	if got := fresh("db-data", 2); got != "db-data-2" {
		t.Errorf("first upgrade into %s", got)
	}
	if _, err := s.pool.Exec(ctx, "INSERT INTO used_volumes VALUES ('shop-db-data-2', 'shop', 'production'), ('shop-x-data', 'shop-x', 'production') ON CONFLICT DO NOTHING"); err != nil {
		t.Fatal(err)
	}
	for n, want := range map[int]string{0: "db-data-3", 2: "db-data-3", 4: "db-data-4"} {
		if got := fresh("db-data", n); got != want {
			t.Errorf("from %d: %s, not %s", n, got, want)
		}
	}
	if got := fresh("x-data", 0); got != "x-data-2" {
		t.Errorf("a volume another project has on the server: %s", got)
	}
}

func TestPendingPasswords(t *testing.T) {
	s := replicaSetup(t, 1)
	db := deployed(t, s, putDatabase(t, s, "", "db"))
	next := map[string]string{"POSTGRES_PASSWORD": "the-new-one"}
	if err := s.PendPasswords(ctx, db, next); err != nil {
		t.Fatal(err)
	}
	if err := s.PendPasswords(ctx, db, map[string]string{"POSTGRES_PASSWORD": "another"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("the first ones are forgotten: %v", err)
	}
	var raw string
	if err := s.pool.QueryRow(ctx, "SELECT pending_passwords::text FROM services WHERE id = $1", db.ID).Scan(&raw); err != nil || strings.Contains(raw, "the-new-one") {
		t.Fatalf("kept readable: %v", err)
	}
	master, err := seal.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.RotateMasterKey(ctx, testMaster, master); err != nil {
		t.Fatal(err)
	}
	list, err := s.PasswordsPending(ctx)
	if err != nil || len(list) != 1 || !maps.Equal(list[0].PendingPasswords, next) {
		t.Fatalf("after the key changed: %v", err)
	}
	after, _, err := s.SetDatabasePasswords(ctx, "shop", "", "db", next, t0)
	if err != nil || after.Secrets["POSTGRES_PASSWORD"] != "the-new-one" {
		t.Fatal(err)
	}
	if list, err := s.PasswordsPending(ctx); err != nil || len(list) != 0 {
		t.Fatalf("still pending: %d, %v", len(list), err)
	}
}

func TestAddresses(t *testing.T) {
	s := replicaSetup(t, 2)
	for _, a := range []map[string]string{{"shop-web": "10.0.0.1", "shop-db": "10.0.0.2"}, {"shop-web": "10.0.0.3"}} {
		if err := s.SaveAddresses(ctx, "n1", a); err != nil {
			t.Fatal(err)
		}
		got, err := s.Addresses(ctx)
		if err != nil || len(got) != 1 || !maps.Equal(got["n1"], a) {
			t.Fatalf("%v, %v", got, err)
		}
	}
	if err := s.SaveAddresses(ctx, "gone", map[string]string{"shop-web": "10.0.0.1"}); err != nil {
		t.Fatalf("a server removed just now: %v", err)
	}
	if _, err := s.DeleteNode(ctx, "n1", NodeRemoval{}); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Addresses(ctx); err != nil || len(got) != 0 {
		t.Fatalf("%v, %v", got, err)
	}
}

// What was used and deleted before this release counts as used.
func TestUsedVolumesAreFilledIn(t *testing.T) {
	s := replicaSetup(t, 1)
	deployed(t, s, putDatabase(t, s, "", "db"))
	m, err := NewMigrator(s.Pool())
	if err != nil {
		t.Fatal(err)
	}
	// Back to before migration 0082, which fills them in.
	since := 0
	for _, mig := range m.migrations {
		if mig.Version >= 82 {
			since++
		}
	}
	if _, err := m.Down(ctx, since); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, "DELETE FROM used_volumes"); err != nil {
		t.Fatal(err)
	}
	for _, e := range []AuditEntry{
		{Action: "service.delete", Project: "shop", Target: "gone", Status: 204},
		{Action: "service.delete", Project: "shop", Environment: "staging", Target: "gone", Status: 204},
		{Action: "service.delete", Project: "shop", Target: "kept", Status: 409},
	} {
		e.At = t0
		if _, err := s.AppendAudit(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := m.Up(ctx); err != nil {
		t.Fatal(err)
	}
	rows, err := s.pool.Query(context.Background(), "SELECT volume FROM used_volumes ORDER BY volume")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			t.Fatal(err)
		}
		got = append(got, v)
	}
	if want := []string{"shop-db-data", "shop-gone-data", "shop-staging-gone-data"}; !slices.Equal(got, want) {
		t.Fatalf("used %q, not %q", got, want)
	}
}
