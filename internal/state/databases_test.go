package state

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Disdemon/DokForge/internal/workload"
)

func TestDatabaseNormalized(t *testing.T) {
	for _, tc := range []struct {
		in   Database
		want Database
		err  string
	}{
		{in: Database{Engine: "Postgres"}, want: Database{Engine: "postgres", Version: "17"}},
		{in: Database{Engine: "mysql", Version: "8.0"}, want: Database{Engine: "mysql", Version: "8.0"}},
		{in: Database{Engine: "redis", Backup: "Daily"}, want: Database{Engine: "redis", Version: "7.4", Backup: "daily", Keep: DefaultKeep}},
		{in: Database{Engine: "postgres", Keep: 3}, want: Database{Engine: "postgres", Version: "17"}},
		{in: Database{Engine: "mongo"}, err: "not one of"},
		{in: Database{Engine: "MongoDB"}, want: Database{Engine: "mongodb", Version: "8.0"}},
		{in: Database{Engine: "mongodb", Version: "5.0"}, want: Database{Engine: "mongodb", Version: "5.0"}},
		{in: Database{Engine: "mongodb", Version: "4.4"}, err: "use 5.0 or newer"},
		{in: Database{Engine: "mariadb", Version: "11.4"}, want: Database{Engine: "mariadb", Version: "11.4"}},
		{in: Database{Engine: "postgres", Version: "latest"}, err: "must be a version"},
		{in: Database{Engine: "postgres", Version: "17;rm"}, err: "must be a version"},
		{in: Database{Engine: "postgres", Backup: "monthly"}, err: "not hourly"},
		{in: Database{Engine: "postgres", Backup: "daily", Keep: -1}, err: "keep"},
	} {
		got, err := tc.in.Normalized()
		if tc.err != "" {
			if err == nil || !strings.Contains(err.Error(), tc.err) {
				t.Errorf("%+v: err %v, want %q", tc.in, err, tc.err)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Errorf("%+v = %+v, %v; want %+v", tc.in, got, err, tc.want)
		}
	}
}

func TestNewEngines(t *testing.T) {
	mongo := Database{Engine: EngineMongoDB, Version: "8.0"}
	env := mongo.DefaultEnv("docs")
	if want := "mongodb://${{docs.MONGO_INITDB_ROOT_USERNAME}}:${{docs.MONGO_INITDB_ROOT_PASSWORD}}@${{docs.DOKFORGE_PRIVATE_HOST}}:27017/${{docs.MONGO_INITDB_DATABASE}}?authSource=admin&replicaSet=rs0"; env["MONGO_URL"] != want {
		t.Errorf("MONGO_URL = %s", env["MONGO_URL"])
	}
	if env["MONGO_INITDB_ROOT_PASSWORD"] != "" || env["MONGO_REPLICA_KEY"] != "" || !mongo.IsDatabaseSecret("MONGO_REPLICA_KEY") {
		t.Errorf("passwords are not secrets: %v", env)
	}
	if mongo.Image() != "mongo:8.0" || mongo.DataPath() != "/data/db" || len(mongo.Command()) != 3 {
		t.Errorf("image %s, path %s, command %q", mongo.Image(), mongo.DataPath(), mongo.Command())
	}
	maria := Database{Engine: EngineMariaDB, Version: "11.8"}
	if want := "mysql://${{shop-db.MARIADB_USER}}:${{shop-db.MARIADB_PASSWORD}}@${{shop-db.DOKFORGE_PRIVATE_HOST}}:3306/${{shop-db.MARIADB_DATABASE}}"; maria.DefaultEnv("shop-db")["DATABASE_URL"] != want {
		t.Errorf("DATABASE_URL = %s", maria.DefaultEnv("shop-db")["DATABASE_URL"])
	}
	if backupExt(EngineMongoDB) != ".archive.gz" || backupExt(EngineMariaDB) != ".sql.gz" {
		t.Error("backup file names")
	}

	for _, c := range []struct {
		from, to Database
		err      string
	}{
		{Database{Engine: EngineMongoDB, Version: "7.0"}, Database{Engine: EngineMongoDB, Version: "8.0"}, ""},
		{Database{Engine: EngineMongoDB, Version: "8.0"}, Database{Engine: EngineMongoDB, Version: "8.2"}, ""},
		{Database{Engine: EngineMongoDB, Version: "6.0"}, Database{Engine: EngineMongoDB, Version: "8.0"}, "go to 7 first"},
		{Database{Engine: EngineMongoDB, Version: "8.0"}, Database{Engine: EngineMongoDB, Version: "7.0"}, "older major"},
		{Database{Engine: EngineMySQL, Version: "8.4"}, Database{Engine: EngineMariaDB, Version: "11.8"}, "cannot become"},
	} {
		err := checkDatabaseChange(&c.from, &c.to)
		if (c.err == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), c.err)) {
			t.Errorf("%v -> %v: %v, want %q", c.from, c.to, err, c.err)
		}
	}
}

