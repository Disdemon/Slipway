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
		{"n1", 0, "a.example.com  DokForge (no certificate yet)\nb.example.com  Dokploy\n\nOnly Dokploy has: old.example.com", ""},
		{"n2", 1, "does not share this server", ""},
		{"n3", 1, "no server n3", ""},
		{"--here b.example.com n1", 0, "come to DokForge", `/api/v1/nodes/n1/beside/domains {"here":true,"host":"b.example.com"}`},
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

func TestTheOldPlatform(t *testing.T) {
	besidePoll = time.Millisecond
	var sent []string
	var off, gone bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost {
			b, _ := io.ReadAll(r.Body)
			sent = append(sent, strings.TrimSpace(string(b)))
			off, gone = strings.Contains(string(b), "off"), strings.Contains(string(b), "delete")
		}
		since := ""
		if off {
			since = `"off":"2026-12-31T10:00:00Z",`
		}
		_, _ = fmt.Fprintf(w, `{"title":"Dokploy",%s"gone":%v,"kept":["the volume bot-data"],"folder":"/etc/dokploy","core":[{"name":"dokploy","volumes":["dokploy"]}],"apps":[
			{"name":"bot","running":true,"volumes":["bot-data"]},
			{"name":"shop","part":"db","running":true,"volumes":["shop-db"],"project":"shop","service":"db","copied_at":"2026-12-31T10:00:00Z"}]}`, since, gone)
	}))
	defer srv.Close()
	for _, tt := range []struct {
		args       string
		code       int
		want, sent string
	}{
		{"--platform n1", 0, "only there  not copied", ""},
		{"--turn-off n1", 1, "only at Dokploy and stop too: bot", ""},
		{"--turn-off --yes n1", 0, "nothing was deleted", `{"do":"off"}`},
		{"--turn-on n1", 0, "runs as before", `{"do":"on"}`},
		{"--delete --data n1", 1, "2 volumes go with it. So does its folder /etc/dokploy. 1 stay", ""},
		{"--delete --data --yes n1", 0, "Left: the volume bot-data", `{"do":"delete","folder":true,"volumes":["dokploy","shop-db"]}`},
		{"--data n1", 1, "Usage", ""},
	} {
		sent, gone = nil, false
		out, code := runCLI(t, srv, append([]string{"nodes", "beside"}, strings.Fields(tt.args)...)...)
		if (code != 0) != (tt.code != 0) || !strings.Contains(out, tt.want) || strings.Join(sent, "|") != tt.sent {
			t.Errorf("%s: exit %d, sent %q:\n%s", tt.args, code, sent, out)
		}
	}
	gone = false
	if _, code := runCLI(t, srv, "nodes", "beside", "--delete", "--yes", "n1"); code != 0 || sent[len(sent)-1] != `{"do":"delete","folder":false,"volumes":[]}` {
		t.Errorf("without --data: exit %d, sent %q", code, sent)
	}
}

func TestMoveOldApps(t *testing.T) {
	besidePoll = time.Millisecond
	var sent []string
	// moves are the answers after a move began, one after the other.
	var moves []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		move := "null"
		if r.Method == http.MethodPost {
			b, _ := io.ReadAll(r.Body)
			sent = append(sent, strings.TrimPrefix(r.URL.Path, "/api/v1/nodes/n1/beside/")+" "+strings.TrimSpace(string(b)))
		} else if len(sent) > 0 && len(moves) > 0 {
			move = moves[0]
			moves = moves[1:]
			if move == "away" {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
		}
		_, _ = fmt.Fprintf(w, `{"groups":[
			{"project":"shop","environment":"production","services":[{"name":"web"},{"name":"db"}],"hosts":["shop.example.com"],"jobs":["web/nightly"],"warnings":["Mind this."],"move":%s},
			{"project":"shop","environment":"test","services":[{"name":"web"}],"hosts":[],"jobs":[],"why":"web is still starting here"}]}`, move)
	}))
	defer srv.Close()
	const done = `{"status":"done","services":["web","db"],"hosts":["shop.example.com"],"notes":["A log stayed there."]}`
	for _, tt := range []struct {
		args  string
		moves []string
		code  int
		want  []string
		sent  string
	}{
		{args: "--apps n1", want: []string{"web, db  shop/production  not moved yet", "shop/test        cannot move now: web is still starting here"}},
		{args: "--move web n1", code: 1, want: []string{"several have an app web: shop/production, shop/test. Say which one with -p and -e"}},
		{args: "--move bot n1", code: 1, want: []string{"no app bot moved in"}},
		{args: "--move web -e production --jobs n1", moves: []string{`{"status":"running","step":"copy"}`, "away", `{"status":"running","step":"switch"}`, done},
			want: []string{"These move together: web, db.", "Mind this.", "Copying what was saved since...\nSwitching its domains...", "A log stayed there.", "web, db moved over. Visitors of shop.example.com come here. Undo it with --move-back web."},
			sent: `apps {"environment":"production","jobs":true,"project":"shop","service":"web"}`},
		{args: "--move db n1", moves: []string{`{"status":"undoing","step":"copy"}`, `{"status":"failed","step":"copy","message":"No room."}`}, code: 1,
			want: []string{"Starting the old one again...", "the old one runs again. No room."}, sent: `apps {"environment":"production","project":"shop","service":"db"}`},
		{args: "--move-back db n1", moves: []string{`{"status":"undoing","step":"back"}`, `{"status":"undone"}`}, want: []string{"The old one runs again"},
			sent: `apps/back {"environment":"production","project":"shop","service":"db"}`},
		{args: "--move-back db n1", moves: []string{`{"status":"done","message":"It stays here."}`}, code: 1, want: []string{"It stays here."},
			sent: `apps/back {"environment":"production","project":"shop","service":"db"}`},
		{args: "--jobs n1", code: 1, want: []string{"Usage"}},
		{args: "--move web --apps n1", code: 1, want: []string{"Usage"}},
	} {
		sent, moves = nil, tt.moves
		out, code := runCLI(t, srv, append([]string{"nodes", "beside"}, strings.Fields(tt.args)...)...)
		if (code != 0) != (tt.code != 0) || strings.Join(sent, "|") != tt.sent {
			t.Errorf("%s: exit %d, sent %q:\n%s", tt.args, code, sent, out)
		}
		for _, want := range tt.want {
			if !strings.Contains(out, want) {
				t.Errorf("%s: no %q in:\n%s", tt.args, want, out)
			}
		}
	}
}
