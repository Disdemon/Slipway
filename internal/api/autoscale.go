package api

import (
	"net/http"

	"github.com/Disdemon/DokForge/internal/state"
)

// setAutoscale has a service's number of replicas follow how busy it is; see
// docs/adr/0086-automatic-scaling.md.
func (s *server) setAutoscale(w http.ResponseWriter, r *http.Request) {
	var req state.Autoscale
	if !decodeStrict(w, r, &req, 1<<10) {
		return
	}
	s.autoscale(w, r, &req)
}

// stopAutoscale has a service keep the number of replicas it has now.
func (s *server) stopAutoscale(w http.ResponseWriter, r *http.Request) { s.autoscale(w, r, nil) }

func (s *server) autoscale(w http.ResponseWriter, r *http.Request, a *state.Autoscale) {
	v, err := s.cp.SetAutoscale(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"), a)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}
