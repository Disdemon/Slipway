package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/Disdemon/DokForge/internal/controlplane"
	"github.com/Disdemon/DokForge/internal/state"
)

func (f *fakeControlPlane) AITools(_ context.Context, project, env string) ([]controlplane.ToolView, error) {
	v := controlplane.ToolView{}
	v.Name = "restart_service"
	if project != "" {
		v.Decision = &controlplane.Decision{Mode: state.PolicyApprove, Reason: "Production needs a person's approval."}
	}
	return []controlplane.ToolView{v}, nil
}

func (f *fakeControlPlane) ListPlans(_ context.Context, pf state.PlanFilter) ([]state.Plan, error) {
	f.planFilter = pf
	plans := []state.Plan{{ID: 1, Project: "default", Status: state.PlanProposed}, {ID: 2, Project: "shop", Status: state.PlanProposed}}
	return slices.DeleteFunc(plans, func(p state.Plan) bool { return pf.Projects != nil && !slices.Contains(pf.Projects, p.Project) }), nil
}

func (f *fakeControlPlane) GetPlan(_ context.Context, project string, id int64) (state.Plan, error) {
	if id != 1 || project != "default" {
		return state.Plan{}, fmt.Errorf("%w: no plan #%d", controlplane.ErrNotFound, id)
	}
	return state.Plan{ID: 1, Project: "default", Status: state.PlanProposed}, nil
}

func (f *fakeControlPlane) decide(project string, id int64, by string, status state.PlanStatus) (state.Plan, error) {
	p, err := f.GetPlan(context.Background(), project, id)
	if err != nil {
		return p, err
	}
	f.planBy = by
	p.Status, p.DecidedBy = status, by
	return p, nil
}

func (f *fakeControlPlane) ApprovePlan(_ context.Context, project string, id int64, by, token string) (state.Plan, error) {
	if token != "" && token == f.proposedWith {
		return state.Plan{}, fmt.Errorf("%w: proposed with this token", controlplane.ErrForbidden)
	}
	return f.decide(project, id, by, state.PlanRunning)
}

func (f *fakeControlPlane) ProposePlan(_ context.Context, project string, req controlplane.ProposeRequest) (state.Plan, error) {
	if len(req.Steps) == 0 {
		return state.Plan{}, fmt.Errorf("%w: a plan has 1 to 5 steps", controlplane.ErrInvalidArgument)
	}
	f.proposed, f.proposedWith = req, req.Token
	return state.Plan{ID: 1, Project: project, Environment: req.Environment, Status: state.PlanProposed}, nil
}

func (f *fakeControlPlane) DenyPlan(_ context.Context, project string, id int64, by string) (state.Plan, error) {
	return f.decide(project, id, by, state.PlanDenied)
}

func (f *fakeControlPlane) UndoPlan(_ context.Context, project string, id int64, by string) (state.Plan, error) {
	return f.decide(project, id, by, state.PlanUndoing)
}

func (f *fakeControlPlane) AIPolicies(context.Context) ([]state.AIPolicy, error) {
	return append([]state.AIPolicy{{ID: 1, Project: "shop", Mode: state.PolicyOff}}, f.policies...), nil
}

func (f *fakeControlPlane) AddAIPolicy(_ context.Context, p state.AIPolicy) (state.AIPolicy, error) {
	if p.Mode == "" {
		return p, fmt.Errorf("%w: a policy needs a mode", controlplane.ErrInvalidArgument)
	}
	p.ID = int64(len(f.policies) + 2)
	f.policies = append(f.policies, p)
	return p, nil
}

func (f *fakeControlPlane) DeleteAIPolicy(_ context.Context, id int64) error {
	if id != 1 {
		return controlplane.ErrNotFound
	}
	return nil
}

