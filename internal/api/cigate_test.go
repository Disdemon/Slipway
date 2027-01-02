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

func (f *fakeControlPlane) SetCIGate(_ context.Context, _, _, name string, wait bool, timeout, minWait time.Duration) (controlplane.ServiceView, error) {
	f.ciWait, f.ciTimeout, f.ciMinWait = &wait, timeout, minWait
	return controlplane.ServiceView{Service: state.Service{Name: name, Git: &state.GitSource{WaitForCI: &wait}}}, nil
}

func TestCIGateRoute(t *testing.T) {
	f := &fakeControlPlane{}
	url := "/api/v1/projects/shop/services/api/wait-for-ci"
	rec := serve(t, f, http.MethodPut, url, `{"enabled":true,"timeout_seconds":1800,"min_wait_seconds":300}`)
	if rec.Code != http.StatusOK || f.ciWait == nil || !*f.ciWait || f.ciTimeout != 30*time.Minute || f.ciMinWait != 5*time.Minute ||
		!strings.Contains(rec.Body.String(), `"wait_for_ci":true`) {
		t.Fatalf("on: %d %s, %v %s", rec.Code, rec.Body, f.ciWait, f.ciTimeout)
	}
	rec = serve(t, f, http.MethodPut, url, `{"enabled":false}`)
	if rec.Code != http.StatusOK || *f.ciWait || f.ciTimeout != 0 {
		t.Fatalf("off: %d %s", rec.Code, rec.Body)
	}
	f.ciWait = nil
	if rec = serve(t, f, http.MethodPut, url, `{}`); rec.Code != http.StatusBadRequest || f.ciWait != nil {
		t.Fatalf("without enabled: %d %s", rec.Code, rec.Body)
	}
}
