// Package moveintest stands in for the platforms movein reads.
package moveintest

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

// Railway answers as Railway's API does, from a file, to whoever has the key.
// It fails the test for anything but a query.
func Railway(t *testing.T, file, key string) *httptest.Server {
	t.Helper()
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var have struct {
		Workspaces, Projects, Project, Environment, Config json.RawMessage
		Raw, Real, TCP                                     map[string]json.RawMessage
	}
	if err := json.Unmarshal(b, &have); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var ask struct {
			Query     string
			Variables map[string]any
		}
		if err := json.Unmarshal(body, &ask); err != nil || r.Method != http.MethodPost || r.URL.Path != "/graphql/v2" || !strings.HasPrefix(ask.Query, "query") {
			t.Errorf("%s %s %s: it must only ask", r.Method, r.URL, body)
		}
		if r.Header.Get("Authorization") != "Bearer "+key {
			_, _ = w.Write([]byte(`{"errors":[{"message":"Not Authorized"}],"data":null}`))
			return
		}
		var data any
		switch {
		case strings.Contains(ask.Query, "apiToken"):
			data = have.Workspaces
		case strings.Contains(ask.Query, "projects("):
			data = have.Projects
		case strings.Contains(ask.Query, "project(id"):
			data = have.Project
		case strings.Contains(ask.Query, "serviceInstances"):
			data = have.Environment
		case strings.Contains(ask.Query, "config("):
			data = have.Config
		default:
			or := func(m map[string]json.RawMessage, id, none string) json.RawMessage {
				if v, ok := m[id]; ok {
					return v
				}
				return json.RawMessage(none)
			}
			out := map[string]json.RawMessage{"shared": have.Raw[""], "sharedReal": have.Real[""]}
			for k, v := range ask.Variables {
				if n, ok := strings.CutPrefix(k, "s"); ok {
					id, _ := v.(string)
					out["raw"+n], out["real"+n], out["tcp"+n] = or(have.Raw, id, "{}"), or(have.Real, id, "{}"), or(have.TCP, id, "[]")
				}
			}
			data = out
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	}))
	t.Cleanup(srv.Close)
	return srv
}
