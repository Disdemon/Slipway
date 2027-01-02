package api

import (
	"net/http"

	"github.com/Disdemon/DokForge/internal/state"
)

// setSource changes what a service is built from; see
// docs/adr/0007-builds-from-git.md.
func (s *server) setSource(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Repository string `json:"repository"`
		Branch     string `json:"branch,omitempty"`
		// Context is the folder of the repository to build; empty is its root.
		Context    string `json:"context,omitempty"`
		Dockerfile string `json:"dockerfile,omitempty"`
		// Builder is "dockerfile", "railpack", or empty to find out.
		Builder string `json:"builder,omitempty"`
		// GitToken replaces the service's token for the repository, and ""
		// removes it. Without it, the token stays with the same repository.
		GitToken *string `json:"git_token,omitempty"`
	}
	if !decodeStrict(w, r, &req, 1<<14) {
		return
	}
	if req.Repository == "" {
		writeError(w, http.StatusBadRequest, "say which repository to build: repository, and branch if it is not main")
		return
	}
	v, err := s.cp.SetSource(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"), state.GitSource{
		Repository: req.Repository, Branch: req.Branch, Context: req.Context, Dockerfile: req.Dockerfile, Builder: req.Builder}, req.GitToken)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

// setWatch sets the paths a push must change to build a service; see
// docs/adr/0050-watch-paths.md.
func (s *server) setWatch(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Watch []string `json:"watch"`
	}
	if !decodeStrict(w, r, &req, 1<<15) {
		return
	}
	v, err := s.cp.SetWatch(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"), req.Watch)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}
