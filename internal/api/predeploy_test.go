package api

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/Disdemon/DokForge/internal/controlplane"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/workload"
)

func (f *fakeControlPlane) SetPreDeploy(_ context.Context, _, _, name string, p *workload.PreDeploy) (controlplane.ServiceView, error) {
	f.preDeploySet, f.preDeploy = true, p
	return controlplane.ServiceView{}, nil
}

func (f *fakeControlPlane) GetPreDeployLog(_ context.Context, _, _, _ string, number int) (state.PreDeployLog, error) {
	if number != 2 {
		return state.PreDeployLog{}, controlplane.ErrNotFound
	}
	return state.PreDeployLog{Deploy: 2, Command: "migrate", Status: state.PreDeployFailed, Output: "boom"}, nil
}

func TestSetPreDeploy(t *testing.T) {
	const url = "/api/v1/projects/default/services/web/pre-deploy"
	cp := &fakeControlPlane{}
	rec := serve(t, cp, http.MethodPut, url, `{"command":"  npm run migrate ","timeout_seconds":120}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	if want := (workload.PreDeploy{Command: "npm run migrate", TimeoutSeconds: 120}); cp.preDeploy == nil || *cp.preDeploy != want {
		t.Fatalf("set %+v, want %+v", cp.preDeploy, want)
	}
	cp = &fakeControlPlane{}
	if rec := serve(t, cp, http.MethodPut, url, `{"command":""}`); rec.Code != http.StatusOK || !cp.preDeploySet || cp.preDeploy != nil {
		t.Fatalf("an empty command should remove it: %d %+v", rec.Code, cp.preDeploy)
	}
	if rec := serve(t, &fakeControlPlane{}, http.MethodPut, url, `{"cmd":"x"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown field: %d", rec.Code)
	}
}

func (f *fakeControlPlane) GetDeployOutput(_ context.Context, _, _, _ string, number int) (state.DeployOutput, error) {
	return state.DeployOutput{Deploy: number, Output: "Error: no DATABASE_URL\n"}, nil
}

func TestGetDeployOutput(t *testing.T) {
	const url = "/api/v1/projects/default/services/web/deploys/"
	rec := serve(t, &fakeControlPlane{}, http.MethodGet, url+"2/output", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"output":"Error: no DATABASE_URL\n"`) {
		t.Fatalf("output: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, &fakeControlPlane{}, http.MethodGet, url+"x/output", ""); rec.Code != http.StatusBadRequest {
		t.Fatalf("deploy x: %d", rec.Code)
	}
}

func TestGetPreDeployLog(t *testing.T) {
	const url = "/api/v1/projects/default/services/web/deploys/"
	rec := serve(t, &fakeControlPlane{}, http.MethodGet, url+"2/pre-deploy", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"status":"failed"`) || !strings.Contains(rec.Body.String(), `"output":"boom"`) {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, &fakeControlPlane{}, http.MethodGet, url+"0/pre-deploy", ""); rec.Code != http.StatusBadRequest {
		t.Fatalf("deploy 0: %d", rec.Code)
	}
}
