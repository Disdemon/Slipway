package backup

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/docker"
)

type fakeDocker struct {
	mu        sync.Mutex
	execs     []string
	copied    map[string][]byte
	restarted int
	exitCode  int
	output    string
}

func (d *fakeDocker) ListContainers(_ context.Context, labels map[string]string) ([]docker.Container, error) {
	if labels["dokforge.workload"] != "shop-db" {
		return nil, nil
	}
	return []docker.Container{{ID: "old", State: "exited"}, {ID: "c1", State: "running"}}, nil
}

func (d *fakeDocker) Exec(_ context.Context, id string, cmd, _ []string, stdout, stderr io.Writer) (int, error) {
	if cmd[len(cmd)-1] == "databases" {
		io.WriteString(stdout, "db 617070\n") // app
		return 0, nil
	}
	d.mu.Lock()
	d.execs = append(d.execs, id+": "+strings.Join(cmd, " "))
	d.mu.Unlock()
	if d.exitCode != 0 {
		io.WriteString(stderr, "pg_dump: error: connection failed\n")
		return d.exitCode, nil
	}
	io.WriteString(stdout, d.output)
	return 0, nil
}

func (d *fakeDocker) CopyFile(_ context.Context, id, dir, name string, size int64, r io.Reader) error {
	b, _ := io.ReadAll(r)
	if int64(len(b)) != size {
		return errors.New("size")
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.copied == nil {
		d.copied = map[string][]byte{}
	}
	d.copied[id+":"+dir+"/"+name] = b
	return nil
}

func (d *fakeDocker) StopContainer(context.Context, string, time.Duration) error { return nil }
func (d *fakeDocker) StartContainer(context.Context, string) error {
	d.restarted++
	return nil
}

func gz(s string) []byte {
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	io.WriteString(w, s)
	w.Close()
	return b.Bytes()
}

func newRunner(t *testing.T, d *fakeDocker, jobs ...*agentv1.Backup) (*Runner, *map[string][]byte) {
	stored := map[string][]byte{"/b/restore": gz("PGDMP data")}
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.Method {
		case http.MethodPut:
			if r.ContentLength <= 0 {
				w.WriteHeader(http.StatusLengthRequired)
				return
			}
			b, _ := io.ReadAll(r.Body)
			stored[r.URL.Path] = b
		case http.MethodGet:
			b, ok := stored[r.URL.Path]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				io.WriteString(w, "<Error><Code>NoSuchKey</Code><Message>The specified key does not exist.</Message></Error>")
				return
			}
			w.Write(b)
		}
	}))
	t.Cleanup(srv.Close)
	ds := &agentv1.DesiredState{Backups: jobs}
	r := &Runner{
		Docker:  d,
		Current: func() *agentv1.DesiredState { return ds },
		Changed: func() <-chan struct{} { return make(chan struct{}) },
		URL: func(_ context.Context, workload string, number uint64) (string, error) {
			if number == 2 {
				return srv.URL + "/b/restore?X-Amz-Signature=x", nil
			}
			if number == 3 {
				return srv.URL + "/b/missing?X-Amz-Signature=x", nil
			}
			return "", errors.New("not a restore")
		},
		Upload: func(context.Context, string, uint64, int64) (*agentv1.GetBackupURLResponse, error) {
			return &agentv1.GetBackupURLResponse{Url: srv.URL + "/b/backup?X-Amz-Signature=x"}, nil
		},
		TempDir: t.TempDir(),
	}
	return r, &stored
}

