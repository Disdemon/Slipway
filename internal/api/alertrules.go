package api

import (
	"net/http"

	"github.com/Disdemon/DokForge/internal/controlplane"
)

// Alert rules, for everyone and for one project; see
// docs/adr/0054-telegram-and-alert-thresholds.md.

func (s *server) listAlertRules(w http.ResponseWriter, r *http.Request) {
	rules, err := s.cp.ListAlertRules(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"rules": rules})
}

// setAlertRule answers PUT /api/v1/alert-rules/{rule}. A field left out
// keeps its value; a null threshold or for_seconds goes back to the
// built-in one.
func (s *server) setAlertRule(w http.ResponseWriter, r *http.Request) {
	var patch controlplane.AlertRulePatch
	if !decodeStrict(w, r, &patch, 1<<10) {
		return
	}
	rule, err := s.cp.SetAlertRule(r.Context(), r.PathValue("rule"), patch)
	s.writeRule(w, rule, err)
}

func (s *server) resetAlertRule(w http.ResponseWriter, r *http.Request) {
	rule, err := s.cp.ResetAlertRule(r.Context(), r.PathValue("rule"))
	s.writeRule(w, rule, err)
}

func (s *server) listProjectAlertRules(w http.ResponseWriter, r *http.Request) {
	rules, err := s.cp.ProjectAlertRules(r.Context(), r.PathValue("project"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"rules": rules})
}

// setProjectAlertRule answers PUT
// /api/v1/projects/{project}/alert-rules/{rule}. A field left out keeps
// what the project has; a null threshold or for_seconds inherits again.
func (s *server) setProjectAlertRule(w http.ResponseWriter, r *http.Request) {
	var patch controlplane.AlertRulePatch
	if !decodeStrict(w, r, &patch, 1<<10) {
		return
	}
	rule, err := s.cp.SetProjectAlertRule(r.Context(), r.PathValue("project"), r.PathValue("rule"), patch)
	s.writeRule(w, rule, err)
}

func (s *server) resetProjectAlertRule(w http.ResponseWriter, r *http.Request) {
	rule, err := s.cp.ResetProjectAlertRule(r.Context(), r.PathValue("project"), r.PathValue("rule"))
	s.writeRule(w, rule, err)
}

func (s *server) writeRule(w http.ResponseWriter, rule controlplane.AlertRule, err error) {
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, rule)
}
