package api

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/Disdemon/DokForge/internal/controlplane"
	"github.com/Disdemon/DokForge/internal/state"
)

func (f *fakeControlPlane) ScaleService(_ context.Context, project, env, name string, replicas int) (controlplane.ServiceView, error) {
	if replicas < 1 || replicas > state.MaxReplicas {
		return controlplane.ServiceView{}, controlplane.ErrInvalidArgument
	}
	f.scaledTo = replicas
	return controlplane.ServiceView{Service: state.Service{Name: name, Replicas: replicas}}, nil
}

func TestScaleRoute(t *testing.T) {
	f := &fakeControlPlane{}
	url := "/api/v1/projects/shop/services/web/replicas"
	rec := serve(t, f, http.MethodPut, url, `{"replicas":3}`)
	if rec.Code != http.StatusOK || f.scaledTo != 3 || !strings.Contains(rec.Body.String(), `"replicas":3`) {
		t.Fatalf("scale: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, f, http.MethodPut, url, `{"replicas":0}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("scale to 0: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, f, http.MethodPut, url, `{"count":2}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown field: %d", rec.Code)
	}
}
