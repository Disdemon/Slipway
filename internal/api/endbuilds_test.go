package api

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Disdemon/DokForge/internal/controlplane"
	"github.com/Disdemon/DokForge/internal/state"
)

func (f *fakeControlPlane) CancelBuild(_ context.Context, _, _, _ string, number int) (state.Build, error) {
	f.canceledBuild = number
	return state.Build{BuildSummary: state.BuildSummary{Number: number, Status: state.BuildCanceled}}, nil
}

func (f *fakeControlPlane) SetBuildTimeout(_ context.Context, _, _, name string, timeout time.Duration) (controlplane.ServiceView, error) {
	f.buildTimeout = &timeout
	return controlplane.ServiceView{Service: state.Service{Name: name, Git: &state.GitSource{TimeoutSeconds: int(timeout / time.Second)}}}, nil
}

func TestCancelBuildRoute(t *testing.T) {
	f := &fakeControlPlane{}
	rec := serve(t, f, http.MethodPost, "/api/v1/projects/shop/services/api/builds/4/cancel", "")
	if rec.Code != http.StatusOK || f.canceledBuild != 4 || !strings.Contains(rec.Body.String(), `"status":"canceled"`) {
		t.Fatalf("cancel: %d %s, build %d", rec.Code, rec.Body, f.canceledBuild)
	}
	if rec := serve(t, f, http.MethodPost, "/api/v1/projects/shop/services/api/builds/x/cancel", ""); rec.Code != http.StatusBadRequest {
		t.Fatalf("no number: %d %s", rec.Code, rec.Body)
	}
}

func TestBuildLimitRoute(t *testing.T) {
	f := &fakeControlPlane{}
	url := "/api/v1/projects/shop/services/api/build-limit"
	rec := serve(t, f, http.MethodPut, url, `{"timeout_seconds":5400}`)
	if rec.Code != http.StatusOK || f.buildTimeout == nil || *f.buildTimeout != 90*time.Minute || !strings.Contains(rec.Body.String(), `"timeout_seconds":5400`) {
		t.Fatalf("set: %d %s", rec.Code, rec.Body)
	}
	f.buildTimeout = nil
	if rec := serve(t, f, http.MethodPut, url, `{}`); rec.Code != http.StatusBadRequest || f.buildTimeout != nil {
		t.Fatalf("without a limit: %d %s", rec.Code, rec.Body)
	}
}
