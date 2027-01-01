package mcpserver

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// fakeDokForge answers the API calls the tools make, as one token.
type fakeDokForge struct {
	mu       sync.Mutex
	role     string
	calls    []string
	proposed map[string]any
	planWait string // the status a proposed plan gets
	diagRuns int
}

func (f *fakeDokForge) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer dok_good" {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"error":"sign in first"}`)
		return
	}
	f.calls = append(f.calls, r.Method+" "+r.URL.RequestURI())
	reply := func(code int, body string) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_, _ = io.WriteString(w, body)
	}
	switch p := r.URL.Path; {
	case p == "/api/v1/auth/session":
		reply(200, `{"user":{"email":"dev@example.test","role":"`+f.role+`"}}`)
	case p == "/api/v1/projects":
		reply(200, `{"projects":[{"name":"shop","id":"p1","environments":[{"name":"production"},{"name":"staging"}]}]}`)
	case p == "/api/v1/projects/shop/services":
		reply(200, `{"services":[{"project":"shop","environment":"staging","name":"web","spec":{"image":"web:1"},"replicas":1,
			"domains":[{"host":"shop.example.com"}],"deploy":{"number":3,"status":"failed"},"status":{"state":"failed","message":"exited 1"}}]}`)
	case p == "/api/v1/projects/shop/services/web/logs":
		reply(200, `{"logs":"boom\n","container_state":"exited","failed_deploy":3,"failed_logs":"panic: no DATABASE_URL"}`)
	case p == "/api/v1/projects/shop/traces":
		reply(200, `{"requests":[{"id":"`+strings.Repeat("a", 32)+`","service":"web","name":"`+r.URL.Query().Get("sort")+` in `+r.URL.Query().Get("environment")+`","duration_ms":640}],"recorders":[{"service":"web"}]}`)
	case p == "/api/v1/projects/shop/traces/"+strings.Repeat("a", 32):
		reply(200, `{"id":"a","service":"web","name":"GET /cart","duration_ms":640,"finding":{"text":"web sent shop-db the same query 24 times."},"steps":[{"id":"1","service":"web","type":"app","label":"GET /cart","duration_ms":640}]}`)
	case p == "/api/v1/projects/shop/timeline":
		reply(200, `{"events":[{"at":"2026-12-13T09:00:00Z","kind":"deploy","service":"web","title":"Deploy #3","changes":["removed variable DATABASE_URL"]}]}`)
	case p == "/api/v1/projects/shop/services/ghost":
		reply(404, `{"error":"no service ghost in shop/production"}`)
	case p == "/api/v1/projects/shop/ai/plans" && r.Method == http.MethodPost:
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.proposed = body
		reply(201, `{"id":7,"project":"shop","environment":"production","service":"web","summary":"Roll web back.","status":"`+f.planWait+`",
			"steps":[{"description":"Roll web back to its previous good deploy","decision":"approve","reason":"Production asks for approval."}]}`)
	case p == "/api/v1/projects/shop/services/web/diagnoses" && r.Method == http.MethodPost:
		reply(202, `{"number":4,"status":"running"}`)
	case p == "/api/v1/projects/shop/services/web/diagnoses/4":
		f.diagRuns++
		if f.diagRuns < 2 {
			reply(200, `{"number":4,"status":"running"}`)
			return
		}
		reply(200, `{"number":4,"status":"done","result":"DATABASE_URL is missing."}`)
	case p == "/api/v1/projects/shop/ai/plans":
		reply(200, `{"plans":[{"id":8,"project":"shop","environment":"production","summary":"No action would help.","status":"no_action","steps":[]}]}`)
	default:
		reply(404, `{"error":"not found"}`)
	}
}

func connect(t *testing.T, s *mcp.Server) *mcp.ClientSession {
	t.Helper()
	ct, st := mcp.NewInMemoryTransports()
	ctx := context.Background()
	if _, err := s.Connect(ctx, st, nil); err != nil {
		t.Fatal(err)
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

func toolNames(t *testing.T, cs *mcp.ClientSession) []string {
	t.Helper()
	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range res.Tools {
		names = append(names, tool.Name)
	}
	return names
}

func call(t *testing.T, cs *mcp.ClientSession, name string, args map[string]any) (string, bool) {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	var b strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			b.WriteString(tc.Text)
		}
	}
	return b.String(), res.IsError
}

