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

func TestShellJoin(t *testing.T) {
	for _, c := range []struct {
		in   []string
		want string
	}{
		{[]string{"php artisan schedule:run"}, "php artisan schedule:run"},
		{[]string{"./report", "--since=1d"}, "./report --since=1d"},
		{[]string{"sh", "-c", "echo hi && date"}, "sh -c 'echo hi && date'"},
		{[]string{"echo", "it's"}, `echo 'it'\''s'`},
		{[]string{"echo", ""}, "echo ''"},
	} {
		if got := shellJoin(c.in); got != c.want {
			t.Errorf("shellJoin(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestCronCommands(t *testing.T) {
	cronPollInterval = time.Millisecond
	var mu sync.Mutex
	var created, patched map[string]any
	polls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		job := `{"name":"report","schedule":"0 3 * * *","timezone":"Europe/Berlin","command":"./report","enabled":true,
			"next_runs":["2026-12-13T02:00:00Z","2026-12-14T02:00:00Z"]}`
		switch r.Method + " " + r.URL.RequestURI() {
		case "POST /api/v1/projects/shop/services/web/crons?environment=staging":
			_ = json.NewDecoder(r.Body).Decode(&created)
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, job)
		case "PATCH /api/v1/projects/default/services/web/crons/report":
			_ = json.NewDecoder(r.Body).Decode(&patched)
			_, _ = io.WriteString(w, strings.Replace(job, `"enabled":true`, `"enabled":false`, 1))
		case "GET /api/v1/projects/default/services/web/crons":
			_, _ = io.WriteString(w, `{"crons":[`+strings.Replace(job, `"enabled":true,`, `"enabled":true,"last_run":{"number":7,"status":"failed"},`, 1)+`]}`)
		case "POST /api/v1/projects/default/services/web/crons/report/run":
			w.WriteHeader(http.StatusAccepted)
			_, _ = io.WriteString(w, `{"number":8,"status":"queued"}`)
		case "GET /api/v1/projects/default/services/web/crons/report/runs/8":
			polls++
			if polls < 2 {
				_, _ = io.WriteString(w, `{"number":8,"status":"running"}`)
				return
			}
			_, _ = io.WriteString(w, `{"number":8,"status":"failed","exit_code":3,"output":"made 0 reports\n"}`)
		case "GET /api/v1/projects/default/services/web/crons/report/runs":
			_, _ = io.WriteString(w, `{"runs":[{"number":8,"status":"failed","trigger":"retry","attempt":2,"exit_code":3,
				"started_at":"2026-12-13T02:00:00Z","finished_at":"2026-12-13T02:01:05Z","created_at":"2026-12-13T02:00:00Z"}]}`)
		default:
			http.Error(w, `{"error":"unexpected `+r.Method+" "+r.URL.RequestURI()+`"}`, http.StatusBadRequest)
		}
	}))
	defer srv.Close()

	out, code := runCLI(t, srv, "cron", "add", "--project", "shop", "--environment", "staging", "--schedule", "0 3 * * *",
		"--timezone", "Europe/Berlin", "--timeout", "10m", "--retries", "2", "web", "report", "--", "sh", "-c", "./report | tee out")
	if code != 0 || created["command"] != "sh -c './report | tee out'" || created["timeout_seconds"] != float64(600) ||
		created["retries"] != float64(2) || created["name"] != "report" || !strings.Contains(out, "Next runs:") {
		t.Fatalf("add: %d %v\n%s", code, created, out)
	}
	if out, code := runCLI(t, srv, "cron", "add", "web", "report", "--", "x"); code == 0 || !strings.Contains(out, "--schedule") {
		t.Fatalf("add without a schedule: %d\n%s", code, out)
	}

	out, code = runCLI(t, srv, "cron", "set", "--disable", "--retries", "0", "web", "report")
	if code != 0 || patched["enabled"] != false || patched["retries"] != float64(0) || len(patched) != 2 || !strings.Contains(out, ", off.") {
		t.Fatalf("set: %d %v\n%s", code, patched, out)
	}
	if out, code := runCLI(t, srv, "cron", "set", "web", "report"); code == 0 || !strings.Contains(out, "nothing to change") {
		t.Fatalf("set nothing: %d\n%s", code, out)
	}

	out, code = runCLI(t, srv, "cron", "web")
	if code != 0 || !strings.Contains(out, "report") || !strings.Contains(out, "#7 failed") || !strings.Contains(out, "Europe/Berlin") {
		t.Fatalf("list: %d\n%s", code, out)
	}

	// --wait prints the output and exits with the command's code.
	out, code = runCLI(t, srv, "cron", "run", "--wait", "web", "report")
	if code != 3 || !strings.Contains(out, "made 0 reports") {
		t.Fatalf("run --wait: %d\n%s", code, out)
	}
	out, code = runCLI(t, srv, "cron", "runs", "web", "report")
	if code != 0 || !strings.Contains(out, "retry 1") || !strings.Contains(out, "1m5s") {
		t.Fatalf("runs: %d\n%s", code, out)
	}
	out, code = runCLI(t, srv, "cron", "logs", "web", "report")
	if code != 0 || !strings.Contains(out, "made 0 reports") || !strings.Contains(out, "Run #8") {
		t.Fatalf("logs: %d\n%s", code, out)
	}
	if _, code := runCLI(t, srv, "cron", "rm", "web", "report", "--", "x"); code == 0 {
		t.Fatal("rm with a command")
	}
}
