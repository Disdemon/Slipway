package main

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestDBCareCommands(t *testing.T) {
	upgradePoll = time.Millisecond
	const times = `,"copying_at":"2026-12-31T10:00:00Z","copied_at":"2026-12-31T10:01:05Z"`
	run := func(stages []string, args ...string) (string, error) {
		n := 0
		var sent []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if r.Method != http.MethodGet {
				b, _ := io.ReadAll(r.Body)
				sent = append(sent, r.Method+" "+r.URL.RequestURI()+" "+string(b))
			}
			switch _, end, _ := strings.Cut(r.URL.Path, "/services/db"); {
			case end == "/password" && r.Method == http.MethodGet:
				_, _ = io.WriteString(w, `{"services":["web"],"typed":["old"]}`)
			case end == "/logins" && r.Method == http.MethodPost:
				_, _ = io.WriteString(w, `{"name":"anna_readonly","password":"pw","url":"postgresql://anna_readonly:pw@db/app"}`)
			case end == "/logins":
				_, _ = io.WriteString(w, `{"logins":[{"name":"anna_readonly","look_only":true},{"name":"bo"}]}`)
			case end == "/upgrade" && r.Method == http.MethodGet:
				_, _ = io.WriteString(w, `{"versions":["18"],"practised":["18"]}`)
			case strings.HasPrefix(end, "/pool"):
				_, _ = io.WriteString(w, `{"pool":"db-pool","on":true,"switched":["web"],"apps":[{"name":"web","pooled":true},{"name":"api"}]}`)
			case r.Method == http.MethodDelete && strings.HasPrefix(end, "/logins"):
				w.WriteHeader(http.StatusNoContent)
			default:
				_, _ = io.WriteString(w, `{"name":"db","upgrades":[`+stages[min(n, len(stages)-1)]+`]}`)
				n++
			}
		}))
		defer srv.Close()
		var out bytes.Buffer
		err := dbCommand(&client{base: srv.URL, token: "t", http: srv.Client()}, args, &out, &out)
		return strings.Join(sent, "\n") + "\n" + out.String(), err
	}
	for _, c := range []struct {
		args   string
		stages []string
		fails  string
		want   []string
	}{
		{"password --project shop db", nil, "--yes", []string{"typed into old", "starts again with a new password, and so do web"}},
		{"password --project shop --yes db", nil, "", []string{"POST /api/v1/projects/shop/services/db/password", "has a new password"}},
		{"login add --project shop db anna", nil, "", []string{`"who":"anna"`, "postgresql://anna_readonly:pw@db/app", "not shown again"}},
		{"login rm --project shop --environment staging db anna_readonly", nil, "", []string{"DELETE /api/v1/projects/shop/services/db/logins/anna_readonly?environment=staging"}},
		{"login ls --project shop db", nil, "", []string{"anna_readonly  (look only)", "bo  (made by hand)"}},
		{"upgrade --project shop db", nil, "", []string{"18  (practised)", "slip db upgrade"}},
		{"upgrade --project shop --to 18 db", []string{`{"practice":true,"to":"18","status":"starting"}`, `{"practice":true,"to":"18","status":"copying"}`,
			`{"practice":true,"to":"18","status":"succeeded"` + times + `}`}, "", []string{`"practice":true`, "runs as before", "copying took 1m5s", "--move db"}},
		{"upgrade --project shop --to 18 --move db", []string{`{"to":"18","status":"starting"}`, `{"to":"18","status":"copying"}`, `{"to":"18","status":"succeeded","cleanup":"kept"` + times + `}`}, "",
			[]string{`"practice":false`, "takes no writes", "runs version 18", "slip db upgrade back"}},
		{"upgrade --project shop --to 18 --move db", []string{`{"to":"18","from":"17","status":"failed","message":"No room."}`}, "version 17 as before: No room.", nil},
		{"upgrade back --project shop db", nil, "--yes", nil},
		{"upgrade back --project shop --yes db", []string{`{"to":"18","from":"17","status":"returned"}`}, "", []string{"/upgrade/back", "runs version 17 again"}},
		{"upgrade clean --project shop --yes db", []string{`{}`}, "", []string{"DELETE /api/v1/projects/shop/services/db/upgrade/left"}},
		{"pool on --project shop db web", nil, "", []string{`"apps":["web"]`, "db-pool", "through it now: web"}},
		{"pool status --project shop db", nil, "", []string{"web connects through the pool", "api connects straight"}},
		{"pool off --project shop db", nil, "", []string{"DELETE /api/v1/projects/shop/services/db/pool", "itself again: web"}},
		{"pool --project shop db", nil, "needs on, off, status", nil},
		{"nope", nil, "slip db upgrade", nil},
	} {
		out, err := run(append(c.stages, `{}`)[:max(len(c.stages), 1)], strings.Fields(c.args)...)
		if (err != nil) != (c.fails != "") || err != nil && !strings.Contains(err.Error(), c.fails) {
			t.Errorf("slip db %s: %v", c.args, err)
		}
		for _, w := range c.want {
			if !strings.Contains(out, w) {
				t.Errorf("slip db %s has no %q in:\n%s", c.args, w, out)
			}
		}
	}
}
