package controlplane

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Disdemon/DokForge/internal/cpbackup"
	"github.com/Disdemon/DokForge/internal/seal"
	"github.com/Disdemon/DokForge/internal/state"
)

// memBucket is a bucket in memory, path style, that keeps what is put.
type memBucket struct {
	mu      sync.Mutex
	objects map[string][]byte
}

func (b *memBucket) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b.mu.Lock()
	defer b.mu.Unlock()
	key := strings.TrimPrefix(r.URL.Path, "/b/")
	switch {
	case r.Method == http.MethodGet && r.URL.Query().Get("list-type") == "2":
		type obj struct {
			Key  string
			Size int
		}
		var res struct {
			XMLName  xml.Name `xml:"ListBucketResult"`
			Contents []obj
		}
		var keys []string
		for k := range b.objects {
			if strings.HasPrefix(k, r.URL.Query().Get("prefix")) {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		for _, k := range keys {
			res.Contents = append(res.Contents, obj{k, len(b.objects[k])})
		}
		_ = xml.NewEncoder(w).Encode(res)
	case r.Method == http.MethodPut:
		b.objects[key], _ = io.ReadAll(r.Body)
	case r.Method == http.MethodGet:
		_, _ = w.Write(b.objects[key])
	case r.Method == http.MethodDelete:
		delete(b.objects, key)
		w.WriteHeader(http.StatusNoContent)
	}
}

func (b *memBucket) backups() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []string
	for k := range b.objects {
		if strings.HasSuffix(k, cpbackup.Ext) {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

func TestControlPlaneBackups(t *testing.T) {
	var mu sync.Mutex
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	setNow := func(t time.Time) { mu.Lock(); now = t; mu.Unlock() }
	cp := newControlPlane(t, clock)
	ctx := context.Background()

	master, _ := seal.NewKey()
	masterFile := filepath.Join(t.TempDir(), "master.key")
	if err := seal.WriteFile(masterFile, master); err != nil {
		t.Fatal(err)
	}
	var failDump bool
	cp.cpBackups.cfg.Source.MasterKeyFile = masterFile
	cp.cpBackups.cfg.Source.Run = func(_ context.Context, _ []string, _ string, args ...string) error {
		if failDump {
			return errors.New("pg_dump: connection refused")
		}
		dir := strings.TrimSuffix(args[7], ":/backup")
		return os.WriteFile(filepath.Join(dir, "dokd.dump"), []byte("db"), 0o600)
	}
	bucket := &memBucket{objects: map[string][]byte{}}
	srv := httptest.NewServer(bucket)
	defer srv.Close()

	v, err := cp.ControlPlaneBackup(ctx)
	if err != nil || !v.Available || v.StorageConfigured || v.Enabled {
		t.Fatalf("at first: %+v %v", v, err)
	}
	if _, err := cp.EnableControlPlaneBackup(ctx, "me"); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("turned on without storage: %v", err)
	}
	if err := cp.StartControlPlaneBackup(ctx); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("backed up while off: %v", err)
	}
	if err := cp.backupBeforeUpgrade(ctx); err != nil {
		t.Fatalf("an upgrade with backups off: %v", err)
	}
	if _, err := cp.SetBackupStorage(ctx, state.BackupStorage{Endpoint: srv.URL, Bucket: "b", Prefix: "dok", PathStyle: true,
		AccessKey: "AK", SecretKey: "SK"}); err != nil {
		t.Fatal(err)
	}

	key, err := cp.EnableControlPlaneBackup(ctx, "me")
	if err != nil {
		t.Fatal(err)
	}
	rk, err := cpbackup.ParseRecoveryKey(key)
	if err != nil {
		t.Fatal(err)
	}
	// Turning on starts a backup.
	waitFor(t, func() bool {
		v, _ := cp.ControlPlaneBackup(ctx)
		return v.LastRun != nil && v.Running == ""
	})
	v, err = cp.ControlPlaneBackup(ctx)
	if err != nil || !v.Enabled || v.KeyID != rk.ID() || !v.LastRun.OK || v.LastRun.Trigger != CPBackupManual || len(v.Backups) != 1 {
		t.Fatalf("after turning on: %+v %v", v, err)
	}
	if v.Folder != "dok/dokforge-control-plane/" || v.NextAt == nil || !v.NextAt.Equal(time.Date(2026, 12, 10, 3, 0, 0, 0, time.UTC)) {
		t.Errorf("folder %q, next %v", v.Folder, v.NextAt)
	}
	got := bucket.backups()
	if len(got) != 1 || !strings.HasPrefix(got[0], "dok/dokforge-control-plane/20261209T120000Z-") {
		t.Fatalf("in the bucket: %v", got)
	}
	m, err := cpbackup.Extract(bytes.NewReader(bucket.objects[got[0]]), rk, filepath.Join(t.TempDir(), "x"))
	if err != nil || m.Trigger != CPBackupManual || m.AgentAddress != "panel.example.com:7443" {
		t.Fatalf("the backup: %+v %v", m, err)
	}

	// Not due again until tonight's slot.
	cp.nightlyCPBackup(ctx)
	if n := len(bucket.backups()); n != 1 {
		t.Fatalf("%d backups before the night", n)
	}
	setNow(time.Date(2026, 12, 10, 3, 1, 0, 0, time.UTC))
	cp.nightlyCPBackup(ctx)
	if n := len(bucket.backups()); n != 2 {
		t.Fatalf("%d backups after the night", n)
	}

	// A failure is kept, and tried again an hour later.
	setNow(time.Date(2026, 12, 11, 3, 1, 0, 0, time.UTC))
	failDump = true
	cp.nightlyCPBackup(ctx)
	v, _ = cp.ControlPlaneBackup(ctx)
	if v.LastRun.OK || !strings.Contains(v.LastRun.Error, "connection refused") || !v.LastSuccessAt.Equal(time.Date(2026, 12, 10, 3, 1, 0, 0, time.UTC)) {
		t.Errorf("after a failure: %+v %v", v.LastRun, v.LastSuccessAt)
	}
	if !v.NextAt.Equal(time.Date(2026, 12, 11, 4, 1, 0, 0, time.UTC)) {
		t.Errorf("next after a failure: %v", v.NextAt)
	}
	if err := cp.backupBeforeUpgrade(ctx); err == nil || !strings.Contains(err.Error(), "--skip-backup") {
		t.Errorf("an upgrade with a failing backup: %v", err)
	}
	failDump = false
	setNow(time.Date(2026, 12, 11, 4, 2, 0, 0, time.UTC))
	cp.nightlyCPBackup(ctx)
	if n := len(bucket.backups()); n != 3 {
		t.Fatalf("%d backups after the retry", n)
	}
	if err := cp.backupBeforeUpgrade(ctx); err != nil {
		t.Fatal(err)
	}
	// Of the day's backups, only the newest stays.
	if n := len(bucket.backups()); n != 3 {
		t.Fatalf("%d backups after the upgrade's", n)
	}

	for action, want := range map[string]int{"control_plane.backup": 4, "control_plane.backup_failed": 2} {
		entries, err := cp.store.ListAudit(ctx, state.AuditFilter{Action: action})
		if err != nil || len(entries) != want {
			t.Errorf("%s: %d entries, want %d (%v)", action, len(entries), want, err)
		}
	}

	// A new key opens new backups only.
	key2, err := cp.EnableControlPlaneBackup(ctx, "me")
	if err != nil || key2 == key {
		t.Fatal(err)
	}
	waitFor(t, func() bool {
		entries, _ := cp.store.ListAudit(ctx, state.AuditFilter{Action: "control_plane.backup"})
		return len(entries) == 5 && cp.cpBackups.runningNow() == ""
	})
	if _, err := cpbackup.Extract(bytes.NewReader(bucket.objects[got[0]]), rk, filepath.Join(t.TempDir(), "y")); err != nil {
		t.Errorf("the old key no longer opens the old backup: %v", err)
	}

	if err := cp.DisableControlPlaneBackup(ctx); err != nil {
		t.Fatal(err)
	}
	v, _ = cp.ControlPlaneBackup(ctx)
	if v.Enabled || v.NextAt != nil || len(v.Backups) != 3 {
		t.Errorf("after turning off: %+v", v)
	}
}

func TestNextCPBackup(t *testing.T) {
	at := func(d, h, m int) time.Time { return time.Date(2026, 12, d, h, m, 0, 0, time.UTC) }
	ptr := func(t time.Time) *time.Time { return &t }
	for _, c := range []struct {
		name string
		now  time.Time
		set  state.ControlPlaneBackup
		want time.Time
	}{
		{"never", at(9, 12, 0), state.ControlPlaneBackup{}, at(9, 12, 0)},
		{"done last night", at(9, 12, 0), state.ControlPlaneBackup{LastSuccessAt: ptr(at(9, 3, 5))}, at(10, 3, 0)},
		{"before tonight", at(9, 2, 0), state.ControlPlaneBackup{LastSuccessAt: ptr(at(8, 3, 5))}, at(10-1, 3, 0)},
		{"missed", at(9, 12, 0), state.ControlPlaneBackup{LastSuccessAt: ptr(at(8, 3, 5))}, at(9, 12, 0)},
		{"failed", at(9, 3, 30), state.ControlPlaneBackup{LastSuccessAt: ptr(at(8, 3, 5)),
			LastRun: &state.ControlPlaneBackupRun{FinishedAt: at(9, 3, 1)}}, at(9, 4, 1)},
		{"failed long ago", at(9, 5, 0), state.ControlPlaneBackup{LastSuccessAt: ptr(at(8, 3, 5)),
			LastRun: &state.ControlPlaneBackupRun{FinishedAt: at(9, 3, 1)}}, at(9, 5, 0)},
	} {
		if got := nextCPBackup(c.now, c.set); !got.Equal(c.want) {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	for range 200 {
		if ok() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("timed out")
}
