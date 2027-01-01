package api

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/Disdemon/DokForge/internal/controlplane"
	"github.com/Disdemon/DokForge/internal/state"
)

type stackCall struct {
	op, project, env, name string
	req                    controlplane.StackRequest
}

func (f *fakeControlPlane) stack(op, project, env, name string, req controlplane.StackRequest) (controlplane.StackView, error) {
	f.stackCalls = append(f.stackCalls, stackCall{op, project, env, name, req})
	if project != "shop" {
		return controlplane.StackView{}, controlplane.ErrNotFound
	}
	return controlplane.StackView{Stack: state.Stack{Project: project, Name: name, Services: []string{"web"}, Content: f.stackContent}, Removed: []string{}}, nil
}

func (f *fakeControlPlane) PutStack(_ context.Context, project, env, name string, req controlplane.StackRequest) (controlplane.StackView, error) {
	return f.stack("put", project, env, name, req)
}

func (f *fakeControlPlane) ApplyStack(_ context.Context, project, env, name string) (controlplane.StackView, error) {
	return f.stack("apply", project, env, name, controlplane.StackRequest{})
}

func (f *fakeControlPlane) GetStack(_ context.Context, project, env, name string) (controlplane.StackView, error) {
	return f.stack("get", project, env, name, controlplane.StackRequest{})
}

func (f *fakeControlPlane) ListStacks(_ context.Context, project, env string) ([]controlplane.StackView, error) {
	st, err := f.stack("list", project, env, "", controlplane.StackRequest{})
	return []controlplane.StackView{st}, err
}

func (f *fakeControlPlane) DeleteStack(_ context.Context, project, env, name string) error {
	_, err := f.stack("delete", project, env, name, controlplane.StackRequest{})
	return err
}

func (f *fakeControlPlane) AppUpdate(_ context.Context, project, env, name string) (controlplane.AppUpdate, error) {
	_, err := f.stack("update?", project, env, name, controlplane.StackRequest{})
	return controlplane.AppUpdate{Title: "Wiki", Revision: "r1"}, err
}

func (f *fakeControlPlane) UpdateApp(_ context.Context, project, env, name, revision string, inputs map[string]string) (controlplane.StackView, error) {
	return f.stack("update to "+revision+" with "+inputs["mail"], project, env, name, controlplane.StackRequest{})
}

func TestStackRoutes(t *testing.T) {
	cp := &fakeControlPlane{}
	rec := serve(t, cp, http.MethodPut, "/api/v1/projects/shop/stacks/app?environment=staging",
		`{"git":{"repository":"https://github.com/acme/shop","path":"deploy/compose.yaml"}}`)
	last := func() stackCall { return cp.stackCalls[len(cp.stackCalls)-1] }
	if rec.Code != http.StatusOK || last().op != "put" || last().env != "staging" || last().req.Git == nil ||
		last().req.Git.Path != "deploy/compose.yaml" || !strings.Contains(rec.Body.String(), `"removed":[]`) {
		t.Fatalf("put git: %d %s %+v", rec.Code, rec.Body, last())
	}
	if rec := serve(t, cp, http.MethodPut, "/api/v1/projects/shop/stacks/tools", `{"content":"services: {}"}`); rec.Code != http.StatusOK || last().req.Content != "services: {}" {
		t.Fatalf("put pasted: %d", rec.Code)
	}
	if rec := serve(t, cp, http.MethodPut, "/api/v1/projects/shop/stacks/tools", `{"file":"x"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown field: %d", rec.Code)
	}
	for _, c := range []struct {
		method, path, op string
		code             int
	}{
		{http.MethodPost, "/api/v1/projects/shop/stacks/app/apply", "apply", http.StatusOK},
		{http.MethodGet, "/api/v1/projects/shop/stacks/app", "get", http.StatusOK},
		{http.MethodGet, "/api/v1/projects/shop/stacks", "list", http.StatusOK},
		{http.MethodDelete, "/api/v1/projects/shop/stacks/app", "delete", http.StatusNoContent},
		{http.MethodGet, "/api/v1/projects/nope/stacks/app", "get", http.StatusNotFound},
		{http.MethodGet, "/api/v1/projects/shop/stacks/app/update", "update?", http.StatusOK},
	} {
		if rec := serve(t, cp, c.method, c.path, ""); rec.Code != c.code || last().op != c.op {
			t.Errorf("%s %s: %d %s", c.method, c.path, rec.Code, last().op)
		}
	}
	if rec := serve(t, cp, http.MethodPost, "/api/v1/projects/shop/stacks/app/update?environment=staging", `{"revision":"r1","inputs":{"mail":"a@b.co"}}`); rec.Code != http.StatusOK ||
		last().op != "update to r1 with a@b.co" || last().env != "staging" {
		t.Errorf("update: %d %+v", rec.Code, last())
	}
}
