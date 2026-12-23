package api

import (
	"context"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/Disdemon/Slipway/internal/controlplane"
	"github.com/Disdemon/Slipway/internal/state"
)

func (f *fakeControlPlane) Inbox(_ context.Context, u state.User) (controlplane.Inbox, error) {
	return controlplane.Inbox{Items: []controlplane.InboxItem{{ID: "alert:1", Kind: controlplane.InboxAlert, Subject: u.Email}}, Unread: 1}, nil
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
