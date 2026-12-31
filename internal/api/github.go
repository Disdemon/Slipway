package api

import (
	"io"
	"net/http"
)

// The GitHub App routes; see docs/adr/0011-github-app.md.

func (s *server) getGitHub(w http.ResponseWriter, r *http.Request) {
	info, err := s.cp.GitHub(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, info)
}

// GitHubManifestRequest is the body of POST /api/v1/github/manifest.
type GitHubManifestRequest struct {
	// Origin is the dashboard's address, where GitHub sends the browser
	// back.
	Origin string `json:"origin"`
	// Organization, if not empty, owns the app; otherwise the person
	// signed in to GitHub does.
	Organization string `json:"organization,omitempty"`
	// Writes lets the app push branches, for the pull requests that the AI's
	// code fixes come in.
	Writes bool `json:"writes,omitempty"`
}

func (s *server) githubManifest(w http.ResponseWriter, r *http.Request) {
	var req GitHubManifestRequest
	if !decodeStrict(w, r, &req, 4<<10) {
		return
	}
	form, err := s.cp.GitHubManifest(r.Context(), req.Origin, req.Organization, req.Writes)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, form)
}

// GitHubConnectRequest is the body of POST /api/v1/github/connect: what
// GitHub sent the browser back with once the app was made.
type GitHubConnectRequest struct {
	Code  string `json:"code"`
	State string `json:"state"`
}

func (s *server) githubConnect(w http.ResponseWriter, r *http.Request) {
	var req GitHubConnectRequest
	if !decodeStrict(w, r, &req, 4<<10) {
		return
	}
	info, err := s.cp.GitHubConnect(r.Context(), req.Code, req.State)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, info)
}

// GitHubInstalledRequest is the body of POST /api/v1/github/installations:
// the installation GitHub sent the browser back with.
type GitHubInstalledRequest struct {
	InstallationID int64 `json:"installation_id"`
}

func (s *server) githubInstalled(w http.ResponseWriter, r *http.Request) {
	var req GitHubInstalledRequest
	if !decodeStrict(w, r, &req, 1<<10) {
		return
	}
	if req.InstallationID <= 0 {
		writeError(w, http.StatusBadRequest, "installation_id is required")
		return
	}
	info, err := s.cp.GitHubInstalled(r.Context(), req.InstallationID)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, info)
}

func (s *server) githubDisconnect(w http.ResponseWriter, r *http.Request) {
	if err := s.cp.GitHubDisconnect(r.Context()); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) githubRepositories(w http.ResponseWriter, r *http.Request) {
	repos, err := s.cp.GitHubRepositories(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, repos)
}

func (s *server) githubAppHook(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxHookBody))
	if err != nil {
		writeError(w, http.StatusRequestEntityTooLarge, "the payload is too large")
		return
	}
	res := s.cp.GitHubAppHook(r.Context(), r.Header.Get("X-GitHub-Event"), r.Header.Get("X-Hub-Signature-256"), body)
	writeJSON(w, res.Status, res)
}
