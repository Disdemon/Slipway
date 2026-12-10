package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/Disdemon/Slipway/internal/controlplane"
	"github.com/Disdemon/Slipway/internal/state"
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
	return []state.Preview{{Project: "shop-pr12", Parent: "shop", Repository: "acme/shop", PR: 12, CommentID: 5}}, nil
}

func (f *fakeControlPlane) RemovePreview(_ context.Context, project, reason string) error {
	if project != "shop-pr12" {
		return controlplane.ErrNotFound
	}
	f.removed, f.removeReason = project, reason
	return nil
}

func TestPreviewRoutes(t *testing.T) {
	cp := &fakeControlPlane{}
	rec := serve(t, cp, http.MethodPut, "/api/v1/projects/shop/previews",
		`{"domain":"preview.example.com","ttl_seconds":7200,"env":{"DATABASE_URL":"postgres://staging"}}`)
	if rec.Code != http.StatusOK || cp.previewSettings == nil || cp.previewSettings.TTLSeconds != 7200 || cp.previewSettings.Env["DATABASE_URL"] != "postgres://staging" {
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

	if rec := serve(t, cp, http.MethodDelete, "/api/v1/previews/shop-pr12", ""); rec.Code != http.StatusNoContent ||
		cp.removed != "shop-pr12" || cp.removeReason != "it was removed in Slipway" {
		t.Fatalf("remove: %d %q", rec.Code, cp.removeReason)
	}
	if rec := serve(t, cp, http.MethodDelete, "/api/v1/previews/shop", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("remove a project that is not a preview: %d", rec.Code)
	}
	if rec := serve(t, cp, http.MethodDelete, "/api/v1/projects/shop/previews", ""); rec.Code != http.StatusOK || cp.previewSettings != nil {
		t.Fatalf("disable: %d", rec.Code)
	}
}
