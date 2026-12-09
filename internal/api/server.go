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
)

// ControlPlane is what the API needs from the control plane.
type ControlPlane interface {
	CreateJoinToken(ctx context.Context, ttl time.Duration, uses int) (controlplane.IssuedToken, error)
	ListNodes(ctx context.Context) ([]controlplane.NodeStatus, error)
	RemoveNode(ctx context.Context, id string) error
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

// fail maps a control-plane error to an HTTP status.
func (s *server) fail(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, controlplane.ErrInvalidArgument):
		writeError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, controlplane.ErrNodeNotFound):
		writeError(w, http.StatusNotFound, "node not found")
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
