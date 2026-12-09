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
	"github.com/Disdemon/Slipway/internal/version"
	"github.com/Disdemon/Slipway/internal/workload"
)

// ControlPlane is what the API needs from the control plane.
type ControlPlane interface {
	CreateJoinToken(ctx context.Context, ttl time.Duration, uses int) (controlplane.IssuedToken, error)
	ListNodes(ctx context.Context) ([]controlplane.NodeStatus, error)
	RemoveNode(ctx context.Context, id string) error
	SetWorkload(ctx context.Context, nodeID string, spec workload.Spec) (uint64, error)
	RemoveWorkload(ctx context.Context, nodeID, name string) (uint64, error)
	NodeWorkloads(ctx context.Context, nodeID string) (controlplane.NodeWorkloads, error)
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
	mux.HandleFunc("GET /api/v1/nodes/{id}/workloads", s.nodeWorkloads)
	mux.HandleFunc("PUT /api/v1/nodes/{id}/workloads/{name}", s.putWorkload)
	mux.HandleFunc("DELETE /api/v1/nodes/{id}/workloads/{name}", s.deleteWorkload)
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

func (s *server) nodeWorkloads(w http.ResponseWriter, r *http.Request) {
	out, err := s.cp.NodeWorkloads(r.Context(), r.PathValue("id"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *server) putWorkload(w http.ResponseWriter, r *http.Request) {
	var spec workload.Spec
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&spec); err != nil {
		writeError(w, http.StatusBadRequest, "request body must be a workload spec: "+err.Error())
		return
	}
	name := r.PathValue("name")
	if spec.Name == "" {
		spec.Name = name
	}
	if spec.Name != name {
		writeError(w, http.StatusBadRequest, "name in the body does not match the URL")
		return
	}
	gen, err := s.cp.SetWorkload(r.Context(), r.PathValue("id"), spec)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]uint64{"generation": gen})
}

func (s *server) deleteWorkload(w http.ResponseWriter, r *http.Request) {
	gen, err := s.cp.RemoveWorkload(r.Context(), r.PathValue("id"), r.PathValue("name"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]uint64{"generation": gen})
}

// fail maps a control-plane error to an HTTP status.
func (s *server) fail(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, controlplane.ErrInvalidArgument):
		writeError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, controlplane.ErrNodeNotFound):
		writeError(w, http.StatusNotFound, "not found")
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
