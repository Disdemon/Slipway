package api

import (
	"net/http"

	"github.com/Disdemon/DokForge/internal/state"
)

// Domain rules and maintenance mode: see
// docs/adr/0053-domain-rules-and-maintenance.md.

// setDomainRules replaces a domain's redirects, basic auth users and
// response headers. A user sent without a password keeps theirs.
func (s *server) setDomainRules(w http.ResponseWriter, r *http.Request) {
	var req state.EdgeRules
	if !decodeStrict(w, r, &req, 256<<10) {
		return
	}
	rules, err := s.cp.SetDomainRules(r.Context(), r.PathValue("project"), r.PathValue("host"), req)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, rules)
}

// MaintenanceRequest is the body of PUT .../services/{name}/maintenance.
// The fields left out keep what the service has.
type MaintenanceRequest struct {
	Enabled    bool      `json:"enabled"`
	Title      *string   `json:"title,omitempty"`
	Message    *string   `json:"message,omitempty"`
	RetryAfter *int      `json:"retry_after_seconds,omitempty"`
	Allow      *[]string `json:"allow,omitempty"`
}

func (s *server) setMaintenance(w http.ResponseWriter, r *http.Request) {
	var req MaintenanceRequest
	if !decodeStrict(w, r, &req, 16<<10) {
		return
	}
	v, err := s.cp.SetMaintenance(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"),
		state.MaintenanceChange{Enabled: req.Enabled, Title: req.Title, Message: req.Message, RetryAfter: req.RetryAfter, Allow: req.Allow})
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}
