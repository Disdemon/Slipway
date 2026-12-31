package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestTraces(t *testing.T) {
	var query string
	var body map[string]any
	id := strings.Repeat("ab", 16)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/projects/shop/traces":
			query = r.URL.RawQuery
			_, _ = io.WriteString(w, `{"requests":[{"id":"`+id+`","service":"web","name":"GET /cart","start":"2026-12-31T10:00:00Z","duration_ms":1640,"status":502,"failed":true}],
				"more_before":"2026-12-31T09:00:00Z","recorders":[{"service":"web"},{"service":"api","problem":"nothing of its language was found"}],"unavailable":[{"server":"c","error":"not connected"}]}`)
		case "GET /api/v1/projects/shop/traces/" + id:
			_, _ = io.WriteString(w, `{"id":"`+id+`","service":"web","name":"GET /cart","start":"2026-12-31T10:00:00Z","duration_ms":1640,"steps":[{"id":"1","service":"web","type":"visit","label":"GET /cart","duration_ms":1640}]}`)
		case "PATCH /api/v1/projects/shop/services/web/settings":
			body = nil
			_ = json.NewDecoder(r.Body).Decode(&body)
			_, _ = io.WriteString(w, `{"project":"shop","environment":"production","name":"web","deploy":{"number":4,"status":"pending"}}`)
		default:
			http.Error(w, `{"error":"unexpected `+r.Method+" "+r.URL.Path+`"}`, http.StatusBadRequest)
		}
	}))
	defer srv.Close()

	out, code := runCLI(t, srv, "traces", "--project", "shop", "--service", "web", "--slowest", "--failed", "--over", "1.5s", "--grep", "cart")
	for _, want := range []string{id, "1.64 s", "502", "GET /cart", "api: nothing of its language was found", "Server c was not searched"} {
		if code != 0 || !strings.Contains(out, want) {
			t.Fatalf("list: %d, no %q in\n%s", code, want, out)
		}
	}
	for _, want := range []string{"service=web", "sort=slowest", "failed=true", "min_ms=1500", "q=cart", "since=", "limit=30"} {
		if !strings.Contains(query, want) {
			t.Errorf("query %q lacks %q", query, want)
		}
	}
	if out, code = runCLI(t, srv, "traces", "--project", "shop", id); code != 0 || !strings.Contains(out, "GET /cart to web took 1.64 s") {
		t.Errorf("one: %d %s", code, out)
	}
	if out, code = runCLI(t, srv, "traces", "on", "--project", "shop", "--every", "16", "--detach", "web"); code != 0 || body["trace"].(map[string]any)["every"] != 16.0 {
		t.Errorf("on: %d %v %s", code, body, out)
	}
	if out, code = runCLI(t, srv, "traces", "off", "--project", "shop", "--detach", "web"); code != 0 || body["no_trace"] != true {
		t.Errorf("off: %d %v %s", code, body, out)
	}
	if out, code = runCLI(t, srv, "traces", "off", "--every", "4", "web"); code == 0 || !strings.Contains(out, "usage: slip traces") {
		t.Errorf("off with a share: %d %s", code, out)
	}
}
