package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestScaleAndPs(t *testing.T) {
	var scaled map[string]any
	view := `{"project":"shop","name":"web","replicas":2,"domains":[{"host":"web.example.com"}],
		"replica_status":[{"ordinal":1,"node_id":"n1","status":{"state":"running"}},{"ordinal":2,"node_id":"n2","status":{"state":"starting"}}]}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.RequestURI() {
		case "PUT /api/v1/projects/shop/services/web/replicas":
			_ = json.NewDecoder(r.Body).Decode(&scaled)
			_, _ = io.WriteString(w, view)
		case "GET /api/v1/services":
			_, _ = io.WriteString(w, `{"services":[`+view+`]}`)
		default:
			http.Error(w, `{"error":"unexpected `+r.Method+" "+r.URL.RequestURI()+`"}`, http.StatusBadRequest)
		}
	}))
	defer srv.Close()

	out, code := runCLI(t, srv, "scale", "--project", "shop", "web", "2")
	if code != 0 || scaled["replicas"] != float64(2) || !strings.Contains(out, "replica 2 on n2") || !strings.Contains(out, "Point the DNS") {
		t.Fatalf("scale: %d %v\n%s", code, scaled, out)
	}
	if out, code := runCLI(t, srv, "scale", "web", "21"); code == 0 || !strings.Contains(out, "1 to 20") {
		t.Fatalf("scale 21: %d\n%s", code, out)
	}
	out, code = runCLI(t, srv, "ps")
	if code != 0 || !strings.Contains(out, "n1,n2") || !strings.Contains(out, "running 1/2") {
		t.Fatalf("ps: %d\n%s", code, out)
	}
}

func TestScaleAutomatically(t *testing.T) {
	var got map[string]any
	var method string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.RequestURI() != "/api/v1/projects/shop/services/web/autoscale?environment=staging" {
			http.Error(w, `{"error":"unexpected `+r.URL.RequestURI()+`"}`, http.StatusBadRequest)
			return
		}
		if method, got = r.Method, nil; r.Method == http.MethodPut {
			_ = json.NewDecoder(r.Body).Decode(&got)
		}
		_, _ = io.WriteString(w, `{"project":"shop","name":"web","replicas":3,"domains":[{"host":"web.example.com"}],
			"autoscale":{"min":2,"max":6,"cpu_percent":70},"replica_status":[{"ordinal":1,"node_id":"n1"},{"ordinal":2,"node_id":"n2"},{"ordinal":3,"node_id":"n3"}]}`)
	}))
	defer srv.Close()
	at := []string{"scale", "--project", "shop", "--environment", "staging"}

	out, code := runCLI(t, srv, append(at, "--min", "2", "--max", "6", "web")...)
	if code != 0 || got["min"] != 2.0 || got["max"] != 6.0 || got["cpu_percent"] != nil ||
		!strings.Contains(out, "2 to 6 replicas, aiming at 70% CPU each. Now 3.") || !strings.Contains(out, "at n1, n2:") {
		t.Fatalf("set: %d %v\n%s", code, got, out)
	}
	if out, code = runCLI(t, srv, append(at, "--off", "web")...); code != 0 || method != http.MethodDelete || !strings.Contains(out, "keeps 3") {
		t.Fatalf("off: %d %s\n%s", code, method, out)
	}
	for _, args := range [][]string{{"--min", "2", "web"}, {"--off", "--max", "3", "web"}, {"--max", "3"}, {"--off", "web", "3"}} {
		if out, code := runCLI(t, srv, append(at, args...)...); code == 0 {
			t.Errorf("%v: accepted\n%s", args, out)
		}
	}
}
