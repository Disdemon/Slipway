package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAlertRuleCommands(t *testing.T) {
	var last string
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		last, body = r.Method+" "+r.URL.Path, nil
		_ = json.NewDecoder(r.Body).Decode(&body)
		switch {
		case r.URL.Path == "/api/v1/alert-channels":
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"id":"ch_1","kind":"telegram"}`)
		case r.Method == http.MethodGet:
			_, _ = io.WriteString(w, `{"rules":[
				{"id":"memory_high","description":"Memory.","enabled":true,"threshold":80,"unit":"percent","threshold_from":"project","for_seconds":90,"for_from":"global"},
				{"id":"cert_expiring","description":"Certificate.","enabled":false,"enabled_from":"project","threshold":14,"unit":"days","threshold_from":"default"},
				{"id":"deploy_failed","description":"Deploy.","enabled":true}]}`)
		default:
			_, _ = io.WriteString(w, `{"id":"memory_high","enabled":true,"threshold":80,"unit":"percent","threshold_from":"project","for_seconds":0,"for_from":"default"}`)
		}
	}))
	defer srv.Close()

	out, code := runCLI(t, srv, "alerts", "rules", "--project", "shop")
	if code != 0 || last != "GET /api/v1/projects/shop/alert-rules" {
		t.Fatalf("rules: %d %s\n%s", code, last, out)
	}
	fields := strings.Join(strings.Fields(out), " ")
	for _, want := range []string{"memory_high on 80% (project) 1m30s (global) Memory.",
		"cert_expiring off (project) 14 days - Certificate.", "deploy_failed on - - Deploy."} {
		if !strings.Contains(fields, want) {
			t.Errorf("rules: no %q in\n%s", want, out)
		}
	}

	out, code = runCLI(t, srv, "alerts", "rule", "memory_high", "--threshold", "80", "--for", "5m", "--project", "shop")
	if code != 0 || last != "PUT /api/v1/projects/shop/alert-rules/memory_high" || body["threshold"] != 80.0 || body["for_seconds"] != 300.0 {
		t.Fatalf("tune: %d %s %v\n%s", code, last, body, out)
	}
	if _, sent := body["enabled"]; sent {
		t.Errorf("tuning switched the rule: %v", body)
	}
	if !strings.Contains(out, "for project shop is on: threshold 80% (project), for 0.") {
		t.Errorf("tune output: %s", out)
	}
	if _, code = runCLI(t, srv, "alerts", "rule", "memory_high", "off", "--threshold", "default"); code != 0 ||
		last != "PUT /api/v1/alert-rules/memory_high" || body["enabled"] != false {
		t.Fatalf("off: %d %s %v", code, last, body)
	}
	if v, sent := body["threshold"]; !sent || v != nil {
		t.Errorf("--threshold default sends null: %v", body)
	}
	if _, code = runCLI(t, srv, "alerts", "rule", "memory_high", "reset", "--project", "shop"); code != 0 ||
		last != "DELETE /api/v1/projects/shop/alert-rules/memory_high" {
		t.Fatalf("reset: %d %s", code, last)
	}
	for _, bad := range [][]string{
		{"memory_high"}, {"memory_high", "maybe"}, {"memory_high", "--threshold", "lots"},
		{"memory_high", "--for", "soon"}, {"memory_high", "reset", "--for", "1m"},
	} {
		if out, code := runCLI(t, srv, append([]string{"alerts", "rule"}, bad...)...); code == 0 {
			t.Errorf("%v was accepted: %s", bad, out)
		}
	}

	// The bot's token comes from standard input, not a flag.
	old := stdin
	defer func() { stdin = old }()
	stdin = strings.NewReader("123456:token\n")
	out, code = runCLI(t, srv, "alerts", "channel", "add", "--telegram", "-1001234567890")
	if code != 0 || body["kind"] != "telegram" || body["chat_id"] != "-1001234567890" || body["bot_token"] != "123456:token" {
		t.Fatalf("telegram: %d %v\n%s", code, body, out)
	}
	stdin = strings.NewReader("")
	if out, code = runCLI(t, srv, "alerts", "channel", "add", "--telegram", "-1001234567890"); code == 0 || !strings.Contains(out, "standard input") {
		t.Fatalf("telegram without a token: %d\n%s", code, out)
	}
	for _, c := range []struct {
		args []string
		in   string
		want map[string]any
	}{
		{[]string{"--teams", "https://x.example/w"}, "", map[string]any{"kind": "teams", "url": "https://x.example/w"}},
		{[]string{"--ntfy", "https://ntfy.sh/a"}, "", map[string]any{"kind": "ntfy", "url": "https://ntfy.sh/a", "token": nil}},
		{[]string{"--ntfy", "https://ntfy.sh/a", "--with-token"}, "tk_1\n", map[string]any{"kind": "ntfy", "token": "tk_1"}},
		{[]string{"--pushover", "user"}, "app", map[string]any{"kind": "pushover", "user_key": "user", "token": "app"}},
		{[]string{"--pagerduty", "eu"}, "key", map[string]any{"kind": "pagerduty", "url": "https://events.eu.pagerduty.com", "token": "key"}},
	} {
		stdin = strings.NewReader(c.in)
		out, code := runCLI(t, srv, append([]string{"alerts", "channel", "add"}, c.args...)...)
		for k, v := range c.want {
			if code != 0 || body[k] != v {
				t.Errorf("%v: %d %v\n%s", c.args, code, body, out)
			}
		}
	}
	for _, bad := range [][]string{{"--gotify", "https://x.example"}, {"--pagerduty", "mars"}, {"--teams", "https://x.example", "--with-token"}} {
		stdin = strings.NewReader("")
		if out, code := runCLI(t, srv, append([]string{"alerts", "channel", "add"}, bad...)...); code == 0 {
			t.Errorf("%v was accepted: %s", bad, out)
		}
	}
}
