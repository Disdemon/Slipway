package api

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/Disdemon/DokForge/internal/controlplane"
	"github.com/Disdemon/DokForge/internal/state"
)

// The AI action routes; see docs/adr/0039-ai-actions.md.

func planFilter(r *http.Request) (state.PlanFilter, bool) {
	q := r.URL.Query()
	f := state.PlanFilter{Project: r.PathValue("project"), Environment: q.Get("environment"), Service: q.Get("service")}
	for _, st := range strings.Split(q.Get("status"), ",") {
		if st != "" {
			f.Statuses = append(f.Statuses, state.PlanStatus(st))
		}
	}
	for key, dst := range map[string]*int{"diagnosis": &f.Diagnosis, "limit": &f.Limit} {
		if v := q.Get(key); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil || n < 1 {
				return f, false
			}
			*dst = n
		}
	}
	if v := q.Get("alert"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 1 {
			return f, false
		}
		f.AlertID = n
	}
	return f, true
}

// listPlans answers GET /api/v1/ai/plans, across the projects the member
// can reach, and GET /api/v1/projects/{project}/ai/plans.
func (s *server) listPlans(w http.ResponseWriter, r *http.Request) {
	f, ok := planFilter(r)
	if !ok {
		writeError(w, http.StatusBadRequest, "diagnosis, alert and limit are positive numbers")
		return
	}
	if f.Project == "" && f.Environment != "" {
		writeError(w, http.StatusBadRequest, "environment goes with a project")
		return
	}
	// Asked for, not left out after: the plans of other projects would take
	// up the limit.
	f.Projects = principalFrom(r.Context()).User.OnlyProjects()
	plans, err := s.cp.ListPlans(r.Context(), f)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"plans": plans})
}

func planID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		writeError(w, http.StatusNotFound, "no such plan")
		return 0, false
	}
	return id, true
}

func (s *server) getPlan(w http.ResponseWriter, r *http.Request) {
	id, ok := planID(w, r)
	if !ok {
		return
	}
	p, err := s.cp.GetPlan(r.Context(), r.PathValue("project"), id)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

// decidePlan approves, denies or undoes a plan, as the member asking.
func (s *server) decidePlan(act func(*server, *http.Request, string, int64, string) (state.Plan, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, ok := planID(w, r)
		if !ok {
			return
		}
		p, err := act(s, r, r.PathValue("project"), id, requester(r))
		if err != nil {
			s.fail(w, err)
			return
		}
		writeJSON(w, http.StatusOK, p)
	}
}

func approvePlan(s *server, r *http.Request, project string, id int64, by string) (state.Plan, error) {
	return s.cp.ApprovePlan(r.Context(), project, id, by, tokenID(r))
}

// tokenID is the ID of the API token a request used, or "".
func tokenID(r *http.Request) string {
	if t := principalFrom(r.Context()).Token; t != nil {
		return t.ID
	}
	return ""
}

// proposePlan answers POST /api/v1/projects/{project}/ai/plans: an agent's
// change, which runs as the policies allow (ADR-040).
func (s *server) proposePlan(w http.ResponseWriter, r *http.Request) {
	var req controlplane.ProposeRequest
	if !decodeStrict(w, r, &req, 64<<10) {
		return
	}
	req.By, req.Token = requester(r), tokenID(r)
	p, err := s.cp.ProposePlan(r.Context(), r.PathValue("project"), req)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, p)
}

func denyPlan(s *server, r *http.Request, project string, id int64, by string) (state.Plan, error) {
	return s.cp.DenyPlan(r.Context(), project, id, by)
}

func undoPlan(s *server, r *http.Request, project string, id int64, by string) (state.Plan, error) {
	return s.cp.UndoPlan(r.Context(), project, id, by)
}

// aiTools answers GET /api/v1/ai/tools: the actions plans may take, and
// with ?project=&environment=, what the policies decide for each now.
func (s *server) aiTools(w http.ResponseWriter, r *http.Request) {
	project := r.URL.Query().Get("project")
	if project != "" && !principalFrom(r.Context()).User.CanReach(project) {
		writeError(w, http.StatusNotFound, "project "+project+" does not exist")
		return
	}
	tools, err := s.cp.AITools(r.Context(), project, r.URL.Query().Get("environment"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"tools": tools})
}

func (s *server) listAIPolicies(w http.ResponseWriter, r *http.Request) {
	list, err := s.cp.AIPolicies(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"policies": reachable(r, list, func(p state.AIPolicy) string { return p.Project })})
}

// AIPolicyRequest is the body of POST /api/v1/ai/policies.
type AIPolicyRequest struct {
	Project     string   `json:"project,omitempty"`
	Environment string   `json:"environment,omitempty"`
	Tools       []string `json:"tools,omitempty"`
	Mode        string   `json:"mode"`
	Days        []int    `json:"days,omitempty"`
	Start       string   `json:"start,omitempty"`
	End         string   `json:"end,omitempty"`
	TimeZone    string   `json:"time_zone,omitempty"`
}

func (s *server) addAIPolicy(w http.ResponseWriter, r *http.Request) {
	var req AIPolicyRequest
	if !decodeStrict(w, r, &req, 8<<10) {
		return
	}
	p, err := s.cp.AddAIPolicy(r.Context(), state.AIPolicy{Project: req.Project, Environment: req.Environment, Tools: req.Tools,
		Mode: req.Mode, Days: req.Days, Start: req.Start, End: req.End, TimeZone: req.TimeZone, CreatedBy: requester(r)})
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, p)
}

func (s *server) deleteAIPolicy(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		writeError(w, http.StatusNotFound, "no such policy")
		return
	}
	if err := s.cp.DeleteAIPolicy(r.Context(), id); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
