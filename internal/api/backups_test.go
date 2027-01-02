package api

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Disdemon/DokForge/internal/controlplane"
	"github.com/Disdemon/DokForge/internal/state"
)

func (f *fakeControlPlane) BackupStorage(context.Context) (controlplane.BackupStorageView, error) {
	if f.bkStorage == nil {
		return controlplane.BackupStorageView{}, nil
	}
	return controlplane.BackupStorageView{Configured: true, BackupStorage: f.bkStorage, SecretKeySet: true}, nil
}

func (f *fakeControlPlane) SetBackupStorage(ctx context.Context, b state.BackupStorage) (controlplane.BackupStorageView, error) {
	if b.Bucket == "" {
		return controlplane.BackupStorageView{}, controlplane.ErrInvalidArgument
	}
	f.bkStorage = &b
	return f.BackupStorage(ctx)
}

func (f *fakeControlPlane) DeleteBackupStorage(context.Context) error {
	f.bkStorage = nil
	return nil
}

func (f *fakeControlPlane) ListBackups(_ context.Context, project, env, name string) ([]state.Backup, error) {
	if name != "db" {
		return nil, controlplane.ErrNotFound
	}
	return []state.Backup{{Number: 1, Kind: state.KindBackup, Status: state.BackupSucceeded, Key: "shop/production/db/1.dump.gz"}}, nil
}

func (f *fakeControlPlane) BackupNow(_ context.Context, project, env, name string) (state.Backup, error) {
	return state.Backup{Number: 2, Kind: state.KindBackup, Status: state.BackupQueued}, nil
}

func (f *fakeControlPlane) Restore(_ context.Context, project, env, name string, number int) (state.Backup, error) {
	f.bkRestored = number
	return state.Backup{Number: 3, Kind: state.KindRestore, RestoreOf: number}, nil
}

func (f *fakeControlPlane) BackupDownloadURL(_ context.Context, project, env, name string, number int) (string, error) {
	if number == 2 {
		return "", controlplane.ErrBackupStreamed
	}
	return "https://bucket.example.com/1.dump.gz?X-Amz-Signature=x", nil
}

func (f *fakeControlPlane) StreamBackup(_ context.Context, _, _, name string, _ int, start func(string) io.Writer) error {
	_, err := io.WriteString(start(name+"-backup-2.tar.gz"), "archive")
	return err
}

func (f *fakeControlPlane) BackupRepositories(context.Context) ([]controlplane.BackupRepositoryView, error) {
	return []controlplane.BackupRepositoryView{}, nil
}

func (f *fakeControlPlane) BackupRepositoryPassword(context.Context, string) (string, error) {
	return "p", nil
}

func (f *fakeControlPlane) SetVolumeBackup(_ context.Context, project, env, name string, v state.VolumeBackup) (controlplane.ServiceView, error) {
	if v.Schedule == "yearly" {
		return controlplane.ServiceView{}, controlplane.ErrInvalidArgument
	}
	f.volumeBackup = &v
	return controlplane.ServiceView{}, nil
}

func (f *fakeControlPlane) ChangeBackupSchedule(_ context.Context, project, env, name string, ch state.BackupScheduleChange) (controlplane.ServiceView, error) {
	f.schedule = &ch
	return controlplane.ServiceView{}, nil
}

func TestVolumeBackupRoute(t *testing.T) {
	f := &fakeControlPlane{}
	rec := serve(t, f, http.MethodPut, "/api/v1/projects/shop/services/web/volume-backup", `{"schedule":"daily","keep":3,"stop":true}`)
	if rec.Code != http.StatusOK || f.volumeBackup == nil || *f.volumeBackup != (state.VolumeBackup{Schedule: "daily", Keep: 3, Stop: true}) {
		t.Fatalf("set: %d %s %+v", rec.Code, rec.Body, f.volumeBackup)
	}
	if rec = serve(t, f, http.MethodPut, "/api/v1/projects/shop/services/web/volume-backup", `{"schedule":"yearly"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad schedule: %d", rec.Code)
	}
	if rec = serve(t, f, http.MethodPut, "/api/v1/projects/shop/services/web/volume-backup", `{"every":"day"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown field: %d", rec.Code)
	}
}

func TestBackupRoutes(t *testing.T) {
	f := &fakeControlPlane{}
	if rec := serve(t, f, http.MethodGet, "/api/v1/backup-storage", ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"configured":false`) {
		t.Fatalf("no storage: %d %s", rec.Code, rec.Body)
	}
	rec := serve(t, f, http.MethodPut, "/api/v1/backup-storage", `{"endpoint":"https://s3.example.com","bucket":"b","access_key":"a","secret_key":"TOPSECRET"}`)
	if rec.Code != http.StatusOK || f.bkStorage.SecretKey != "TOPSECRET" || strings.Contains(rec.Body.String(), "TOPSECRET") ||
		!strings.Contains(rec.Body.String(), `"secret_key_set":true`) {
		t.Fatalf("set storage: %d %s", rec.Code, rec.Body)
	}
	if rec = serve(t, f, http.MethodPut, "/api/v1/backup-storage", `{"endpoint":"x"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad storage: %d", rec.Code)
	}
	if rec = serve(t, f, http.MethodGet, "/api/v1/projects/shop/services/db/backups", ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "1.dump.gz") {
		t.Fatalf("list: %d %s", rec.Code, rec.Body)
	}
	if rec = serve(t, f, http.MethodPost, "/api/v1/projects/shop/services/db/backups", ""); rec.Code != http.StatusAccepted {
		t.Fatalf("backup now: %d %s", rec.Code, rec.Body)
	}
	if rec = serve(t, f, http.MethodPost, "/api/v1/projects/shop/services/db/backups/x/restore", ""); rec.Code != http.StatusBadRequest {
		t.Fatalf("restore x: %d", rec.Code)
	}
	if rec = serve(t, f, http.MethodPost, "/api/v1/projects/shop/services/db/backups/1/restore", ""); rec.Code != http.StatusAccepted || f.bkRestored != 1 {
		t.Fatalf("restore: %d %s", rec.Code, rec.Body)
	}
	if rec = serve(t, f, http.MethodGet, "/api/v1/projects/shop/services/db/backups/1/download", ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "X-Amz-Signature") {
		t.Fatalf("download: %d %s", rec.Code, rec.Body)
	}
	// A restic backup has no link: the address itself sends it.
	if rec = serve(t, f, http.MethodGet, "/api/v1/projects/shop/services/db/backups/2/download", ""); rec.Code != http.StatusOK || rec.Body.String() != "archive" ||
		rec.Header().Get("Content-Disposition") != "attachment; filename=db-backup-2.tar.gz" {
		t.Fatalf("streamed download: %d %v %s", rec.Code, rec.Header(), rec.Body)
	}
	if rec = serve(t, f, http.MethodDelete, "/api/v1/backup-storage", ""); rec.Code != http.StatusNoContent || f.bkStorage != nil {
		t.Fatalf("delete storage: %d", rec.Code)
	}
	if rec = serve(t, f, http.MethodPut, "/api/v1/projects/default/services/db", `{"image":"postgres:17","database":{"engine":"postgres"}}`); rec.Code != http.StatusOK ||
		f.setDatabase == nil || f.setDatabase.Engine != "postgres" {
		t.Fatalf("put database: %d %s", rec.Code, rec.Body)
	}
}
