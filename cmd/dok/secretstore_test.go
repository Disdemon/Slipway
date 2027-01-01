package main

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSecretStoreCommand(t *testing.T) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		got = append(got, strings.TrimSpace(r.Method+" "+r.URL.String()+" "+string(body)))
		_, _ = io.WriteString(w, `{"store":{"kind":"infisical","address":"https://app.infisical.com","environment":"prod","path":"/","names":["A","B"],
			"left_out":[{"name":"B","why":"gone"}],"synced_at":"2026-12-27T10:00:00Z","error":"too slow"}}`)
	}))
	defer srv.Close()
	old := stdin
	stdin = strings.NewReader("hush\n")
	defer func() { stdin = old }()
	run := func(args ...string) (string, error) {
		var out bytes.Buffer
		err := secretStore(&client{base: srv.URL, http: srv.Client()}, args, &out, io.Discard)
		return out.String(), err
	}
	out, err := run("--project", "shop", "--environment", "staging")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"environment prod", "Secrets: A, B", "B: gone from Infisical", "too slow"} {
		if !strings.Contains(out, want) {
			t.Errorf("it lacks %q:\n%s", want, out)
		}
	}
	if out, err := run("connect", "--project", "shop", "--project-id", "p-1", "--client-id", "me"); err != nil || strings.Contains(out, "hush") {
		t.Errorf("connect: %s, %v", out, err)
	}
	if _, err := run("connect"); err == nil {
		t.Error("connect without IDs went through")
	}
	for _, args := range [][]string{{"sync", "--project", "shop"}, {"disconnect", "--project", "shop"}} {
		if _, err := run(args...); err != nil {
			t.Errorf("%q: %v", args, err)
		}
	}
	want := []string{
		"GET /api/v1/projects/shop/shared?environment=staging",
		`PUT /api/v1/projects/shop/secret-store {"address":"https://app.infisical.com","client_id":"me","client_secret":"hush","environment":"prod","path":"/","project_id":"p-1"}`,
		"POST /api/v1/projects/shop/secret-store/sync", "DELETE /api/v1/projects/shop/secret-store",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("asked for\n%s\nnot\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}
