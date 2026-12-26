package api

import (
	"net/http"

	"github.com/Disdemon/Slipway/internal/controlplane"
	"github.com/Disdemon/Slipway/internal/state"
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

func (s *server) environmentMetrics(w http.ResponseWriter, r *http.Request) {
	m, err := s.cp.EnvironmentMetrics(r.Context(), r.PathValue("project"), environment(r), r.URL.Query().Get("range"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, m)
}

func (s *server) serviceTraffic(w http.ResponseWriter, r *http.Request) {
	t, err := s.cp.ServiceTraffic(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"), r.URL.Query().Get("range"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, t)
}

func (s *server) serviceTrafficPages(w http.ResponseWriter, r *http.Request) {
	t, err := s.cp.ServiceTrafficPages(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"), r.URL.Query().Get("range"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, t)
}

func (s *server) environmentTraffic(w http.ResponseWriter, r *http.Request) {
	t, err := s.cp.EnvironmentTraffic(r.Context(), r.PathValue("project"), environment(r), r.URL.Query().Get("range"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, t)
}

func (s *server) environmentLinks(w http.ResponseWriter, r *http.Request) {
	l, err := s.cp.EnvironmentLinks(r.Context(), r.PathValue("project"), environment(r), r.URL.Query().Get("range"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, l)
}

func (s *server) serviceUsage(w http.ResponseWriter, r *http.Request) {
	u, err := s.cp.ServiceUsage(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, u)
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
	// An alert about a server, with no project, is for everyone.
	list = reachable(r, list, func(a state.Alert) string { return a.Project })
	writeJSON(w, http.StatusOK, map[string]any{"alerts": list})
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

// ChannelRulesRequest is the body of PUT /api/v1/alert-channels/{id}/rules:
// the rules the channel gets, or null for every rule.
type ChannelRulesRequest struct {
	Rules []string `json:"rules"`
}

func (s *server) setAlertChannelRules(w http.ResponseWriter, r *http.Request) {
	var req ChannelRulesRequest
	if !decodeStrict(w, r, &req, 4<<10) {
		return
	}
	c, err := s.cp.SetAlertChannelRules(r.Context(), r.PathValue("id"), req.Rules)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, c)
}

func (s *server) getSMTP(w http.ResponseWriter, r *http.Request) {
	view, err := s.cp.SMTP(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

// SMTPRequest is the body of PUT /api/v1/smtp: the server alert emails go
// through. Security is starttls (the default), tls or none; a port of 0 is
// the usual one for it. An empty password keeps the stored one for the
// same user.
type SMTPRequest struct {
	Host     string `json:"host"`
	Port     int    `json:"port,omitempty"`
	Security string `json:"security,omitempty"`
	Username string `json:"username,omitempty"`
	Password string `json:"password,omitempty"`
	From     string `json:"from"`
}

func (s *server) setSMTP(w http.ResponseWriter, r *http.Request) {
	var req SMTPRequest
	if !decodeStrict(w, r, &req, 8<<10) {
		return
	}
	view, err := s.cp.SetSMTP(r.Context(), state.SMTPSettings{Host: req.Host, Port: req.Port, Security: req.Security,
		Username: req.Username, Password: req.Password, From: req.From})
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (s *server) deleteSMTP(w http.ResponseWriter, r *http.Request) {
	if err := s.cp.DeleteSMTP(r.Context()); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// SMTPTestRequest is the body of POST /api/v1/smtp/test.
type SMTPTestRequest struct {
	To string `json:"to"`
}

func (s *server) testSMTP(w http.ResponseWriter, r *http.Request) {
	var req SMTPTestRequest
	if !decodeStrict(w, r, &req, 1<<10) {
		return
	}
	if err := s.cp.TestSMTP(r.Context(), req.To); err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"sent": true})
}
