package backup

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/docker"
	"github.com/Disdemon/DokForge/internal/reconcile"
)

func TestVerdict(t *testing.T) {
	c := func(o, r uint64) *agentv1.BackupCounts { return &agentv1.BackupCounts{Objects: o, Rows: r} }
	cases := []struct {
		expect, got *agentv1.BackupCounts
		err         string
	}{
		{nil, c(0, 0), ""},
		{c(3, 1000), c(3, 1000), ""},
		{c(3, 1000), c(3, 950), ""},
		{c(3, 1000), c(3, 1100), ""},
		{c(3, 5), c(3, 0), "has no rows; the backup had 5"},
		{c(3, 1000), c(2, 1000), "the backup had 3 tables, the restored copy has 2"},
		{c(3, 1000), c(3, 800), "has 800 rows, the backup had 1000: more than 10% apart"},
		{c(0, 0), c(0, 0), ""},
		{c(1, 0), c(1, 9), ""},
	}
	for _, tc := range cases {
		err := verdict("postgres", tc.expect, tc.got)
		if (tc.err == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), tc.err)) {
			t.Errorf("verdict(%v, %v) = %v, want %q", tc.expect, tc.got, err, tc.err)
		}
	}
	if err := verdict("mongodb", c(2, 10), c(1, 10)); err == nil || !strings.Contains(err.Error(), "2 collections") {
		t.Errorf("mongodb: %v", err)
	}
}

func TestPassesAndCounts(t *testing.T) {
	for out, want := range map[string]bool{
		"t\n": true, "true": true, "1": true, "42\n": true, "0.5": true, " 7 \nmore": true,
		"f": false, "0": false, "-1": false, "": false, "(nil)": false, "false": false, "orders": false,
	} {
		if got := passes(out); got != want {
			t.Errorf("passes(%q) = %v", out, got)
		}
	}
	if c, err := parseCounts("SET\n12 3400\n"); err != nil || c.GetObjects() != 12 || c.GetRows() != 3400 {
		t.Errorf("parse %v %v", c, err)
	}
	for _, bad := range []string{"", "12", "a b", "1 2 3"} {
		if _, err := parseCounts(bad); err == nil {
			t.Errorf("parse %q passed", bad)
		}
	}
}

func TestLabelStart(t *testing.T) {
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	add := func(name, body string) {
		tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(body))})
		io.WriteString(tw, body)
	}
	add("PG_VERSION", "17\n")
	add("backup_label", "START WAL LOCATION: 0/2000028 (file 000000010000000000000002)\nCHECKPOINT LOCATION: 0/2000080\n")
	add("base/1/1259", strings.Repeat("x", 4096))
	tw.Close()
	if got := labelStart(bytes.NewReader(b.Bytes())); got != "000000010000000000000002" {
		t.Fatalf("start %q", got)
	}
	if got := labelStart(strings.NewReader("not a tar")); got != "" {
		t.Fatalf("garbage %q", got)
	}
}

// drillDocker plays a database container: execs answer by what they run.
type fakeDrillDocker struct {
	fakeVolumeDocker
	mu       sync.Mutex
	execs    []string
	envs     map[string][]string
	created  []docker.ContainerConfig
	removed  []string
	copies   map[string][]byte
	answers  func(cmd string) (int, string)
	started  []string
	notReady int
}

func (d *fakeDrillDocker) ListContainers(_ context.Context, labels map[string]string) ([]docker.Container, error) {
	switch {
	case labels[LabelDrill] != "":
		return []docker.Container{{ID: "leftover", State: "exited"}}, nil
	case labels["dokforge.workload"] == "shop-db":
		return []docker.Container{{ID: "live", State: "running"}}, nil
	}
	return nil, nil
}

