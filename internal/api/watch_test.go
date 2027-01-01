package api

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/Disdemon/DokForge/internal/controlplane"
	"github.com/Disdemon/DokForge/internal/state"
)

func (f *fakeControlPlane) SetWatch(_ context.Context, _, _, name string, watch []string) (controlplane.ServiceView, error) {
	f.watched = watch
	return controlplane.ServiceView{Service: state.Service{Name: name, Git: &state.GitSource{Watch: watch}}}, nil
}

func (f *fakeControlPlane) SetSource(_ context.Context, _, _, name string, git state.GitSource, token *string) (controlplane.ServiceView, error) {
	f.source, f.sourceToken = git, token
	return controlplane.ServiceView{Service: state.Service{Name: name, Git: &git}}, nil
}

func TestSourceRoute(t *testing.T) {
	f := &fakeControlPlane{}
	url := "/api/v1/projects/shop/services/api/source"
	rec := serve(t, f, http.MethodPut, url, `{"repository":"https://github.com/acme/shop","branch":"next","context":"api"}`)
	if rec.Code != http.StatusOK || f.source.Repository != "https://github.com/acme/shop" || f.source.Branch != "next" || f.source.Context != "api" || f.sourceToken != nil {
		t.Fatalf("set: %d %s, %+v", rec.Code, rec.Body, f.source)
	}
	if rec := serve(t, f, http.MethodPut, url, `{"repository":"https://github.com/acme/shop","git_token":""}`); rec.Code != http.StatusOK || f.sourceToken == nil {
		t.Errorf("removing the token: %d, %v", rec.Code, f.sourceToken)
	}
	for _, body := range []string{`{}`, `{"branch":"next"}`, `{"repository":"https://github.com/acme/shop","watch":["api/**"]}`} {
		if rec := serve(t, f, http.MethodPut, url, body); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", body, rec.Code, rec.Body)
		}
	}
}

func TestWatchRoute(t *testing.T) {
	f := &fakeControlPlane{}
	url := "/api/v1/projects/shop/services/api/watch"
	rec := serve(t, f, http.MethodPut, url, `{"watch":["api/**","!**/*.md"]}`)
	if rec.Code != http.StatusOK || !slices.Equal(f.watched, []string{"api/**", "!**/*.md"}) || !strings.Contains(rec.Body.String(), `"watch":["api/**"`) {
		t.Fatalf("set: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, f, http.MethodPut, url, `{"paths":[]}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("an unknown field: %d %s", rec.Code, rec.Body)
	}
}
