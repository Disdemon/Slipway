package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeSlipd serves a service whose deploys move through the given states,
// one per request for the deploy history.
type fakeSlipd struct {
	mu       sync.Mutex
	steps    [][]map[string]any
	put      map[string]any
	rollback string
	// preDeploy is the last body of PUT .../pre-deploy, preDeployLog what
	// GET .../deploys/2/pre-deploy answers.
	preDeploy    map[string]any
	preDeployLog string
	// deployOutput is what GET .../deploys/2/output answers.
	deployOutput string
}

func (f *fakeSlipd) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	switch {
	case r.Method == http.MethodPut && r.URL.Path == "/api/v1/projects/default/services/web":
		_ = json.NewDecoder(r.Body).Decode(&f.put)
		_, _ = io.WriteString(w, `{"project":"default","name":"web","node_id":"node-1","domains":[],
			"deploy":{"number":2,"status":"pending"}}`)
	case r.Method == http.MethodPut && r.URL.Path == "/api/v1/projects/default/services/web/pre-deploy":
		f.preDeploy = nil
		_ = json.NewDecoder(r.Body).Decode(&f.preDeploy)
		_, _ = io.WriteString(w, `{"project":"default","name":"web","node_id":"node-1",
			"deploy":{"number":2,"status":"pending"}}`)
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/projects/default/services/web/deploys/2/output":
		_, _ = io.WriteString(w, f.deployOutput)
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/projects/default/services/web/deploys/2/pre-deploy":
		_, _ = io.WriteString(w, f.preDeployLog)
	case r.Method == http.MethodPost && r.URL.Path == "/api/v1/projects/default/services/web/rollback":
		body, _ := io.ReadAll(r.Body)
		f.rollback = string(body)
		_, _ = io.WriteString(w, `{"project":"default","name":"web","node_id":"node-1",
			"deploy":{"number":3,"status":"pending","rollback_of":1}}`)
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/projects/default/services/web/deploys":
		step := f.steps[0]
		if len(f.steps) > 1 {
			f.steps = f.steps[1:]
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"deploys": step})
	default:
		http.Error(w, `{"error":"unexpected"}`, http.StatusBadRequest)
	}
}

func runCLI(t *testing.T, srv *httptest.Server, args ...string) (string, int) {
	t.Helper()
	pollInterval = time.Millisecond
	var out, errOut bytes.Buffer
	code := run(append([]string{"--server", srv.URL}, args...), &out, &errOut)
	return out.String() + errOut.String(), code
}

func d(number int, status string, extra map[string]any) map[string]any {
	m := map[string]any{"number": number, "status": status, "created_at": "2026-12-09T10:00:00Z",
		"spec": map[string]any{"name": "web", "image": "app:" + string(rune('0'+number))}}
	for k, v := range extra {
		m[k] = v
	}
	return m
}

