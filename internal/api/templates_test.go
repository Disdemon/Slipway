package api

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/Disdemon/Slipway/internal/controlplane"
	"github.com/Disdemon/Slipway/templates"
)

func (f *fakeControlPlane) Templates() ([]templates.Template, error) {
	return []templates.Template{{Name: "umami", Title: "Umami"}}, nil
}

func (f *fakeControlPlane) Template(name string) (templates.Template, error) {
	if name != "umami" {
		return templates.Template{}, controlplane.ErrNotFound
	}
	return templates.Template{Name: "umami", Title: "Umami", File: "[services.umami]"}, nil
}

func (f *fakeControlPlane) DeployTemplate(_ context.Context, project, env, name string, req controlplane.TemplateRequest) (controlplane.TemplateDeploy, error) {
	if name != "umami" {
		return controlplane.TemplateDeploy{}, controlplane.ErrNotFound
	}
	if req.Inputs["domain"] == "" {
		return controlplane.TemplateDeploy{}, controlplane.ErrInvalidArgument
	}
	f.stackCalls = append(f.stackCalls, stackCall{"template", project, env, req.Stack, controlplane.StackRequest{}})
	return controlplane.TemplateDeploy{Notes: "open https://" + req.Inputs["domain"],
		Credentials: []templates.Credential{{Service: "umami", Key: "K", Value: "v"}}}, nil
}

func TestTemplateRoutes(t *testing.T) {
	cp := &fakeControlPlane{}
	if rec := serve(t, cp, http.MethodGet, "/api/v1/templates", ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"name":"umami"`) {
		t.Fatalf("list: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, cp, http.MethodGet, "/api/v1/templates/umami", ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"file":"[services.umami]"`) {
		t.Fatalf("get: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, cp, http.MethodGet, "/api/v1/templates/nope", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("get nope: %d", rec.Code)
	}
	rec := serve(t, cp, http.MethodPost, "/api/v1/projects/web/templates/umami", `{"environment":"staging","stack":"stats","inputs":{"domain":"stats.example.com"}}`)
	if rec.Code != http.StatusCreated || !strings.Contains(rec.Body.String(), `"notes":"open https://stats.example.com"`) ||
		!strings.Contains(rec.Body.String(), `"credentials":[{"service":"umami","key":"K","value":"v"}]`) {
		t.Fatalf("deploy: %d %s", rec.Code, rec.Body)
	}
	if last := cp.stackCalls[len(cp.stackCalls)-1]; last.project != "web" || last.env != "staging" || last.name != "stats" {
		t.Fatalf("deploy call %+v", last)
	}
	if rec := serve(t, cp, http.MethodPost, "/api/v1/projects/web/templates/umami", `{"inputs":{}}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("deploy without a domain: %d", rec.Code)
	}
	if rec := serve(t, cp, http.MethodPost, "/api/v1/projects/web/templates/umami", `{"input":{}}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown field: %d", rec.Code)
	}
}
