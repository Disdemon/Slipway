package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestServiceMaintenanceCommand(t *testing.T) {
	var calls []string
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		calls = append(calls, r.Method+" "+r.URL.RequestURI())
		body = nil
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["enabled"] == true {
			_, _ = io.WriteString(w, `{"maintenance":{"enabled":true,"title":"Back soon","retry_after_seconds":1800,"allow":["203.0.113.7"]}}`)
			return
		}
		_, _ = io.WriteString(w, `{"maintenance":{"enabled":false}}`)
	}))
	defer srv.Close()
	t.Setenv("SLIP_TOKEN", "slp_secret")

	out, code := runCLI(t, srv, "service", "maintenance", "on", "--project", "shop", "--title", "Back soon",
		"--retry-after", "30m", "--allow", "203.0.113.7", "web")
	if code != 0 || !strings.Contains(calls[0], "PUT /api/v1/projects/shop/services/web/maintenance") {
		t.Fatalf("on: %d %s %v", code, out, calls)
	}
	// Flags left out are not sent, so the service keeps what it has.
	if _, sent := body["message"]; sent || body["title"] != "Back soon" || body["retry_after_seconds"] != 1800.0 {
		t.Errorf("sent %v", body)
	}
	for _, want := range []string{"web is in maintenance mode", "Back soon", "30m0s", "203.0.113.7"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q: %s", want, out)
		}
	}
	out, code = runCLI(t, srv, "service", "maintenance", "off", "web")
	if code != 0 || body["enabled"] != false || len(body) != 1 || !strings.Contains(out, "not in maintenance mode") {
		t.Fatalf("off: %d %v %s", code, body, out)
	}
	n := len(calls)
	for _, args := range [][]string{
		{"service", "maintenance", "off", "--title", "x", "web"},
		{"service", "maintenance", "on", "--retry-after", "1.5s", "web"},
		{"service", "maintenance", "web"},
		{"service", "maintenance", "on"},
	} {
		if out, code := runCLI(t, srv, args...); code == 0 {
			t.Errorf("%v was accepted: %s", args, out)
		}
	}
	if len(calls) != n {
		t.Errorf("refused commands reached slipd: %v", calls[n:])
	}
}
