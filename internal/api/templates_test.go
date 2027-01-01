package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Disdemon/DokForge/internal/controlplane"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/templates"
)

func (f *fakeControlPlane) Templates(context.Context) ([]templates.Template, error) {
	return []templates.Template{{Name: "umami", Title: "Umami", Tier: templates.TierVerified, File: "[services.umami]"},
		{Name: "ghost", Title: "Ghost", Tier: templates.TierCommunity, Catalogue: "dokforge", File: "[services.ghost]"}}, nil
}

func (f *fakeControlPlane) Template(_ context.Context, name, catalogue string) (templates.Template, error) {
	switch {
	case name == "umami" && catalogue == "":
		return templates.Template{Name: "umami", Title: "Umami", File: "[services.umami]",
			LogoID: "abc123", Logo: templates.Logo{Type: "image/svg+xml", Data: []byte("<svg/>")}}, nil
	case name == "ghost" && catalogue == "dokforge":
		return templates.Template{Name: "ghost", Title: "Ghost", Tier: templates.TierCommunity, Catalogue: "dokforge", File: "[services.ghost]"}, nil
	}
	return templates.Template{}, controlplane.ErrNotFound
}

func (f *fakeControlPlane) DraftOwnTemplate(_ context.Context, project, env string) (controlplane.OwnTemplateDraft, error) {
	return controlplane.OwnTemplateDraft{Name: project, Title: env}, nil
}

func (f *fakeControlPlane) SaveOwnTemplate(_ context.Context, project, env string, req controlplane.OwnTemplateRequest) (templates.Template, error) {
	if req.Choices["web.KEY"] == controlplane.ChoiceKeep {
		return templates.Template{}, controlplane.ErrInvalidArgument
	}
	return templates.Template{Name: req.Name, Title: req.Title, Tier: templates.TierOwn, Saved: &templates.Saved{Project: project, Environment: env}}, nil
}

func (f *fakeControlPlane) DeleteOwnTemplate(_ context.Context, name string) error {
	if name != "shop" {
		return controlplane.ErrNotFound
	}
	return nil
}

func (f *fakeControlPlane) TemplateCatalogues(context.Context) ([]controlplane.CatalogueView, error) {
	return f.catalogues, nil
}

func (f *fakeControlPlane) AddTemplateCatalogue(_ context.Context, c state.TemplateCatalogue) (controlplane.CatalogueView, error) {
	if c.URL == "" {
		return controlplane.CatalogueView{}, controlplane.ErrInvalidArgument
	}
	c.TokenSet = c.Token != ""
	v := controlplane.CatalogueView{TemplateCatalogue: c, Templates: 3}
	f.catalogues = append(f.catalogues, v)
	return v, nil
}

func (f *fakeControlPlane) UpdateTemplateCatalogue(_ context.Context, id string, u state.CatalogueUpdate) (controlplane.CatalogueView, error) {
	for i := range f.catalogues {
		if f.catalogues[i].ID == id {
			if u.Enabled != nil {
				f.catalogues[i].Enabled = *u.Enabled
			}
			return f.catalogues[i], nil
		}
	}
	return controlplane.CatalogueView{}, controlplane.ErrNotFound
}

func (f *fakeControlPlane) DeleteTemplateCatalogue(_ context.Context, id string) error {
	for i := range f.catalogues {
		if f.catalogues[i].ID == id {
			f.catalogues = append(f.catalogues[:i], f.catalogues[i+1:]...)
			return nil
		}
	}
	return controlplane.ErrNotFound
}

