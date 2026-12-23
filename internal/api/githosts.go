package api

import (
	"io"
	"net/http"

	"github.com/Disdemon/Slipway/internal/controlplane"
)

// The routes of git hosts besides GitHub; see docs/adr/0035-git-hosts.md.

func (s *server) listGitConnections(w http.ResponseWriter, r *http.Request) {
	out, err := s.cp.GitConnections(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *server) addGitConnection(w http.ResponseWriter, r *http.Request) {
	var req controlplane.GitConnectionRequest
	if !decodeStrict(w, r, &req, 16<<10) {
		return
	}
	c, err := s.cp.AddGitConnection(r.Context(), req)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, c)
}

func (s *server) deleteGitConnection(w http.ResponseWriter, r *http.Request) {
	if err := s.cp.DeleteGitConnection(r.Context(), r.PathValue("id")); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) gitConnectionRepositories(w http.ResponseWriter, r *http.Request) {
	repos, err := s.cp.GitConnectionRepositories(r.Context(), r.PathValue("id"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, repos)
}

// gitHook takes a delivery to a service's webhook, from any git host.
func (s *server) gitHook(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxHookBody))
	if err != nil {
		writeError(w, http.StatusRequestEntityTooLarge, "the payload is too large")
		return
	}
	res := s.cp.GitHook(r.Context(), r.PathValue("id"), r.Header, body)
	writeJSON(w, res.Status, res)
}

// gitConnectionHook takes a delivery to a webhook Slipway added through a
// git connection.
func (s *server) gitConnectionHook(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxHookBody))
	if err != nil {
		writeError(w, http.StatusRequestEntityTooLarge, "the payload is too large")
		return
	}
	res := s.cp.GitConnectionHook(r.Context(), r.PathValue("id"), r.Header, body)
	writeJSON(w, res.Status, res)
}

// hookRoutes are the webhook routes, on the API and on the listener that
// faces the internet.
func (s *server) hookRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST "+controlplane.HooksPath+"{id}", s.gitHook)
	mux.HandleFunc("POST "+controlplane.GitHooksPath+"{id}", s.gitHook)
	mux.HandleFunc("POST "+controlplane.ConnectionHooksPath+"{id}", s.gitConnectionHook)
	mux.HandleFunc("POST "+controlplane.AppHookPath, s.githubAppHook)
	mux.HandleFunc(controlplane.DeployLinksPath+"{id}/{secret}", s.useDeployLink)
}
