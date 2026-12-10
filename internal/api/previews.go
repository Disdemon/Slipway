package api

import (
	"net/http"

	"github.com/Disdemon/Slipway/internal/state"
)

// Preview environments. See docs/adr/0009-preview-environments.md.

// PreviewSettingsRequest is the body of PUT /api/v1/projects/{project}/previews.
// Zero values take the defaults: a TTL of 72 hours and at most 5 previews.
type PreviewSettingsRequest struct {
	Domain     string            `json:"domain"`
	TTLSeconds int64             `json:"ttl_seconds,omitempty"`
	Max        int               `json:"max,omitempty"`
	Env        map[string]string `json:"env,omitempty"`
}

func (s *server) setPreviewSettings(w http.ResponseWriter, r *http.Request) {
	var req PreviewSettingsRequest
	if !decodeStrict(w, r, &req, 1<<20) {
		return
	}
	p, err := s.cp.SetPreviewSettings(r.Context(), r.PathValue("project"), state.PreviewSettings{
		Domain: req.Domain, TTLSeconds: req.TTLSeconds, Max: req.Max, Env: req.Env,
	})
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
	writeJSON(w, http.StatusOK, map[string]any{"previews": previews})
}

func (s *server) removePreview(w http.ResponseWriter, r *http.Request) {
	// The reason goes on the pull request, so it names no one.
	if err := s.cp.RemovePreview(r.Context(), r.PathValue("name"), "it was removed in Slipway"); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
