package api

import "net/http"

// Files that outlive what they were made for. See
// docs/adr/0131-data-outlives-what-it-was-made-for.md.

func (s *server) nodeRemoval(w http.ResponseWriter, r *http.Request) {
	v, err := s.cp.NodeRemoval(r.Context(), r.PathValue("id"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (s *server) leftDatabases(w http.ResponseWriter, r *http.Request) {
	list, err := s.cp.LeftDatabases(r.Context(), r.PathValue("project"), environment(r))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"databases": list})
}

func (s *server) useLeftDatabase(w http.ResponseWriter, r *http.Request) {
	var req struct {
		// Name is what to call it; empty for the name it had.
		Name string `json:"name"`
		// Node is the server with the files, if its server was removed from
		// DokForge and joined again since.
		Node string `json:"node"`
	}
	if !decodeStrict(w, r, &req, 1<<10) {
		return
	}
	v, err := s.cp.UseLeftDatabase(r.Context(), r.PathValue("project"), environment(r), r.PathValue("id"), req.Name, req.Node)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, v)
}
