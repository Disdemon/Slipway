package main

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestNodesBeside(t *testing.T) {
	besidePoll = time.Millisecond
	var sent []string
	ports, refuse := "false", ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost {
			b, _ := io.ReadAll(r.Body)
			sent = append(sent, r.URL.Path+" "+strings.TrimSpace(string(b)))
			if strings.HasSuffix(r.URL.Path, "/ports") && refuse == "" {
				ports = fmt.Sprint(strings.Contains(string(b), "true"))
			}
		}
		_, _ = fmt.Fprintf(w, `{"nodes":[{"id":"n2"},{"id":"n1","beside":{"platform":"dokploy","title":"Dokploy","ports":%s,"failed":%q,
			"domains":[{"host":"a.example.com","here":true,"switched":true,"no_certificate":true},{"host":"b.example.com","here":false}],"others":["old.example.com"]}}]}`, ports, refuse)
	}))
	defer srv.Close()
	for _, tt := range []struct {
		args       string
		code       int
		want, sent string
	}{
		{"n1", 0, "a.example.com  Slipway (no certificate yet)\nb.example.com  Dokploy\n\nOnly Dokploy has: old.example.com", ""},
		{"n2", 1, "does not share this server", ""},
		{"n3", 1, "no server n3", ""},
		{"--here b.example.com n1", 0, "come to Slipway", `/api/v1/nodes/n1/beside/domains {"here":true,"host":"b.example.com"}`},
		{"--back a.example.com n1", 0, "go to the other platform", `/api/v1/nodes/n1/beside/domains {"here":false,"host":"a.example.com"}`},
		{"--take-ports n1", 1, "old.example.com. Move them first, or add --yes", ""},
		{"--take-ports --yes n1", 0, "start it again with --give-back", `/api/v1/nodes/n1/beside/ports {"take":true}`},
		{"--give-back n1", 0, "again", `/api/v1/nodes/n1/beside/ports {"take":false}`},
		{"--give-back --take-ports n1", 1, "Usage", ""},
	} {
		sent = nil
		out, code := runCLI(t, srv, append([]string{"nodes", "beside"}, strings.Fields(tt.args)...)...)
		if (code != 0) != (tt.code != 0) || !strings.Contains(out, tt.want) || strings.Join(sent, "|") != tt.sent {
			t.Errorf("%s: exit %d, sent %q:\n%s", tt.args, code, sent, out)
		}
	}
	refuse = "port 80 is taken"
	if out, code := runCLI(t, srv, "nodes", "beside", "--give-back", "n1"); code == 0 || !strings.Contains(out, "port 80 is taken") {
		t.Errorf("refused: %d %s", code, out)
	}
}
