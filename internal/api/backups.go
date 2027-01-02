package api

import (
	"errors"
	"io"
	"mime"
	"net/http"
	"strconv"
	"time"

	"github.com/Disdemon/DokForge/internal/controlplane"
	"github.com/Disdemon/DokForge/internal/state"
)

// The database backup routes; see docs/adr/0012-databases.md.

func (s *server) getBackupStorage(w http.ResponseWriter, r *http.Request) {
	view, err := s.cp.BackupStorage(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

// BackupStorageRequest is the body of PUT /api/v1/backup-storage. An empty
// secret key keeps the stored one.
type BackupStorageRequest struct {
	Endpoint  string `json:"endpoint"`
	Region    string `json:"region,omitempty"`
	Bucket    string `json:"bucket"`
	Prefix    string `json:"prefix,omitempty"`
	PathStyle bool   `json:"path_style,omitempty"`
	AccessKey string `json:"access_key"`
	SecretKey string `json:"secret_key,omitempty"`
}

func (s *server) setBackupStorage(w http.ResponseWriter, r *http.Request) {
	var req BackupStorageRequest
	if !decodeStrict(w, r, &req, 8<<10) {
		return
	}
	view, err := s.cp.SetBackupStorage(r.Context(), state.BackupStorage{Endpoint: req.Endpoint, Region: req.Region,
		Bucket: req.Bucket, Prefix: req.Prefix, PathStyle: req.PathStyle, AccessKey: req.AccessKey, SecretKey: req.SecretKey})
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (s *server) deleteBackupStorage(w http.ResponseWriter, r *http.Request) {
	if err := s.cp.DeleteBackupStorage(r.Context()); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) listBackups(w http.ResponseWriter, r *http.Request) {
	list, err := s.cp.ListBackups(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"backups": list})
}

func (s *server) backupNow(w http.ResponseWriter, r *http.Request) {
	b, err := s.cp.BackupNow(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, b)
}

func backupNumber(w http.ResponseWriter, r *http.Request) (int, bool) {
	n, err := strconv.Atoi(r.PathValue("number"))
	if err != nil || n < 1 {
		writeError(w, http.StatusBadRequest, "a backup is a positive number")
		return 0, false
	}
	return n, true
}

func (s *server) restore(w http.ResponseWriter, r *http.Request) {
	n, ok := backupNumber(w, r)
	if !ok {
		return
	}
	b, err := s.cp.Restore(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"), n)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, b)
}

// DownloadResponse is a link to a backup that works for a short time.
type DownloadResponse struct {
	URL string `json:"url"`
}

func (s *server) downloadBackup(w http.ResponseWriter, r *http.Request) {
	n, ok := backupNumber(w, r)
	if !ok {
		return
	}
	url, err := s.cp.BackupDownloadURL(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"), n)
	if errors.Is(err, controlplane.ErrBackupStreamed) {
		s.streamBackup(w, r, n)
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, DownloadResponse{URL: url})
}

// streamBackup sends a restic backup, which the service's server makes into
// an archive as it goes.
func (s *server) streamBackup(w http.ResponseWriter, r *http.Request, number int) {
	started := false
	err := s.cp.StreamBackup(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"), number, func(file string) io.Writer {
		started = true
		w.Header().Set("Content-Type", "application/gzip")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": file}))
		_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(controlplane.FileTransfer))
		w.WriteHeader(http.StatusOK)
		return w
	})
	switch {
	case err == nil:
		_ = http.NewResponseController(w).SetWriteDeadline(time.Time{})
	case !started:
		s.fail(w, err)
	default:
		auditNoteFrom(r.Context()).set("cut_off", true)
		s.log.Warn("a backup's download was cut off", "service", r.PathValue("project")+"/"+r.PathValue("name"), "err", err)
		// The browser must not take what it has for the whole archive.
		panic(http.ErrAbortHandler)
	}
}

// BackupRepositoriesResponse is the body of GET /api/v1/backup-repositories.
type BackupRepositoriesResponse struct {
	Repositories []controlplane.BackupRepositoryView `json:"repositories"`
}

// RepositoryPasswordResponse is the password of a backup repository.
type RepositoryPasswordResponse struct {
	Password string `json:"password"`
}

func (s *server) listBackupRepositories(w http.ResponseWriter, r *http.Request) {
	repos, err := s.cp.BackupRepositories(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, BackupRepositoriesResponse{Repositories: repos})
}

func (s *server) backupRepositoryPassword(w http.ResponseWriter, r *http.Request) {
	password, err := s.cp.BackupRepositoryPassword(r.Context(), r.PathValue("id"))
	if err != nil {
		s.fail(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, RepositoryPasswordResponse{Password: password})
}

// BackupScheduleRequest is the body of PATCH .../services/{name}/backup-schedule:
// for a database, file storage or a service with volumes. What is left out
// stays as it is.
type BackupScheduleRequest struct {
	// Schedule is hourly, daily, weekly or empty for none.
	Schedule *string `json:"schedule,omitempty"`
	Keep     *int    `json:"keep,omitempty"`
	// Stop stops a service with volumes while they are copied.
	Stop *bool `json:"stop,omitempty"`
}

func (s *server) changeBackupSchedule(w http.ResponseWriter, r *http.Request) {
	var req BackupScheduleRequest
	if !decodeStrict(w, r, &req, 4<<10) {
		return
	}
	v, err := s.cp.ChangeBackupSchedule(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"),
		state.BackupScheduleChange{Schedule: req.Schedule, Keep: req.Keep, Stop: req.Stop})
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

// VolumeBackupRequest is the body of PUT .../services/{name}/volume-backup:
// how a service's volumes are backed up. See
// docs/adr/0037-volume-backups.md.
type VolumeBackupRequest struct {
	Schedule string `json:"schedule"`
	Keep     int    `json:"keep,omitempty"`
	Stop     bool   `json:"stop,omitempty"`
}

func (s *server) setVolumeBackup(w http.ResponseWriter, r *http.Request) {
	var req VolumeBackupRequest
	if !decodeStrict(w, r, &req, 4<<10) {
		return
	}
	v, err := s.cp.SetVolumeBackup(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"),
		state.VolumeBackup{Schedule: req.Schedule, Keep: req.Keep, Stop: req.Stop})
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}
