// Package api serves the slipd HTTP API: the REST endpoints described by the
// OpenAPI 3.1 document and, later, the WebSocket event stream the dashboard
// and CLI subscribe to.
//
// There is no user authentication yet, so slipd binds this API to 127.0.0.1
// by default.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/Disdemon/Slipway/internal/controlplane"
	"github.com/Disdemon/Slipway/internal/state"
	"github.com/Disdemon/Slipway/internal/version"
	"github.com/Disdemon/Slipway/internal/workload"
)

// ControlPlane is what the API needs from the control plane.
type ControlPlane interface {
	CreateJoinToken(ctx context.Context, ttl time.Duration, uses int) (controlplane.IssuedToken, error)
	ListNodes(ctx context.Context) ([]controlplane.NodeStatus, error)
	RemoveNode(ctx context.Context, id string) error
	CreateProject(ctx context.Context, name string) (state.Project, error)
	ListProjects(ctx context.Context) ([]state.Project, error)
	DeleteProject(ctx context.Context, name string) error
	PutService(ctx context.Context, project string, spec workload.Spec, opts state.ServiceOptions) (controlplane.ServiceView, error)
	DeleteService(ctx context.Context, project, name string) error
	ListServices(ctx context.Context, project string) ([]controlplane.ServiceView, error)
	ListDeploys(ctx context.Context, project, name string) ([]state.Deploy, error)
	Rollback(ctx context.Context, project, name string, to int) (controlplane.ServiceView, error)
}

// NewHandler returns the HTTP handler for the slipd API.
func NewHandler(cp ControlPlane, log *slog.Logger) http.Handler {
	s := &server{cp: cp, log: log}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", handleHealth)
	mux.HandleFunc("GET /api/v1/version", handleVersion)
	mux.HandleFunc("POST /api/v1/join-tokens", s.createJoinToken)
	mux.HandleFunc("GET /api/v1/nodes", s.listNodes)
	mux.HandleFunc("DELETE /api/v1/nodes/{id}", s.removeNode)
	mux.HandleFunc("GET /api/v1/projects", s.listProjects)
	mux.HandleFunc("POST /api/v1/projects", s.createProject)
	mux.HandleFunc("DELETE /api/v1/projects/{project}", s.deleteProject)
	mux.HandleFunc("GET /api/v1/services", s.listServices)
	mux.HandleFunc("GET /api/v1/projects/{project}/services", s.listServices)
	mux.HandleFunc("PUT /api/v1/projects/{project}/services/{name}", s.putService)
	mux.HandleFunc("DELETE /api/v1/projects/{project}/services/{name}", s.deleteService)
	mux.HandleFunc("GET /api/v1/projects/{project}/services/{name}/deploys", s.listDeploys)
	mux.HandleFunc("POST /api/v1/projects/{project}/services/{name}/rollback", s.rollback)
	return mux
}

type server struct {
	cp  ControlPlane
	log *slog.Logger
}

func handleHealth(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write([]byte("ok\n"))
}

func handleVersion(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, version.Get())
}

// CreateJoinTokenRequest is the body of POST /api/v1/join-tokens. Both
// fields are optional.
type CreateJoinTokenRequest struct {
	// TTL is a Go duration such as "1h" or "30m".
	TTL  string `json:"ttl,omitempty"`
	Uses int    `json:"uses,omitempty"`
}

func (s *server) createJoinToken(w http.ResponseWriter, r *http.Request) {
	var req CreateJoinTokenRequest
	body := http.MaxBytesReader(w, r.Body, 64<<10)
	if err := json.NewDecoder(body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		writeError(w, http.StatusBadRequest, "request body must be JSON")
		return
	}
	var ttl time.Duration
	if req.TTL != "" {
		var err error
		if ttl, err = time.ParseDuration(req.TTL); err != nil {
			writeError(w, http.StatusBadRequest, "ttl must be a duration such as 1h or 30m")
			return
		}
	}
	tok, err := s.cp.CreateJoinToken(r.Context(), ttl, req.Uses)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, tok)
}

