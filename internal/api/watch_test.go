package api

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/Disdemon/Slipway/internal/controlplane"
	"github.com/Disdemon/Slipway/internal/state"
)

func (f *fakeControlPlane) SetWatch(_ context.Context, _, _, name string, watch []string) (controlplane.ServiceView, error) {
	f.watched = watch
	return controlplane.ServiceView{Service: state.Service{Name: name, Git: &state.GitSource{Watch: watch}}}, nil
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
