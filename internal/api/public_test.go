package api

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/Disdemon/DokForge/internal/controlplane"
	"github.com/Disdemon/DokForge/internal/state"
)

func (f *fakeControlPlane) SetPublicAccess(_ context.Context, project, env, name string, on bool, allow []string) (controlplane.ServiceView, error) {
	allow, err := state.ParseAllow(allow)
	if err != nil {
		return controlplane.ServiceView{}, controlplane.ErrInvalidArgument
	}
	svc := state.Service{Name: name, Database: &state.Database{Engine: state.EnginePostgres}}
	if on {
		svc.Public = &state.PublicAccess{Port: state.PublicPortMin, Allow: allow}
	}
	return controlplane.ServiceView{Service: svc}, nil
}

func TestPublicAccessRoute(t *testing.T) {
	f := &fakeControlPlane{}
	url := "/api/v1/projects/shop/services/db/public"
	rec := serve(t, f, http.MethodPut, url, `{"enabled":true,"allow":["203.0.113.7"]}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"allow":["203.0.113.7/32"]`) {
		t.Fatalf("public on: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, f, http.MethodPut, url, `{"enabled":true,"allow":["::1"]}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("IPv6 allowed: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, f, http.MethodPut, url, `{"enabled":false}`); rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), `"public"`) {
		t.Fatalf("public off: %d %s", rec.Code, rec.Body)
	}
}
