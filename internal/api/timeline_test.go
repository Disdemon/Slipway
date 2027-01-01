package api

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/Disdemon/DokForge/internal/controlplane"
	"github.com/Disdemon/DokForge/internal/state"
)

func (f *fakeControlPlane) Timeline(_ context.Context, project string, tf state.TimelineFilter) ([]state.TimelineEvent, error) {
	if project != "shop" && project != "default" {
		return nil, controlplane.ErrNotFound
	}
	f.timelineFilter = tf
	at := time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC)
	evs := []state.TimelineEvent{
		{At: at, Kind: state.EventDeploy, Project: project, Environment: "production", Service: "web", Title: "Deploy #4",
			Changes: []string{"image 1.27 → 1.28"}, Actor: "alice@example.com", Address: "203.0.113.7"},
		{At: at.Add(-time.Hour), Kind: state.EventAlert, Project: project, Environment: "production", Service: "web", Title: "shop/web is down"},
	}
	if tf.Limit < len(evs) {
		evs = evs[:tf.Limit]
	}
	return evs, nil
}

func (f *fakeControlPlane) NodeTimeline(_ context.Context, id, rangeName string) ([]state.TimelineEvent, error) {
	if id != "node-1" {
		return nil, controlplane.ErrNotFound
	}
	return []state.TimelineEvent{
		{Kind: state.EventDeploy, Project: "shop", Service: "web", Title: "Deploy #4", Actor: "alice@example.com"},
		{Kind: state.EventDeploy, Project: "secret", Service: "api", Title: "Deploy #9"},
	}, nil
}

func (f *fakeControlPlane) SinceRange(rangeName string) (time.Time, error) {
	if rangeName == "1y" {
		return time.Time{}, &invalidArg{}
	}
	return time.Date(2026, 12, 13, 8, 0, 0, 0, time.UTC), nil
}

type invalidArg struct{}

func (*invalidArg) Error() string { return "range is one of 1h, 6h, 24h and 7d" }
func (*invalidArg) Is(target error) bool {
	return target == controlplane.ErrInvalidArgument
}

func TestTimelineRoutes(t *testing.T) {
	f := &fakeControlPlane{}
	rec := serve(t, f, http.MethodGet, "/api/v1/projects/shop/timeline?environment=staging&service=web&before=2026-12-13T10:00:00Z", "")
	var page TimelinePage
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &page) != nil || len(page.Events) != 2 || page.Next != nil ||
		f.timelineFilter.Environment != "staging" || f.timelineFilter.Service != "web" || f.timelineFilter.Limit != 100 ||
		!f.timelineFilter.Before.Equal(time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)) {
		t.Fatalf("list: %d %s %+v", rec.Code, rec.Body, f.timelineFilter)
	}
	if rec = serve(t, f, http.MethodGet, "/api/v1/projects/shop/timeline?limit=1", ""); json.Unmarshal(rec.Body.Bytes(), &page) != nil ||
		len(page.Events) != 1 || page.Next == nil {
		t.Fatalf("page: %d %s", rec.Code, rec.Body)
	}
	if rec = serve(t, f, http.MethodGet, "/api/v1/projects/shop/timeline?range=6h", ""); rec.Code != http.StatusOK ||
		f.timelineFilter.Limit != state.MaxTimeline || f.timelineFilter.Since.IsZero() {
		t.Fatalf("range: %d %+v", rec.Code, f.timelineFilter)
	}
	for _, bad := range []string{"limit=0", "limit=501", "since=yesterday", "range=1y"} {
		if rec = serve(t, f, http.MethodGet, "/api/v1/projects/shop/timeline?"+bad, ""); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d", bad, rec.Code)
		}
	}
	if rec = serve(t, f, http.MethodGet, "/api/v1/projects/nope/timeline", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown project: %d", rec.Code)
	}
	if rec = serve(t, f, http.MethodGet, "/api/v1/nodes/node-1/timeline?range=1h", ""); rec.Code != http.StatusOK {
		t.Fatalf("node: %d %s", rec.Code, rec.Body)
	}
}

func TestTimelineHidesActorsFromNonAdmins(t *testing.T) {
	h := NewHandler(&fakeControlPlane{}, Options{Auth: teamAuth()})
	for cookie, want := range map[string]string{"c-admin": "alice@example.com", "c-dev": "", "c-viewer": ""} {
		rec := browser(t, h, http.MethodGet, "/api/v1/projects/shop/timeline", "", cookie, false)
		var page TimelinePage
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &page) != nil || page.Events[0].Actor != want ||
			(want == "" && page.Events[0].Address != "") {
			t.Errorf("%s: %d %s", cookie, rec.Code, rec.Body)
		}
	}
	// A member limited to shop sees only shop's events on a server.
	rec := browser(t, h, http.MethodGet, "/api/v1/nodes/node-1/timeline", "", "c-shopdev", false)
	var page TimelinePage
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &page) != nil || len(page.Events) != 1 || page.Events[0].Project != "shop" ||
		page.Events[0].Actor != "" {
		t.Fatalf("limited node: %d %s", rec.Code, rec.Body)
	}
}
