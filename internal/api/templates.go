package api

import (
	"net/http"

	"github.com/Disdemon/Slipway/internal/controlplane"
)

// Templates. See docs/adr/0021-templates.md.

func (s *server) listTemplates(w http.ResponseWriter, r *http.Request) {
	all, err := s.cp.Templates()
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"templates": all})
}

func (s *server) getTemplate(w http.ResponseWriter, r *http.Request) {
	t, err := s.cp.Template(r.PathValue("name"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, t)
}

// DeployTemplateRequest is the body of
// POST /api/v1/projects/{project}/templates/{name}.
type DeployTemplateRequest struct {
	Environment string `json:"environment,omitempty"`
	// Stack names its stack; empty is the template's name.
	Stack  string            `json:"stack,omitempty"`
	Inputs map[string]string `json:"inputs"`
}

func (s *server) deployTemplate(w http.ResponseWriter, r *http.Request) {
	var req DeployTemplateRequest
	if !decodeStrict(w, r, &req, 64<<10) {
		return
	}
	d, err := s.cp.DeployTemplate(r.Context(), r.PathValue("project"), req.Environment, r.PathValue("name"),
		controlplane.TemplateRequest{Stack: req.Stack, Inputs: req.Inputs})
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, d)
}