func (s *server) listNodes(w http.ResponseWriter, r *http.Request) {
	nodes, err := s.cp.ListNodes(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"nodes": nodes})
}

func (s *server) removeNode(w http.ResponseWriter, r *http.Request) {
	if err := s.cp.RemoveNode(r.Context(), r.PathValue("id")); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// CreateProjectRequest is the body of POST /api/v1/projects.
type CreateProjectRequest struct {
	Name string `json:"name"`
}

func (s *server) createProject(w http.ResponseWriter, r *http.Request) {
	var req CreateProjectRequest
	if !decodeStrict(w, r, &req, 64<<10) {
		return
	}
	p, err := s.cp.CreateProject(r.Context(), req.Name)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, p)
}

func (s *server) listProjects(w http.ResponseWriter, r *http.Request) {
	projects, err := s.cp.ListProjects(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"projects": projects})
}

func (s *server) deleteProject(w http.ResponseWriter, r *http.Request) {
	if err := s.cp.DeleteProject(r.Context(), r.PathValue("project")); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// listServices serves both GET /api/v1/services (every project) and
// GET /api/v1/projects/{project}/services.
func (s *server) listServices(w http.ResponseWriter, r *http.Request) {
	services, err := s.cp.ListServices(r.Context(), r.PathValue("project"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"services": services})
}

// PutServiceRequest is the body of PUT /api/v1/projects/{project}/services/{name}:
// a workload spec, optionally the node to pin the service to, and the
// domains to route to it. The request replaces the service's previous pin and
// domains.
type PutServiceRequest struct {
	workload.Spec
	PinnedNode string         `json:"pinned_node,omitempty"`
	Domains    []state.Domain `json:"domains,omitempty"`
}

func (s *server) putService(w http.ResponseWriter, r *http.Request) {
	var req PutServiceRequest
	if !decodeStrict(w, r, &req, 1<<20) {
		return
	}
	name := r.PathValue("name")
	if req.Name == "" {
		req.Name = name
	}
	if req.Name != name {
		writeError(w, http.StatusBadRequest, "name in the body does not match the URL")
		return
	}
	svc, err := s.cp.PutService(r.Context(), r.PathValue("project"), req.Spec,
		state.ServiceOptions{PinnedNode: req.PinnedNode, Domains: req.Domains})
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, svc)
}

func (s *server) deleteService(w http.ResponseWriter, r *http.Request) {
	if err := s.cp.DeleteService(r.Context(), r.PathValue("project"), r.PathValue("name")); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) listDeploys(w http.ResponseWriter, r *http.Request) {
	deploys, err := s.cp.ListDeploys(r.Context(), r.PathValue("project"), r.PathValue("name"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deploys": deploys})
}

// RollbackRequest is the optional body of POST .../services/{name}/rollback.
// To is the deploy to return to; 0 or no body means the newest deploy that
// succeeded before the latest one.
type RollbackRequest struct {
	To int `json:"to,omitempty"`
}

func (s *server) rollback(w http.ResponseWriter, r *http.Request) {
	var req RollbackRequest
	if r.ContentLength != 0 && !decodeStrict(w, r, &req, 1<<10) {
		return
	}
	if req.To < 0 {
		writeError(w, http.StatusBadRequest, "to must be a deploy number")
		return
	}
	svc, err := s.cp.Rollback(r.Context(), r.PathValue("project"), r.PathValue("name"), req.To)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, svc)
}

// decodeStrict decodes a JSON body that may not have unknown fields. It
// writes the error response and returns false if the body is not valid.
func decodeStrict(w http.ResponseWriter, r *http.Request, v any, limit int64) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body: "+err.Error())
		return false
	}
	return true
}

// fail maps a control-plane error to an HTTP status.
func (s *server) fail(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, controlplane.ErrInvalidArgument):
		writeError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, controlplane.ErrNotFound):
		writeError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, controlplane.ErrConflict):
		writeError(w, http.StatusConflict, err.Error())
	default:
		s.log.Error("api request failed", "err", err)
		writeError(w, http.StatusInternalServerError, "internal error")
	}
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
