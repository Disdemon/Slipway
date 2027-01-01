package api

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/Disdemon/DokForge/internal/controlplane"
	"github.com/Disdemon/DokForge/internal/dbcare"
	"github.com/Disdemon/DokForge/internal/state"
)

func (f *fakeControlPlane) care(words ...string) controlplane.ServiceView {
	f.cared = append(f.cared, strings.Join(words, " "))
	return controlplane.ServiceView{Service: state.Service{Name: words[0]}}
}

func (f *fakeControlPlane) PasswordUse(_ context.Context, _, _, name string) (controlplane.PasswordUse, error) {
	f.care(name, "use")
	return controlplane.PasswordUse{Services: []string{"web"}, Typed: []string{}}, nil
}

func (f *fakeControlPlane) ChangePassword(_ context.Context, _, _, name string) (controlplane.ServiceView, error) {
	return f.care(name, "password"), nil
}

func (f *fakeControlPlane) DatabaseLogins(_ context.Context, _, _, name string) (controlplane.Logins, error) {
	f.care(name, "logins")
	return controlplane.Logins{Logins: []dbcare.Login{{Name: "anna_readonly", LookOnly: true}}}, nil
}

func (f *fakeControlPlane) AddLogin(_ context.Context, _, _, name, who string) (controlplane.NewLogin, error) {
	f.care(name, "add", who)
	return controlplane.NewLogin{Name: who + "_readonly", Password: "pw"}, nil
}

func (f *fakeControlPlane) RemoveLogin(_ context.Context, _, _, name, login string) error {
	f.care(name, "remove", login)
	return nil
}

func (f *fakeControlPlane) UpgradeChoice(_ context.Context, _, _, name string) (controlplane.UpgradeChoice, error) {
	f.care(name, "choice")
	return controlplane.UpgradeChoice{Versions: []string{"18"}, Practised: []string{}}, nil
}

func (f *fakeControlPlane) UpgradeDatabase(_ context.Context, _, _, name, to string, practice bool) (controlplane.ServiceView, error) {
	if practice {
		to += " practice"
	}
	return f.care(name, "to", to), nil
}

func (f *fakeControlPlane) CancelDatabaseUpgrade(_ context.Context, _, _, name string) (controlplane.ServiceView, error) {
	return f.care(name, "cancel"), nil
}

func (f *fakeControlPlane) ReturnDatabaseUpgrade(_ context.Context, _, _, name string) (controlplane.ServiceView, error) {
	return f.care(name, "back"), nil
}

func (f *fakeControlPlane) CleanDatabaseUpgrade(_ context.Context, _, _, name string) (controlplane.ServiceView, error) {
	return f.care(name, "clean"), nil
}

func (f *fakeControlPlane) Pool(_ context.Context, _, _, name string) (controlplane.PoolStatus, error) {
	f.care(name, "pool")
	return controlplane.PoolStatus{Pool: name + "-pool", Apps: []controlplane.PoolApp{}}, nil
}

func (f *fakeControlPlane) SetPool(_ context.Context, _, _, name string, apps []string) (controlplane.PoolResult, error) {
	f.care(append([]string{name, "pool", "for"}, apps...)...)
	return controlplane.PoolResult{Pool: name + "-pool", Switched: apps}, nil
}

func (f *fakeControlPlane) RemovePool(_ context.Context, _, _, name string) (controlplane.PoolResult, error) {
	f.care(name, "no pool")
	return controlplane.PoolResult{Pool: name + "-pool", Switched: []string{}}, nil
}

