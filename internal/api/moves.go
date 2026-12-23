package api

import "net/http"

// Moving a service to another server with its files; see
// docs/adr/0060-moving-a-service.md.

func (s *server) moveService(w http.ResponseWriter, r *http.Request) {
	var req struct {
		// To is the server's ID or host name.
		To string `json:"to"`
		// UseCopy starts the service there on the copy of its files that an
		// older move left, instead of the files it has now.
		UseCopy bool `json:"use_copy"`
	}
	if !decodeStrict(w, r, &req, 1<<10) {
		return
	}
	v, err := s.cp.MoveService(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"), req.To, req.UseCopy)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, v)
}

func (s *server) cancelMove(w http.ResponseWriter, r *http.Request) {
	var req struct {
		// Force takes the service back although its new server cannot say
		// that it has stopped it: that server is off for good.
		Force bool `json:"force"`
	}
	if !decodeStrict(w, r, &req, 1<<10) {
		return
	}
	v, err := s.cp.CancelMove(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"), req.Force)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (s *server) cleanUpMoves(w http.ResponseWriter, r *http.Request) {
	var req struct {
		// Force cleans up although a domain still points at the old server,
		// or the copy may be the only one with the service's files.
		Force bool `json:"force"`
		// Seen, if set, are the reasons not to that force was given for, as
		// GET move/dns has them. Any other reason still refuses it.
		Seen []string `json:"seen"`
	}
	if !decodeStrict(w, r, &req, 64<<10) {
		return
	}
	v, err := s.cp.CleanUpMoves(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"), req.Force, req.Seen)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, v)
}

// moveDNS says where a moved service's domains point.
func (s *server) moveDNS(w http.ResponseWriter, r *http.Request) {
	v, err := s.cp.MoveDNS(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}