func TestPassword(t *testing.T) {
	seen := map[string]bool{}
	for range 50 {
		p := password()
		if len(p) != 32 || strings.Trim(p, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789") != "" || seen[p] {
			t.Fatalf("password %q", p)
		}
		seen[p] = true
	}
}

func TestDatabases(t *testing.T) {
	s := openStore(t)
	enroll(t, s, "n1", t0)
	if _, err := s.CreateProject(ctx, "shop", t0); err != nil {
		t.Fatal(err)
	}

	// A Postgres database: its image, volume, health check, user and
	// passwords come from DokForge.
	db, _, err := s.PutService(ctx, "shop", "", workload.Spec{Name: "db"}, ServiceOptions{Database: &Database{Engine: "postgres"}}, t0)
	if err != nil {
		t.Fatal(err)
	}
	pw := db.Secrets["POSTGRES_PASSWORD"]
	switch {
	case db.Database == nil || *db.Database != (Database{Engine: "postgres", Version: "17"}):
		t.Fatalf("database %+v", db.Database)
	case db.Spec.Image != "postgres:17" || db.Spec.Health == nil || db.Spec.Health.Port != 5432:
		t.Fatalf("spec %+v", db.Spec)
	case !slices.Equal(db.Spec.Volumes, []workload.Volume{{Name: db.Name + "-data", Path: "/var/lib/postgresql/data"}}):
		t.Fatalf("volumes %+v", db.Spec.Volumes)
	case len(pw) != 32 || db.Spec.Env["POSTGRES_PASSWORD"] != "":
		t.Fatalf("password %q, env %v", pw, db.Spec.Env)
	case db.Workload().Env["DATABASE_URL"] != "postgresql://app:"+pw+"@db.shop.internal:5432/app":
		t.Fatalf("url %q", db.Workload().Env["DATABASE_URL"])
	case db.NodeID != "n1":
		t.Fatal("not placed")
	}
	if raw, _ := json.Marshal(db); strings.Contains(string(raw), pw) {
		t.Fatal("the password is in the API")
	}

	// Another service refers to its URL.
	web, _, err := s.PutService(ctx, "shop", "", workload.Spec{Name: "web", Image: "acme/web:1",
		Env: map[string]string{"DATABASE_URL": "${{db.DATABASE_URL}}"}}, ServiceOptions{}, t0)
	if err != nil || web.Workload().Env["DATABASE_URL"] != "postgresql://app:"+pw+"@db.shop.internal:5432/app" {
		t.Fatalf("web %v %v", web.Workload().Env, err)
	}

	// Changed without the database option, it stays a database, keeps its
	// passwords, and a variable can be changed; its image cannot.
	spec := db.Spec
	spec.Env = map[string]string{"POSTGRES_DB": "shop"}
	db, _, err = s.PutService(ctx, "shop", "", spec, ServiceOptions{}, t0)
	if err != nil || db.Database == nil || db.Secrets["POSTGRES_PASSWORD"] != pw || db.Spec.Env["POSTGRES_USER"] != "app" ||
		db.Workload().Env["DATABASE_URL"] != "postgresql://app:"+pw+"@db.shop.internal:5432/shop" {
		t.Fatalf("changed db %+v %v", db, err)
	}
	spec.Image = "postgres:16"
	if _, _, err := s.PutService(ctx, "shop", "", spec, ServiceOptions{}, t0); !errors.Is(err, ErrInvalid) {
		t.Fatalf("image changed: %v", err)
	}
	spec.Image = ""
	if _, _, err := s.PutService(ctx, "shop", "", spec, ServiceOptions{Database: &Database{Engine: "postgres", Version: "18"}}, t0); !errors.Is(err, ErrInvalid) {
		t.Fatalf("major upgrade: %v", err)
	}
	if _, _, err := s.PutService(ctx, "shop", "", spec, ServiceOptions{Database: &Database{Engine: "mysql"}}, t0); !errors.Is(err, ErrInvalid) {
		t.Fatalf("engine changed: %v", err)
	}
	if _, _, err := s.PutService(ctx, "shop", "", workload.Spec{Name: "web"}, ServiceOptions{Database: &Database{Engine: "redis"}}, t0); !errors.Is(err, ErrConflict) {
		t.Fatalf("web made a database: %v", err)
	}

	// A password removed is kept; it is the database's.
	db, _, err = s.SetEnv(ctx, "shop", "", "db", EnvChange{Secrets: map[string]*string{"POSTGRES_PASSWORD": nil, "EXTRA": strPtr("x")}}, t0)
	if err != nil || db.Secrets["POSTGRES_PASSWORD"] != pw || db.Secrets["EXTRA"] != "x" {
		t.Fatalf("set env %v %v", db.SecretKeys, err)
	}

	// Redis and MySQL.
	r, _, err := s.PutService(ctx, "shop", "", workload.Spec{Name: "cache"}, ServiceOptions{Database: &Database{Engine: "redis"}}, t0)
	if err != nil || r.Spec.Image != "redis:7.4" || len(r.Spec.Command) == 0 ||
		r.Workload().Env["REDIS_URL"] != "redis://default:"+r.Secrets["REDIS_PASSWORD"]+"@cache.shop.internal:6379" {
		t.Fatalf("redis %+v %v", r, err)
	}
	m, _, err := s.PutService(ctx, "shop", "", workload.Spec{Name: "legacy"}, ServiceOptions{Database: &Database{Engine: "mysql"}}, t0)
	if err != nil || len(m.Secrets) != 2 || m.Spec.Volumes[0].Path != "/var/lib/mysql" {
		t.Fatalf("mysql %+v %v", m, err)
	}

	// A copy is empty, has its own passwords, and no schedule. Changing
	// only the schedule is saved, and makes no deploy.
	before := db.Deploy.Number
	if db, _, err = s.PutService(ctx, "shop", "", db.Spec, ServiceOptions{Database: &Database{Engine: "postgres", Backup: "daily"}}, t0); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.GetService(ctx, "shop", "", "db"); got.Database.Backup != "daily" || got.Deploy.Number != before {
		t.Fatalf("schedule not saved: %+v, deploy %d", got.Database, got.Deploy.Number)
	}
	out, err := s.CreateEnvironment(ctx, "shop", "staging", "production", t0)
	if err != nil {
		t.Fatal(err)
	}
	var copied Service
	for _, svc := range out.Services {
		if svc.Name == "db" {
			copied = svc
		}
	}
	if copied.Database == nil || copied.Database.Backup != "" || copied.Secrets["POSTGRES_PASSWORD"] == pw ||
		len(copied.Secrets["POSTGRES_PASSWORD"]) != 32 || copied.Secrets["EXTRA"] != "" {
		t.Fatalf("copied %+v", copied)
	}
	notes := strings.Join(out.Notes, "\n")
	if strings.Contains(notes, "POSTGRES_PASSWORD") || !strings.Contains(notes, "EXTRA") || !strings.Contains(notes, "empty postgres database") {
		t.Fatalf("notes %q", notes)
	}
}

