package api

import (
	"net/http"

	"github.com/Disdemon/DokForge/internal/controlplane"
	"github.com/Disdemon/DokForge/internal/state"
)

// Preview environments. See docs/adr/0009-preview-environments.md.

// PreviewSettingsRequest is the body of PUT /api/v1/projects/{project}/previews.
// Zero values take the defaults: a TTL of 72 hours and at most 5 previews.
// With PATCH, what is left out stays as it is.
type PreviewSettingsRequest struct {
	// Base is the environment previews copy; empty means production.
	Base       string            `json:"base,omitempty"`
	Domain     string            `json:"domain"`
	TTLSeconds int64             `json:"ttl_seconds,omitempty"`
	Max        int               `json:"max,omitempty"`
	Env        map[string]string `json:"env,omitempty"`
	// SleepAfter is after how many minutes without a visitor previews sleep,
	// 0 for as what they copy; left out, it stays as it is.
	SleepAfter *int `json:"sleep_after_minutes,omitempty"`
}

func (s *server) setPreviewSettings(w http.ResponseWriter, r *http.Request) {
	var cur state.PreviewSettings
	projects, err := s.cp.ListProjects(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	on := false
	for _, p := range projects {
		if p.Name == r.PathValue("project") && p.Previews != nil {
			cur, on = *p.Previews, true
		}
	}
	var req PreviewSettingsRequest
	if r.Method == http.MethodPatch {
		if !on {
			writeError(w, http.StatusConflict, "previews are not on for this project")
			return
		}
		req = PreviewSettingsRequest{Base: cur.Base, Domain: cur.Domain, TTLSeconds: cur.TTLSeconds, Max: cur.Max}
	}
	if !decodeStrict(w, r, &req, 1<<20) {
		return
	}
	if r.Method == http.MethodPatch && req.Env == nil {
		req.Env = cur.Env
	}
	settings := state.PreviewSettings{Base: req.Base, Domain: req.Domain, TTLSeconds: req.TTLSeconds, Max: req.Max, Env: req.Env, SleepAfter: cur.SleepAfter}
	if req.SleepAfter != nil {
		settings.SleepAfter = *req.SleepAfter
	}
	p, err := s.cp.SetPreviewSettings(r.Context(), r.PathValue("project"), settings)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

func (s *server) disablePreviews(w http.ResponseWriter, r *http.Request) {
	p, err := s.cp.DisablePreviews(r.Context(), r.PathValue("project"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

// listPreviews serves GET /api/v1/previews (every project's) and
// GET /api/v1/projects/{project}/previews.
func (s *server) listPreviews(w http.ResponseWriter, r *http.Request) {
	previews, err := s.cp.ListPreviews(r.Context(), r.PathValue("project"))
	if err != nil {
		s.fail(w, err)
		return
	}
	previews = reachable(r, previews, func(p state.Preview) string { return p.Project })
	writeJSON(w, http.StatusOK, map[string]any{"previews": previews})
}

func (s *server) removePreview(w http.ResponseWriter, r *http.Request) {
	// The reason goes on the pull request, so it names no one.
	if err := s.cp.RemovePreview(r.Context(), r.PathValue("project"), r.PathValue("environment"), "it was removed in DokForge"); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// createPreview serves POST /api/v1/projects/{project}/previews: a preview of
// a branch or an image. Asked again, it brings that preview up to date and
// starts its time over.
func (s *server) createPreview(w http.ResponseWriter, r *http.Request) {
	var req controlplane.PreviewOf
	if !decodeStrict(w, r, &req, 1<<12) {
		return
	}
	out, err := s.cp.CreatePreview(r.Context(), r.PathValue("project"), req)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, out)
}

func (s *server) listBranches(w http.ResponseWriter, r *http.Request) {
	out, err := s.cp.Branches(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// CreateEnvironmentRequest is the body of POST
// /api/v1/projects/{project}/environments. From names an environment to
// copy, without its secrets and domains; empty makes an empty one.
type CreateEnvironmentRequest struct {
	Name string `json:"name"`
	From string `json:"from,omitempty"`
}

func (s *server) createEnvironment(w http.ResponseWriter, r *http.Request) {
	var req CreateEnvironmentRequest
	if !decodeStrict(w, r, &req, 1<<10) {
		return
	}
	out, err := s.cp.CreateEnvironment(r.Context(), r.PathValue("project"), req.Name, req.From)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, out)
}

func (s *server) deleteEnvironment(w http.ResponseWriter, r *http.Request) {
	if _, err := s.cp.DeleteEnvironment(r.Context(), r.PathValue("project"), r.PathValue("environment"), "it was removed in DokForge"); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
