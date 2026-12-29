package ai

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRedact(t *testing.T) {
	r := NewRedactor([]string{"hunter2-very-secret", "abc", "  ", "hunter2-very-secret"})
	cases := []struct{ in, want string }{
		{"connecting with hunter2-very-secret now", "connecting with [secret] now"},
		{"abc stays: too short to match safely", "abc stays: too short to match safely"},
		{"dial postgresql://app:s3cretpw@db:5432/app failed", "dial postgresql://app:[redacted]@db:5432/app failed"},
		{"redis://default:pw123456@cache:6379", "redis://default:[redacted]@cache:6379"},
		{"key sk-ant-api03-AAAAAAAAAAAAAAAAAAAA used", "key [redacted] used"},
		{"token ghp_abcdefghijklmnopqrstuvwxyz0123", "token [redacted]"},
		{"AWS AKIAIOSFODNN7EXAMPLE here", "AWS [redacted] here"},
		{"Authorization: Bearer abcdefghijklmnop.qrs", "Authorization: Bearer [redacted]"},
		{`password=topsecret user=app`, `password=[redacted] user=app`},
		{`"DB_PASSWORD": "xyz789"`, `"DB_PASSWORD": "[redacted]"`},
		{"STRIPE_API_KEY: live_1234", "STRIPE_API_KEY: [redacted]"},
		{"listening on :8080", "listening on :8080"},
		{"-----BEGIN RSA PRIVATE KEY-----\nMIIE\n-----END RSA PRIVATE KEY-----", "[redacted private key]"},
	}
	for _, c := range cases {
		if got := r.Redact(c.in); got != c.want {
			t.Errorf("Redact(%q)\n got %q\nwant %q", c.in, got, c.want)
		}
	}
}

func TestDiff(t *testing.T) {
	type spec struct {
		Image string            `json:"image"`
		Env   map[string]string `json:"env,omitempty"`
		Ports []int             `json:"ports,omitempty"`
	}
	got := Diff(
		spec{Image: "web:1", Env: map[string]string{"A": "1", "GONE": "x"}, Ports: []int{80}},
		spec{Image: "web:2", Env: map[string]string{"A": "1", "NEW": "y"}, Ports: []int{80, 443}},
	)
	want := []string{
		`- env.GONE removed (was "x")`,
		`+ env.NEW added: "y"`,
		`~ image: "web:1" -> "web:2"`,
		`+ ports[1] added: 443`,
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("Diff:\n%s", strings.Join(got, "\n"))
	}
	if len(Diff(spec{Image: "a"}, spec{Image: "a"})) != 0 {
		t.Fatal("no change should be no lines")
	}
}

func TestPrompt(t *testing.T) {
	long := strings.Repeat("x", maxSectionChars) + "THE END"
	p := Prompt("Why did deploy #2 fail?", []Section{{Title: "Deploys", Body: "#2 failed\n"}, {Title: "Logs", Body: long}, {Title: "Build"}})
	for _, want := range []string{"Why did deploy #2 fail?\n", "## Deploys\n\n<<<\n#2 failed\n>>>", "[... earlier lines cut ...]", "THE END\n>>>", "## Build\n\n<<<\n(empty)\n>>>"} {
		if !strings.Contains(p, want) {
			t.Errorf("prompt lacks %q", want)
		}
	}
}