func TestDatabaseCareEndpoints(t *testing.T) {
	f := &fakeControlPlane{}
	const db = "/api/v1/projects/shop/services/db"
	for _, c := range []struct {
		method, path, body, want string
		code                     int
	}{
		{http.MethodGet, "/password", "", "db use", http.StatusOK},
		{http.MethodPost, "/password", "", "db password", http.StatusAccepted},
		{http.MethodGet, "/logins", "", "db logins", http.StatusOK},
		{http.MethodPost, "/logins", `{"who":"anna"}`, "db add anna", http.StatusCreated},
		{http.MethodDelete, "/logins/anna_readonly", "", "db remove anna_readonly", http.StatusNoContent},
		{http.MethodGet, "/upgrade", "", "db choice", http.StatusOK},
		{http.MethodPost, "/upgrade", `{"to":"18","practice":true}`, "db to 18 practice", http.StatusAccepted},
		{http.MethodPost, "/upgrade", `{"to":"18"}`, "db to 18", http.StatusAccepted},
		{http.MethodDelete, "/upgrade", "", "db cancel", http.StatusAccepted},
		{http.MethodPost, "/upgrade/back", "", "db back", http.StatusAccepted},
		{http.MethodDelete, "/upgrade/left", "", "db clean", http.StatusAccepted},
		{http.MethodGet, "/pool", "", "db pool", http.StatusOK},
		{http.MethodPut, "/pool", `{"apps":["web","api"]}`, "db pool for web api", http.StatusAccepted},
		{http.MethodDelete, "/pool", "", "db no pool", http.StatusAccepted},
	} {
		rec := serve(t, f, c.method, db+c.path, c.body)
		if got := f.cared[len(f.cared)-1]; rec.Code != c.code || got != c.want {
			t.Errorf("%s %s: %d %q, want %d %q: %s", c.method, c.path, rec.Code, got, c.code, c.want, rec.Body)
		}
	}
	if rec := serve(t, f, http.MethodPost, db+"/upgrade", `{"version":"18"}`); rec.Code != http.StatusBadRequest {
		t.Errorf("a wrong name: %d", rec.Code)
	}
}

func (f *fakeControlPlane) NodeRemoval(_ context.Context, id string) (controlplane.NodeRemoval, error) {
	if id != "node-1" {
		return controlplane.NodeRemoval{}, controlplane.ErrNotFound
	}
	return controlplane.NodeRemoval{Destroys: true, Files: []state.StayingFiles{{Label: "shop/db", Database: true}}}, nil
}

func (f *fakeControlPlane) LeftDatabases(_ context.Context, project, env string) ([]state.LeftDatabase, error) {
	return []state.LeftDatabase{{ID: "left_1", Name: "db-" + project + "-" + env}}, nil
}

func (f *fakeControlPlane) UseLeftDatabase(_ context.Context, project, env, id, name, node string) (controlplane.ServiceView, error) {
	if id != "left_1" {
		return controlplane.ServiceView{}, controlplane.ErrNotFound
	}
	return controlplane.ServiceView{Service: state.Service{Project: project, Environment: env, Name: name, NodeID: node}}, nil
}

// What a server or a deleted database leaves behind is named before it goes,
// and can be used again.
func TestLeftDataRoutes(t *testing.T) {
	f := &fakeControlPlane{}
	if rec := serve(t, f, http.MethodGet, "/api/v1/nodes/node-1/removal", ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"label":"shop/db"`) {
		t.Fatalf("removal: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, f, http.MethodDelete, "/api/v1/nodes/node-1?losing=shop%2Fdb,shop%2Ffiles", ""); rec.Code != http.StatusNoContent ||
		!slices.Equal(f.losing, []string{"shop/db", "shop/files"}) {
		t.Fatalf("remove: %d %q", rec.Code, f.losing)
	}
	left := "/api/v1/projects/shop/left-databases"
	if rec := serve(t, f, http.MethodGet, left+"?environment=staging", ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "db-shop-staging") {
		t.Fatalf("list: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, f, http.MethodPost, left+"/left_1", `{"name":"db2","node":"n1"}`); rec.Code != http.StatusCreated || !strings.Contains(rec.Body.String(), `"name":"db2"`) {
		t.Fatalf("use: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, f, http.MethodPost, left+"/nope", `{}`); rec.Code != http.StatusNotFound {
		t.Fatalf("use an unknown one: %d", rec.Code)
	}
}
