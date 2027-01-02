package api

import "net/http"

// A second copy of a database on another server; see
// docs/adr/0109-database-failover.md. How it does is in failover and
// failover_status of the service.

func (s *server) setFailover(w http.ResponseWriter, r *http.Request) {
	var req struct {
		// Second is the ID or host name of the server for the second copy,
		// and Third of the one that only votes. DokForge chooses what is left
		// out.
		Second string `json:"second"`
		Third  string `json:"third"`
	}
	if !decodeStrict(w, r, &req, 1<<10) {
		return
	}
	v, err := s.cp.SetFailover(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"), req.Second, req.Third)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, v)
}

func (s *server) removeFailover(w http.ResponseWriter, r *http.Request) {
	v, err := s.cp.RemoveFailover(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, v)
}

func (s *server) switchFailover(w http.ResponseWriter, r *http.Request) {
	v, err := s.cp.SwitchFailover(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, v)
}

func (s *server) replaceFailover(w http.ResponseWriter, r *http.Request) {
	var req struct {
		// Lost is the ID or host name of the server whose part another one
		// takes, or empty for one that was removed from DokForge.
		Lost string `json:"lost"`
		// To is the other one; DokForge chooses when it is left out.
		To string `json:"to"`
	}
	if !decodeStrict(w, r, &req, 1<<10) {
		return
	}
	v, err := s.cp.ReplaceFailover(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"), req.Lost, req.To)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, v)
}
