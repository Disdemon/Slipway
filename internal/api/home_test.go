package api

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/Disdemon/DokForge/internal/state"
)

func (f *fakeControlPlane) HomePanels(context.Context) ([]state.HomePanel, error) {
	return slices.Clone(f.home), nil
}

func (f *fakeControlPlane) SetHomePanels(_ context.Context, p []state.HomePanel) error {
	f.home = p
	return nil
}

func TestHome(t *testing.T) {
	cp := &fakeControlPlane{}
	h := NewHandler(cp, Options{Auth: teamAuth()})
	body := `{"panels":[{"kind":"projects","x":0,"y":0,"w":12},{"kind":"app","project":"shop","service":"web","x":0,"y":1,"w":4},{"kind":"app","project":"secret","service":"db","x":4,"y":1,"w":4}]}`
	if rec := browser(t, h, "PUT", "/api/v1/home", body, "c-dev", true); rec.Code != http.StatusForbidden {
		t.Errorf("a developer arranged Home for everyone: %d", rec.Code)
	}
	if rec := browser(t, h, "PUT", "/api/v1/home", body, "c-admin", true); rec.Code != http.StatusOK {
		t.Fatalf("admin: %d %s", rec.Code, rec.Body)
	}
	// Someone with one project does not learn the names of others.
	rec := browser(t, h, "GET", "/api/v1/home", "", "c-shopdev", true)
	if got := rec.Body.String(); rec.Code != http.StatusOK || strings.Contains(got, "secret") || !strings.Contains(got, `"web"`) || !strings.Contains(got, `"projects"`) {
		t.Errorf("shop's developer: %d %s", rec.Code, got)
	}
}
