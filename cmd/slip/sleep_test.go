package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSleepAndWakeCommands(t *testing.T) {
	var last string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		last = strings.TrimSpace(r.Method + " " + r.URL.RequestURI() + " " + string(body))
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{}`)
	}))
	defer srv.Close()
	t.Setenv("SLIP_TOKEN", "slp_secret")
	for _, c := range []struct {
		args       []string
		call, says string
	}{
		{[]string{"service", "sleep", "--project", "shop", "--after", "90m", "web"}, `PUT /api/v1/projects/shop/services/web/sleep {"after_minutes":90}`, "sleeps after"},
		{[]string{"service", "sleep", "--project", "shop", "--after", "never", "web"}, `PUT /api/v1/projects/shop/services/web/sleep {"after_minutes":0}`, "never sleeps"},
		{[]string{"service", "wake", "--project", "shop", "web"}, `POST /api/v1/projects/shop/services/web/wake`, "is awake"},
	} {
		out, code := runCLI(t, srv, c.args...)
		if code != 0 || last != c.call || !strings.Contains(out, c.says) {
			t.Errorf("%v: %d %q, sent %q", c.args, code, out, last)
		}
	}
	last = ""
	for _, args := range [][]string{{"service", "sleep", "web"}, {"service", "sleep", "--after", "90s", "web"}, {"service", "wake"}} {
		if out, code := runCLI(t, srv, args...); code == 0 || last != "" {
			t.Errorf("%v was accepted: %s", args, out)
		}
	}
}
