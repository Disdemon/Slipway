package api

import (
	"net/http"
	"time"
)

// setCIGate turns waiting for CI on or off for a service; see
// docs/adr/0052-wait-for-ci.md.
func (s *server) setCIGate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Enabled *bool `json:"enabled"`
		// TimeoutSeconds is the wait limit; left out, the service keeps its own.
		TimeoutSeconds int `json:"timeout_seconds"`
		// MinWaitSeconds is the least to wait for checks to report; left out,
		// likewise.
		MinWaitSeconds int `json:"min_wait_seconds"`
	}
	if !decodeStrict(w, r, &req, 1<<10) {
		return
	}
	if req.Enabled == nil {
		writeError(w, http.StatusBadRequest, "say whether the service waits for CI: enabled true or false")
		return
	}
	v, err := s.cp.SetCIGate(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"), *req.Enabled,
		time.Duration(req.TimeoutSeconds)*time.Second, time.Duration(req.MinWaitSeconds)*time.Second)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}
