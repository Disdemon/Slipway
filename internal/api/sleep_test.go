package api

import (
	"context"
	"net/http"
	"testing"

	"github.com/Disdemon/DokForge/internal/controlplane"
)

func (f *fakeControlPlane) SetSleep(_ context.Context, project, env, name string, minutes int) (controlplane.ServiceView, error) {
	f.maintained, f.sleepAfter = "sleep "+project+"/"+env+"/"+name, minutes
	return controlplane.ServiceView{}, nil
}

func (f *fakeControlPlane) WakeService(_ context.Context, project, env, name string) (controlplane.ServiceView, error) {
	f.maintained = "wake " + project + "/" + env + "/" + name
	return controlplane.ServiceView{}, nil
}

func TestSleepRoutes(t *testing.T) {
	f := &fakeControlPlane{}
	if res := serve(t, f, http.MethodPut, "/api/v1/projects/shop/services/web/sleep?environment=staging", `{"after_minutes":15}`); res.Code != http.StatusOK ||
		f.maintained != "sleep shop/staging/web" || f.sleepAfter != 15 {
		t.Fatalf("sleep: %d %q %d", res.Code, f.maintained, f.sleepAfter)
	}
	if res := serve(t, f, http.MethodPost, "/api/v1/projects/shop/services/web/wake?environment=staging", ""); res.Code != http.StatusOK ||
		f.maintained != "wake shop/staging/web" {
		t.Fatalf("wake: %d %q", res.Code, f.maintained)
	}
}