func TestRunWaitsForASucceededDeploy(t *testing.T) {
	f := &fakeSlipd{steps: [][]map[string]any{
		{d(2, "pending", nil), d(1, "succeeded", nil)},
		{d(2, "succeeded", nil), d(1, "succeeded", nil)},
	}}
	srv := httptest.NewServer(f)
	defer srv.Close()
	out, code := runCLI(t, srv, "run", "--name", "web", "--image", "app:2", "--health-path", "/healthz", "--health-timeout", "30s")
	if code != 0 || !strings.Contains(out, "default/web deploy #2 succeeded.") {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	h, _ := f.put["health"].(map[string]any)
	if h["path"] != "/healthz" || h["timeout_seconds"] != float64(30) {
		t.Fatalf("health sent = %v", f.put["health"])
	}
}

func TestRunReportsFailureAndRollback(t *testing.T) {
	f := &fakeSlipd{steps: [][]map[string]any{{
		d(3, "pending", map[string]any{"rollback_of": 1, "automatic": true, "message": "deploy #2 failed"}),
		d(2, "failed", map[string]any{"message": "health check (GET /healthz on port 8080) did not pass within 1m0s"}),
		d(1, "succeeded", nil),
	}}}
	srv := httptest.NewServer(f)
	defer srv.Close()
	out, code := runCLI(t, srv, "run", "--name", "web", "--image", "app:2")
	if code != 1 || !strings.Contains(out, "deploy #2 failed: health check") || !strings.Contains(out, "Rolled back to deploy #1") {
		t.Fatalf("exit %d:\n%s", code, out)
	}
}

func TestRunDetach(t *testing.T) {
	f := &fakeSlipd{steps: [][]map[string]any{{d(2, "pending", nil)}}}
	srv := httptest.NewServer(f)
	defer srv.Close()
	out, code := runCLI(t, srv, "run", "--name", "web", "--image", "app:2", "--detach")
	if code != 0 || !strings.Contains(out, "Follow it with: slip deploys") || strings.Contains(out, "Waiting") {
		t.Fatalf("exit %d:\n%s", code, out)
	}
}

func TestRollbackAndHistory(t *testing.T) {
	f := &fakeSlipd{steps: [][]map[string]any{{
		d(3, "succeeded", map[string]any{"rollback_of": 1, "finished_at": "2026-12-09T10:00:04Z"}),
		d(2, "failed", map[string]any{"message": "the container exited with code 1"}),
		d(1, "succeeded", nil),
	}}}
	srv := httptest.NewServer(f)
	defer srv.Close()
	out, code := runCLI(t, srv, "rollback", "--to", "1", "web")
	if code != 0 || strings.TrimSpace(f.rollback) != `{"to":1}` || !strings.Contains(out, "Rolling back to deploy #1") || !strings.Contains(out, "#3 succeeded") {
		t.Fatalf("exit %d, body %q:\n%s", code, f.rollback, out)
	}
	out, code = runCLI(t, srv, "deploys", "web")
	for _, want := range []string{"DEPLOY", "#3  ", "rollback to #1", "4s", "the container exited with code 1"} {
		if code != 0 || !strings.Contains(out, want) {
			t.Fatalf("history lacks %q (exit %d):\n%s", want, code, out)
		}
	}
}

func TestHealthFlags(t *testing.T) {
	for _, args := range [][]string{
		{"--health-path", "healthz"},
		{"--health-timeout", "1500ms"},
	} {
		srv := httptest.NewServer(&fakeSlipd{})
		out, code := runCLI(t, srv, append([]string{"run", "--name", "web", "--image", "app:2"}, args...)...)
		srv.Close()
		if code != 1 {
			t.Errorf("%v accepted (exit %d): %s", args, code, out)
		}
	}
}

func TestRunSendsThePreDeployCommandAndShowsItsFailure(t *testing.T) {
	f := &fakeSlipd{steps: [][]map[string]any{{
		d(3, "pending", map[string]any{"rollback_of": 1, "automatic": true}),
		d(2, "failed", map[string]any{"message": "pre-deploy command exited with code 1", "pre_deploy_status": "failed"}),
		d(1, "succeeded", nil),
	}}, preDeployLog: `{"deploy":2,"command":"npm run migrate","status":"failed","output":"relation users already exists\n"}`}
	srv := httptest.NewServer(f)
	defer srv.Close()
	out, code := runCLI(t, srv, "run", "--name", "web", "--image", "app:2", "--pre-deploy", "npm run migrate", "--pre-deploy-timeout", "20m")
	if code != 1 || !strings.Contains(out, "relation users already exists") || !strings.Contains(out, "Rolled back to deploy #1") {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	p, _ := f.put["pre_deploy"].(map[string]any)
	if p["command"] != "npm run migrate" || p["timeout_seconds"] != float64(1200) {
		t.Fatalf("sent %v", f.put["pre_deploy"])
	}
	out, code = runCLI(t, srv, "deploys", "--output", "2", "web")
	if code != 0 || !strings.Contains(out, "npm run migrate (failed)") || !strings.Contains(out, "relation users already exists") {
		t.Fatalf("exit %d:\n%s", code, out)
	}
}

// A CI job shows why the app did not start, and not only that it did not.
func TestAFailedDeployShowsWhatTheAppWrote(t *testing.T) {
	f := &fakeSlipd{steps: [][]map[string]any{{
		d(3, "pending", map[string]any{"rollback_of": 1, "automatic": true}),
		d(2, "failed", map[string]any{"message": "the container exited with code 1", "has_output": true}),
		d(1, "succeeded", nil),
	}}, deployOutput: `{"deploy":2,"output":"Error: no DATABASE_URL\n"}`}
	srv := httptest.NewServer(f)
	defer srv.Close()
	for _, args := range [][]string{{"run", "--name", "web", "--image", "app:2"}, {"deploys", "--output", "2", "web"}} {
		if out, _ := runCLI(t, srv, args...); !strings.Contains(out, "before it failed:\nError: no DATABASE_URL\n") {
			t.Errorf("%v:\n%s", args, out)
		}
	}
}

func TestPreDeployCommandSetsAndRemoves(t *testing.T) {
	f := &fakeSlipd{}
	srv := httptest.NewServer(f)
	defer srv.Close()
	out, code := runCLI(t, srv, "pre-deploy", "--detach", "--timeout", "90s", "web", "npm", "run", "migrate")
	if code != 0 || f.preDeploy["command"] != "npm run migrate" || f.preDeploy["timeout_seconds"] != float64(90) {
		t.Fatalf("exit %d, sent %v:\n%s", code, f.preDeploy, out)
	}
	if out, code = runCLI(t, srv, "pre-deploy", "--detach", "--remove", "web"); code != 0 || f.preDeploy["command"] != "" {
		t.Fatalf("exit %d, sent %v:\n%s", code, f.preDeploy, out)
	}
	for _, args := range [][]string{
		{"web", "--timeout", "1s"},
		{"--timeout", "2h", "web", "x"},
		{"--remove", "web", "x"},
		{},
	} {
		f.preDeploy = nil
		out, code := runCLI(t, srv, append([]string{"pre-deploy"}, args...)...)
		if code == 0 || f.preDeploy != nil {
			t.Errorf("%v accepted (exit %d): %s", args, code, out)
		}
	}
}
