package api

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/Disdemon/DokForge/internal/controlplane"
	"github.com/Disdemon/DokForge/internal/state"
)

func (f *fakeControlPlane) HeldChanges(_ context.Context, project, env string, check bool) (state.HeldChanges, error) {
	f.serviceChanges = append(f.serviceChanges, fmt.Sprintf("held %s/%s %t", project, env, check))
	return state.HeldChanges{}, nil
}

func (f *fakeControlPlane) DeployHeld(_ context.Context, project, env, revision, message string) (state.HeldChanges, error) {
	f.serviceChanges = append(f.serviceChanges, fmt.Sprintf("deploy %s/%s %s %s", project, env, revision, message))
	if revision == "old" {
		return state.HeldChanges{}, controlplane.ErrConflict
	}
	return state.HeldChanges{Count: 1}, nil
}

func (f *fakeControlPlane) DiscardHeld(_ context.Context, project, env string, d state.Discard) (state.HeldChanges, error) {
	f.serviceChanges = append(f.serviceChanges, fmt.Sprintf("discard %s/%s %+v", project, env, d))
	return state.HeldChanges{}, nil
}

func (f *fakeControlPlane) SetReviewChanges(_ context.Context, project, env string, on bool) error {
	f.serviceChanges = append(f.serviceChanges, fmt.Sprintf("review %s/%s %t", project, env, on))
	return nil
}

func (f *fakeControlPlane) CompareEnvironments(_ context.Context, project, from, to string) (state.Comparison, error) {
	f.serviceChanges = append(f.serviceChanges, fmt.Sprintf("compare %s %s %s", project, from, to))
	return state.Comparison{}, nil
}

func (f *fakeControlPlane) CopyChanges(ctx context.Context, project, to string, req state.CopyRequest) (controlplane.ChangesCopied, error) {
	f.serviceChanges = append(f.serviceChanges, fmt.Sprintf("copy %s %s %+v %t", project, to, req, state.Holding(ctx, true)))
	return controlplane.ChangesCopied{}, nil
}

func TestHeldChanges(t *testing.T) {
	const base = "/api/v1/projects/shop"
	f := &fakeControlPlane{}
	for _, c := range []struct {
		method, url, body string
		want              int
	}{
		{http.MethodPut, base + "/services/web/image", `{"image":"a:1"}`, http.StatusOK},
		{http.MethodPut, base + "/services/web/image?review=auto", `{"image":"a:2"}`, http.StatusOK},
		{http.MethodPut, base + "/services/web/image?review=yes", `{"image":"a:3"}`, http.StatusBadRequest},
		{http.MethodGet, base + "/changes?environment=qa&check=true", "", http.StatusOK},
		{http.MethodPost, base + "/changes/deploy", `{"revision":"r1","message":"hi"}`, http.StatusOK},
		{http.MethodPost, base + "/changes/deploy", `{"revision":"old"}`, http.StatusConflict},
		{http.MethodPost, base + "/changes/discard", `{"service":"web","change":"variable:A"}`, http.StatusOK},
		{http.MethodPost, base + "/changes/discard", `{"change":"variable:A"}`, http.StatusBadRequest},
		{http.MethodGet, base + "/changes/compare?environment=qa&from=staging", "", http.StatusOK},
		{http.MethodGet, base + "/changes/compare?environment=qa", "", http.StatusBadRequest},
		{http.MethodPost, base + "/changes/copy?environment=qa&review=auto", `{"from":"staging","new":["web"]}`, http.StatusOK},
		{http.MethodPost, base + "/changes/copy", `{"new":["web"]}`, http.StatusBadRequest},
		{http.MethodPatch, base + "/environments/qa", `{"review_changes":false}`, http.StatusNoContent},
		{http.MethodPatch, base + "/environments/qa", `{}`, http.StatusBadRequest},
	} {
		if rec := serve(t, f, c.method, c.url, c.body); rec.Code != c.want {
			t.Errorf("%s %s %s: %d %s", c.method, c.url, c.body, rec.Code, rec.Body)
		}
	}
	want := []string{
		"image shop//web a:1", "image shop//web a:2 held", "held shop/qa true", "deploy shop/ r1 hi", "deploy shop/ old ",
		"discard shop/ {Service:web Shared:false Change:variable:A}",
		"compare shop staging qa", "copy shop qa {From:staging Revision: Changes:[] New:[web] Secrets:[]} true", "review shop/qa false",
	}
	if !slices.Equal(f.serviceChanges, want) {
		t.Errorf("got %q", f.serviceChanges)
	}
}
