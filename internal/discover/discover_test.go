package discover

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

func finder(t *testing.T, h http.HandlerFunc) *Finder {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return &Finder{GitHubAPI: srv.URL, HubAPI: srv.URL}
}

func TestRepositories(t *testing.T) {
	var asked []string
	f := finder(t, func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.URL.Path+" "+r.URL.Query().Get("q")+" "+r.Header.Get("Authorization"))
		switch r.URL.Path {
		case "/repos/umami-software/umami":
			fmt.Fprint(w, `{"full_name":"umami-software/umami","clone_url":"https://github.com/umami-software/umami.git","default_branch":"master","stargazers_count":5}`)
		case "/search/repositories":
			fmt.Fprint(w, `{"items":[{"full_name":"a/b","clone_url":"https://github.com/a/b.git","default_branch":"main","description":"x\n y"},
				{"full_name":"a/secret","clone_url":"https://github.com/a/secret.git","private":true},{"full_name":"a/odd","clone_url":"ext::sh"}]}`)
		default:
			http.NotFound(w, r)
		}
	})
	ctx := context.Background()
	got, err := f.Repositories(ctx, "  web   app ", "tok")
	if err != nil || len(got) != 1 || got[0].FullName != "a/b" || got[0].Description != "x y" {
		t.Fatalf("%+v %v", got, err)
	}
	if want := []string{"/search/repositories web app is:public Bearer tok"}; !slices.Equal(asked, want) {
		t.Fatalf("asked %q", asked)
	}
	// Again, from memory.
	if _, err := f.Repositories(ctx, "Web App", ""); err != nil || len(asked) != 1 {
		t.Fatalf("asked again: %q %v", asked, err)
	}
	if got, err = f.Repositories(ctx, "umami-software/umami", ""); err != nil || len(got) != 1 || got[0].DefaultBranch != "master" {
		t.Fatalf("by name: %+v %v", got, err)
	}
	// Not a repository: searched for instead.
	if got, err = f.Repositories(ctx, "no/such", ""); err != nil || len(got) != 1 || !strings.HasPrefix(asked[len(asked)-1], "/search") {
		t.Fatalf("%+v %v %q", got, err, asked)
	}
	for _, q := range []string{"", "  ", strings.Repeat("x", MaxQuery+1)} {
		if _, err := f.Repositories(ctx, q, ""); !errors.Is(err, ErrBadQuery) {
			t.Errorf("%q: %v", q, err)
		}
	}
}

func TestBusy(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	asked := 0
	f := finder(t, func(w http.ResponseWriter, _ *http.Request) {
		if asked++; asked == 1 {
			w.Header().Set("X-RateLimit-Reset", fmt.Sprint(now.Unix()+30))
			w.WriteHeader(http.StatusForbidden)
			return
		}
		fmt.Fprint(w, `{"items":[]}`)
	})
	f.Now = func() time.Time { return now }
	ctx := context.Background()
	var u *Unavailable
	if _, err := f.Repositories(ctx, "a", ""); !errors.As(err, &u) || !strings.Contains(u.Reason, "31 seconds") {
		t.Fatalf("%v", err)
	}
	// GitHub is left alone until then, and Docker Hub is not affected.
	if _, err := f.Repositories(ctx, "b", ""); !errors.As(err, &u) || asked != 1 {
		t.Fatalf("%v, asked %d times", err, asked)
	}
	if _, err := f.Images(ctx, "b"); err != nil {
		t.Fatal(err)
	}
	now = now.Add(31 * time.Second)
	if _, err := f.Repositories(ctx, "b", ""); err != nil {
		t.Fatal(err)
	}
	f.GitHubAPI = "http://127.0.0.1:1"
	if _, err := f.Repositories(ctx, "c", ""); !errors.As(err, &u) || strings.Contains(u.Reason, "127.0.0.1") {
		t.Fatalf("unreachable: %v", err)
	}
}

func TestImagesAndTags(t *testing.T) {
	f := finder(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v2/search/repositories/":
			fmt.Fprint(w, `{"results":[{"repo_name":"mcp/redis","pull_count":2},{"repo_name":"redis","pull_count":100,"is_official":true},
				{"repo_name":"redis/redis-stack","pull_count":50},{"repo_name":"bad name; rm","pull_count":999}]}`)
		case "/v2/repositories/library/redis/tags":
			fmt.Fprint(w, `{"results":[{"name":"latest"},{"name":"8.2"},{"name":"8.10.0"},{"name":"8.10.1"},{"name":"8.10"},{"name":"7-alpine"},{"name":"8"}]}`)
		case "/v2/repositories/me/app/tags":
			fmt.Fprint(w, `{"results":[{"name":"latest"},{"name":"main"}]}`)
		default:
			http.NotFound(w, r)
		}
	})
	ctx := context.Background()
	got, err := f.Images(ctx, "redis")
	if err != nil || len(got) != 3 || got[0].Name != "redis" || !got[0].Official || got[1].Name != "redis/redis-stack" {
		t.Fatalf("%+v %v", got, err)
	}
	if tags, err := f.Tags(ctx, "redis"); err != nil || !slices.Equal(tags, []string{"8.10.1", "8.10", "8.2", "8"}) {
		t.Fatalf("%q %v", tags, err)
	}
	if tags, err := f.Tags(ctx, "me/app"); err != nil || !slices.Equal(tags, []string{"latest", "main"}) {
		t.Fatalf("%q %v", tags, err)
	}
	if tags, err := f.Tags(ctx, "no/such"); err != nil || tags == nil || len(tags) != 0 {
		t.Fatalf("no such image: %q %v", tags, err)
	}
	for _, name := range []string{"../x", "a/b/c", "ghcr.io/a/b", "a?b", ""} {
		if _, err := f.Tags(ctx, name); !errors.Is(err, ErrBadQuery) {
			t.Errorf("%q: %v", name, err)
		}
	}
}
