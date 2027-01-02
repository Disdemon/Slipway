package main

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestScanCommand(t *testing.T) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		got = append(got, strings.TrimSpace(r.Method+" "+r.URL.String()+" "+string(body)))
		_, _ = io.WriteString(w, `{"enabled":true,"scan":{"deploy":3,"image":"shop:3","scanned_at":"2026-12-27T10:00:00Z","tried_at":"2026-12-27T10:00:00Z",
			"counts":{"critical":2,"critical_fixable":1,"accepted":1},"holes":[
			{"id":"CVE-1","severity":"critical","attacked":true,"packages":[{"name":"openssl","version":"1","fixed_in":"2"},{"name":"libssl","version":"1"}]},
			{"id":"CVE-2","severity":"critical","packages":[{"name":"zlib","version":"1"}]},
			{"id":"CVE-3","severity":"low","accepted":true,"packages":[{"name":"tar","version":"1","fixed_in":"2"}]}]}}`)
	}))
	defer srv.Close()
	run := func(args ...string) string {
		t.Helper()
		var out bytes.Buffer
		if err := scanCommand(&client{base: srv.URL, http: srv.Client()}, args, &out, io.Discard); err != nil {
			t.Fatalf("%q: %v", args, err)
		}
		return out.String()
	}
	out := run("--environment", "staging", "--deploy", "3", "web")
	for _, want := range []string{"shop:3", "2 critical (1 with a fix)", "1 accepted", "CVE-1", "used in attacks", "2 more"} {
		if !strings.Contains(out, want) {
			t.Errorf("the list lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "CVE-2") || strings.Contains(out, "CVE-3") {
		t.Errorf("a hole without a fix, or accepted, is listed:\n%s", out)
	}
	if out = run("--all", "web"); !strings.Contains(out, "CVE-2") || strings.Contains(out, "CVE-3") {
		t.Errorf("all of them:\n%s", out)
	}
	run("accept", "--deploy", "3", "web", "CVE-1", "CVE-2")
	want := []string{"GET /api/v1/projects/default/services/web/scan?environment=staging&deploy=3", "GET /api/v1/projects/default/services/web/scan",
		`POST /api/v1/projects/default/services/web/scan/accept {"accept":true,"deploy":3,"holes":["CVE-1","CVE-2"]}`}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("asked %q", got)
	}
}
