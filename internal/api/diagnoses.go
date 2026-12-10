package api

import (
	"net/http"
	"strconv"

	"github.com/Disdemon/Slipway/internal/controlplane"
	"github.com/Disdemon/Slipway/internal/state"
)

// The AI diagnosis and logs routes; see docs/adr/0013-ai-diagnosis.md.

func (s *server) getAISettings(w http.ResponseWriter, r *http.Request) {
	view, err := s.cp.AISettings(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

// AISettingsRequest is the body of PUT /api/v1/ai. An empty API key keeps
// the stored one.
type AISettingsRequest struct {
	Provider string `json:"provider,omitempty"`
	Model    string `json:"model,omitempty"`
	APIKey   string `json:"api_key,omitempty"`
}

func (s *server) setAISettings(w http.ResponseWriter, r *http.Request) {
	var req AISettingsRequest
	if !decodeStrict(w, r, &req, 4<<10) {
		return
	}
	view, err := s.cp.SetAISettings(r.Context(), state.AISettings{Provider: req.Provider, Model: req.Model, APIKey: req.APIKey})
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (s *server) deleteAISettings(w http.ResponseWriter, r *http.Request) {
	if err := s.cp.DeleteAISettings(r.Context()); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) serviceLogs(w http.ResponseWriter, r *http.Request) {
	lines := 200
	if v := r.URL.Query().Get("lines"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			writeError(w, http.StatusBadRequest, "lines is a positive number")
			return
		}
		lines = n
	}
	logs, err := s.cp.ServiceLogs(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"), lines)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, logs)
}

func (s *server) listDiagnoses(w http.ResponseWriter, r *http.Request) {
	list, err := s.cp.ListDiagnoses(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"diagnoses": list})
}

// DiagnoseRequest is the body of POST .../diagnoses. With no subject, the
// newest failed deploy or build is diagnosed, else the service as it is.
type DiagnoseRequest struct {
	Subject state.DiagnosisSubject `json:"subject,omitempty"`
	Number  int                    `json:"number,omitempty"`
}

func (s *server) diagnose(w http.ResponseWriter, r *http.Request) {
	var req DiagnoseRequest
	if r.ContentLength != 0 && !decodeStrict(w, r, &req, 1<<10) {
		return
	}
	d, err := s.cp.Diagnose(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"),
		controlplane.DiagnoseRequest{Subject: req.Subject, Number: req.Number, By: requester(r)})
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, d)
}

func (s *server) getDiagnosis(w http.ResponseWriter, r *http.Request) {
	n, err := strconv.Atoi(r.PathValue("number"))
	if err != nil || n < 1 {
		writeError(w, http.StatusBadRequest, "a diagnosis is a positive number")
		return
	}
	d, err := s.cp.GetDiagnosis(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"), n)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, d)
}

// requester names who made a request, for the record.
func requester(r *http.Request) string {
	p := principalFrom(r.Context())
	if p.Token != nil {
		return p.User.Email + " (token " + p.Token.Name + ")"
	}
	return p.User.Email
}
