package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

const testPlan = `{"id":3,"project":"shop","environment":"","service":"web","diagnosis_number":2,"alert_id":9,
	"summary":"Roll back to deploy #6.","status":"%s","requested_by":"alert #9","decided_by":"%s","auto":false,
	"steps":[{"tool":"rollback_service","service":"web","deploy":6,"why":"Deploy #7 broke it.","description":"Roll web back to deploy #6",
	"decision":"approve","reason":"Production needs a person's approval.","status":"%s","undo":%s}],
	"verification":"%s"}`

func TestAIActionCommands(t *testing.T) {
	var paths []string
	var policy map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		paths = append(paths, r.Method+" "+r.URL.RequestURI())
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/ai/plans":
			_, _ = io.WriteString(w, `{"plans":[`+fill(testPlan, "proposed", "", "", "null", "")+`]}`)
		case "GET /api/v1/projects/shop/ai/plans":
			_, _ = io.WriteString(w, `{"plans":[]}`)
		case "GET /api/v1/projects/shop/ai/plans/3":
			_, _ = io.WriteString(w, fill(testPlan, "succeeded", "ops@example.test", "done", `{"tool":"rollback_service","service":"web","deploy":7}`, `web deploy #8 succeeded: its health check passed.`))
		case "POST /api/v1/projects/shop/ai/plans/3/approve":
			_, _ = io.WriteString(w, fill(testPlan, "running", "ops@example.test", "", "null", ""))
		case "POST /api/v1/projects/shop/ai/plans/3/deny":
			_, _ = io.WriteString(w, fill(testPlan, "denied", "ops@example.test", "", "null", ""))
		case "POST /api/v1/projects/shop/ai/plans/3/undo":
			_, _ = io.WriteString(w, fill(testPlan, "undoing", "ops@example.test", "done", "null", ""))
		case "GET /api/v1/ai/policies":
			_, _ = io.WriteString(w, `{"policies":[{"id":1,"environment":"production","tools":["restart_service"],"mode":"auto","days":[1,2,3,4,5],"start":"09:00","end":"18:00","time_zone":"Europe/Berlin"}]}`)
		case "POST /api/v1/ai/policies":
			_ = json.NewDecoder(r.Body).Decode(&policy)
			_, _ = io.WriteString(w, `{"id":2,"project":"shop","mode":"off","tools":["set_env_var"]}`)
		case "DELETE /api/v1/ai/policies/2":
			w.WriteHeader(http.StatusNoContent)
		default:
			http.Error(w, `{"error":"unexpected `+r.Method+" "+r.URL.Path+`"}`, http.StatusBadRequest)
		}
	}))
	defer srv.Close()

	out, code := runCLI(t, srv, "ai", "plans")
	if code != 0 || !strings.Contains(out, "shop/production/web") || !strings.Contains(paths[len(paths)-1], "status=proposed%2Cblocked") {
		t.Fatalf("plans: %d %s %v", code, out, paths)
	}
	if out, code = runCLI(t, srv, "ai", "plans", "--project", "shop", "--all"); code != 0 || !strings.Contains(out, "no plans") {
		t.Fatalf("no plans: %d %s", code, out)
	}
	out, code = runCLI(t, srv, "ai", "show", "--project", "shop", "#3")
	for _, want := range []string{"Plan #3 for shop/production/web: succeeded", "alert #9", "Approved by ops@example.test", "1. Roll web back to deploy #6 [done]",
		"Why: Deploy #7 broke it.", "deploy #8 succeeded", "slip ai undo --project shop 3"} {
		if code != 0 || !strings.Contains(out, want) {
			t.Fatalf("show lacks %q: %d %s", want, code, out)
		}
	}
	for verb, want := range map[string]string{"approve": "taking its 1 steps", "deny": "denied", "undo": "Undoing plan #3"} {
		if out, code = runCLI(t, srv, "ai", verb, "--project", "shop", "3"); code != 0 || !strings.Contains(out, want) {
			t.Fatalf("%s: %d %s", verb, code, out)
		}
	}
	if out, code = runCLI(t, srv, "ai", "approve", "--project", "shop", "x"); code == 0 || !strings.Contains(out, "not a plan number") {
		t.Fatalf("bad id: %d %s", code, out)
	}
	if out, code = runCLI(t, srv, "ai", "policies"); code != 0 || !strings.Contains(out, "mon,tue,wed,thu,fri 09:00–18:00 Europe/Berlin") {
		t.Fatalf("policies: %d %s", code, out)
	}
	out, code = runCLI(t, srv, "ai", "policies", "add", "--project", "shop", "--tools", "set_env_var", "--mode", "off", "--days", "sat-sun")
	if code != 0 || !strings.Contains(out, "Policy #2 added: off for set_env_var in every environment of shop") ||
		policy["mode"] != "off" || len(policy["days"].([]any)) != 2 {
		t.Fatalf("add: %d %s %v", code, out, policy)
	}
	if out, code = runCLI(t, srv, "ai", "policies", "add", "--tools", "x"); code == 0 || !strings.Contains(out, "usage") {
		t.Fatalf("add without mode: %d %s", code, out)
	}
	if out, code = runCLI(t, srv, "ai", "policies", "rm", "2"); code != 0 || !strings.Contains(out, "removed") {
		t.Fatalf("rm: %d %s", code, out)
	}
}

