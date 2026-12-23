package api

import "net/http"

// setSleep sets after how many minutes without a visitor a service sleeps, 0
// for never. See docs/adr/0070-sleeping-apps.md.
func (s *server) setSleep(w http.ResponseWriter, r *http.Request) {
	var req struct {
		AfterMinutes int `json:"after_minutes"`
	}
	if !decodeStrict(w, r, &req, 1<<10) {
		return
	}
	v, err := s.cp.SetSleep(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"), req.AfterMinutes)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

// wakeService wakes a sleeping service, and answers once it is awake.
func (s *server) wakeService(w http.ResponseWriter, r *http.Request) {
	v, err := s.cp.WakeService(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}