func (d *fakeDrillDocker) Exec(_ context.Context, id string, cmd, env []string, stdout, stderr io.Writer) (int, error) {
	d.mu.Lock()
	line := id + ": " + strings.Join(cmd, " ")
	d.execs = append(d.execs, line)
	if d.envs == nil {
		d.envs = map[string][]string{}
	}
	d.envs[line] = env
	if strings.Contains(line, "SELECT 1") && d.notReady > 0 {
		d.notReady--
		d.mu.Unlock()
		return 2, nil
	}
	d.mu.Unlock()
	code, out := d.answers(line)
	if code != 0 {
		io.WriteString(stderr, out)
		return code, nil
	}
	io.WriteString(stdout, out)
	return 0, nil
}

func (d *fakeDrillDocker) CopyFile(_ context.Context, id, dir, name string, size int64, r io.Reader) error {
	b, _ := io.ReadAll(r)
	if int64(len(b)) != size {
		return errors.New("size")
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.copies == nil {
		d.copies = map[string][]byte{}
	}
	d.copies[id+":"+dir+"/"+name] = b
	return nil
}

func (d *fakeDrillDocker) CreateContainer(_ context.Context, name string, cfg docker.ContainerConfig) (string, error) {
	d.created = append(d.created, cfg)
	return "copy", nil
}

func (d *fakeDrillDocker) StartContainer(_ context.Context, id string) error {
	d.started = append(d.started, id)
	return nil
}

func (d *fakeDrillDocker) StopContainer(context.Context, string, time.Duration) error { return nil }

func (d *fakeDrillDocker) RemoveContainerVolumes(_ context.Context, id string) error {
	d.removed = append(d.removed, id)
	return nil
}

// store serves a bucket of gzipped objects, and takes uploads.
func store(t *testing.T, objects map[string][]byte) (string, *sync.Map) {
	got := &sync.Map{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			b, ok := objects[r.URL.Path]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Write(b)
		case http.MethodPut:
			b, _ := io.ReadAll(r.Body)
			got.Store(r.URL.Path, b)
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL, got
}

func drillRunner(t *testing.T, d *fakeDrillDocker, url string, jobs ...*agentv1.Backup) *Runner {
	ds := &agentv1.DesiredState{Backups: jobs}
	return &Runner{
		Docker:  d,
		Current: func() *agentv1.DesiredState { return ds },
		Changed: func() <-chan struct{} { return make(chan struct{}) },
		URL: func(_ context.Context, workload string, number uint64) (string, error) {
			return url + "/obj?X-Amz-Signature=x", nil
		},
		Upload: func(context.Context, string, uint64, int64) (*agentv1.GetBackupURLResponse, error) {
			return &agentv1.GetBackupURLResponse{Url: url + "/obj?X-Amz-Signature=x"}, nil
		},
		TempDir: t.TempDir(),
	}
}

func TestDrill(t *testing.T) {
	url, _ := store(t, map[string][]byte{"/obj": gz("PGDMP data")})
	d := &fakeDrillDocker{notReady: 2}
	check := "0"
	d.answers = func(cmd string) (int, string) {
		switch {
		case strings.Contains(cmd, "DOKFORGE_SQL"):
			return 0, "3 118\n"
		case strings.Contains(cmd, "DOKFORGE_CHECK"):
			return 0, check + "\n"
		}
		return 0, ""
	}
	job := &agentv1.Backup{Workload: "shop-db", Number: 5, Engine: "postgres", Kind: agentv1.BackupKind_BACKUP_KIND_DRILL,
		Image: "postgres:17", Env: map[string]string{"POSTGRES_USER": "shop", "POSTGRES_DB": "app"}, SecretEnv: []string{"POSTGRES_PASSWORD"},
		Check: "SELECT count(*) FROM orders", Expect: &agentv1.BackupCounts{Objects: 3, Rows: 120}}
	r := drillRunner(t, d, url, job)
	ctx := context.Background()
	r.Pass(ctx)
	st := r.Statuses()[0]
	// The check returned 0: the drill fails, with what the copy held.
	if st.GetState() != agentv1.BackupState_BACKUP_STATE_FAILED || !strings.Contains(st.GetMessage(), "the check returned 0") ||
		st.GetCounts().GetRows() != 118 {
		t.Fatalf("status %v", st)
	}
	// The copy: the database's image, no network, capped, its own password,
	// the leftover from before removed first and the copy after.
	cfg := d.created[0]
	if cfg.Image != "postgres:17" || cfg.HostConfig.NetworkMode != "none" || cfg.HostConfig.Memory != drillMemory || cfg.Cmd != nil ||
		!slices.Contains(cfg.Env, "POSTGRES_USER=shop") || cfg.Labels[LabelDrill] != "shop-db" {
		t.Fatalf("copy %+v", cfg)
	}
	pw := ""
	for _, e := range cfg.Env {
		if v, ok := strings.CutPrefix(e, "POSTGRES_PASSWORD="); ok {
			pw = v
		}
	}
	if len(pw) != 32 {
		t.Fatalf("password %q", pw)
	}
	if !slices.Equal(d.removed, []string{"leftover", "copy"}) {
		t.Fatalf("removed %v", d.removed)
	}
	// It waited for the copy, restored into it, counted it and ran the check
	// with the check in its environment; the live database was not touched.
	if string(d.copies["copy:/tmp/dokforge-restore.dump"]) != "PGDMP data" {
		t.Fatalf("copies %v", d.copies)
	}
	var restored, checked bool
	for _, e := range d.execs {
		if strings.HasPrefix(e, "live:") {
			t.Fatalf("exec in the live database: %s", e)
		}
		restored = restored || strings.Contains(e, "pg_restore")
		if strings.Contains(e, "DOKFORGE_CHECK") {
			checked = slices.Contains(d.envs[e], "DOKFORGE_CHECK=SELECT count(*) FROM orders")
		}
	}
	if !restored || !checked || !strings.Contains(d.execs[0], "SELECT 1") || !strings.Contains(d.execs[2], "SELECT 1") {
		t.Fatalf("execs %v", d.execs)
	}

	// The check returns a number above 0: it passes.
	check = "12"
	d2 := &fakeDrillDocker{answers: d.answers}
	r = drillRunner(t, d2, url, job)
	r.Pass(ctx)
	if st := r.Statuses()[0]; st.GetState() != agentv1.BackupState_BACKUP_STATE_SUCCEEDED || st.GetCounts().GetObjects() != 3 {
		t.Fatalf("passed %v", st)
	}
}

func TestDrillFailures(t *testing.T) {
	url, _ := store(t, map[string][]byte{"/obj": gz("REDIS0011")})
	ctx := context.Background()
	// Redis loads the backup when it starts; a copy with no keys fails.
	d := &fakeDrillDocker{answers: func(cmd string) (int, string) {
		if strings.Contains(cmd, "info keyspace") {
			return 0, "0 0\n"
		}
		return 0, ""
	}}
	job := &agentv1.Backup{Workload: "shop-db", Number: 2, Engine: "redis", Kind: agentv1.BackupKind_BACKUP_KIND_DRILL,
		Image: "redis:7.4", SecretEnv: []string{"REDIS_PASSWORD"}, Expect: &agentv1.BackupCounts{Objects: 1, Rows: 50}}
	r := drillRunner(t, d, url, job)
	r.Pass(ctx)
	st := r.Statuses()[0]
	if st.GetState() != agentv1.BackupState_BACKUP_STATE_FAILED || !strings.Contains(st.GetMessage(), "the backup had 1 databases, the restored copy has 0") {
		t.Fatalf("redis %v", st)
	}
	if string(d.copies["copy:/data/dump.rdb"]) != "REDIS0011" || len(d.created[0].Cmd) != 3 || len(d.started) != 1 {
		t.Fatalf("redis copy %v %v", d.copies, d.created)
	}
	// A restore that fails says so.
	d = &fakeDrillDocker{answers: func(cmd string) (int, string) {
		if strings.Contains(cmd, "pg_restore") {
			return 1, "pg_restore: error: could not read input file"
		}
		return 0, ""
	}}
	job = &agentv1.Backup{Workload: "shop-db", Number: 3, Engine: "postgres", Kind: agentv1.BackupKind_BACKUP_KIND_DRILL, Image: "postgres:17"}
	r = drillRunner(t, d, url, job)
	r.Pass(ctx)
	if st := r.Statuses()[0]; st.GetState() != agentv1.BackupState_BACKUP_STATE_FAILED ||
		!strings.Contains(st.GetMessage(), "the restore failed: pg_restore exited with 1: pg_restore: error: could not read input file") {
		t.Fatalf("restore failed %v", st)
	}
}

func TestBaseBackup(t *testing.T) {
	url, got := store(t, nil)
	var label bytes.Buffer
	tw := tar.NewWriter(&label)
	body := "START WAL LOCATION: 0/5000028 (file 000000010000000000000005)\n"
	tw.WriteHeader(&tar.Header{Name: "backup_label", Mode: 0o600, Size: int64(len(body))})
	io.WriteString(tw, body)
	tw.Close()
	d := &fakeDrillDocker{answers: func(cmd string) (int, string) {
		switch {
		case strings.Contains(cmd, "SHOW archive_mode"):
			return 0, "on\n"
		case strings.Contains(cmd, "pg_basebackup"):
			return 0, label.String()
		}
		return 0, ""
	}}
	job := &agentv1.Backup{Workload: "shop-db", Number: 7, Engine: "postgres", Kind: agentv1.BackupKind_BACKUP_KIND_BASE}
	r := drillRunner(t, d, url, job)
	r.Pass(context.Background())
	st := r.Statuses()[0]
	if st.GetState() != agentv1.BackupState_BACKUP_STATE_SUCCEEDED || st.GetWalStart() != "000000010000000000000005" {
		t.Fatalf("base %v", st)
	}
	up, ok := got.Load("/obj")
	if !ok {
		t.Fatal("nothing uploaded")
	}
	zr, err := gzip.NewReader(bytes.NewReader(up.([]byte)))
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := io.ReadAll(zr); !bytes.Equal(b, label.Bytes()) {
		t.Fatalf("uploaded %d bytes", len(b))
	}
}

func TestPITRFill(t *testing.T) {
	url, _ := store(t, map[string][]byte{
		"/base":                     gz("base tar"),
		"/000000010000000000000002": gz("segment 2"),
		"/00000002.history":         gz("history"),
	})
	d := &fakeDrillDocker{answers: func(string) (int, string) { return 0, "" }}
	job := &agentv1.Backup{Workload: "shop-db-restored", Number: 1, Engine: "postgres", Kind: agentv1.BackupKind_BACKUP_KIND_PITR,
		Image: "postgres:17", MountPath: "/var/lib/postgresql/data", Volumes: []*agentv1.BackupVolume{{Name: "data", Volume: "shop-db-restored-data"}},
		TargetTime: timestamppb.New(time.Date(2026, 12, 12, 9, 41, 0, 0, time.UTC))}
	r := drillRunner(t, d, url, job)
	r.Files = func(_ context.Context, workload string, number uint64) (string, []*agentv1.WALFile, error) {
		return url + "/base", []*agentv1.WALFile{
			{Name: "000000010000000000000002", Url: url + "/000000010000000000000002"},
			{Name: "00000002.history", Url: url + "/00000002.history"},
		}, nil
	}
	r.Pauses = &reconcile.Pauses{}
	r.Pass(context.Background())
	st := r.Statuses()[0]
	if st.GetState() != agentv1.BackupState_BACKUP_STATE_SUCCEEDED {
		t.Fatalf("fill %v", st)
	}
	if string(d.copies["copy:/tmp/dokforge-base.tar.gz"]) != string(gz("base tar")) ||
		string(d.copies["copy:/tmp/000000010000000000000002"]) != "segment 2" || string(d.copies["copy:/tmp/00000002.history"]) != "history" {
		t.Fatalf("copies %v", d.copies)
	}
	cfg := d.created[0]
	if cfg.Image != HelperImage || len(cfg.Cmd) != 7 || cfg.Cmd[4] != "" || cfg.Cmd[5] != "/var/lib/postgresql/data" ||
		cfg.Cmd[6] != "2026-12-12 09:41:00+00" || len(cfg.HostConfig.Mounts) != 1 || cfg.HostConfig.Mounts[0].Source != "shop-db-restored-data" {
		t.Fatalf("helper %+v", cfg)
	}

	// A segment with a name that is not one is refused.
	r.Files = func(context.Context, string, uint64) (string, []*agentv1.WALFile, error) {
		return url + "/base", []*agentv1.WALFile{{Name: "../../etc/passwd", Url: url + "/x"}}, nil
	}
	job.Number = 2
	r.Pass(context.Background())
	if st := r.Statuses()[0]; st.GetState() != agentv1.BackupState_BACKUP_STATE_FAILED || !strings.Contains(st.GetMessage(), "not a log segment") {
		t.Fatalf("bad segment %v", st)
	}
}

func TestShipper(t *testing.T) {
	url, got := store(t, nil)
	d := &fakeDrillDocker{}
	spool := map[string]string{"000000010000000000000003": "three", "000000010000000000000002": "two", "00000001.history": "h"}
	var mu sync.Mutex
	var calls []*agentv1.ShipWALRequest
	d.answers = func(cmd string) (int, string) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case strings.Contains(cmd, "stat -c"):
			var b strings.Builder
			for name, body := range spool {
				b.WriteString("1765530000 " + string(rune('0'+len(body))) + " " + name + "\n")
			}
			b.WriteString("1765530000 9 .000000010000000000000004.tmp\n")
			return 0, b.String()
		case strings.HasPrefix(cmd, "live: cat "):
			return 0, spool[strings.TrimPrefix(cmd, "live: cat "+Spool+"/")]
		case strings.HasPrefix(cmd, "live: rm -f "):
			if len(calls) != 2 {
				t.Errorf("removed before dokd had written it down")
			}
			for _, name := range strings.Fields(strings.TrimPrefix(cmd, "live: rm -f ")) {
				delete(spool, strings.TrimPrefix(name, Spool+"/"))
			}
		}
		return 0, ""
	}
	var lost error // what becomes of a report
	s := &Shipper{
		Docker: d,
		Current: func() *agentv1.DesiredState {
			return &agentv1.DesiredState{PitrWorkloads: []string{"shop-db", "shop-gone"}}
		},
		Ship: func(_ context.Context, req *agentv1.ShipWALRequest) (*agentv1.ShipWALResponse, error) {
			if lost != nil && len(req.GetWant()) == 0 {
				return nil, lost
			}
			calls = append(calls, req)
			resp := &agentv1.ShipWALResponse{}
			for _, name := range req.GetWant() {
				if name == "000000010000000000000003" {
					continue // no URL: it fails
				}
				resp.Urls = append(resp.Urls, &agentv1.WALFile{Name: name, Url: url + "/wal/" + name})
			}
			return resp, nil
		},
	}
	// A report that is lost leaves the segments, for the next pass.
	lost = errors.New("connection lost")
	s.Pass(context.Background())
	if len(spool) != 3 {
		t.Fatalf("spool %v", spool)
	}
	calls, lost = nil, nil
	s.Pass(context.Background())
	if len(calls) != 2 || !slices.Equal(calls[0].GetWant(), []string{"00000001.history", "000000010000000000000002", "000000010000000000000003"}) {
		t.Fatalf("calls %v", calls)
	}
	rep := calls[1]
	if len(rep.GetShipped()) != 2 || rep.GetShipped()[0].GetName() != "00000001.history" || rep.GetPending() != 1 ||
		rep.GetOldestPending() == nil || !strings.Contains(rep.GetError(), "000000010000000000000003") {
		t.Fatalf("report %v", rep)
	}
	up, ok := got.Load("/wal/000000010000000000000002")
	if !ok {
		t.Fatal("not uploaded")
	}
	zr, _ := gzip.NewReader(bytes.NewReader(up.([]byte)))
	if b, _ := io.ReadAll(zr); string(b) != "two" {
		t.Fatalf("uploaded %q", b)
	}
	// Uploaded segments left the spool; the one without a URL stayed.
	if _, ok := spool["000000010000000000000002"]; ok || len(spool) != 1 {
		t.Fatalf("spool %v", spool)
	}
}
