package api

import (
	"net/http"
	"slices"

	"github.com/Disdemon/DokForge/internal/state"
)

// HomeLayout is how Home is arranged, in the body and the answer of
// /api/v1/home. Without panels it is the usual order.
type HomeLayout struct {
	Panels []state.HomePanel `json:"panels,omitempty"`
}

// home answers GET /api/v1/home: Home for members who have not arranged
// theirs, without what the member cannot reach.
func (s *server) home(w http.ResponseWriter, r *http.Request) {
	panels, err := s.cp.HomePanels(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	u := principalFrom(r.Context()).User
	panels = slices.DeleteFunc(panels, func(p state.HomePanel) bool { return p.Project != "" && !u.CanReach(p.Project) })
	writeJSON(w, http.StatusOK, HomeLayout{Panels: panels})
}

func (s *server) setHome(w http.ResponseWriter, r *http.Request) {
	var req HomeLayout
	if !decodeStrict(w, r, &req, 64<<10) {
		return
	}
	if err := s.cp.SetHomePanels(r.Context(), req.Panels); err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, req)
}