// fakeAnthropic answers the Messages and Models APIs.
func fakeAnthropic(t *testing.T, handle func(w http.ResponseWriter, body map[string]any)) *Anthropic {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Api-Key") != "sk-test" && r.Header.Get("Authorization") != "Bearer sk-test" {
			w.WriteHeader(http.StatusUnauthorized)
			io.WriteString(w, `{"type":"error","error":{"type":"authentication_error","message":"invalid x-api-key"}}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/models/claude-opus-5-6":
			io.WriteString(w, `{"type":"model","id":"claude-opus-5-6","display_name":"Claude Opus 5.6","created_at":"2026-12-01T00:00:00Z"}`)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/models/"):
			w.WriteHeader(http.StatusNotFound)
			io.WriteString(w, `{"type":"error","error":{"type":"not_found_error","message":"model not found"}}`)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			// A plan goes without the fallback, which may not keep to its schema.
			config, _ := body["output_config"].(map[string]any)
			if plan := config["format"] != nil; plan == strings.Contains(r.Header.Get("Anthropic-Beta"), "server-side-fallback-2026-07-01") {
				t.Errorf("beta header = %q", r.Header.Get("Anthropic-Beta"))
			}
			handle(w, body)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
		}
	}))
	t.Cleanup(srv.Close)
	return &Anthropic{APIKey: "sk-test", Model: "claude-opus-5-6", BaseURL: srv.URL, HTTP: srv.Client()}
}

func TestAnthropic(t *testing.T) {
	ctx := context.Background()
	a := fakeAnthropic(t, func(w http.ResponseWriter, body map[string]any) {
		if body["model"] != "claude-opus-5-6" || body["fallbacks"] != "default" {
			t.Errorf("body = %v", body)
		}
		if oc, _ := body["output_config"].(map[string]any); oc["effort"] != "high" {
			t.Errorf("output_config = %v", body["output_config"])
		}
		if _, ok := body["thinking"]; ok {
			t.Error("thinking should be left to the model's default (adaptive)")
		}
		sys, _ := body["system"].([]any)
		if len(sys) != 1 || !strings.Contains(sys[0].(map[string]any)["text"].(string), "You diagnose") {
			t.Errorf("system = %v", body["system"])
		}
		io.WriteString(w, `{"id":"msg_1","type":"message","role":"assistant","model":"claude-opus-5-6",
			"content":[{"type":"thinking","thinking":"","signature":"sig"},{"type":"text","text":"**Summary**: the port is wrong."}],
			"stop_reason":"end_turn","usage":{"input_tokens":1200,"output_tokens":300}}`)
	})
	if err := a.Check(ctx); err != nil {
		t.Fatal(err)
	}
	rep, err := a.Complete(ctx, Request{System: SystemPrompt, Prompt: "why?"})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Text != "**Summary**: the port is wrong." || rep.Model != "claude-opus-5-6" || rep.InputTokens != 1200 || rep.OutputTokens != 300 {
		t.Fatalf("reply = %+v", rep)
	}

	// A wrong key, an unknown model.
	bad := *a
	bad.APIKey = "sk-wrong"
	if err := bad.Check(ctx); err == nil || !strings.Contains(err.Error(), "refused the API key") {
		t.Fatalf("bad key: %v", err)
	}
	unknown := *a
	unknown.Model = "claude-nope"
	if err := unknown.Check(ctx); err == nil || !strings.Contains(err.Error(), "does not know this model") {
		t.Fatalf("unknown model: %v", err)
	}
}

func TestAnthropicRefusalAndCutOff(t *testing.T) {
	ctx := context.Background()
	reply := `{"id":"m","type":"message","role":"assistant","model":"claude-opus-5-6","content":[],"stop_reason":"refusal",
		"stop_details":{"type":"refusal","category":null,"explanation":""},"usage":{"input_tokens":10,"output_tokens":0}}`
	a := fakeAnthropic(t, func(w http.ResponseWriter, _ map[string]any) { io.WriteString(w, reply) })
	if _, err := a.Complete(ctx, Request{Prompt: "x"}); !errors.Is(err, ErrRefused) {
		t.Fatalf("refusal: %v", err)
	}
	reply = `{"id":"m","type":"message","role":"assistant","model":"claude-opus-5-6","content":[{"type":"text","text":"**Summary**: partial"}],
		"stop_reason":"max_tokens","usage":{"input_tokens":10,"output_tokens":16000}}`
	rep, err := a.Complete(ctx, Request{Prompt: "x"})
	if err != nil || !strings.Contains(rep.Text, "cut off") {
		t.Fatalf("cut off: %+v %v", rep, err)
	}
}

func TestAnthropicPlanFormatAndRetention(t *testing.T) {
	ctx := context.Background()
	schema := Request{Prompt: "x", Schema: PlanSchema()}
	calls, good := 0, 2
	a := fakeAnthropic(t, func(w http.ResponseWriter, _ map[string]any) {
		calls++
		if calls < good {
			io.WriteString(w, `{"id":"m","type":"message","role":"assistant","model":"claude-opus-5-6","content":[{"type":"text","text":"{\"summary\""}],
				"stop_reason":"schema_enforcement_failed","usage":{"input_tokens":10,"output_tokens":5}}`)
			return
		}
		io.WriteString(w, `{"id":"m","type":"message","role":"assistant","model":"claude-opus-5-6","content":[{"type":"text","text":"{\"sum"},{"type":"text","text":"{\"summary\":\"ok\",\"steps\":[]}"}],
			"stop_reason":"end_turn","usage":{"input_tokens":10,"output_tokens":5}}`)
	})
	rep, err := a.Complete(ctx, schema)
	if err != nil || calls != 2 || rep.Text != `{"summary":"ok","steps":[]}` || rep.InputTokens != 20 {
		t.Fatalf("asked again: %+v %v after %d calls", rep, err, calls)
	}
	calls, good = 0, 99
	if _, err := a.Complete(ctx, schema); err == nil || calls != 2 || !strings.Contains(err.Error(), "did not follow its format") {
		t.Fatalf("never right: %v after %d calls", err, calls)
	}

	a = fakeAnthropic(t, func(w http.ResponseWriter, _ map[string]any) {
		w.WriteHeader(http.StatusBadRequest)
		io.WriteString(w, `{"type":"error","error":{"type":"invalid_request_error","message":"This model requires 30-day data retention."}}`)
	})
	if _, err := a.Complete(ctx, Request{Prompt: "x"}); err == nil || !strings.Contains(err.Error(), "choose Claude Opus 5.5") {
		t.Fatalf("no retention: %v", err)
	}
}
