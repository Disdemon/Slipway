package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestDiagnoseCommands(t *testing.T) {
	pollInterval = time.Millisecond
	defer func() { pollInterval = time.Second }()
	var posted map[string]any
	var polls atomic.Int32
	var aiPut map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "POST /api/v1/projects/shop/services/web/diagnoses":
			posted = map[string]any{}
			_ = json.NewDecoder(r.Body).Decode(&posted)
			_, _ = io.WriteString(w, `{"number":4,"subject":"deploy","subject_number":7,"status":"running"}`)
		case "GET /api/v1/projects/shop/services/web/diagnoses/4":
			if polls.Add(1) < 3 {
				_, _ = io.WriteString(w, `{"number":4,"status":"running"}`)
				return
			}
			_, _ = io.WriteString(w, `{"number":4,"status":"succeeded","result":"**Summary**: the port is wrong.\n","model":"claude-opus-5-5","input_tokens":900,"output_tokens":80,"prompt":"Why did deploy #7 fail?"}`)
		case "GET /api/v1/projects/shop/services/web/diagnoses/5":
			_, _ = io.WriteString(w, `{"number":5,"status":"failed","message":"Anthropic refused the API key"}`)
		case "GET /api/v1/projects/shop/services/web/logs":
			if r.URL.Query().Get("lines") != "50" {
				t.Errorf("lines = %q", r.URL.RawQuery)
			}
			_, _ = io.WriteString(w, `{"logs":"listening on :8080\n","container_state":"running","failed_deploy":7,"failed_logs":"panic: no port\n"}`)
		case "PUT /api/v1/ai":
			_ = json.NewDecoder(r.Body).Decode(&aiPut)
			_, _ = io.WriteString(w, `{"configured":true,"provider":"anthropic","model":"claude-opus-5-5","api_key_set":true}`)
		case "GET /api/v1/ai":
			_, _ = io.WriteString(w, `{"configured":false}`)
		default:
			http.Error(w, `{"error":"unexpected `+r.Method+" "+r.URL.Path+`"}`, http.StatusBadRequest)
		}
	}))
	defer srv.Close()

	out, code := runCLI(t, srv, "diagnose", "--project", "shop", "web")
	if code != 0 || len(posted) != 0 || !strings.Contains(out, "Diagnosing deploy #7 of shop/web") ||
		!strings.Contains(out, "**Summary**: the port is wrong.") || !strings.Contains(out, "it changed nothing") || polls.Load() != 3 {
		t.Fatalf("diagnose: %d %v %d\n%s", code, posted, polls.Load(), out)
	}
	if _, code = runCLI(t, srv, "diagnose", "--project", "shop", "--build", "3", "web"); code != 0 || posted["subject"] != "build" || posted["number"] != float64(3) {
		t.Fatalf("diagnose --build: %d %v", code, posted)
	}
	if out, code = runCLI(t, srv, "diagnose", "--project", "shop", "--deploy", "2", "--now", "web"); code == 0 || !strings.Contains(out, "one of") {
		t.Fatalf("two subjects: %d\n%s", code, out)
	}
	if out, code = runCLI(t, srv, "diagnose", "--project", "shop", "--show", "4", "--prompt", "web"); code != 0 || !strings.Contains(out, "Why did deploy #7 fail?") {
		t.Fatalf("show --prompt: %d\n%s", code, out)
	}
	if out, code = runCLI(t, srv, "diagnose", "--project", "shop", "--show", "5", "web"); code == 0 || !strings.Contains(out, "refused the API key") {
		t.Fatalf("show failed: %d\n%s", code, out)
	}

	out, code = runCLI(t, srv, "logs", "--project", "shop", "--lines", "50", "web")
	if code != 0 || !strings.Contains(out, "listening on :8080") || !strings.Contains(out, "slip logs --failed --project shop web") {
		t.Fatalf("logs: %d\n%s", code, out)
	}
	if out, code = runCLI(t, srv, "logs", "--project", "shop", "--lines", "50", "--failed", "web"); code != 0 || !strings.Contains(out, "panic: no port") {
		t.Fatalf("logs --failed: %d\n%s", code, out)
	}

	if out, code = runCLI(t, srv, "ai"); code != 0 || !strings.Contains(out, "No AI provider is set") {
		t.Fatalf("ai: %d\n%s", code, out)
	}
	stdin = strings.NewReader("sk-ant-KEY\n")
	defer func() { stdin = os.Stdin }()
	if out, code = runCLI(t, srv, "ai", "set"); code != 0 || aiPut["api_key"] != "sk-ant-KEY" || !strings.Contains(out, "claude-opus-5-5") {
		t.Fatalf("ai set: %d %v\n%s", code, aiPut, out)
	}
}
