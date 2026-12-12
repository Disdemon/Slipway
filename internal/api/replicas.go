package api

import "net/http"

// scaleService sets how many replicas a service runs; see
// docs/adr/0034-replicas.md.
func (s *server) scaleService(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Replicas int `json:"replicas"`
	}
	if !decodeStrict(w, r, &req, 1<<10) {
		return
	}
	v, err := s.cp.ScaleService(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"), req.Replicas)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}
