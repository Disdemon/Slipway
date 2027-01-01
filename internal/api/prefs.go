package api

import (
	"net/http"

	"github.com/Disdemon/DokForge/internal/state"
)

// prefs answers GET /api/v1/prefs: how the member likes the dashboard.
func (s *server) prefs(w http.ResponseWriter, r *http.Request) {
	p, err := s.cp.Prefs(r.Context(), principalFrom(r.Context()).User.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

// changePrefs answers PATCH /api/v1/prefs: what it names is set, or removed
// when null; the rest stays.
func (s *server) changePrefs(w http.ResponseWriter, r *http.Request) {
	var req state.Prefs
	if !decodeStrict(w, r, &req, state.MaxPrefs) {
		return
	}
	p, err := s.cp.ChangePrefs(r.Context(), principalFrom(r.Context()).User.ID, req)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}
