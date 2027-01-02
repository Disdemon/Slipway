package api

import (
	"context"
	"net/http"
	"testing"

	"github.com/Disdemon/DokForge/internal/state"
)

func (f *fakeControlPlane) Prefs(_ context.Context, userID string) (state.Prefs, error) {
	return state.Prefs{"who": []byte(`"` + userID + `"`)}, nil
}

func (f *fakeControlPlane) ChangePrefs(_ context.Context, userID string, change state.Prefs) (state.Prefs, error) {
	change["who"] = []byte(`"` + userID + `"`)
	return change, nil
}

func TestPrefsAreTheMembersOwn(t *testing.T) {
	h := NewHandler(&fakeControlPlane{}, Options{Auth: teamAuth()})
	for _, c := range []struct {
		method, body, cookie string
		code                 int
		want                 string
	}{
		{"GET", "", "c-viewer", http.StatusOK, `{"who":"usr_v"}` + "\n"},
		{"PATCH", `{"look":"nord"}`, "c-viewer", http.StatusOK, `{"look":"nord","who":"usr_v"}` + "\n"},
		{"PATCH", `["nord"]`, "c-viewer", http.StatusBadRequest, ""},
		{"GET", "", "", http.StatusUnauthorized, ""},
	} {
		if rec := browser(t, h, c.method, "/api/v1/prefs", c.body, c.cookie, true); rec.Code != c.code || c.want != "" && rec.Body.String() != c.want {
			t.Errorf("%s %s: %d %s", c.method, c.body, rec.Code, rec.Body)
		}
	}
}
