package api

import (
	"net/http"
	"time"
)

// inbox answers GET /api/v1/inbox: what happened that the member may want
// to know (ADR-068).
func (s *server) inbox(w http.ResponseWriter, r *http.Request) {
	box, err := s.cp.Inbox(r.Context(), principalFrom(r.Context()).User)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, box)
}

// readInbox answers POST /api/v1/inbox/read: items marks them read, and to
// marks everything up to that time.
func (s *server) readInbox(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Items []string  `json:"items"`
		To    time.Time `json:"to"`
	}
	if !decodeStrict(w, r, &req, 32<<10) {
		return
	}
	if err := s.cp.MarkInboxRead(r.Context(), principalFrom(r.Context()).User.ID, req.Items, req.To); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// overview answers GET /api/v1/overview: what the home page shows of the
// member's projects (ADR-074).
func (s *server) overview(w http.ResponseWriter, r *http.Request) {
	o, err := s.cp.Overview(r.Context(), principalFrom(r.Context()).User)
	if err != nil {
		s.fail(w, err)
		return
	}
	o.Events = forViewer(r, o.Events)
	writeJSON(w, http.StatusOK, o)
}
