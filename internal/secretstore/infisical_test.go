package secretstore

import (
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestFetch(t *testing.T) {
	now := time.Now()
	logins, lists, status, answer := 0, 0, 200, ""
	good := "token-1"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "POST /api/v1/auth/universal-auth/login":
			logins++
			var in map[string]string
			_ = json.NewDecoder(r.Body).Decode(&in)
			if in["clientId"] != "id" || in["clientSecret"] != "hush" || len(in) != 2 {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = io.WriteString(w, `{"accessToken":"`+good+`","expiresIn":7200,"accessTokenMaxTTL":43244,"tokenType":"Bearer"}`)
		case "GET /api/v4/secrets":
			lists++
			q := r.URL.Query()
			if r.Header.Get("Authorization") != "Bearer "+good {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if q.Get("projectId") != "p-1" || q.Get("environment") != "prod" || q.Get("secretPath") != "/web" || q.Get("includeImports") != "true" {
				t.Errorf("asked for %v", q)
			}
			w.WriteHeader(status)
			_, _ = io.WriteString(w, answer)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := New()
	c.Now = func() time.Time { return now }
	src, err := Clean(Source{Address: srv.URL + "/login ", ProjectID: "p-1", Environment: "prod", Path: "web/", ClientID: "id", ClientSecret: " hush\n"})
	if err != nil || src.Address != srv.URL || src.Path != "/web" {
		t.Fatalf("source = %+v, %v", src, err)
	}
	answer = `{"secrets":[{"secretKey":"A","secretValue":"own","type":"shared"},{"secretKey":"A","secretValue":"mine","type":"personal"}],
		"imports":[{"secrets":[{"secretKey":"A","secretValue":"x"},{"secretKey":"B","secretValue":"first"}]},{"secrets":[{"secretKey":"B","secretValue":"last"}]}]}`
	want := map[string]string{"A": "own", "B": "last"}
	for range 2 {
		if got, err := c.Fetch(t.Context(), src); err != nil || !maps.Equal(got, want) {
			t.Fatalf("secrets = %v, %v", got, err)
		}
	}
	if logins != 1 {
		t.Errorf("signed in %d times for two reads", logins)
	}
	// A token that was ended, and one that is over, are replaced.
	good = "token-2"
	if _, err := c.Fetch(t.Context(), src); err != nil || logins != 2 {
		t.Errorf("after its token ended: %v, %d sign-ins", err, logins)
	}
	now = now.Add(2 * time.Hour)
	if _, err := c.Fetch(t.Context(), src); err != nil || logins != 3 {
		t.Errorf("two hours later: %v, %d sign-ins", err, logins)
	}

	for _, tt := range []struct {
		status       int
		answer, want string
	}{
		{403, `{"message":"private words"}`, "may not read prod"}, {404, "", "no such project"}, {429, "", "too many requests"}, {302, "", "another address"},
		{500, "private words", "answered 500"}, {200, "<html>private words", "does not answer as Infisical"}, {200, "{}", "does not answer as Infisical"},
		{200, `{"secrets":[{"secretKey":"A","secretValue":"<hidden>","secretValueHidden":true}]}`, "but not their values"},
	} {
		status, answer = tt.status, tt.answer
		if _, err := c.Fetch(t.Context(), src); err == nil || !strings.Contains(err.Error(), tt.want) || strings.Contains(err.Error(), "private words") {
			t.Errorf("%d %q: %v", tt.status, tt.answer, err)
		}
	}
	src.ClientSecret = "wrong"
	if _, err := c.Fetch(t.Context(), src); err == nil || !strings.Contains(err.Error(), "refused the client ID") {
		t.Errorf("a wrong secret: %v", err)
	}
	srv.Close()
	src.ClientSecret = "hush"
	if _, err := c.Fetch(t.Context(), src); err == nil || !strings.Contains(err.Error(), "cannot be reached") {
		t.Errorf("a server that is gone: %v", err)
	}
}

func TestClean(t *testing.T) {
	ok := Source{Address: "app.infisical.com", ProjectID: "p-1", Environment: "prod", ClientID: "id", ClientSecret: "s"}
	if got, err := Clean(ok); err != nil || got.Address != "https://app.infisical.com" || got.Path != "/" {
		t.Errorf("%+v, %v", got, err)
	}
	for _, at := range []string{"http://10.0.0.5:8080", "http://localhost:80", "http://infisical:8080", "https://Secrets.example.com/api"} {
		s := ok
		s.Address = at
		if _, err := Clean(s); err != nil {
			t.Errorf("%s: %v", at, err)
		}
	}
	for _, at := range []string{"http://secrets.example.com", "http://8.8.8.8", "ftp://x.example.com", "https://u:p@x.example.com", "https://x.example.com?a=b", ""} {
		s := ok
		s.Address = at
		if _, err := Clean(s); err == nil {
			t.Errorf("%q was taken", at)
		}
	}
}
