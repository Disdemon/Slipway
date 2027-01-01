package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/Disdemon/DokForge/internal/controlplane"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/uptime"
)

// Uptime checks, probes, status pages and incidents (ADR-041).

func (s *server) uptimeRoutes(mux *http.ServeMux, view, deploy, admin func(http.HandlerFunc) http.HandlerFunc) {
	mux.HandleFunc("GET /api/v1/uptime/checks", view(s.listUptimeChecks))
	mux.HandleFunc("GET /api/v1/projects/{project}/uptime/checks/{id}", view(s.getUptimeCheck))
	mux.HandleFunc("POST /api/v1/projects/{project}/uptime/checks", deploy(s.createUptimeCheck))
	mux.HandleFunc("PATCH /api/v1/projects/{project}/uptime/checks/{id}", deploy(s.updateUptimeCheck))
	mux.HandleFunc("DELETE /api/v1/projects/{project}/uptime/checks/{id}", deploy(s.deleteUptimeCheck))
	mux.HandleFunc("GET /api/v1/uptime/probes", admin(s.listProbes))
	mux.HandleFunc("POST /api/v1/uptime/probes", admin(s.createProbe))
	mux.HandleFunc("DELETE /api/v1/uptime/probes/{id}", admin(s.deleteProbe))
	// Probes sign in with their own token.
	mux.HandleFunc("POST /api/v1/uptime/probe", s.probeExchange)
	mux.HandleFunc("GET /api/v1/status-pages", view(s.listStatusPages))
	mux.HandleFunc("POST /api/v1/status-pages", admin(s.saveStatusPage))
	mux.HandleFunc("PUT /api/v1/status-pages/{id}", admin(s.saveStatusPage))
	mux.HandleFunc("PATCH /api/v1/status-pages/{id}", admin(s.saveStatusPage))
	mux.HandleFunc("DELETE /api/v1/status-pages/{id}", admin(s.deleteStatusPage))
	mux.HandleFunc("POST /api/v1/status-pages/{id}/incidents", admin(s.openIncident))
	mux.HandleFunc("GET /api/v1/incidents", view(s.listIncidents))
	mux.HandleFunc("POST /api/v1/incidents/{id}/updates", admin(s.updateIncident))
	// Public pages, also served at their own domains.
	mux.HandleFunc("GET /status/{slug}", s.statusPage)
	mux.HandleFunc("GET /status/{slug}/status.json", s.statusPage)
}

func pathID(w http.ResponseWriter, r *http.Request, what string) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		writeError(w, http.StatusNotFound, "no such "+what)
		return 0, false
	}
	return id, true
}

func (s *server) listUptimeChecks(w http.ResponseWriter, r *http.Request) {
	list, err := s.cp.ListUptimeChecks(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"checks": reachable(r, list, func(c controlplane.UptimeCheckView) string { return c.Project })})
}

func (s *server) getUptimeCheck(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "uptime check")
	if !ok {
		return
	}
	c, err := s.cp.GetUptimeCheck(r.Context(), r.PathValue("project"), id)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, c)
}

// UptimeCheckRequest is the body of POST .../uptime/checks.
type UptimeCheckRequest struct {
	Name           string `json:"name,omitempty"`
	Kind           string `json:"kind"`
	Target         string `json:"target"`
	ExpectedStatus int    `json:"expected_status,omitempty"`
	Keyword        string `json:"keyword,omitempty"`
	Interval       int    `json:"interval_seconds,omitempty"`
	Timeout        int    `json:"timeout_seconds,omitempty"`
}

func (s *server) createUptimeCheck(w http.ResponseWriter, r *http.Request) {
	var req UptimeCheckRequest
	if !decodeStrict(w, r, &req, 16<<10) {
		return
	}
	c, err := s.cp.CreateUptimeCheck(r.Context(), r.PathValue("project"), state.UptimeCheck{Name: req.Name, Kind: req.Kind, Target: req.Target,
		ExpectedStatus: req.ExpectedStatus, Keyword: req.Keyword, Interval: req.Interval, Timeout: req.Timeout})
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, c)
}

func (s *server) updateUptimeCheck(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "uptime check")
	if !ok {
		return
	}
	var u state.UptimeCheckUpdate
	if !decodeStrict(w, r, &u, 16<<10) {
		return
	}
	c, err := s.cp.UpdateUptimeCheck(r.Context(), r.PathValue("project"), id, u)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, c)
}

func (s *server) deleteUptimeCheck(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "uptime check")
	if !ok {
		return
	}
	if err := s.cp.DeleteUptimeCheck(r.Context(), r.PathValue("project"), id); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) listProbes(w http.ResponseWriter, r *http.Request) {
	list, err := s.cp.ListProbes(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	if list == nil {
		list = []state.Probe{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"probes": list})
}

func (s *server) createProbe(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name string `json:"name"`
	}
	if !decodeStrict(w, r, &req, 1<<10) {
		return
	}
	p, err := s.cp.CreateProbe(r.Context(), req.Name)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, p)
}