func TestTools(t *testing.T) {
	fake := &fakeDokForge{role: "developer", planWait: "proposed"}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	api := &API{Base: srv.URL, Token: "dok_good"}
	ctx := context.Background()
	if _, err := (&API{Base: srv.URL, Token: "dok_bad"}).WhoAmI(ctx); err == nil {
		t.Fatal("a bad token passed")
	}
	who, err := api.WhoAmI(ctx)
	if err != nil || !who.CanWrite() {
		t.Fatalf("%+v %v", who, err)
	}
	cs := connect(t, New(api, who, Options{DashboardURL: "https://panel.example.com/", DiagnoseWait: time.Second}))

	names := toolNames(t, cs)
	for _, want := range []string{"list_projects", "get_logs", "rollback_service", "deploy_image", "diagnose", "get_plan"} {
		if !slices.Contains(names, want) {
			t.Errorf("no tool %s in %v", want, names)
		}
	}
	for _, never := range []string{"approve_plan", "delete_service", "undo_plan"} {
		if slices.Contains(names, never) {
			t.Errorf("tool %s offered", never)
		}
	}

	if text, _ := call(t, cs, "list_projects", nil); !strings.Contains(text, `"staging"`) {
		t.Errorf("projects %s", text)
	}
	if text, _ := call(t, cs, "list_services", map[string]any{"project": "shop"}); !strings.Contains(text, `"state": "failed"`) || !strings.Contains(text, "shop.example.com") {
		t.Errorf("services %s", text)
	}
	if text, _ := call(t, cs, "get_logs", map[string]any{"project": "shop", "service": "web", "environment": "staging", "grep": "boom"}); !strings.Contains(text, "boom") || !strings.Contains(text, "failed: true") {
		t.Errorf("logs %s", text)
	}
	if text, _ := call(t, cs, "get_logs", map[string]any{"project": "shop", "service": "web", "failed": true}); !strings.Contains(text, "no DATABASE_URL") {
		t.Errorf("failed logs %s", text)
	}
	if text, _ := call(t, cs, "list_traces", map[string]any{"project": "shop", "environment": "staging"}); !strings.Contains(text, "slowest in staging") {
		t.Errorf("traces %s", text)
	}
	if text, _ := call(t, cs, "get_trace", map[string]any{"project": "shop", "id": strings.Repeat("a", 32)}); !strings.Contains(text, "same query 24 times") || !strings.Contains(text, "web: GET /cart") {
		t.Errorf("trace %s", text)
	}
	if text, _ := call(t, cs, "get_timeline", map[string]any{"project": "shop", "service": "web", "since": "24h"}); !strings.Contains(text, "removed variable DATABASE_URL") ||
		!slices.Contains(fake.calls, "GET /api/v1/projects/shop/timeline?range=24h&service=web") {
		t.Errorf("timeline %s %v", text, fake.calls)
	}
	if text, isErr := call(t, cs, "get_service", map[string]any{"project": "shop", "service": "ghost"}); !isErr || !strings.Contains(text, "no service ghost") {
		t.Errorf("missing service: %v %s", isErr, text)
	}
	// A missing required argument is the client's error, before any call.
	if _, isErr := call(t, cs, "get_service", map[string]any{"project": "shop"}); !isErr {
		t.Error("no service passed")
	}

	// A change becomes a plan; the agent is told to ask the user to approve.
	text, _ := call(t, cs, "rollback_service", map[string]any{"project": "shop", "service": "web", "why": "Deploy 3 broke it."})
	if !strings.Contains(text, "Waiting for approval") || !strings.Contains(text, "https://panel.example.com/approvals") ||
		!strings.Contains(text, "dok ai approve --project shop 7") || !strings.Contains(text, "Do not approve it yourself") {
		t.Errorf("plan result %s", text)
	}
	steps, _ := fake.proposed["steps"].([]any)
	if len(steps) != 1 || steps[0].(map[string]any)["tool"] != "rollback_service" || steps[0].(map[string]any)["why"] != "Deploy 3 broke it." {
		t.Errorf("proposed %v", fake.proposed)
	}
	call(t, cs, "deploy_image", map[string]any{"project": "shop", "service": "web", "image": "web:4"})
	if st := fake.proposed["steps"].([]any)[0].(map[string]any); st["tool"] != "deploy_image" || st["value"] != "web:4" {
		t.Errorf("deploy_image %v", st)
	}

	// Community templates need the user's yes first.
	if text, isErr := call(t, cs, "deploy_template", map[string]any{"project": "shop", "template": "x", "catalogue": "coolify"}); !isErr || !strings.Contains(text, "ask the user") {
		t.Errorf("untested template: %v %s", isErr, text)
	}

	// diagnose waits for the result and the plan after it.
	if text, _ := call(t, cs, "diagnose", map[string]any{"project": "shop", "service": "web"}); !strings.Contains(text, "DATABASE_URL is missing") || !strings.Contains(text, "No action") {
		t.Errorf("diagnose %s", text)
	}
}

func TestReadOnlyTools(t *testing.T) {
	fake := &fakeDokForge{role: "viewer"}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	api := &API{Base: srv.URL, Token: "dok_good"}
	who, err := api.WhoAmI(context.Background())
	if err != nil || who.CanWrite() {
		t.Fatalf("%+v %v", who, err)
	}
	names := toolNames(t, connect(t, New(api, who, Options{})))
	if slices.Contains(names, "restart_service") || slices.Contains(names, "diagnose") || !slices.Contains(names, "get_logs") {
		t.Fatalf("read-only tools %v", names)
	}
}

func TestHTTPHandler(t *testing.T) {
	fake := &fakeDokForge{role: "developer", planWait: "running"}
	mux := http.NewServeMux()
	mux.Handle(Path, HTTPHandler(fake, nil, Options{}))
	srv := httptest.NewServer(mux)
	defer srv.Close()

	for _, auth := range []string{"", "Bearer ", "Basic abc", "Bearer dok_bad"} {
		req, _ := http.NewRequest(http.MethodPost, srv.URL+Path, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		if res.StatusCode != http.StatusUnauthorized || !strings.HasPrefix(res.Header.Get("WWW-Authenticate"), "Bearer") {
			t.Errorf("%q: %d", auth, res.StatusCode)
		}
	}

	client := &http.Client{Transport: bearer{"dok_good"}}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).Connect(context.Background(),
		&mcp.StreamableClientTransport{Endpoint: srv.URL + Path, HTTPClient: client, MaxRetries: -1}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	text, isErr := call(t, cs, "restart_service", map[string]any{"project": "shop", "service": "web"})
	if isErr || !strings.Contains(text, "Running now") {
		t.Fatalf("restart over HTTP: %s", text)
	}
	if !slices.Contains(fake.calls, "POST /api/v1/projects/shop/ai/plans") {
		t.Fatalf("calls %v", fake.calls)
	}
}

type bearer struct{ token string }

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return http.DefaultTransport.RoundTrip(r)
}
