package api

import (
	"context"
	"net/http"
	"testing"

	"github.com/Disdemon/DokForge/internal/controlplane"
	"github.com/Disdemon/DokForge/internal/state"
)

func (f *fakeControlPlane) SetAutoscale(_ context.Context, _, _, name string, a *state.Autoscale) (controlplane.ServiceView, error) {
	if a != nil {
		if err := a.Check(); err != nil {
			return controlplane.ServiceView{}, controlplane.ErrInvalidArgument
		}
	}
	f.autoscale, f.autoscaleSet = a, true
	return controlplane.ServiceView{Service: state.Service{Name: name, Autoscale: a}}, nil
}

func TestAutoscaleRoutes(t *testing.T) {
	f := &fakeControlPlane{}
	url := "/api/v1/projects/shop/services/web/autoscale"
	if rec := serve(t, f, http.MethodPut, url, `{"min":2,"max":6,"requests_per_minute":600}`); rec.Code != http.StatusOK ||
		f.autoscale == nil || *f.autoscale != (state.Autoscale{Min: 2, Max: 6, RequestsPerMinute: 600}) {
		t.Fatalf("set: %d %s, %+v", rec.Code, rec.Body, f.autoscale)
	}
	for _, body := range []string{`{"min":2,"max":2}`, `{"min":1,"max":3,"memory":70}`} {
		if rec := serve(t, f, http.MethodPut, url, body); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", body, rec.Code, rec.Body)
		}
	}
	if rec := serve(t, f, http.MethodDelete, url, ""); rec.Code != http.StatusOK || f.autoscale != nil {
		t.Fatalf("off: %d %s", rec.Code, rec.Body)
	}
}