func (s *server) deleteProbe(w http.ResponseWriter, r *http.Request) {
	if err := s.cp.DeleteProbe(r.Context(), r.PathValue("id")); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ProbeRequest is the body of POST /api/v1/uptime/probe: a probe's results
// since its last call. The answer lists the checks it runs.
type ProbeRequest struct {
	Results ProbeResults `json:"results"`
}

// ProbeResults are as many results as a probe keeps, at most.
type ProbeResults []uptime.Result

// UnmarshalJSON stops at one too many: an empty result is two bytes as JSON
// and over a hundred here.
func (p *ProbeResults) UnmarshalJSON(b []byte) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	switch t, err := dec.Token(); {
	case err != nil || t == nil:
		return err
	case t != json.Delim('['):
		return errors.New("results is a list")
	}
	for dec.More() {
		if len(*p) == uptime.MaxPending {
			return fmt.Errorf("send at most %d results at once", uptime.MaxPending)
		}
		var r uptime.Result
		if err := dec.Decode(&r); err != nil {
			return err
		}
		*p = append(*p, r)
	}
	return nil
}

func (s *server) probeExchange(w http.ResponseWriter, r *http.Request) {
	// Whose it is first: what a stranger sends is not read.
	token, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	probe, err := s.cp.ProbeByToken(r.Context(), strings.TrimSpace(token))
	if errors.Is(err, controlplane.ErrUnauthenticated) {
		w.Header().Set("WWW-Authenticate", `Bearer realm="dokforge-probe"`)
		writeError(w, http.StatusUnauthorized, "send the probe's token as Authorization: Bearer <token>")
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	var req ProbeRequest
	if !decodeStrict(w, r, &req, 2<<20) {
		return
	}
	host, _, _ := net.SplitHostPort(r.RemoteAddr)
	checks, err := s.cp.ProbeExchange(r.Context(), probe, host, req.Results)
	if err != nil {
		s.fail(w, err)
		return
	}
	if checks == nil {
		checks = []uptime.Check{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"checks": checks})
}

func (s *server) listStatusPages(w http.ResponseWriter, r *http.Request) {
	list, err := s.cp.ListStatusPages(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	if list == nil {
		list = []state.StatusPage{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"pages": list})
}

// StatusPageRequest is the body of POST and PUT /api/v1/status-pages, and of
// PATCH, where what is left out stays as it is.
type StatusPageRequest struct {
	Slug        string              `json:"slug"`
	Title       string              `json:"title"`
	Domain      string              `json:"domain,omitempty"`
	Description string              `json:"description,omitempty"`
	LogoURL     string              `json:"logo_url,omitempty"`
	Accent      string              `json:"accent,omitempty"`
	Groups      []state.StatusGroup `json:"groups"`
}

func (s *server) saveStatusPage(w http.ResponseWriter, r *http.Request) {
	var id int64
	if r.PathValue("id") != "" {
		var ok bool
		if id, ok = pathID(w, r, "status page"); !ok {
			return
		}
	}
	var req StatusPageRequest
	var groups []state.StatusGroup
	if r.Method == http.MethodPatch {
		list, err := s.cp.ListStatusPages(r.Context())
		if err != nil {
			s.fail(w, err)
			return
		}
		i := slices.IndexFunc(list, func(p state.StatusPage) bool { return p.ID == id })
		if i < 0 {
			writeError(w, http.StatusNotFound, "no such status page")
			return
		}
		p := list[i]
		groups = p.Groups
		req = StatusPageRequest{Slug: p.Slug, Title: p.Title, Domain: p.Domain, Description: p.Description, LogoURL: p.LogoURL, Accent: p.Accent}
	}
	if !decodeStrict(w, r, &req, 64<<10) {
		return
	}
	if req.Groups == nil {
		req.Groups = groups
	}
	p, err := s.cp.SaveStatusPage(r.Context(), state.StatusPage{ID: id, Slug: req.Slug, Title: req.Title, Domain: req.Domain,
		Description: req.Description, LogoURL: req.LogoURL, Accent: req.Accent, Groups: req.Groups})
	if err != nil {
		s.fail(w, err)
		return
	}
	code := http.StatusOK
	if id == 0 {
		code = http.StatusCreated
	}
	writeJSON(w, code, p)
}

func (s *server) deleteStatusPage(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "status page")
	if !ok {
		return
	}
	if err := s.cp.DeleteStatusPage(r.Context(), id); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) openIncident(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "status page")
	if !ok {
		return
	}
	var req controlplane.IncidentRequest
	if !decodeStrict(w, r, &req, 16<<10) {
		return
	}
	req.By = requester(r)
	in, err := s.cp.OpenIncident(r.Context(), id, req)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, in)
}

func (s *server) updateIncident(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "incident")
	if !ok {
		return
	}
	var req controlplane.IncidentRequest
	if !decodeStrict(w, r, &req, 16<<10) {
		return
	}
	req.By = requester(r)
	in, err := s.cp.UpdateIncident(r.Context(), id, req)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, in)
}

func (s *server) listIncidents(w http.ResponseWriter, r *http.Request) {
	list, err := s.cp.ListIncidents(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	checks, err := s.cp.ListUptimeChecks(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	projectOf := map[int64]string{}
	for _, c := range checks {
		projectOf[c.ID] = c.Project
	}
	// A check's incident is its project's; a page's is everyone's, as the
	// page is public.
	out := []state.Incident{}
	for _, in := range list {
		if in.CheckID == 0 || len(reachable(r, []string{projectOf[in.CheckID]}, func(p string) string { return p })) == 1 {
			out = append(out, in)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"incidents": out})
}