func TestAIActionRoutes(t *testing.T) {
	f := &fakeControlPlane{}
	rec := serve(t, f, http.MethodGet, "/api/v1/ai/plans?status=proposed,blocked&limit=5", "")
	if rec.Code != http.StatusOK || len(f.planFilter.Statuses) != 2 || f.planFilter.Limit != 5 || !strings.Contains(rec.Body.String(), `"plans":[`) {
		t.Fatalf("inbox: %d %s %+v", rec.Code, rec.Body, f.planFilter)
	}
	if rec := serve(t, f, http.MethodGet, "/api/v1/ai/plans?environment=staging", ""); rec.Code != http.StatusBadRequest {
		t.Fatalf("environment without project: %d", rec.Code)
	}
	if rec := serve(t, f, http.MethodGet, "/api/v1/ai/plans?limit=x", ""); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad limit: %d", rec.Code)
	}
	if rec := serve(t, f, http.MethodGet, "/api/v1/projects/default/ai/plans?environment=staging&diagnosis=3&alert=7", ""); rec.Code != http.StatusOK ||
		f.planFilter.Project != "default" || f.planFilter.Environment != "staging" || f.planFilter.Diagnosis != 3 || f.planFilter.AlertID != 7 {
		t.Fatalf("project plans: %d %+v", rec.Code, f.planFilter)
	}
	if rec := serve(t, f, http.MethodGet, "/api/v1/projects/default/ai/plans/1", ""); rec.Code != http.StatusOK {
		t.Fatalf("get: %d", rec.Code)
	}
	if rec := serve(t, f, http.MethodGet, "/api/v1/projects/shop/ai/plans/1", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("plan of another project: %d", rec.Code)
	}
	for action, status := range map[string]string{"approve": "running", "deny": "denied", "undo": "undoing"} {
		rec := serve(t, f, http.MethodPost, "/api/v1/projects/default/ai/plans/1/"+action, "")
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"status":"`+status+`"`) || f.planBy == "" {
			t.Fatalf("%s: %d %s", action, rec.Code, rec.Body)
		}
	}
	rec = serve(t, f, http.MethodGet, "/api/v1/ai/tools?project=default", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"mode":"approve"`) {
		t.Fatalf("tools: %d %s", rec.Code, rec.Body)
	}
	rec = serve(t, f, http.MethodPost, "/api/v1/ai/policies", `{"environment":"production","tools":["restart_service"],"mode":"auto","days":[1,2,3,4,5],"start":"09:00","end":"18:00","time_zone":"Europe/Berlin"}`)
	var p state.AIPolicy
	_ = json.Unmarshal(rec.Body.Bytes(), &p)
	if rec.Code != http.StatusCreated || p.Mode != state.PolicyAuto || p.CreatedBy == "" || len(p.Days) != 5 {
		t.Fatalf("add policy: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, f, http.MethodPost, "/api/v1/ai/policies", `{"tools":["restart_service"]}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("policy without mode: %d", rec.Code)
	}
	if rec := serve(t, f, http.MethodDelete, "/api/v1/ai/policies/1", ""); rec.Code != http.StatusNoContent {
		t.Fatalf("delete policy: %d", rec.Code)
	}
	if rec := serve(t, f, http.MethodDelete, "/api/v1/ai/policies/9", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("delete missing policy: %d", rec.Code)
	}
}

func TestAIActionRoles(t *testing.T) {
	h := NewHandler(&fakeControlPlane{}, Options{Auth: teamAuth()})
	for _, c := range []struct {
		cookie, method, path, body string
		want                       int
	}{
		{"c-viewer", "GET", "/api/v1/ai/plans", "", 200},
		{"c-viewer", "POST", "/api/v1/projects/default/ai/plans/1/approve", "", 403},
		{"c-dev", "POST", "/api/v1/projects/default/ai/plans/1/approve", "", 200},
		{"c-dev", "POST", "/api/v1/projects/default/ai/plans/1/undo", "", 200},
		{"c-shopdev", "POST", "/api/v1/projects/default/ai/plans/1/approve", "", 404},
		{"c-dev", "GET", "/api/v1/ai/policies", "", 200},
		{"c-dev", "POST", "/api/v1/ai/policies", `{"mode":"auto"}`, 403},
		{"c-dev", "DELETE", "/api/v1/ai/policies/1", "", 403},
		{"c-admin", "POST", "/api/v1/ai/policies", `{"mode":"auto"}`, 201},
		{"c-shopdev", "GET", "/api/v1/ai/tools?project=default", "", 404},
	} {
		if rec := browser(t, h, c.method, c.path, c.body, c.cookie, true); rec.Code != c.want {
			t.Errorf("%s %s %s = %d %s, want %d", c.cookie, c.method, c.path, rec.Code, rec.Body, c.want)
		}
	}
	// A limited member's inbox and policies leave out other projects; the
	// global policy the admin added applies to theirs too.
	var got struct {
		Plans    []state.Plan     `json:"plans"`
		Policies []state.AIPolicy `json:"policies"`
	}
	_ = json.Unmarshal(browser(t, h, "GET", "/api/v1/ai/plans", "", "c-shopdev", true).Body.Bytes(), &got)
	_ = json.Unmarshal(browser(t, h, "GET", "/api/v1/ai/policies", "", "c-shopdev", true).Body.Bytes(), &got)
	if len(got.Plans) != 1 || got.Plans[0].Project != "shop" || len(got.Policies) != 2 {
		t.Fatalf("limited member sees %+v", got)
	}
}

func TestProposePlanRoute(t *testing.T) {
	cp := &fakeControlPlane{}
	rec := serve(t, cp, http.MethodPost, "/api/v1/projects/shop/ai/plans",
		`{"environment":"staging","summary":"Ship it.","steps":[{"tool":"deploy_image","service":"web","value":"web:2","why":"New tag."}]}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("propose: %d %s", rec.Code, rec.Body)
	}
	if p := cp.proposed; p.Environment != "staging" || p.Token != "tok_1" || p.By == "" || len(p.Steps) != 1 || p.Steps[0].Value != "web:2" {
		t.Fatalf("proposed %+v", p)
	}
	if rec := serve(t, cp, http.MethodPost, "/api/v1/projects/shop/ai/plans", `{"steps":[],"by":"someone"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown field or no steps: %d", rec.Code)
	}
	// The token that proposed it cannot approve it.
	if rec := serve(t, cp, http.MethodPost, "/api/v1/projects/shop/ai/plans/1/approve", ""); rec.Code != http.StatusForbidden {
		t.Fatalf("self-approval: %d %s", rec.Code, rec.Body)
	}
}
