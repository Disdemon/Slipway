package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestObserveCommands(t *testing.T) {
	pollInterval = time.Millisecond
	followPolls = 2
	defer func() { pollInterval, followPolls = time.Second, 0 }()
	var mu sync.Mutex
	var sinces []string
	var ruleBody, chanBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		q := r.URL.Query()
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/projects/shop/services/web/logs":
			if q.Get("q") != "" && q.Get("q") != "timeout" {
				t.Errorf("q = %q", q.Get("q"))
			}
			mu.Lock()
			sinces = append(sinces, q.Get("since"))
			n := len(sinces)
			mu.Unlock()
			switch n {
			case 1:
				_, _ = io.WriteString(w, `{"logs":"2026-12-11T10:00:00.1Z first\n","container_state":"running"}`)
			case 2:
				_, _ = io.WriteString(w, `{"logs":"2026-12-11T10:00:05.2Z second\n","container_state":"running"}`)
			default:
				_, _ = io.WriteString(w, `{"logs":"","container_state":"running"}`)
			}
		case "GET /api/v1/projects/shop/services/web/metrics":
			if q.Get("range") != "6h" {
				t.Errorf("range = %q", q.Get("range"))
			}
			_, _ = io.WriteString(w, `{"range":"6h","points":[{"at":"2026-12-11T10:00:00Z","cpu":10,"memory_used":1048576,"memory_total":4194304},{"at":"2026-12-11T10:01:00Z","cpu":30,"memory_used":2097152,"memory_total":4194304,"restarts":2}]}`)
		case "GET /api/v1/nodes/n1/metrics":
			_, _ = io.WriteString(w, `{"range":"1h","points":[]}`)
		case "GET /api/v1/alerts":
			_, _ = io.WriteString(w, `{"alerts":[{"rule":"service_down","subject":"shop/web","message":"shop/web is not running.","firing":true,"started_at":"2026-12-11T10:00:00Z"}]}`)
		case "GET /api/v1/alert-rules":
			_, _ = io.WriteString(w, `{"rules":[{"id":"disk_full","description":"A server's disk is more than 90% full.","enabled":false}]}`)
		case "PUT /api/v1/alert-rules/disk_full":
			_ = json.NewDecoder(r.Body).Decode(&ruleBody)
			_, _ = io.WriteString(w, `{"id":"disk_full","enabled":true}`)
		case "POST /api/v1/alert-channels":
			_ = json.NewDecoder(r.Body).Decode(&chanBody)
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"id":"ch_1","kind":"webhook","secret":"whsec_abc"}`)
		case "GET /api/v1/alert-channels":
			_, _ = io.WriteString(w, `{"channels":[{"id":"ch_1","kind":"discord","name":"dev","url":"https://discord.com/…"}]}`)
		case "POST /api/v1/alert-channels/ch_1/test":
			_, _ = io.WriteString(w, `{"sent":true}`)
		case "DELETE /api/v1/alert-channels/ch_1":
			w.WriteHeader(http.StatusNoContent)
		default:
			http.Error(w, `{"error":"unexpected `+r.Method+" "+r.URL.Path+`"}`, http.StatusBadRequest)
		}
	}))
	defer srv.Close()

	out, code := runCLI(t, srv, "logs", "--project", "shop", "-f", "--grep", "timeout", "web")
	if code != 0 || !strings.Contains(out, "first") || !strings.Contains(out, "second") {
		t.Fatalf("logs -f: %d\n%s", code, out)
	}
	if len(sinces) != 3 || sinces[0] != "" || sinces[1] != "2026-12-11T10:00:00.1Z" || sinces[2] != "2026-12-11T10:00:05.2Z" {
		t.Fatalf("since = %q", sinces)
	}

	out, code = runCLI(t, srv, "metrics", "--project", "shop", "--range", "6h", "web")
	if code != 0 || !strings.Contains(out, "30.0%") || !strings.Contains(out, "2.0 MiB of 4.0 MiB") || !strings.Contains(out, "Restarts  2") {
		t.Fatalf("metrics: %d\n%s", code, out)
	}
	if out, code = runCLI(t, srv, "metrics", "--node", "n1"); code != 0 || !strings.Contains(out, "No metrics for server n1") {
		t.Fatalf("node metrics: %d\n%s", code, out)
	}
	if out, code = runCLI(t, srv, "metrics"); code == 0 || !strings.Contains(out, "usage") {
		t.Fatalf("metrics without a name: %d\n%s", code, out)
	}

	if out, code = runCLI(t, srv, "alerts"); code != 0 || !strings.Contains(out, "FIRING") || !strings.Contains(out, "shop/web is not running.") {
		t.Fatalf("alerts: %d\n%s", code, out)
	}
	if out, code = runCLI(t, srv, "alerts", "rules"); code != 0 || !strings.Contains(out, "disk_full  off") {
		t.Fatalf("rules: %d\n%s", code, out)
	}
	if _, code = runCLI(t, srv, "alerts", "rule", "disk_full", "on"); code != 0 || ruleBody["enabled"] != true {
		t.Fatalf("rule on: %d %v", code, ruleBody)
	}
	out, code = runCLI(t, srv, "alerts", "channel", "add", "--webhook", "https://ops.example.com/x", "--name", "ops")
	if code != 0 || chanBody["kind"] != "webhook" || chanBody["name"] != "ops" || !strings.Contains(out, "whsec_abc") {
		t.Fatalf("channel add: %d %v\n%s", code, chanBody, out)
	}
	if out, code = runCLI(t, srv, "alerts", "channel", "add", "--discord", "a", "--webhook", "b"); code == 0 || !strings.Contains(out, "usage") {
		t.Fatalf("two kinds: %d\n%s", code, out)
	}
	if out, code = runCLI(t, srv, "alerts", "channels"); code != 0 || !strings.Contains(out, "https://discord.com/…") || !strings.Contains(out, "never") {
		t.Fatalf("channels: %d\n%s", code, out)
	}
	if out, code = runCLI(t, srv, "alerts", "channel", "test", "ch_1"); code != 0 || !strings.Contains(out, "delivered") {
		t.Fatalf("test: %d\n%s", code, out)
	}
	if _, code = runCLI(t, srv, "alerts", "channel", "rm", "ch_1"); code != 0 {
		t.Fatalf("rm: %d", code)
	}
}

func TestSparkline(t *testing.T) {
	if got := sparkline([]float64{0, 1, 2, 4}, 40); got != "▁▃▅█" {
		t.Fatalf("sparkline = %q", got)
	}
	if got := sparkline([]float64{0, 0}, 40); got != "▁▁" {
		t.Fatalf("flat = %q", got)
	}
	if got := []rune(sparkline(make([]float64, 100), 40)); len(got) != 40 {
		t.Fatalf("width = %d", len(got))
	}
}

func TestAlertsSlackEmailAndSMTP(t *testing.T) {
	var mu sync.Mutex
	bodies := map[string]map[string]any{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		key := r.Method + " " + r.URL.Path
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		bodies[key] = body
		mu.Unlock()
		switch key {
		case "POST /api/v1/alert-channels":
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"id":"ch_2","kind":"email"}`)
		case "GET /api/v1/alert-channels":
			_, _ = io.WriteString(w, `{"channels":[{"id":"ch_1","kind":"slack","name":"ops","url":"https://hooks.slack.com/…","rules":null},`+
				`{"id":"ch_2","kind":"email","name":"on-call","url":"","recipients":["a@example.com","b@example.com"],"rules":["service_down","backup_failed"]}]}`)
		case "PUT /api/v1/alert-channels/ch_2/rules":
			_, _ = io.WriteString(w, `{}`)
		case "GET /api/v1/smtp":
			_, _ = io.WriteString(w, `{"configured":true,"host":"smtp.example.com","port":587,"security":"starttls","username":"apikey","from":"a@example.com","password_set":true}`)
		case "PUT /api/v1/smtp", "POST /api/v1/smtp/test":
			_, _ = io.WriteString(w, `{}`)
		case "DELETE /api/v1/smtp":
			w.WriteHeader(http.StatusNoContent)
		default:
			http.Error(w, `{"error":"unexpected `+key+`"}`, http.StatusBadRequest)
		}
	}))
	defer srv.Close()
	got := func(key string) map[string]any {
		mu.Lock()
		defer mu.Unlock()
		return bodies[key]
	}

	if out, code := runCLI(t, srv, "alerts", "channel", "add", "--email", "a@example.com, b@example.com", "--rules", "service_down,backup_failed", "--name", "on-call"); code != 0 {
		t.Fatalf("add email: %d %s", code, out)
	}
	b := got("POST /api/v1/alert-channels")
	if b["kind"] != "email" || len(b["recipients"].([]any)) != 2 || len(b["rules"].([]any)) != 2 || b["url"] != nil {
		t.Fatalf("email channel body %v", b)
	}
	if out, code := runCLI(t, srv, "alerts", "channel", "add", "--slack", "https://hooks.slack.com/services/T/B/x"); code != 0 {
		t.Fatalf("add slack: %d %s", code, out)
	}
	if b = got("POST /api/v1/alert-channels"); b["kind"] != "slack" || b["rules"] != nil {
		t.Fatalf("slack channel body %v", b)
	}
	if out, code := runCLI(t, srv, "alerts", "channel", "add", "--slack", "x", "--email", "y"); code == 0 || !strings.Contains(out, "usage") {
		t.Fatalf("two kinds: %d %s", code, out)
	}
	out, code := runCLI(t, srv, "alerts", "channels")
	if code != 0 || !strings.Contains(out, "a@example.com, b@example.com") || !strings.Contains(out, "service_down,backup_failed") ||
		!strings.Contains(out, "https://hooks.slack.com/…") || !strings.Contains(out, "RULES") {
		t.Fatalf("channels: %d\n%s", code, out)
	}
	if out, code := runCLI(t, srv, "alerts", "channel", "rules", "ch_2", "all"); code != 0 || !strings.Contains(out, "every rule") {
		t.Fatalf("rules all: %d %s", code, out)
	}
	if b := got("PUT /api/v1/alert-channels/ch_2/rules"); b["rules"] != nil {
		t.Fatalf("rules all body %v", b)
	}
	if _, code := runCLI(t, srv, "alerts", "channel", "rules", "ch_2", "deploy_failed"); code != 0 || len(got("PUT /api/v1/alert-channels/ch_2/rules")["rules"].([]any)) != 1 {
		t.Fatal("rules deploy_failed")
	}

	// SMTP: the password comes from standard input.
	stdin = strings.NewReader("s3cret\n")
	if out, code := runCLI(t, srv, "alerts", "smtp", "set", "--host", "smtp.example.com", "--user", "apikey", "--from", "a@example.com"); code != 0 {
		t.Fatalf("smtp set: %d %s", code, out)
	}
	if b := got("PUT /api/v1/smtp"); b["password"] != "s3cret" || b["security"] != "starttls" || b["username"] != "apikey" {
		t.Fatalf("smtp body %v", b)
	}
	stdin = strings.NewReader("")
	if out, code := runCLI(t, srv, "alerts", "smtp", "set", "--host", "smtp.example.com", "--user", "apikey", "--from", "a@example.com"); code == 0 ||
		!strings.Contains(out, "standard input") {
		t.Fatalf("smtp set without password: %d %s", code, out)
	}
	if _, code := runCLI(t, srv, "alerts", "smtp", "set", "--host", "smtp.example.com", "--user", "apikey", "--keep-password", "--from", "a@example.com"); code != 0 ||
		got("PUT /api/v1/smtp")["password"] != nil {
		t.Fatal("keep password")
	}
	if out, code := runCLI(t, srv, "alerts", "smtp"); code != 0 || !strings.Contains(out, "smtp.example.com:587 (starttls)") || !strings.Contains(out, "apikey (password set)") {
		t.Fatalf("smtp: %d %s", code, out)
	}
	if out, code := runCLI(t, srv, "alerts", "smtp", "test", "me@example.com"); code != 0 || got("POST /api/v1/smtp/test")["to"] != "me@example.com" {
		t.Fatalf("smtp test: %d %s", code, out)
	}
	if _, code := runCLI(t, srv, "alerts", "smtp", "rm"); code != 0 {
		t.Fatal("smtp rm")
	}
}
