package api

import (
	"context"
	"net/http"
	"testing"

	"github.com/Disdemon/DokForge/internal/controlplane"
	"github.com/Disdemon/DokForge/internal/state"
)

func (f *fakeControlPlane) MoveService(_ context.Context, project, _, name, to string, _ bool) (controlplane.ServiceView, error) {
	return controlplane.ServiceView{Service: state.Service{Project: project, Name: name, Moves: []state.Move{{Number: 1, ToNode: to, Status: state.MovePreparing}}}}, nil
}

func (f *fakeControlPlane) CancelMove(_ context.Context, project, _, name string, _ bool) (controlplane.ServiceView, error) {
	return controlplane.ServiceView{Service: state.Service{Project: project, Name: name}}, nil
}

func (f *fakeControlPlane) CleanUpMoves(_ context.Context, project, _, name string, _ bool, _ []string) (controlplane.ServiceView, error) {
	return controlplane.ServiceView{Service: state.Service{Project: project, Name: name}}, nil
}

func (f *fakeControlPlane) MoveDNS(context.Context, string, string, string) (controlplane.MoveDNS, error) {
	return controlplane.MoveDNS{Address: "203.0.113.9"}, nil
}

func TestMoveAPI(t *testing.T) {
	const base = "/api/v1/projects/shop/services/files/move"
	f := &fakeControlPlane{}
	if rec := serve(t, f, http.MethodPost, base, `{"to":"srv-2"}`); rec.Code != http.StatusAccepted {
		t.Fatalf("move: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, f, http.MethodPost, base, `{"server":"srv-2"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown field: %d %s", rec.Code, rec.Body)
	}
	for path, want := range map[string]int{base + "/cancel": http.StatusOK, base + "/cleanup": http.StatusAccepted} {
		if rec := serve(t, f, http.MethodPost, path, "{}"); rec.Code != want {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body)
		}
	}
	if rec := serve(t, f, http.MethodGet, base+"/dns", ""); rec.Code != http.StatusOK {
		t.Fatalf("dns: %d %s", rec.Code, rec.Body)
	}
}
