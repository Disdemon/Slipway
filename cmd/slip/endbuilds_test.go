package main

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestBuildsCancelAndLimit(t *testing.T) {
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		path := strings.TrimPrefix(r.URL.Path, "/api/v1/projects/default/services/")
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && path == "web/builds":
			fmt.Fprint(w, `{"builds":[{"number":4,"status":"canceled"},{"number":3,"status":"running"},{"number":2,"status":"succeeded"}]}`)
		case r.Method == http.MethodGet && strings.HasSuffix(path, "/builds"):
			fmt.Fprint(w, `{"builds":[{"number":1,"status":"succeeded"}]}`)
		case r.Method == http.MethodPost && strings.HasSuffix(path, "/cancel"):
			calls = append(calls, path)
			fmt.Fprint(w, `{"number":3,"status":"canceled"}`)
		case r.Method == http.MethodPut && path == "web/build-limit":
			calls = append(calls, path+string(body))
			fmt.Fprint(w, `{"name":"web","git":{"timeout_seconds":5400}}`)
		case path == "web":
			fmt.Fprint(w, `{"name":"web","git":{}}`)
		default:
			http.Error(w, `{"error":"unexpected"}`, http.StatusBadRequest)
		}
	}))
	defer srv.Close()
	for _, c := range []struct {
		args, want, call string
		code             int
	}{
		{"builds cancel web", "build #3 is canceled", "web/builds/3/cancel", 0},
		{"builds cancel web 2", "is canceled", "web/builds/2/cancel", 0},
		{"builds cancel web x", "not the number of a build", "", 1},
		{"builds cancel idle", "no build that waits or runs", "", 1},
		// A service can be called that.
		{"builds cancel", "succeeded", "", 0},
		{"builds limit web", "may take 1h.", "", 0},
		{"builds limit web 90m", "may take 1h30m.", `web/build-limit{"timeout_seconds":5400}`, 0},
		{"builds limit web soon", "not a time", "", 1},
	} {
		calls = nil
		out, code := runCLI(t, srv, strings.Fields(c.args)...)
		if code != c.code || !strings.Contains(out, c.want) || strings.TrimSpace(strings.Join(calls, " ")) != c.call {
			t.Errorf("slip %s: exit %d, calls %q: %s", c.args, code, calls, out)
		}
	}
}
