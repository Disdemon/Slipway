package api

import (
	"net/http"

	"github.com/Disdemon/DokForge/internal/controlplane"
)

// Updates of a server's operating system: see docs/adr/0075-server-updates.md.

func (s *server) nodeSystem(w http.ResponseWriter, r *http.Request) {
	d, err := s.cp.NodeSystemOf(r.Context(), r.PathValue("id"))
	s.writeSystem(w, http.StatusOK, d, err)
}

func (s *server) checkNodeUpdates(w http.ResponseWriter, r *http.Request) {
	d, err := s.cp.CheckNodeUpdates(r.Context(), r.PathValue("id"))
	s.writeSystem(w, http.StatusOK, d, err)
}

// InstallUpdatesRequest is the body of POST
// /api/v1/nodes/{id}/updates/install. Without one, every update but Docker's
// own is installed.
type InstallUpdatesRequest struct {
	SecurityOnly bool `json:"security_only,omitempty"`
	// Docker also updates Docker, which restarts every app on the server.
	Docker bool `json:"docker,omitempty"`
}

func (s *server) installNodeUpdates(w http.ResponseWriter, r *http.Request) {
	var req InstallUpdatesRequest
	if r.ContentLength != 0 && !decodeStrict(w, r, &req, 1<<10) {
		return
	}
	d, err := s.cp.InstallNodeUpdates(r.Context(), r.PathValue("id"), req.SecurityOnly, req.Docker)
	s.writeSystem(w, http.StatusAccepted, d, err)
}

func (s *server) restartNode(w http.ResponseWriter, r *http.Request) {
	if err := s.cp.RestartNode(r.Context(), r.PathValue("id")); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusAccepted)
}

func (s *server) writeSystem(w http.ResponseWriter, code int, d controlplane.NodeSystemDetails, err error) {
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, code, d)
}
