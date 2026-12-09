// Package api serves the slipd HTTP API: the REST endpoints described by the
// OpenAPI 3.1 document and, later, the WebSocket event stream the dashboard
// and CLI subscribe to.
package api

import (
	"encoding/json"
	"net/http"

	"github.com/Disdemon/Slipway/internal/version"
)

// NewHandler returns the HTTP handler for the slipd API.
func NewHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", handleHealth)
	mux.HandleFunc("GET /api/v1/version", handleVersion)
	return mux
}

func handleHealth(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write([]byte("ok\n"))
}

func handleVersion(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, version.Get())
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
