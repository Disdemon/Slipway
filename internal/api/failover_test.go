package api

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/Disdemon/DokForge/internal/controlplane"
	"github.com/Disdemon/DokForge/internal/state"
)

func (f *fakeControlPlane) failover(name string, words ...string) (controlplane.ServiceView, error) {
	f.failovers = append(f.failovers, append([]string{name}, words...))
	return controlplane.ServiceView{Service: state.Service{Name: name, Failover: &state.Failover{Stage: state.FailoverOn}}}, nil
}

func (f *fakeControlPlane) SetFailover(_ context.Context, _, _, name, second, third string) (controlplane.ServiceView, error) {
	return f.failover(name, "on", second, third)
}

func (f *fakeControlPlane) RemoveFailover(_ context.Context, _, _, name string) (controlplane.ServiceView, error) {
	return f.failover(name, "off")
}

func (f *fakeControlPlane) SwitchFailover(_ context.Context, _, _, name string) (controlplane.ServiceView, error) {
	return f.failover(name, "switch")
}

func (f *fakeControlPlane) ReplaceFailover(_ context.Context, _, _, name, lost, to string) (controlplane.ServiceView, error) {
	return f.failover(name, "replace", lost, to)
}

func TestFailoverEndpoints(t *testing.T) {
	f := &fakeControlPlane{}
	const path = "/api/v1/projects/shop/services/db/failover"
	for _, c := range []struct{ method, path, body, want string }{
		{http.MethodPut, path, `{"second":"srv-2"}`, "db on srv-2 "},
		{http.MethodDelete, path, "", "db off"},
		{http.MethodPost, path + "/switch", "", "db switch"},
		{http.MethodPost, path + "/replace", `{"to":"srv-4"}`, "db replace  srv-4"},
	} {
		rec := serve(t, f, c.method, c.path, c.body)
		if rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), `"stage":"on"`) {
			t.Errorf("%s %s: %d %s", c.method, c.path, rec.Code, rec.Body)
		}
		if got := strings.Join(f.failovers[len(f.failovers)-1], " "); got != c.want {
			t.Errorf("%s %s: %q, want %q", c.method, c.path, got, c.want)
		}
	}
	if rec := serve(t, f, http.MethodPut, path, `{"secnd":"srv-2"}`); rec.Code != http.StatusBadRequest {
		t.Errorf("a misspelt name: %d", rec.Code)
	}
}
