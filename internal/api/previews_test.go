package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/Disdemon/DokForge/internal/controlplane"
	"github.com/Disdemon/DokForge/internal/state"
)

func (f *fakeControlPlane) SetPreviewSettings(_ context.Context, project string, s state.PreviewSettings) (state.Project, error) {
	if project != "shop" {
		return state.Project{}, controlplane.ErrNotFound
	}
	f.previewSettings = &s
	return state.Project{Name: project, Previews: &s}, nil
}

func (f *fakeControlPlane) DisablePreviews(_ context.Context, project string) (state.Project, error) {
	f.previewSettings = nil
	return state.Project{Name: project}, nil
}

func (f *fakeControlPlane) ListPreviews(_ context.Context, project string) ([]state.Preview, error) {
	f.listedProject = project
	return []state.Preview{{Project: "shop", Environment: "pr-12", Repository: "acme/shop", PR: 12, CommentID: 5}}, nil
}

func (f *fakeControlPlane) CreatePreview(_ context.Context, project string, of controlplane.PreviewOf) (controlplane.PreviewMade, error) {
	return controlplane.PreviewMade{Preview: state.Preview{Project: project, Environment: of.Branch, Kind: state.PreviewBranch}, Created: true,
		Building: []string{of.Service}, Notes: []string{}}, nil
}

func (f *fakeControlPlane) Branches(context.Context, string, string, string) (controlplane.BranchList, error) {
	return controlplane.BranchList{Branches: []string{"cart", "main"}, Default: "main"}, nil
}

func (f *fakeControlPlane) RemovePreview(_ context.Context, project, env, reason string) error {
	if project != "shop" || env != "pr-12" {
		return controlplane.ErrNotFound
	}
	f.removed, f.removeReason = project+"/"+env, reason
	return nil
}

func TestEnvironmentRoutes(t *testing.T) {
	cp := &fakeControlPlane{}
	rec := serve(t, cp, http.MethodPost, "/api/v1/projects/shop/environments", `{"name":"staging","from":"production"}`)
	if rec.Code != http.StatusCreated || cp.createdEnv != [2]string{"staging", "production"} || !strings.Contains(rec.Body.String(), "not copied") {
		t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, cp, http.MethodPost, "/api/v1/projects/nope/environments", `{"name":"staging"}`); rec.Code != http.StatusNotFound {
		t.Fatalf("create in a missing project: %d", rec.Code)
	}
	if rec := serve(t, cp, http.MethodDelete, "/api/v1/projects/shop/environments/staging", ""); rec.Code != http.StatusNoContent || cp.deletedEnv != "staging" {
		t.Fatalf("delete: %d", rec.Code)
	}
	if rec := serve(t, cp, http.MethodDelete, "/api/v1/projects/shop/environments/production", ""); rec.Code != http.StatusBadRequest {
		t.Fatalf("delete production: %d", rec.Code)
	}

	// Service routes take the environment as a query parameter.
	if rec := serve(t, cp, http.MethodGet, "/api/v1/projects/shop/services?environment=staging", ""); rec.Code != http.StatusOK || cp.gotEnv != "staging" {
		t.Fatalf("list: %d %q", rec.Code, cp.gotEnv)
	}
	if rec := serve(t, cp, http.MethodGet, "/api/v1/services?environment=staging", ""); rec.Code != http.StatusBadRequest {
		t.Fatalf("an environment without a project: %d", rec.Code)
	}
	rec = serve(t, cp, http.MethodPut, "/api/v1/projects/shop/services/db/env?environment=staging",
		`{"secrets":{"PASSWORD":"s3cret","OLD":null}}`)
	if rec.Code != http.StatusOK || cp.gotEnv != "staging" || cp.setEnv != nil || *cp.setSecrets["PASSWORD"] != "s3cret" ||
		cp.setSecrets["OLD"] != nil || len(cp.setSecrets) != 2 {
		t.Fatalf("set secrets: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, cp, http.MethodPut, "/api/v1/projects/shop/services/db/env", `{}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("set nothing: %d", rec.Code)
	}
}

func TestPreviewRoutes(t *testing.T) {
	cp := &fakeControlPlane{}
	rec := serve(t, cp, http.MethodPut, "/api/v1/projects/shop/previews",
		`{"base":"staging","domain":"preview.example.com","ttl_seconds":7200,"env":{"DATABASE_URL":"postgres://staging"}}`)
	if rec.Code != http.StatusOK || cp.previewSettings == nil || cp.previewSettings.TTLSeconds != 7200 ||
		cp.previewSettings.Env["DATABASE_URL"] != "postgres://staging" || cp.previewSettings.Base != "staging" {
		t.Fatalf("enable: %d %s %+v", rec.Code, rec.Body, cp.previewSettings)
	}
	if rec := serve(t, cp, http.MethodPut, "/api/v1/projects/shop/previews", `{"domain":"x","bogus":1}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown field: %d", rec.Code)
	}
	if rec := serve(t, cp, http.MethodPut, "/api/v1/projects/nope/previews", `{"domain":"x.example.com"}`); rec.Code != http.StatusNotFound {
		t.Fatalf("missing project: %d", rec.Code)
	}

	rec = serve(t, cp, http.MethodGet, "/api/v1/projects/shop/previews", "")
	if rec.Code != http.StatusOK || cp.listedProject != "shop" || strings.Contains(rec.Body.String(), "comment") {
		t.Fatalf("list: %d %s", rec.Code, rec.Body)
	}
	var got struct{ Previews []state.Preview }
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || len(got.Previews) != 1 || got.Previews[0].PR != 12 {
		t.Fatalf("list body = %s (%v)", rec.Body, err)
	}
	if serve(t, cp, http.MethodGet, "/api/v1/previews", ""); cp.listedProject != "" {
		t.Fatalf("listing every preview asked for %q", cp.listedProject)
	}

	rec = serve(t, cp, http.MethodPost, "/api/v1/projects/shop/previews", `{"service":"web","branch":"cart"}`)
	if rec.Code != http.StatusCreated || !strings.Contains(rec.Body.String(), `"building":["web"]`) {
		t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, cp, http.MethodGet, "/api/v1/projects/shop/services/web/branches", ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"default":"main"`) {
		t.Fatalf("branches: %d %s", rec.Code, rec.Body)
	}

	if rec := serve(t, cp, http.MethodDelete, "/api/v1/projects/shop/previews/pr-12", ""); rec.Code != http.StatusNoContent ||
		cp.removed != "shop/pr-12" || cp.removeReason != "it was removed in DokForge" {
		t.Fatalf("remove: %d %q", rec.Code, cp.removeReason)
	}
	if rec := serve(t, cp, http.MethodDelete, "/api/v1/projects/shop/previews/production", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("remove an environment that is not a preview: %d", rec.Code)
	}
	if rec := serve(t, cp, http.MethodDelete, "/api/v1/projects/shop/previews", ""); rec.Code != http.StatusOK || cp.previewSettings != nil {
		t.Fatalf("disable: %d", rec.Code)
	}
}
