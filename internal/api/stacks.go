package api

import (
	"net/http"

	"github.com/Disdemon/Slipway/internal/controlplane"
	"github.com/Disdemon/Slipway/internal/state"
)

// Compose stacks. See docs/adr/0019-compose.md.

// PutStackRequest is the body of PUT /api/v1/projects/{project}/stacks/{name}:
// the Compose file's place in a repository, or the file itself.
type PutStackRequest struct {
	Git     *state.StackGit `json:"git,omitempty"`
	Content string          `json:"content,omitempty"`
}

func (s *server) putStack(w http.ResponseWriter, r *http.Request) {
	var req PutStackRequest
	// A file of up to 1 MiB, escaped as JSON.
	if !decodeStrict(w, r, &req, 4<<20) {
		return
	}
	st, err := s.cp.PutStack(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"),
		controlplane.StackRequest{Git: req.Git, Content: req.Content})
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *server) applyStack(w http.ResponseWriter, r *http.Request) {
	st, err := s.cp.ApplyStack(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *server) getStack(w http.ResponseWriter, r *http.Request) {
	st, err := s.cp.GetStack(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

// listStacks lists a project's stacks, of every environment unless
// ?environment= names one.
func (s *server) listStacks(w http.ResponseWriter, r *http.Request) {
	stacks, err := s.cp.ListStacks(r.Context(), r.PathValue("project"), environment(r))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"stacks": stacks})
}

// deleteStack forgets a stack; its services keep running.
func (s *server) deleteStack(w http.ResponseWriter, r *http.Request) {
	if err := s.cp.DeleteStack(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name")); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
