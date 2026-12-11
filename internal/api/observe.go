package api

import (
	"net/http"

	"github.com/Disdemon/Slipway/internal/controlplane"
)

// Metrics and alerts; see docs/adr/0014-observability.md.

func (s *server) serviceMetrics(w http.ResponseWriter, r *http.Request) {
	m, err := s.cp.ServiceMetrics(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"), r.URL.Query().Get("range"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, m)
}

func (s *server) nodeMetrics(w http.ResponseWriter, r *http.Request) {
	m, err := s.cp.NodeMetrics(r.Context(), r.PathValue("id"), r.URL.Query().Get("range"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, m)
}

// listAlerts answers GET /api/v1/alerts?firing=1.
func (s *server) listAlerts(w http.ResponseWriter, r *http.Request) {
	list, err := s.cp.ListAlerts(r.Context(), r.URL.Query().Get("firing") != "")
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"alerts": list})
}

func (s *server) listAlertRules(w http.ResponseWriter, r *http.Request) {
	rules, err := s.cp.ListAlertRules(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"rules": rules})
}

// SetAlertRuleRequest switches a rule on or off.
type SetAlertRuleRequest struct {
	Enabled *bool `json:"enabled"`
}

func (s *server) setAlertRule(w http.ResponseWriter, r *http.Request) {
	var req SetAlertRuleRequest
	if !decodeStrict(w, r, &req, 1<<10) {
		return
	}
	if req.Enabled == nil {
		writeError(w, http.StatusBadRequest, "enabled is required")
		return
	}
	rule, err := s.cp.SetAlertRule(r.Context(), r.PathValue("rule"), *req.Enabled)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, rule)
}

func (s *server) listAlertChannels(w http.ResponseWriter, r *http.Request) {
	list, err := s.cp.ListAlertChannels(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"channels": list})
}

func (s *server) addAlertChannel(w http.ResponseWriter, r *http.Request) {
	var req controlplane.ChannelRequest
	if !decodeStrict(w, r, &req, 4<<10) {
		return
	}
	c, err := s.cp.AddAlertChannel(r.Context(), req)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, c)
}

func (s *server) deleteAlertChannel(w http.ResponseWriter, r *http.Request) {
	if err := s.cp.DeleteAlertChannel(r.Context(), r.PathValue("id")); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) testAlertChannel(w http.ResponseWriter, r *http.Request) {
	if err := s.cp.TestAlertChannel(r.Context(), r.PathValue("id")); err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"sent": true})
}
