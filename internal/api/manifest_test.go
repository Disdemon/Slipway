package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Disdemon/DokForge/internal/controlplane"
	"github.com/Disdemon/DokForge/internal/eject"
)

func (f *fakeControlPlane) UploadSource(_ context.Context, r io.Reader) (controlplane.SourceInfo, error) {
	b, err := io.ReadAll(r)
	if err != nil {
		return controlplane.SourceInfo{}, err
	}
	if string(b) == "bad" {
		return controlplane.SourceInfo{}, controlplane.ErrInvalidArgument
	}
	return controlplane.SourceInfo{Digest: strings.Repeat("ab", 32), Size: int64(len(b))}, nil
}

func (f *fakeControlPlane) ExportManifest(_ context.Context, project, env string) (string, error) {
	if project != "shop" {
		return "", controlplane.ErrNotFound
	}
	return "project = \"shop\"\n# " + env + "\n", nil
}

func (f *fakeControlPlane) Eject(_ context.Context, project, env string, withSecrets bool) (eject.Output, error) {
	if project != "shop" {
		return eject.Output{}, controlplane.ErrNotFound
	}
	env += map[bool]string{true: "+secrets", false: ""}[withSecrets]
	return eject.Output{Files: map[string]string{"docker-compose.yml": "name: " + env}, Notes: []string{}}, nil
}

func TestManifestRoutes(t *testing.T) {
	cp := &fakeControlPlane{}
	rec := serve(t, cp, http.MethodPost, "/api/v1/sources", "\x1f\x8bsource")
	if rec.Code != http.StatusCreated || !strings.Contains(rec.Body.String(), `"size":8`) {
		t.Fatalf("upload: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, cp, http.MethodPost, "/api/v1/sources", "bad"); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad upload: %d", rec.Code)
	}

	rec = serve(t, cp, http.MethodGet, "/api/v1/projects/shop/manifest?environment=staging", "")
	var exported struct{ Content string }
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &exported) != nil || exported.Content != "project = \"shop\"\n# staging\n" {
		t.Fatalf("export: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, cp, http.MethodGet, "/api/v1/projects/nope/manifest", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("export of nothing: %d", rec.Code)
	}

	rec = serve(t, cp, http.MethodPost, "/api/v1/projects/shop/eject", `{"environment":"staging","with_secrets":true}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"docker-compose.yml":"name: staging+secrets"`) {
		t.Fatalf("eject: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, cp, http.MethodPost, "/api/v1/projects/shop/eject", `{"secrets":true}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("eject with an unknown field: %d", rec.Code)
	}

	// dok up's stack: a pasted dokforge.toml with its uploads.
	rec = serve(t, cp, http.MethodPut, "/api/v1/projects/shop/stacks/dokforge",
		`{"kind":"dokforge","content":"[services.web]\nbuild = \".\"","uploads":{"web":"`+strings.Repeat("ab", 32)+`"}}`)
	if last := cp.stackCalls[len(cp.stackCalls)-1]; rec.Code != http.StatusOK || last.req.Kind != "dokforge" || last.req.Uploads["web"] == "" {
		t.Fatalf("put dokforge: %d %+v", rec.Code, last)
	}
}