func TestBackupAndRestore(t *testing.T) {
	d := &fakeDocker{output: "PGDMP dump of the database"}
	r, stored := newRunner(t, d,
		&agentv1.Backup{Workload: "shop-db", Number: 1, Engine: "postgres", Kind: agentv1.BackupKind_BACKUP_KIND_BACKUP},
		&agentv1.Backup{Workload: "shop-db", Number: 2, Engine: "postgres", Kind: agentv1.BackupKind_BACKUP_KIND_RESTORE},
		&agentv1.Backup{Workload: "shop-db", Number: 3, Engine: "postgres", Kind: agentv1.BackupKind_BACKUP_KIND_RESTORE},
		&agentv1.Backup{Workload: "shop-cache", Number: 1, Engine: "redis", Kind: agentv1.BackupKind_BACKUP_KIND_BACKUP},
	)
	ctx := context.Background()
	for r.Pass(ctx) {
	}
	st := r.Statuses()
	if len(st) != 4 {
		t.Fatalf("statuses %v", st)
	}
	// The backup: dumped in the running container, gzipped, uploaded.
	zr, err := gzip.NewReader(bytes.NewReader((*stored)["/b/backup"]))
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(zr)
	if st[0].GetState() != agentv1.BackupState_BACKUP_STATE_SUCCEEDED || string(got) != "PGDMP dump of the database" ||
		st[0].GetSize() != uint64(len((*stored)["/b/backup"])) || !strings.HasPrefix(d.execs[0], "c1: sh -c export PGPASSWORD") {
		t.Fatalf("backup %v %q %v", st[0], got, d.execs)
	}
	// Then it counted the database; what it printed is no count, so the
	// backup has none.
	if !strings.Contains(d.execs[1], "DOKFORGE_SQL") || st[0].GetCounts() != nil {
		t.Fatalf("count %v %v", d.execs, st[0])
	}
	// The restore: unzipped into the container, then loaded.
	if st[1].GetState() != agentv1.BackupState_BACKUP_STATE_SUCCEEDED || string(d.copied["c1:/tmp/dokforge-restore.dump"]) != "PGDMP data" ||
		!strings.Contains(d.execs[2], "pg_restore") {
		t.Fatalf("restore %v %v %v", st[1], d.copied, d.execs)
	}
	// A missing object fails with the storage's message, without the URL.
	if st[2].GetState() != agentv1.BackupState_BACKUP_STATE_FAILED || !strings.Contains(st[2].GetMessage(), "The specified key does not exist") ||
		strings.Contains(st[2].GetMessage(), "X-Amz") {
		t.Fatalf("missing %v", st[2])
	}
	if st[3].GetState() != agentv1.BackupState_BACKUP_STATE_FAILED || !strings.Contains(st[3].GetMessage(), "no running container") {
		t.Fatalf("no container %v", st[3])
	}
}

func TestFailedDumpAndRedisRestore(t *testing.T) {
	d := &fakeDocker{exitCode: 1}
	r, stored := newRunner(t, d,
		&agentv1.Backup{Workload: "shop-db", Number: 1, Engine: "postgres", Kind: agentv1.BackupKind_BACKUP_KIND_BACKUP})
	for r.Pass(context.Background()) {
	}
	st := r.Statuses()
	if st[0].GetState() != agentv1.BackupState_BACKUP_STATE_FAILED || st[0].GetMessage() != "pg_dump exited with 1: pg_dump: error: connection failed" {
		t.Fatalf("failed %v", st[0])
	}
	if _, ok := (*stored)["/b/backup"]; ok {
		t.Fatal("a failed dump was uploaded")
	}

	d = &fakeDocker{}
	r, _ = newRunner(t, d, &agentv1.Backup{Workload: "shop-db", Number: 2, Engine: "redis", Kind: agentv1.BackupKind_BACKUP_KIND_RESTORE})
	for r.Pass(context.Background()) {
	}
	if st := r.Statuses(); st[0].GetState() != agentv1.BackupState_BACKUP_STATE_SUCCEEDED ||
		string(d.copied["c1:/data/dokforge-restore.rdb"]) != "PGDMP data" || d.restarted != 1 || len(d.execs) != 0 {
		t.Fatalf("redis restore %v %v %d", st, d.copied, d.restarted)
	}
}

func TestDroppedJobsAreForgotten(t *testing.T) {
	d := &fakeDocker{}
	r, _ := newRunner(t, d)
	var reported [][]*agentv1.BackupStatus
	r.OnStatus = func(s []*agentv1.BackupStatus) { reported = append(reported, s) }
	ds := &agentv1.DesiredState{Backups: []*agentv1.Backup{{Workload: "x", Number: 1, Engine: "nope"}}}
	r.Current = func() *agentv1.DesiredState { return ds }
	r.Pass(context.Background())
	if st := r.Statuses(); len(st) != 1 || st[0].GetState() != agentv1.BackupState_BACKUP_STATE_FAILED {
		t.Fatalf("unknown engine %v", st)
	}
	ds = &agentv1.DesiredState{}
	r.Pass(context.Background())
	if len(r.Statuses()) != 0 || len(reported[len(reported)-1]) != 0 {
		t.Fatal("not forgotten")
	}
}
