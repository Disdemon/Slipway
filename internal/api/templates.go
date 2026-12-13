package api

import (
	"net/http"

	"github.com/Disdemon/Slipway/internal/controlplane"
	"github.com/Disdemon/Slipway/internal/state"
	"github.com/Disdemon/Slipway/templates"
)

// Templates. See docs/adr/0021-templates.md.

// listTemplates lists every template. A community template comes without
// its file, which GET .../templates/{name}?catalogue= gives, to keep the
// list small.
func (s *server) listTemplates(w http.ResponseWriter, r *http.Request) {
	all, err := s.cp.Templates(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	for i := range all {
		if all[i].Tier == templates.TierCommunity {
			all[i].File = ""
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"templates": all})
}

func (s *server) getTemplate(w http.ResponseWriter, r *http.Request) {
	t, err := s.cp.Template(r.Context(), r.PathValue("name"), r.URL.Query().Get("catalogue"))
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
		controlplane.TemplateRequest{Stack: req.Stack, Inputs: req.Inputs, Catalogue: r.URL.Query().Get("catalogue")})
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, d)
}

// The community catalogue routes; see docs/adr/0038-community-templates.md.

func (s *server) listCatalogues(w http.ResponseWriter, r *http.Request) {
	list, err := s.cp.TemplateCatalogues(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"catalogues": list})
}

// CatalogueRequest is the body of POST /api/v1/template-catalogues and
// PUT /api/v1/template-catalogues/{id}. On PUT, fields left out stay, an
// empty token keeps the stored one, and clear_token removes it.
type CatalogueRequest struct {
	ID         string  `json:"id,omitempty"`
	Title      *string `json:"title,omitempty"`
	URL        *string `json:"url,omitempty"`
	Token      string  `json:"token,omitempty"`
	ClearToken bool    `json:"clear_token,omitempty"`
	Enabled    *bool   `json:"enabled,omitempty"`
}

func (s *server) addCatalogue(w http.ResponseWriter, r *http.Request) {
	var req CatalogueRequest
	if !decodeStrict(w, r, &req, 8<<10) {
		return
	}
	c := state.TemplateCatalogue{ID: req.ID, Token: req.Token}
	if req.Title != nil {
		c.Title = *req.Title
	}
	if req.URL != nil {
		c.URL = *req.URL
	}
	v, err := s.cp.AddTemplateCatalogue(r.Context(), c)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, v)
}

func (s *server) updateCatalogue(w http.ResponseWriter, r *http.Request) {
	var req CatalogueRequest
	if !decodeStrict(w, r, &req, 8<<10) {
		return
	}
	if req.ID != "" && req.ID != r.PathValue("id") {
		writeError(w, http.StatusBadRequest, "a catalogue's name cannot change")
		return
	}
	v, err := s.cp.UpdateTemplateCatalogue(r.Context(), r.PathValue("id"), state.CatalogueUpdate{
		Title: req.Title, URL: req.URL, Token: req.Token, ClearToken: req.ClearToken, Enabled: req.Enabled})
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (s *server) deleteCatalogue(w http.ResponseWriter, r *http.Request) {
	if err := s.cp.DeleteTemplateCatalogue(r.Context(), r.PathValue("id")); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// refreshCatalogues fetches the catalogues now. A catalogue that fails
// keeps its last copy; the list says why.
func (s *server) refreshCatalogues(w http.ResponseWriter, r *http.Request) {
	_ = s.cp.RefreshCatalogues(r.Context(), r.URL.Query().Get("id"))
	s.listCatalogues(w, r)
}
