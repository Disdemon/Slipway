package api

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/Disdemon/DokForge/internal/controlplane"
	"github.com/Disdemon/DokForge/internal/state"
)

func (f *fakeControlPlane) Inbox(_ context.Context, u state.User) (controlplane.Inbox, error) {
	return controlplane.Inbox{Items: []controlplane.InboxItem{{ID: "alert:1", Kind: controlplane.InboxAlert, Subject: u.Email}}, Unread: 1}, nil
}

func (f *fakeControlPlane) Overview(_ context.Context, u state.User) (controlplane.Overview, error) {
	return controlplane.Overview{Traffic: []controlplane.ProjectRequests{}, Events: []state.TimelineEvent{
		{Project: "shop", Title: u.Email, Actor: "alice@example.com", Address: "203.0.113.7"}}}, nil
}

func (f *fakeControlPlane) MarkInboxRead(_ context.Context, userID string, items []string, to time.Time) error {
	f.inboxRead = append(append(f.inboxRead, userID, to.Format(time.RFC3339)), items...)
	return nil
}

func TestInboxIsTheMembersOwn(t *testing.T) {
	cp := &fakeControlPlane{}
	h := NewHandler(cp, Options{Auth: teamAuth()})
	if rec := browser(t, h, "GET", "/api/v1/inbox", "", "c-viewer", true); rec.Code != http.StatusOK ||
		rec.Body.String() != `{"items":[{"id":"alert:1","kind":"alert","subject":"viewer@example.com","message":"","open":false,"at":"0001-01-01T00:00:00Z","read":false}],"unread":1}`+"\n" {
		t.Errorf("inbox: %d %s", rec.Code, rec.Body)
	}
	if rec := browser(t, h, "POST", "/api/v1/inbox/read", `{"items":["alert:1"],"to":"2026-12-23T10:00:00Z"}`, "c-viewer", true); rec.Code != http.StatusNoContent ||
		!slices.Equal(cp.inboxRead, []string{"usr_v", "2026-12-23T10:00:00Z", "alert:1"}) {
		t.Errorf("read: %d %s, %q", rec.Code, rec.Body, cp.inboxRead)
	}
	if rec := browser(t, h, "POST", "/api/v1/inbox/read", `{"user":"usr_a"}`, "c-viewer", true); rec.Code != http.StatusBadRequest {
		t.Errorf("someone else's: %d", rec.Code)
	}
}

func TestOverviewHidesActorsFromNonAdmins(t *testing.T) {
	h := NewHandler(&fakeControlPlane{}, Options{Auth: teamAuth()})
	for cookie, want := range map[string]string{"c-admin": "alice@example.com", "c-viewer": ""} {
		var o controlplane.Overview
		rec := browser(t, h, "GET", "/api/v1/overview", "", cookie, true)
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &o) != nil || len(o.Events) != 1 || o.Events[0].Actor != want ||
			(want == "") != (o.Events[0].Address == "") {
			t.Errorf("%s: %d %s", cookie, rec.Code, rec.Body)
		}
	}
	if rec := browser(t, h, "GET", "/api/v1/overview", "", "", true); rec.Code != http.StatusUnauthorized {
		t.Errorf("signed out: %d", rec.Code)
	}
}
