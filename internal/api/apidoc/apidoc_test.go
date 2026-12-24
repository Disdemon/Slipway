package apidoc

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The reference is of the API as it is: every route is in it, or left out for
// a reason, and what each takes and answers with is what the code does.
func TestReference(t *testing.T) {
	root := filepath.Join("..", "..", "..")
	got, err := Build(root)
	if err != nil {
		t.Fatal(err)
	}
	has, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(File)))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, bytes.ReplaceAll(has, []byte("\r\n"), []byte("\n"))) {
		t.Errorf("%s is not of the API as it is now: run go run ./internal/api/apidoc/cmd/build-openapi", File)
	}

	var doc struct {
		Paths      map[string]map[string]map[string]any
		Components struct{ Schemas map[string]map[string]any }
	}
	if err := json.Unmarshal(got, &doc); err != nil {
		t.Fatal(err)
	}
	// What is read in ways that are easy to miss.
	in := func(what any, want ...string) {
		t.Helper()
		text, _ := json.Marshal(what)
		for _, w := range want {
			if !strings.Contains(string(text), w) {
				t.Errorf("no %s in %s", w, text)
			}
		}
	}
	svc := doc.Paths["/api/v1/projects/{project}/services/{name}"]
	in(svc["put"], `"x-role":"Developer"`, `"requestBody":{"content"`, `schemas/PutServiceRequest`, `"200"`, `schemas/ServiceView`, `"name":"environment"`)
	in(svc["delete"], `"204"`)
	in(doc.Paths["/api/v1/audit"]["get"], `"name":"until"`, `"name":"before"`, `"x-role":"Admin"`)
	in(doc.Paths["/api/v1/projects/{project}/services/{name}/env"]["put"], `"name":"review"`)
	in(doc.Paths["/api/v1/projects/{project}/services/{name}/rollback"]["post"], `"required":false`)
	in(doc.Paths["/api/v1/control-plane-backup/run"]["post"], `"202"`)
	in(doc.Paths["/api/v1/version"]["get"], `"security":[]`)
	in(doc.Paths["/api/v1/projects/{project}/services/{name}/files/content"]["get"], "schemas/Content")
	in(doc.Paths["/hooks/deploy/{id}/{secret}"]["post"], `"name":"tag"`)

	// What is kept from answers is kept from the reference.
	for name, s := range doc.Components.Schemas {
		props, _ := s["properties"].(map[string]any)
		for k := range props {
			if strings.Contains(strings.ToLower(k), "hash") && name != "AuditEntry" && name != "AuditCheck" {
				t.Errorf("%s has %s", name, k)
			}
		}
	}
}

func TestDescribe(t *testing.T) {
	fields := map[string]string{"ReadOnly": "read_only", "TTL": "ttl"}
	for doc, want := range map[string]string{
		"TTL is a Go duration (ADR-031).":                           "A Go duration.",
		"The body of POST /x. ReadOnly narrows it; see ADR-40.":     "`read_only` narrows it.",
		"TTL makes a job; nil fields stay. See docs/adr/0001-x.md.": "Makes a job; null fields stay.",
	} {
		if got := describe("TTL", doc, fields); got != want {
			t.Errorf("%q is %q, not %q", doc, got, want)
		}
	}
	if got := describe("Patch", "Patch changes a job.", nil); got != "Changes a job." {
		t.Error(got)
	}
}
