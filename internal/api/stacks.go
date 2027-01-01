package api

import (
	"net/http"

	"github.com/Disdemon/DokForge/internal/controlplane"
	"github.com/Disdemon/DokForge/internal/state"
)

// Stacks: Compose files and dokforge.toml files. See
// docs/adr/0019-compose.md and docs/adr/0020-dokforge-toml.md.

// PutStackRequest is the body of PUT /api/v1/projects/{project}/stacks/{name}:
// the file's place in a repository, or the file itself.
type PutStackRequest struct {
	// Kind is compose or dokforge; empty is compose, unless git names a
	// .toml file.
	Kind    string          `json:"kind,omitempty"`
	Git     *state.StackGit `json:"git,omitempty"`
	Content string          `json:"content,omitempty"`
	// Uploads, for a pasted dokforge.toml, are the digests of the source
	// uploaded for its services built from folders.
	Uploads map[string]string `json:"uploads,omitempty"`
	// Variables are the values a Compose file takes as ${NAME}, as its .env
	// file has them. Left out, a stack keeps those it has.
	Variables map[string]string `json:"variables,omitempty"`
}

func (s *server) putStack(w http.ResponseWriter, r *http.Request) {
	var req PutStackRequest
	// A file of up to 1 MiB, escaped as JSON.
	if !decodeStrict(w, r, &req, 4<<20) {
		return
	}
	st, err := s.cp.PutStack(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"),
		controlplane.StackRequest{Kind: req.Kind, Git: req.Git, Content: req.Content, Uploads: req.Uploads, Variables: req.Variables})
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
	writeJSON(w, http.StatusOK, shownStack(r, st))
}

// shownStack is a stack without its file for a Viewer, who may not see what
// is secret in it.
func shownStack(r *http.Request, st controlplane.StackView) controlplane.StackView {
	if state.RoleRank(principalFrom(r.Context()).User.Role) < state.RoleRank(state.RoleDeveloper) && st.Content != "" {
		st.Content, st.ContentHidden = "", true
	}
	return st
}

// listStacks lists a project's stacks, of every environment unless
// ?environment= names one.
func (s *server) listStacks(w http.ResponseWriter, r *http.Request) {
	stacks, err := s.cp.ListStacks(r.Context(), r.PathValue("project"), environment(r))
	if err != nil {
		s.fail(w, err)
		return
	}
	for i := range stacks {
		stacks[i] = shownStack(r, stacks[i])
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

// appUpdate says what the newer version of the template an app was deployed
// from would change, or 404 when there is none. See
// docs/adr/0083-app-updates.md.
func (s *server) appUpdate(w http.ResponseWriter, r *http.Request) {
	u, err := s.cp.AppUpdate(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, u)
}

// UpdateAppRequest is the body of
// POST /api/v1/projects/{project}/stacks/{name}/update.
type UpdateAppRequest struct {
	// Revision is that of the update as it was shown.
	Revision string `json:"revision"`
	// Inputs are those it asks for.
	Inputs map[string]string `json:"inputs,omitempty"`
}

func (s *server) updateApp(w http.ResponseWriter, r *http.Request) {
	var req UpdateAppRequest
	if !decodeStrict(w, r, &req, 64<<10) {
		return
	}
	st, err := s.cp.UpdateApp(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"), req.Revision, req.Inputs)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}
