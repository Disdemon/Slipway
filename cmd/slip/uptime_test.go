package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestUptimeCommands(t *testing.T) {
	var mu sync.Mutex
	var created, patched map[string]any
	var deleted string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		check := `{"id":4,"project":"default","name":"shop.example.com","kind":"http","target":"https://shop.example.com/","auto":true,
			"domain":"shop.example.com","service":"web","environment":"production","interval_seconds":60,"timeout_seconds":10,"enabled":true,
			"status":"down","last_error":"Failed from 2 of 2 places: connection refused","uptime":{"1d":0.98,"7d":0.995,"30d":-1,"90d":-1},
			"locations":[{"name":"server host-n2","at":"2026-12-12T10:00:00Z","ok":false,"failing":true,"latency_ms":3,"error":"connection refused"}]}`
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/uptime/checks":
			_, _ = io.WriteString(w, `{"checks":[`+check+`,{"id":5,"project":"shop","name":"db","kind":"tcp","target":"db.example.org:5432","enabled":false,"status":"unknown","uptime":{}}]}`)
		case "GET /api/v1/projects/default/uptime/checks/4":
			_, _ = io.WriteString(w, check)
		case "POST /api/v1/projects/default/uptime/checks":
			_ = json.NewDecoder(r.Body).Decode(&created)
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"id":6,"target":"x","interval_seconds":60}`)
		case "PATCH /api/v1/projects/default/uptime/checks/4":
			_ = json.NewDecoder(r.Body).Decode(&patched)
			_, _ = io.WriteString(w, `{"id":4,"target":"https://shop.example.com/healthz","interval_seconds":60,"enabled":true}`)
		case "DELETE /api/v1/projects/default/uptime/checks/6":
			deleted = "6"
			w.WriteHeader(http.StatusNoContent)
		case "POST /api/v1/uptime/probes":
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"id":"probe_1","name":"fra-1","token":"slpp_secret"}`)
		case "GET /api/v1/status-pages":
			_, _ = io.WriteString(w, `{"pages":[{"id":1,"slug":"acme","title":"Acme","domain":"status.acme.test","groups":[{"components":[{},{}]}]}]}`)
		case "GET /api/v1/incidents":
			_, _ = io.WriteString(w, `{"incidents":[{"id":3,"check_id":4,"title":"shop.example.com is down","status":"investigating","impact":"major","auto":true,"started_at":"2026-12-12T10:00:00Z"}]}`)
		case "POST /api/v1/status-pages/1/incidents":
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"id":7,"title":"Slow","status":"identified"}`)
		default:
			http.Error(w, `{"error":"unexpected `+r.Method+" "+r.URL.Path+`"}`, http.StatusNotFound)
		}
	}))
	defer srv.Close()

	out, code := runCLI(t, srv, "uptime")
	if code != 0 || !strings.Contains(out, "98.00%") || !strings.Contains(out, "off") || !strings.Contains(out, "db.example.org:5432") {
		t.Fatalf("ls: %d %s", code, out)
	}
	if out, _ := runCLI(t, srv, "uptime", "--project", "shop"); strings.Contains(out, "shop.example.com") {
		t.Fatalf("ls --project: %s", out)
	}
	out, code = runCLI(t, srv, "uptime", "show", "4")
	if code != 0 || !strings.Contains(out, "connection refused") || !strings.Contains(out, "server host-n2") || !strings.Contains(out, "web") {
		t.Fatalf("show: %d %s", code, out)
	}
	out, code = runCLI(t, srv, "uptime", "add", "--keyword", "Welcome", "--interval", "120", "https://docs.example.org/")
	if code != 0 || created["kind"] != "keyword" || created["keyword"] != "Welcome" || created["interval_seconds"] != float64(120) {
		t.Fatalf("add: %d %s %v", code, out, created)
	}
	if _, code := runCLI(t, srv, "uptime", "add", "db.example.org:5432"); code != 0 || created["kind"] != "tcp" {
		t.Fatalf("add tcp: %v", created)
	}
	if out, code := runCLI(t, srv, "uptime", "add", "--keyword", "x", "db.example.org:5432"); code == 0 || !strings.Contains(out, "for URLs") {
		t.Fatalf("keyword on tcp: %d %s", code, out)
	}
	out, code = runCLI(t, srv, "uptime", "set", "--path", "healthz", "--disable", "4")
	if code != 0 || patched["target"] != "https://shop.example.com/healthz" || patched["enabled"] != false {
		t.Fatalf("set: %d %s %v", code, out, patched)
	}
	if _, code := runCLI(t, srv, "uptime", "set", "4"); code == 0 {
		t.Fatal("set with nothing to change")
	}
	if _, code := runCLI(t, srv, "uptime", "rm", "6"); code != 0 || deleted != "6" {
		t.Fatalf("rm: %s", deleted)
	}
	out, code = runCLI(t, srv, "probes", "create", "fra-1")
	if code != 0 || !strings.Contains(out, "SLIP_PROBE_TOKEN=slpp_secret slip --server "+srv.URL+" probe") {
		t.Fatalf("probe create: %d %s", code, out)
	}
	out, code = runCLI(t, srv, "status-pages")
	if code != 0 || !strings.Contains(out, "https://status.acme.test") || !strings.Contains(out, "/status/acme") {
		t.Fatalf("status pages: %d %s", code, out)
	}
	if out, code := runCLI(t, srv, "incidents"); code != 0 || !strings.Contains(out, "from check #4") {
		t.Fatalf("incidents: %d %s", code, out)
	}
	if out, code := runCLI(t, srv, "incidents", "open", "--page", "1", "--title", "Slow", "--status", "identified", "--message", "Looking"); code != 0 ||
		!strings.Contains(out, "#7") {
		t.Fatalf("incident open: %d %s", code, out)
	}
	if _, code := runCLI(t, srv, "incidents", "open", "--title", "x"); code == 0 {
		t.Fatal("open without a page")
	}
}

func TestProbe(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/uptime/probe" || r.Header.Get("Authorization") != "Bearer slpp_good" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = io.WriteString(w, `{"checks":[]}`)
	}))
	defer srv.Close()
	c := &client{base: srv.URL, http: srv.Client()}

	t.Setenv("SLIP_PROBE_TOKEN", "")
	if _, code := runCLI(t, srv, "probe"); code == 0 {
		t.Fatal("ran without a token")
	}
	var errOut bytes.Buffer
	if err := runProbe(context.Background(), c, "slpp_wrong", &errOut); err == nil || !strings.Contains(err.Error(), "does not know this probe token") {
		t.Fatalf("wrong token: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if err := runProbe(ctx, c, "slpp_good", &errOut); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(errOut.String(), "probe running") {
		t.Fatalf("log: %s", errOut.String())
	}
}
