package api

import "net/http"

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
