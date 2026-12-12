package api

import "net/http"

// setPublicAccess turns a database's public port on or off, with the IPv4
// networks allowed to connect; see docs/adr/0036-public-databases.md.
func (s *server) setPublicAccess(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Enabled bool     `json:"enabled"`
		Allow   []string `json:"allow"`
	}
	if !decodeStrict(w, r, &req, 8<<10) {
		return
	}
	v, err := s.cp.SetPublicAccess(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"), req.Enabled, req.Allow)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}
