package api

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/Disdemon/Slipway/internal/controlplane"
	"github.com/Disdemon/Slipway/internal/movein"
)

func (f *fakeControlPlane) ReadMoveIn(_ context.Context, req controlplane.MoveInRequest) (controlplane.MoveInSurvey, error) {
	if req.Key == "" {
		return controlplane.MoveInSurvey{}, controlplane.ErrInvalidArgument
	}
	return controlplane.MoveInSurvey{ID: "m1", Survey: movein.Survey{Platform: req.Platform, Projects: []*movein.Project{{ID: "p", Name: "Shop", Here: "shop",
		Environments: []*movein.Environment{{ID: "e", Here: "production", Shared: map[string]string{"A": "hidden-value"}}}}}}}, nil
}

func (f *fakeControlPlane) MakeMoveIn(_ context.Context, id string, req controlplane.MoveInMake) ([]controlplane.MoveInResult, error) {
	return []controlplane.MoveInResult{{ID: id, Status: controlplane.MoveInMade, Project: req.Into}}, nil
}

func TestMoveIn(t *testing.T) {
	f := &fakeControlPlane{}
	rec := serve(t, f, http.MethodPost, "/api/v1/move-in", `{"platform":"dokploy","address":"panel.example.com","key":"k"}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"id":"m1"`) || !strings.Contains(rec.Body.String(), `"here":"shop"`) {
		t.Errorf("read: %d %s", rec.Code, rec.Body)
	}
	if strings.Contains(rec.Body.String(), "hidden-value") {
		t.Errorf("a value got out: %s", rec.Body)
	}
	if rec := serve(t, f, http.MethodPost, "/api/v1/move-in", `{"platform":"dokploy"}`); rec.Code != http.StatusBadRequest {
		t.Errorf("no key: %d", rec.Code)
	}
	rec = serve(t, f, http.MethodPost, "/api/v1/move-in/m1", `{"project":"p","environment":"e","into":"shop"}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"id":"m1","status":"made","project":"shop"`) {
		t.Errorf("make: %d %s", rec.Code, rec.Body)
	}
}
