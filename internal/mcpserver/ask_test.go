package mcpserver

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func TestAskTools(t *testing.T) {
	type req struct {
		method, uri string
		body        map[string]any
	}
	var got []req
	held := `[]`
	service := func() string {
		return `{"name":"web","secret_keys":["API_KEY"],"spec":{"image":"web:1","env":{"A":"1"},"health":{"path":"/up","port":80}},
			"held":{"changes":` + held + `,"secret_keys":["API_KEY"],"spec":{"env":{"A":"1","B":"2"},"health":{"path":"/up","port":80}}}}`
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Cookie") != "s=1" || r.Header.Get("Authorization") != "" {
			t.Errorf("signed in as %v", r.Header)
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if r.Method != http.MethodGet {
			got = append(got, req{r.Method, r.URL.RequestURI(), body})
		}
		switch {
		case r.URL.Path == "/api/v1/ai/tools":
			mode := "auto"
			if r.URL.Query().Get("environment") == "locked" {
				mode = "off"
			}
			var tools []string
			for _, n := range []string{"restart_service", "rollback_service", "scale_service", "set_env_var", "unset_env_var", "deploy_image", "change_settings"} {
				tools = append(tools, `{"name":"`+n+`","decision":{"mode":"`+mode+`","reason":"Policy #1."}}`)
			}
			_, _ = io.WriteString(w, `{"tools":[`+strings.Join(tools, ",")+`]}`)
		case strings.HasSuffix(r.URL.Path, "/ai/plans"):
			_, _ = io.WriteString(w, `{"id":9,"summary":"Scale web to 3 replicas."}`)
		case strings.HasSuffix(r.URL.Path, "/traffic/between"):
			_, _ = io.WriteString(w, `{"links":[{"from":"web","to":"db","sent":10,"received":20,"opened":3,"counts":[1,2]}]}`)
		case strings.HasSuffix(r.URL.Path, "/data/health"):
			_, _ = io.WriteString(w, `{"running":[{"text":"SELECT * FROM users WHERE email = 'ann@example.test' AND note = 'it''s'","seconds":4}]}`)
		default:
			_, _ = io.WriteString(w, service())
		}
	}))
	defer srv.Close()
	var who Session
	who.User.Role = "developer"
	var touched []Touched
	api := &API{Base: srv.URL, Header: http.Header{"Cookie": {"s=1"}}}
	cs := connect(t, NewAsk(api, who, Options{}, func(x Touched) { touched = append(touched, x) }))

	names := toolNames(t, cs)
	if slices.Contains(names, "deploy_template") || slices.Contains(names, "backup_now") || !slices.Contains(names, "change_settings") || !slices.Contains(names, "get_connections") {
		t.Fatalf("tools %v", names)
	}
	web := func(more map[string]any) map[string]any {
		out := map[string]any{"project": "shop", "service": "web"}
		for k, v := range more {
			out[k] = v
		}
		return out
	}

	// A limit, and a health check whose other parts stay.
	held = `[{"name":"Memory limit","action":"change","from":"256 MiB","to":"512 MiB"}]`
	text, isErr := call(t, cs, "change_settings", web(map[string]any{"memory_mib": 512, "health_path": "/ok"}))
	if isErr || !strings.Contains(text, "Not deployed yet") || !strings.Contains(text, "256 MiB -> 512 MiB") {
		t.Fatalf("change_settings: %s", text)
	}
	if g := got[0]; g.uri != "/api/v1/projects/shop/services/web/settings?review=always" || g.body["memory_bytes"] != float64(512<<20) ||
		g.body["health"].(map[string]any)["path"] != "/ok" || g.body["health"].(map[string]any)["port"] != float64(80) || g.body["cpu_millis"] != nil {
		t.Fatalf("sent %+v", g)
	}
	// Variables are added to those that wait already.
	if text, isErr := call(t, cs, "set_env_var", web(map[string]any{"key": "C", "value": "3"})); isErr {
		t.Fatal(text)
	}
	if env := got[1].body["env"].(map[string]any); len(env) != 3 || env["B"] != "2" || env["C"] != "3" || !strings.HasSuffix(got[1].uri, "/env?review=always") {
		t.Fatalf("sent %+v", got[1])
	}
	if text, isErr := call(t, cs, "set_env_var", web(map[string]any{"key": "API_KEY", "value": "x"})); !isErr || !strings.Contains(text, "is a secret") {
		t.Fatalf("a secret: %s", text)
	}
	if text, isErr := call(t, cs, "unset_env_var", web(map[string]any{"key": "NOPE"})); !isErr || !strings.Contains(text, "no variable") {
		t.Fatalf("an unknown variable: %s", text)
	}
	// Scaling is a plan that waits, though the policy would let it run.
	if text, isErr := call(t, cs, "scale_service", web(map[string]any{"replicas": 3})); isErr || !strings.Contains(text, "Not run yet") {
		t.Fatalf("scale: %s", text)
	}
	if g := got[2]; g.body["wait"] != true {
		t.Fatalf("sent %+v", g)
	}
	want := []Touched{{Project: "shop", Service: "web"}, {Project: "shop", Service: "web"}, {Project: "shop", Plan: 9}}
	if !slices.Equal(touched, want) {
		t.Fatalf("touched %+v", touched)
	}
	// What a policy turns off is refused, and nothing is sent.
	if text, isErr := call(t, cs, "change_settings", web(map[string]any{"environment": "locked", "cpus": 1})); !isErr || !strings.Contains(text, "Policy #1") || len(got) != 3 {
		t.Fatalf("turned off: %s, %d sent", text, len(got))
	}
	held = `[]`
	if text, isErr := call(t, cs, "change_settings", web(map[string]any{"memory_mib": 256})); isErr || !strings.Contains(text, "already") || len(touched) != 3 {
		t.Fatalf("no change: %s", text)
	}

	if text, _ := call(t, cs, "get_connections", map[string]any{"project": "shop"}); !strings.Contains(text, `"bytes_sent": 10`) || strings.Contains(text, "counts") {
		t.Fatalf("connections: %s", text)
	}
	if text, _ := call(t, cs, "get_database_health", web(nil)); strings.Contains(text, "ann@") || strings.Contains(text, "it") {
		t.Fatalf("a statement's values reached the model: %s", text)
	}

	who.User.Role = "viewer"
	if names := toolNames(t, connect(t, NewAsk(api, who, Options{}, nil))); slices.Contains(names, "change_settings") {
		t.Fatalf("a viewer's tools %v", names)
	}
}