func TestAIFix(t *testing.T) {
	defer func(d time.Duration) { pollInterval = d }(pollInterval)
	pollInterval = time.Millisecond
	const plan = `{"id":4,"project":"shop","environment":"production","service":"worker","diagnosis_number":2,"code":true,"status":"%s","doing":"%s","summary":"Smaller batches.","steps":[%s]}`
	const step = `{"tool":"open_pull_request","description":"Open a pull request: Smaller batches","decision":"approve","reason":"Code always waits.","url":"%s",
		"change":{"repository":"https://github.com/acme/shop","branch":"main","title":"Smaller batches","body":"Why","files":[{"path":"a.js","diff":"--- a/a.js\n+++ b/a.js\n@@ -1 +1 @@\n-5000\n+50\u001b[2J\n"}]}}`
	asked := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		answer := ""
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/projects/shop/services/worker/diagnoses":
			answer = `[{"number":2,"status":"succeeded"},{"number":1,"status":"failed"}]`
		case "POST /api/v1/projects/shop/services/worker/diagnoses/2/fix":
			answer = fill(plan, "writing", "Fetching the code", "")
		case "POST /api/v1/projects/shop/ai/plans/4/approve":
			answer = fill(plan, "running", "", fill(step, ""))
		case "GET /api/v1/projects/shop/ai/plans/4":
			asked++
			answer = []string{"", fill(plan, "writing", "Reading a.js", ""), fill(plan, "proposed", "", fill(step, "")), fill(plan, "succeeded", "", fill(step, "https://github.com/acme/shop/pull/12"))}[asked]
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
		_, _ = io.WriteString(w, answer)
	}))
	defer srv.Close()
	out, code := runCLI(t, srv, "ai", "fix", "--project", "shop", "worker")
	for _, want := range []string{"diagnosis #2 (plan #4)", "Reading a.js", "acme/shop, into main", "-5000\n+50[2J\n", "has not run this code", "slip ai approve --project shop 4"} {
		if code != 0 || !strings.Contains(out, want) {
			t.Fatalf("fix lacks %q: %d %s", want, code, out)
		}
	}
	if out, code = runCLI(t, srv, "ai", "approve", "--project", "shop", "4"); code != 0 || !strings.Contains(out, "https://github.com/acme/shop/pull/12") {
		t.Fatalf("approve: %d %s", code, out)
	}
}

func fill(s string, v ...string) string {
	for _, x := range v {
		s = strings.Replace(s, "%s", x, 1)
	}
	return s
}

func TestParseDays(t *testing.T) {
	for in, want := range map[string][]int{"mon-fri": {1, 2, 3, 4, 5}, "sat,sun": {6, 0}, "fri-mon": {5, 6, 0, 1}, "0, 3": {0, 3}} {
		if got, err := parseDays(in); err != nil || !slices.Equal(got, want) {
			t.Errorf("%q = %v %v", in, got, err)
		}
	}
	if _, err := parseDays("someday"); err == nil {
		t.Error("parsed someday")
	}
}
