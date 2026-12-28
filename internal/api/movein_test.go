package api

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/Disdemon/Slipway/internal/backup"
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

func (f *fakeControlPlane) CopyFrom(_ context.Context, _, _, _ string, src backup.Source) (controlplane.DataCopy, error) {
	return controlplane.DataCopy{Status: controlplane.CopyRunning, From: src.Host}, nil
}

func (f *fakeControlPlane) CopyOf(context.Context, string, string, string) (controlplane.DataCopy, error) {
	return controlplane.DataCopy{Status: controlplane.CopySucceeded}, nil
}

func TestCopyFrom(t *testing.T) {
	f := &fakeControlPlane{}
	const path = "/api/v1/projects/shop/services/db/copy-from"
	if rec := serve(t, f, http.MethodPost, path, `{"host":"203.0.113.10","port":5432,"password":"hidden-value"}`); rec.Code != http.StatusAccepted ||
		!strings.Contains(rec.Body.String(), `"status":"running"`) || strings.Contains(rec.Body.String(), "hidden-value") {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, f, http.MethodGet, path, ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "succeeded") {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
}
