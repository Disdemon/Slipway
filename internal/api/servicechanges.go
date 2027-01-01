package api

import (
	"net/http"
	"strings"

	"github.com/Disdemon/DokForge/internal/cron"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/workload"
)

// ServiceDomainRequest is the body of PUT .../services/{name}/domains/{host}:
// the container port the domain routes to, 80 when left out.
type ServiceDomainRequest struct {
	Port int `json:"port,omitempty"`
}

func (s *server) setServiceDomain(w http.ResponseWriter, r *http.Request) {
	var req ServiceDomainRequest
	if !decodeStrict(w, r, &req, 4<<10) {
		return
	}
	v, err := s.cp.SetServiceDomain(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"),
		state.Domain{Host: r.PathValue("host"), Port: req.Port})
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (s *server) removeServiceDomain(w http.ResponseWriter, r *http.Request) {
	v, err := s.cp.RemoveServiceDomain(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"), r.PathValue("host"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (s *server) freeDomain(w http.ResponseWriter, r *http.Request) {
	d, err := s.cp.FreeDomain(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, d)
}

// ImageRequest is the body of PUT .../services/{name}/image.
type ImageRequest struct {
	Image string `json:"image"`
}

func (s *server) setImage(w http.ResponseWriter, r *http.Request) {
	var req ImageRequest
	if !decodeStrict(w, r, &req, 4<<10) {
		return
	}
	v, err := s.cp.SetImage(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"), req.Image)
	if err != nil {
		s.fail(w, err)
		return
	}
	noteHeld(r, v.ReviewChanges)
	writeJSON(w, http.StatusOK, v)
}

// SettingsRequest is the body of PATCH .../services/{name}/settings. Fields
// left out stay as they are; an empty one takes the setting away.
type SettingsRequest struct {
	// Command is what the container runs instead of its image's own command.
	// It is read like a cron job's: by a shell when it uses shell syntax.
	Command *string `json:"command,omitempty"`
	// Entrypoint replaces the image's, read as Command is, which becomes its
	// arguments. User is who the container runs as, user[:group].
	Entrypoint  *string               `json:"entrypoint,omitempty"`
	User        *string               `json:"user,omitempty"`
	Container   *workload.Container   `json:"container,omitempty"`
	Health      *workload.HealthCheck `json:"health,omitempty"`
	MemoryBytes *int64                `json:"memory_bytes,omitempty"`
	CPUMillis   *int64                `json:"cpu_millis,omitempty"`
	// What the server keeps for it when it is short of either.
	MemoryReserved *int64             `json:"memory_reserved_bytes,omitempty"`
	CPUReserved    *int64             `json:"cpu_reserved_millis,omitempty"`
	Volumes        *[]workload.Volume `json:"volumes,omitempty"`
	Ports          *[]workload.Port   `json:"ports,omitempty"`
	// Once has the service run once per deploy and stop; KeepRunning undoes
	// that. WaitFor names the services whose deploys must have ended well
	// before a new version of it starts.
	Once        *workload.Once `json:"once,omitempty"`
	KeepRunning bool           `json:"keep_running,omitempty"`
	// Site has the edge proxy serve the service as a website of files only,
	// without a container; its folder and fallback may be left out for what
	// the build found. RunContainer undoes that.
	Site         *workload.Site `json:"site,omitempty"`
	RunContainer bool           `json:"run_container,omitempty"`
	WaitFor      *[]string      `json:"wait_for,omitempty"`
	// Trace has what the app does for each request recorded, for GET
	// .../traces. NoTrace undoes that.
	Trace   *workload.Trace `json:"trace,omitempty"`
	NoTrace bool            `json:"no_trace,omitempty"`
	// StopFirst has the old version stop before the new one starts, so that
	// two never run at once. It counts from the next deploy on.
	StopFirst *bool `json:"stop_first,omitempty"`
}

func (s *server) changeSettings(w http.ResponseWriter, r *http.Request) {
	var req SettingsRequest
	if !decodeStrict(w, r, &req, 64<<10) {
		return
	}
	ch := state.SettingsChange{Health: req.Health, MemoryBytes: req.MemoryBytes, CPUMillis: req.CPUMillis,
		MemoryReserved: req.MemoryReserved, CPUReserved: req.CPUReserved, Volumes: req.Volumes, Ports: req.Ports,
		Container: req.Container, Once: req.Once, KeepRunning: req.KeepRunning, Site: req.Site, RunContainer: req.RunContainer, Trace: req.Trace, NoTrace: req.NoTrace, WaitFor: req.WaitFor, StopFirst: req.StopFirst}
	if req.Command != nil {
		argv := cron.Argv(*req.Command)
		ch.Command = &argv
	}
	if req.Entrypoint != nil {
		argv := cron.Argv(*req.Entrypoint)
		ch.Entrypoint = &argv
	}
	if req.User != nil {
		user := strings.TrimSpace(*req.User)
		ch.User = &user
	}
	v, err := s.cp.ChangeSettings(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"), ch)
	if err != nil {
		s.fail(w, err)
		return
	}
	noteHeld(r, v.ReviewChanges)
	writeJSON(w, http.StatusOK, v)
}

// FileRequest is the body of PUT .../services/{name}/files: a text file to
// write into the service's container before it starts.
type FileRequest struct {
	Path    string `json:"path"`
	Content string `json:"content"`
	// Secret keeps the content as a secret: it is not shown again.
	Secret bool `json:"secret,omitempty"`
}

func (s *server) setFile(w http.ResponseWriter, r *http.Request) {
	var req FileRequest
	if !decodeStrict(w, r, &req, 4<<20) {
		return
	}
	v, err := s.cp.SetFile(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"),
		state.FileChange{Path: req.Path, Content: req.Content, Secret: req.Secret})
	if err != nil {
		s.fail(w, err)
		return
	}
	noteHeld(r, v.ReviewChanges)
	writeJSON(w, http.StatusOK, v)
}

func (s *server) removeFile(w http.ResponseWriter, r *http.Request) {
	v, err := s.cp.RemoveFile(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"), r.URL.Query().Get("path"))
	if err != nil {
		s.fail(w, err)
		return
	}
	noteHeld(r, v.ReviewChanges)
	writeJSON(w, http.StatusOK, v)
}
