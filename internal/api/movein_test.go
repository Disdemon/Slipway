package api

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/Disdemon/DokForge/internal/backup"
	"github.com/Disdemon/DokForge/internal/controlplane"
	"github.com/Disdemon/DokForge/internal/movein"
	"github.com/Disdemon/DokForge/internal/state"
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

func (f *fakeControlPlane) CopyOld(context.Context, string, string, string) (controlplane.DataCopy, error) {
	return controlplane.DataCopy{Status: controlplane.CopyRunning, From: "Dokploy"}, nil
}

func (f *fakeControlPlane) SwitchDomain(_ context.Context, id, host string, here bool) (controlplane.NodeStatus, error) {
	return controlplane.NodeStatus{Node: state.Node{ID: id}, Beside: &controlplane.NodeBeside{Domains: []controlplane.BesideDomain{{Host: host, Here: here}}}}, nil
}

func (f *fakeControlPlane) TakePorts(_ context.Context, _ string, take bool) (controlplane.NodeStatus, error) {
	if !take {
		return controlplane.NodeStatus{}, controlplane.ErrConflict
	}
	return controlplane.NodeStatus{Beside: &controlplane.NodeBeside{Moving: true}}, nil
}

func (f *fakeControlPlane) OldPlatform(context.Context, string) (controlplane.OldPlatform, error) {
	return controlplane.OldPlatform{Title: "Dokploy", Apps: []controlplane.OldPlatformApp{{Name: "shop"}}}, nil
}

func (f *fakeControlPlane) ChangeOldPlatform(_ context.Context, _, do string, volumes []string, folder bool) (controlplane.OldPlatform, error) {
	if do != "delete" || !folder || len(volumes) != 1 {
		return controlplane.OldPlatform{}, controlplane.ErrConflict
	}
	return controlplane.OldPlatform{Doing: do}, nil
}

func (f *fakeControlPlane) OldGroups(context.Context, string) ([]controlplane.OldGroup, error) {
	return []controlplane.OldGroup{{Project: "shop", Services: []controlplane.OldGroupService{{Name: "web"}}}}, nil
}

func (f *fakeControlPlane) MoveOld(_ context.Context, _, project, env, service string, jobs bool) (controlplane.OldGroup, error) {
	if !jobs {
		return controlplane.OldGroup{}, controlplane.ErrConflict
	}
	return controlplane.OldGroup{Project: project, Environment: env, Services: []controlplane.OldGroupService{{Name: service}}, Move: &state.OldMove{Status: state.OldMoveRunning}}, nil
}

func (f *fakeControlPlane) BackOld(_ context.Context, _, project, env, service string) (controlplane.OldGroup, error) {
	return controlplane.OldGroup{Project: project, Environment: env, Services: []controlplane.OldGroupService{{Name: service}}, Move: &state.OldMove{Status: state.OldMoveUndoing}}, nil
}

func TestBesideRoutes(t *testing.T) {
	f := &fakeControlPlane{}
	const apps = "/api/v1/nodes/n1/beside/apps"
	if rec := serve(t, f, http.MethodGet, apps, ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"groups":[{"project":"shop"`) {
		t.Errorf("groups: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, f, http.MethodPost, apps, `{"project":"shop","environment":"test","service":"web","jobs":true}`); rec.Code != http.StatusAccepted ||
		!strings.Contains(rec.Body.String(), `"environment":"test","services":[{"name":"web"}]`) || !strings.Contains(rec.Body.String(), `"status":"running"`) {
		t.Errorf("move: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, f, http.MethodPost, apps, `{"project":"shop","service":"web"}`); rec.Code != http.StatusConflict {
		t.Errorf("one that cannot: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, f, http.MethodPost, apps+"/back", `{"project":"shop","service":"web"}`); rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), `"status":"undoing"`) {
		t.Errorf("back: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, f, http.MethodPost, apps+"/back", `{"project":"shop","service":"web","jobs":true}`); rec.Code != http.StatusBadRequest {
		t.Errorf("back with what it does not know: %d %s", rec.Code, rec.Body)
	}
	const platform = "/api/v1/nodes/n1/beside/platform"
	if rec := serve(t, f, http.MethodGet, platform, ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"name":"shop"`) {
		t.Errorf("platform: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, f, http.MethodPost, platform, `{"do":"delete","volumes":["x"],"folder":true}`); rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), `"doing":"delete"`) {
		t.Errorf("delete: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, f, http.MethodPost, "/api/v1/projects/shop/services/web/copy-old", ""); rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), `"from":"Dokploy"`) {
		t.Errorf("copy: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, f, http.MethodPost, "/api/v1/nodes/n1/beside/domains", `{"host":"shop.example.com","here":true}`); rec.Code != http.StatusOK ||
		!strings.Contains(rec.Body.String(), `"host":"shop.example.com","here":true`) {
		t.Errorf("switch: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, f, http.MethodPost, "/api/v1/nodes/n1/beside/ports", `{"take":true}`); rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), `"moving":true`) {
		t.Errorf("take: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, f, http.MethodPost, "/api/v1/nodes/n1/beside/ports", `{"take":false}`); rec.Code != http.StatusConflict {
		t.Errorf("give back: %d %s", rec.Code, rec.Body)
	}
}