func TestBackups(t *testing.T) {
	s := openStore(t)
	enroll(t, s, "n1", t0)
	if _, err := s.CreateProject(ctx, "shop", t0); err != nil {
		t.Fatal(err)
	}
	db, _, err := s.PutService(ctx, "shop", "", workload.Spec{Name: "db"},
		ServiceOptions{Database: &Database{Engine: "postgres", Backup: "daily", Keep: 2}}, t0)
	if err != nil {
		t.Fatal(err)
	}
	put(t, s, "shop", workload.Spec{Name: "web", Image: "nginx"}, "")

	manual := BackupRequest{Kind: KindBackup}
	if _, _, err := s.QueueBackup(ctx, "shop", "", "db", manual, t0); !errors.Is(err, ErrInvalid) {
		t.Fatalf("no storage yet: %v", err)
	}
	if _, err := s.SaveBackupStorage(ctx, BackupStorage{Endpoint: "s3.example.com", Bucket: "b", AccessKey: "a", SecretKey: "s"}, t0); !errors.Is(err, ErrInvalid) {
		t.Fatalf("endpoint without a scheme: %v", err)
	}
	st, err := s.SaveBackupStorage(ctx, BackupStorage{Endpoint: "https://s3.example.com/", Bucket: "b", Prefix: "/dokforge", AccessKey: "a", SecretKey: "s"}, t0)
	if err != nil || st.Region != "us-east-1" || st.Prefix != "dokforge/" || st.Endpoint != "https://s3.example.com" {
		t.Fatalf("storage %+v %v", st, err)
	}
	if st, err = s.SaveBackupStorage(ctx, BackupStorage{Endpoint: "https://s3.example.com", Bucket: "c", AccessKey: "a"}, t0); err != nil || st.SecretKey != "s" {
		t.Fatalf("an empty secret key keeps the stored one: %+v %v", st, err)
	}
	if raw, _ := json.Marshal(st); strings.Contains(string(raw), `"s"`) {
		t.Fatalf("secret key in the API: %s", raw)
	}

	if _, _, err := s.QueueBackup(ctx, "shop", "", "web", manual, t0); !errors.Is(err, ErrInvalid) {
		t.Fatalf("web is not a database: %v", err)
	}
	gen := generation(t, s, "n1")
	b, change, err := s.QueueBackup(ctx, "shop", "", "db", manual, t0)
	if err != nil || b.Number != 1 || b.Key != "shop/production/db/20261209T120000Z-1.dump.gz" || !slices.Equal(change.Nodes, []string{"n1"}) ||
		generation(t, s, "n1") != gen+1 {
		t.Fatalf("queued %+v %v %v", b, change, err)
	}
	if _, _, err := s.QueueBackup(ctx, "shop", "", "db", manual, t0); !errors.Is(err, ErrConflict) {
		t.Fatalf("a second at once: %v", err)
	}
	jobs, err := s.ActiveBackups(ctx, "n1")
	if err != nil || len(jobs) != 1 || jobs[0] != (BackupJob{Workload: "shop-db", Number: 1, Kind: KindBackup, Engine: "postgres"}) {
		t.Fatalf("jobs %+v %v", jobs, err)
	}
	if _, err := s.BackupFor(ctx, "n2", "shop-db", 1); !errors.Is(err, ErrNotFound) {
		t.Fatalf("another node's: %v", err)
	}

	// Restoring needs a finished backup.
	if _, err := s.UpdateBackup(ctx, "n1", "shop-db", 1, BackupUpdate{Status: BackupRunning}, t0); err != nil {
		t.Fatal(err)
	}
	out, err := s.UpdateBackup(ctx, "n1", "shop-db", 1, BackupUpdate{Status: BackupSucceeded, Size: 1234}, t0.Add(time.Minute))
	if err != nil || !out.Settled || out.Backup.Size != 1234 || out.Service.Name != "db" || len(out.Change.Nodes) != 1 {
		t.Fatalf("settled %+v %v", out, err)
	}
	if out, err = s.UpdateBackup(ctx, "n1", "shop-db", 1, BackupUpdate{Status: BackupFailed}, t0); err != nil || out.Settled || out.Backup.Status != BackupSucceeded {
		t.Fatalf("finished is final: %+v %v", out, err)
	}
	if _, _, err := s.QueueBackup(ctx, "shop", "", "db", BackupRequest{Kind: KindRestore, RestoreOf: 9}, t0); !errors.Is(err, ErrNotFound) {
		t.Fatalf("restore of none: %v", err)
	}
	r, _, err := s.QueueBackup(ctx, "shop", "", "db", BackupRequest{Kind: KindRestore, RestoreOf: 1}, t0)
	if err != nil || r.Number != 2 || r.Key != b.Key || r.RestoreOf != 1 {
		t.Fatalf("restore %+v %v", r, err)
	}
	if _, _, err := s.QueueBackup(ctx, "shop", "", "db", BackupRequest{Kind: KindRestore, RestoreOf: 2}, t0); !errors.Is(err, ErrConflict) {
		t.Fatalf("while restoring: %v", err)
	}
	if _, err := s.UpdateBackup(ctx, "n1", "shop-db", 2, BackupUpdate{Status: BackupFailed, Message: "no"}, t0); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.QueueBackup(ctx, "shop", "", "db", BackupRequest{Kind: KindRestore, RestoreOf: 2}, t0); !errors.Is(err, ErrInvalid) {
		t.Fatalf("restore of a restore: %v", err)
	}

	// Scheduled: due when none was made within a day.
	now := t0.Add(time.Hour)
	for i := range 3 {
		due, err := s.DueBackups(ctx, now)
		if err != nil || len(due) != 1 || due[0].Name != "db" {
			t.Fatalf("due %d: %+v %v", i, due, err)
		}
		b, _, err := s.QueueBackup(ctx, "shop", "", "db", BackupRequest{Kind: KindBackup, Trigger: BackupSchedule}, now)
		if err != nil {
			t.Fatal(err)
		}
		if due, _ := s.DueBackups(ctx, now); len(due) != 0 {
			t.Fatalf("due while running: %+v", due)
		}
		if _, err := s.UpdateBackup(ctx, "n1", "shop-db", b.Number, BackupUpdate{Status: BackupSucceeded}, now); err != nil {
			t.Fatal(err)
		}
		if due, _ := s.DueBackups(ctx, now.Add(23*time.Hour)); len(due) != 0 {
			t.Fatalf("due within the day: %+v", due)
		}
		now = now.Add(24 * time.Hour)
	}
	expired, err := s.ExpiredBackups(ctx, db.ID, 2)
	if err != nil || len(expired) != 1 || expired[0].Number != 3 {
		t.Fatalf("expired %+v %v", expired, err)
	}
	if err := s.DeleteBackupRecord(ctx, db.ID, 3); err != nil {
		t.Fatal(err)
	}
	list, err := s.ListBackups(ctx, "shop", "", "db")
	if err != nil || len(list) != 4 || list[0].Number != 5 {
		t.Fatalf("list %+v %v", list, err)
	}

	// One that failed is tried again after half an hour, three times, and then
	// at its next turn.
	try := func(at time.Time, due bool) {
		t.Helper()
		list, err := s.DueBackups(ctx, at)
		if err != nil || (len(list) == 1) != due {
			t.Fatalf("at %v: due %+v %v", at, list, err)
		}
		if !due {
			return
		}
		b, _, err := s.QueueBackup(ctx, "shop", "", "db", BackupRequest{Kind: KindBackup, Trigger: BackupSchedule}, at)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.UpdateBackup(ctx, "n1", "shop-db", b.Number, BackupUpdate{Status: BackupFailed}, at); err != nil {
			t.Fatal(err)
		}
	}
	at := now
	try(at, true)
	for range 3 {
		try(at.Add(BackupRetry-time.Minute), false)
		at = at.Add(BackupRetry)
		try(at, true)
	}
	try(at.Add(23*time.Hour), false)
	now = at.Add(24 * time.Hour)
	try(now, true)
	now = now.Add(BackupRetry)
	done, _, err := s.QueueBackup(ctx, "shop", "", "db", BackupRequest{Kind: KindBackup, Trigger: BackupSchedule}, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateBackup(ctx, "n1", "shop-db", done.Number, BackupUpdate{Status: BackupSucceeded, Databases: []string{"app", "stats"}}, now); err != nil {
		t.Fatal(err)
	}
	try(now.Add(23*time.Hour), false)

	// It says which databases it holds, and so does a restore of it.
	again, _, err := s.QueueBackup(ctx, "shop", "", "db", BackupRequest{Kind: KindRestore, RestoreOf: done.Number}, now)
	if err != nil || !slices.Equal(again.Databases, []string{"app", "stats"}) {
		t.Fatalf("restore %+v %v", again, err)
	}
	if got, _ := s.GetBackup(ctx, "shop", "", "db", done.Number); !slices.Equal(got.Databases, again.Databases) {
		t.Fatalf("backup %+v", got)
	}
	if _, err := s.UpdateBackup(ctx, "n1", "shop-db", again.Number, BackupUpdate{Status: BackupSucceeded}, now); err != nil {
		t.Fatal(err)
	}

	// A backup its node never finishes fails.
	stuck, _, err := s.QueueBackup(ctx, "shop", "", "db", manual, now)
	if err != nil {
		t.Fatal(err)
	}
	change, err = s.FailStaleBackups(ctx, now.Add(time.Hour), now.Add(time.Hour))
	if err != nil || !slices.Equal(change.Nodes, []string{"n1"}) {
		t.Fatalf("stale %v %v", change, err)
	}
	if got, _ := s.GetBackup(ctx, "shop", "", "db", stuck.Number); got.Status != BackupFailed || got.Message == "" {
		t.Fatalf("stale backup %+v", got)
	}
}

// Volumes are shared by name within an environment, so each database has
// its own; one made when they were all called data keeps that one.
func TestDatabaseVolumes(t *testing.T) {
	s := openStore(t)
	enroll(t, s, "n1", t0)
	if _, err := s.CreateProject(ctx, "shop", t0); err != nil {
		t.Fatal(err)
	}
	volume := func(name string) string {
		t.Helper()
		svc, err := s.GetService(ctx, "shop", "", name)
		if err != nil || len(svc.Spec.Volumes) != 1 {
			t.Fatalf("%s: %v %+v", name, err, svc.Spec.Volumes)
		}
		return svc.Spec.Volumes[0].Name
	}
	for _, db := range []struct{ name, engine string }{{"db", "postgres"}, {"cache", "redis"}} {
		if _, _, err := s.PutService(ctx, "shop", "", workload.Spec{Name: db.name}, ServiceOptions{Database: &Database{Engine: db.engine}}, t0); err != nil {
			t.Fatal(err)
		}
	}
	if v, w := volume("db"), volume("cache"); v != "db-data" || w != "cache-data" {
		t.Fatalf("volumes %s and %s", v, w)
	}

	// An older database keeps the volume its data is in, through a change.
	if _, err := s.pool.Exec(ctx, `UPDATE services SET spec = jsonb_set(spec, '{volumes,0,name}', '"data"') WHERE name = 'db'`); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.PutService(ctx, "shop", "", workload.Spec{Name: "db", Env: map[string]string{"TZ": "UTC"}}, ServiceOptions{}, t0); err != nil {
		t.Fatal(err)
	}
	if v := volume("db"); v != DatabaseVolume {
		t.Fatalf("older database moved to %s", v)
	}
}

// A new MongoDB's setup cannot hang, and a public one's command is as it was,
// so an upgrade does not restart it.
func TestMongoStart(t *testing.T) {
	d := Database{Engine: EngineMongoDB}
	if c := d.Command()[2]; !strings.Contains(c, "(until timeout -k 5 60 mongosh --quiet") {
		t.Error(c)
	}
	if c := d.tlsCommand()[2]; !strings.Contains(c, "(until mongosh --quiet") || !strings.Contains(c, "--tlsMode") {
		t.Error(c)
	}
}

// A server does one backup at a time: one that waited for another, or that
// began late, is not given up for that.
func TestStaleBackups(t *testing.T) {
	s := openStore(t)
	enroll(t, s, "n1", t0)
	if _, err := s.CreateProject(ctx, "shop", t0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveBackupStorage(ctx, BackupStorage{Endpoint: "https://s3.example.com", Bucket: "b", AccessKey: "a", SecretKey: "s"}, t0); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"db", "stats"} {
		if _, _, err := s.PutService(ctx, "shop", "", workload.Spec{Name: name}, ServiceOptions{Database: &Database{Engine: "postgres"}}, t0); err != nil {
			t.Fatal(err)
		}
		if _, _, err := s.QueueBackup(ctx, "shop", "", name, BackupRequest{Kind: KindBackup}, t0); err != nil {
			t.Fatal(err)
		}
	}
	report := func(name string, status BackupStatus, at time.Time) {
		t.Helper()
		if _, err := s.UpdateBackup(ctx, "n1", "shop-"+name, 1, BackupUpdate{Status: status}, at); err != nil {
			t.Fatal(err)
		}
	}
	const limit = 6 * time.Hour
	check := func(at time.Time, db, stats BackupStatus) {
		t.Helper()
		if _, err := s.FailStaleBackups(ctx, at.Add(-limit), at); err != nil {
			t.Fatal(err)
		}
		for name, want := range map[string]BackupStatus{"db": db, "stats": stats} {
			if b, err := s.GetBackup(ctx, "shop", "", name, 1); err != nil || b.Status != want {
				t.Fatalf("%s at %v: %s, want %s (%v)", name, at, b.Status, want, err)
			}
		}
	}
	report("db", BackupRunning, t0.Add(time.Hour))
	check(t0.Add(limit+30*time.Minute), BackupRunning, BackupQueued)
	report("db", BackupSucceeded, t0.Add(limit+40*time.Minute))
	report("stats", BackupRunning, t0.Add(limit+40*time.Minute))
	// Reported again, as after a restart: it began when it began.
	report("stats", BackupRunning, t0.Add(limit+2*time.Hour))
	check(t0.Add(2*limit+30*time.Minute), BackupSucceeded, BackupRunning)
	check(t0.Add(2*limit+41*time.Minute), BackupSucceeded, BackupFailed)
}
