package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestLogTime(t *testing.T) {
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	for in, want := range map[string]time.Time{
		"2h":                   now.Add(-2 * time.Hour),
		"3d":                   now.Add(-72 * time.Hour),
		"2026-12-11T10:00:00Z": time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC),
	} {
		if got, err := logTime(in, now); err != nil || !got.Equal(want) {
			t.Errorf("%s: %v %v", in, got, err)
		}
	}
	for _, bad := range []string{"yesterday", "-2h", "xd"} {
		if _, err := logTime(bad, now); err == nil {
			t.Errorf("%q was taken", bad)
		}
	}
}

func TestSearchStoredLogsAndDrains(t *testing.T) {
	var query string
	var added map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/projects/shop/services/web/logs/search":
			query = r.URL.RawQuery
			_, _ = io.WriteString(w, `{"entries":[`+
				`{"time":"2026-12-13T10:00:00Z","stream":"stderr","server":"a","line":"boom"},`+
				`{"time":"2026-12-13T10:00:01Z","stream":"http","server":"b","line":"{\"method\":\"GET\",\"host\":\"x.test\",\"path\":\"/p\",\"status\":500,\"duration_ms\":2.5,\"ip\":\"192.0.2.1\"}"}],`+
				`"more_before":"2026-12-13T09:00:00Z","unavailable":[{"server":"c","error":"not connected"}]}`)
		case "POST /api/v1/log-drains":
			_ = json.NewDecoder(r.Body).Decode(&added)
			_, _ = io.WriteString(w, `{"id":"drain_1"}`)
		case "POST /api/v1/log-drains/drain_1/test":
			_, _ = io.WriteString(w, `{"servers":[{"server":"a"},{"server":"b","error":"401 Unauthorized"}]}`)
		default:
			http.Error(w, `{"error":"unexpected `+r.Method+" "+r.URL.Path+`"}`, http.StatusBadRequest)
		}
	}))
	defer srv.Close()

	out, code := runCLI(t, srv, "logs", "--project", "shop", "--since", "2h", "--all", "--field", "level=error", "--level", "warn", "--grep", "bo", "web")
	for _, want := range []string{"[a] boom", "[b] 500 GET x.test/p 2.5ms 192.0.2.1", "add --until 2026-12-13T09:00:00Z", "Server c was not searched"} {
		if code != 0 || !strings.Contains(out, want) {
			t.Fatalf("search: %d, no %q in\n%s", code, want, out)
		}
	}
	for _, want := range []string{"source=all", "field=level%3Derror", "q=bo", "since=", "limit=200"} {
		if !strings.Contains(query, want) {
			t.Errorf("query %q lacks %q", query, want)
		}
	}
	if out, code = runCLI(t, srv, "logs", "--since", "1h", "-f", "web"); code == 0 || !strings.Contains(out, "running container") {
		t.Errorf("follow a search: %d %s", code, out)
	}

	out, code = runCLI(t, srv, "drains", "add", "--header", "Authorization: Bearer k", "--http", "https://logs.example.com")
	if code != 0 || added["http"] != true || added["headers"].(map[string]any)["Authorization"] != "Bearer k" {
		t.Fatalf("add: %d %v %s", code, added, out)
	}
	out, code = runCLI(t, srv, "drains", "test", "drain_1")
	if code == 0 || !strings.Contains(out, "a: delivered") || !strings.Contains(out, "b: 401 Unauthorized") {
		t.Fatalf("test: %d %s", code, out)
	}
}