func (f *fakeControlPlane) RefreshCatalogues(_ context.Context, only string) error {
	f.refreshed = append(f.refreshed, only)
	return nil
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
	if rec := serve(t, cp, http.MethodGet, "/api/v1/templates", ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"name":"umami"`) ||
		strings.Contains(rec.Body.String(), "services.ghost") || !strings.Contains(rec.Body.String(), "services.umami") {
		// A community template's file comes only with the template itself.
		t.Fatalf("list: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, cp, http.MethodGet, "/api/v1/templates/ghost?catalogue=dokforge", ""); rec.Code != http.StatusOK ||
		!strings.Contains(rec.Body.String(), `"tier":"community"`) || !strings.Contains(rec.Body.String(), "services.ghost") {
		t.Fatalf("get community: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, cp, http.MethodGet, "/api/v1/templates/ghost", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("community template without its catalogue: %d", rec.Code)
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

// A logo comes with a policy that lets an SVG do nothing, and is kept by
// browsers only at the address that has its hash.
func TestTemplateLogo(t *testing.T) {
	get := func(path string) *httptest.ResponseRecorder {
		return serve(t, &fakeControlPlane{}, http.MethodGet, path, "")
	}
	rec := get("/api/v1/templates/umami/logo?v=abc123")
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "image/svg+xml" || rec.Header().Get("X-Content-Type-Options") != "nosniff" || rec.Body.String() != "<svg/>" {
		t.Errorf("%d %v %s", rec.Code, rec.Header(), rec.Body)
	}
	if csp := rec.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'none'") || !strings.Contains(csp, "sandbox") {
		t.Errorf("policy %q", csp)
	}
	if cc := rec.Header().Get("Cache-Control"); !strings.Contains(cc, "immutable") {
		t.Errorf("cache %q", cc)
	}
	if cc := get("/api/v1/templates/umami/logo?v=old").Header().Get("Cache-Control"); strings.Contains(cc, "immutable") {
		t.Errorf("an old address is kept: %q", cc)
	}
	for _, path := range []string{"/api/v1/templates/ghost/logo?catalogue=dokforge", "/api/v1/templates/nope/logo"} {
		if rec := get(path); rec.Code != http.StatusNotFound {
			t.Errorf("%s: %d", path, rec.Code)
		}
	}
}

func TestCatalogueRoutes(t *testing.T) {
	cp := &fakeControlPlane{}
	rec := serve(t, cp, http.MethodPost, "/api/v1/template-catalogues", `{"id":"acme","title":"Acme","url":"https://example.com/index.json","token":"t0ken"}`)
	if rec.Code != http.StatusCreated || !strings.Contains(rec.Body.String(), `"token_set":true`) || strings.Contains(rec.Body.String(), "t0ken") {
		t.Fatalf("add: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, cp, http.MethodGet, "/api/v1/template-catalogues", ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"id":"acme"`) {
		t.Fatalf("list: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, cp, http.MethodPut, "/api/v1/template-catalogues/acme", `{"enabled":true}`); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"enabled":true`) {
		t.Fatalf("update: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, cp, http.MethodPut, "/api/v1/template-catalogues/acme", `{"id":"other"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("rename: %d", rec.Code)
	}
	if rec := serve(t, cp, http.MethodPost, "/api/v1/template-catalogues/refresh?id=acme", ""); rec.Code != http.StatusOK || len(cp.refreshed) != 1 || cp.refreshed[0] != "acme" {
		t.Fatalf("refresh: %d %v", rec.Code, cp.refreshed)
	}
	if rec := serve(t, cp, http.MethodDelete, "/api/v1/template-catalogues/acme", ""); rec.Code != http.StatusNoContent {
		t.Fatalf("delete: %d", rec.Code)
	}
	if rec := serve(t, cp, http.MethodDelete, "/api/v1/template-catalogues/acme", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("delete again: %d", rec.Code)
	}
}

func TestOwnTemplateRoutes(t *testing.T) {
	cp := &fakeControlPlane{}
	for _, c := range []struct {
		method, path, body string
		code               int
		want               string
	}{
		{http.MethodGet, "/api/v1/projects/shop/template?environment=staging", "", http.StatusOK, `"title":"staging"`},
		{http.MethodPost, "/api/v1/projects/shop/template?environment=staging", `{"name":"mine","title":"Mine","choices":{"web.KEY":"ask"}}`, http.StatusOK, `"environment":"staging"`},
		{http.MethodPost, "/api/v1/projects/shop/template", `{"name":"mine","title":"Mine","choices":{"web.KEY":"keep"}}`, http.StatusBadRequest, ""},
		{http.MethodPost, "/api/v1/projects/shop/template", `{"file":"x"}`, http.StatusBadRequest, ""},
		{http.MethodDelete, "/api/v1/own-templates/shop", "", http.StatusNoContent, ""},
		{http.MethodDelete, "/api/v1/own-templates/other", "", http.StatusNotFound, ""},
	} {
		if rec := serve(t, cp, c.method, c.path, c.body); rec.Code != c.code || !strings.Contains(rec.Body.String(), c.want) {
			t.Errorf("%s %s: %d %s", c.method, c.path, rec.Code, rec.Body)
		}
	}
}
