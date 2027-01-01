package gitsource

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const (
	shaA = "95790bf891e76fee5e1747ab589903a6a1f80f22"
	shaB = "da1560886d4f094c3e6c9ef40349f7d38b5d27d7"
)

var zeros = strings.Repeat("0", 40)

// What each host's push delivery says about the files it changed.
func TestPushDeliveryFiles(t *testing.T) {
	// github is GitHub's push event, which Gitea and Forgejo follow.
	github := func(before string, extra, commits string) string {
		return `{"ref":"refs/heads/main","before":"` + before + `","after":"` + shaB + `",` + extra + `
			"repository":{"full_name":"acme/shop","clone_url":"https://github.com/acme/shop.git"},
			"head_commit":{"id":"` + shaB + `","message":"Add a cart\n\n[skip ci]"},
			"commits":[` + commits + `]}`
	}
	two := `{"id":"` + shaA + `","added":["api/cart.go"],"removed":[],"modified":["go.mod"]},
		{"id":"` + shaB + `","added":[],"removed":["web/old.ts"],"modified":["go.mod"]}`
	both := []string{"api/cart.go", "go.mod", "web/old.ts"}
	gitlab := func(before string, total int) string {
		return `{"object_kind":"push","ref":"refs/heads/main","before":"` + before + `","after":"` + shaB + `",
			"checkout_sha":"` + shaB + `","total_commits_count":` + strconv.Itoa(total) + `,
			"project":{"git_http_url":"https://gitlab.com/acme/shop.git"},
			"commits":[{"id":"` + shaA + `","message":"One","added":["api/cart.go"],"modified":["go.mod"],"removed":[]},
				{"id":"` + shaB + `","message":"Add a cart\n\n[skip ci]","added":[],"modified":["go.mod"],"removed":["web/old.ts"]}]}`
	}
	bitbucket := `{"repository":{"full_name":"acme/shop"},"push":{"changes":[{
		"old":{"type":"branch","name":"main","target":{"hash":"` + shaA + `"}},
		"new":{"type":"branch","name":"main","target":{"hash":"` + shaB + `","message":"Add a cart\n\n[skip ci]"}},
		"truncated":false,"commits":[{"hash":"` + shaB + `"}]}]}}`

	cases := []struct {
		name, provider, event, header, body string
		files                               []string
		listed                              bool
		before                              string
	}{
		{"github", GitHub, "push", "X-GitHub-Event", github(shaA, "", two), both, true, shaA},
		{"github force push", GitHub, "push", "X-GitHub-Event", github(shaA, `"forced":true,`, two), both, false, shaA},
		{"github new branch", GitHub, "push", "X-GitHub-Event", github(zeros, `"created":true,`, two), both, false, zeros},
		{"github with no commits", GitHub, "push", "X-GitHub-Event", github(shaA, "", ""), nil, false, shaA},
		{"gitlab", GitLab, "Push Hook", "X-Gitlab-Event", gitlab(shaA, 2), both, true, shaA},
		{"gitlab with more commits than listed", GitLab, "Push Hook", "X-Gitlab-Event", gitlab(shaA, 45), both, false, shaA},
		{"gitlab new branch", GitLab, "Push Hook", "X-Gitlab-Event", gitlab(zeros, 2), both, false, zeros},
		{"gitea", Gitea, "push", "X-Gitea-Event", github(shaA, `"total_commits":2,`, two), both, true, shaA},
		{"gitea with more commits than listed", Gitea, "push", "X-Gitea-Event", github(shaA, `"total_commits":9,`, two), both, false, shaA},
		{"forgejo", Gitea, "push", "X-Forgejo-Event", github(shaA, `"total_commits":2,`, two), both, true, shaA},
		{"gitea without a count", Gitea, "push", "X-Gitea-Event", github(shaA, "", two), both, false, shaA},
		{"gitea new branch", Gitea, "push", "X-Gitea-Event", github(zeros, `"total_commits":2,`, two), both, false, zeros},
		{"bitbucket names no files", Bitbucket, "repo:push", "X-Event-Key", bitbucket, nil, false, shaA},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			hook := parse(t, c.provider, header(c.header, c.event), c.body)
			if len(hook.Pushes) != 1 {
				t.Fatalf("pushes: %+v", hook)
			}
			p := hook.Pushes[0]
			files := slices.Clone(p.Files)
			slices.Sort(files)
			if !slices.Equal(files, c.files) || p.Listed != c.listed || p.Before != c.before || p.After != shaB {
				t.Errorf("files %q listed %v before %q after %q; want %q %v %q", files, p.Listed, p.Before, p.After, c.files, c.listed, c.before)
			}
			if !strings.Contains(p.Message, "[skip ci]") {
				t.Errorf("message %q lacks the head commit's body", p.Message)
			}
		})
	}
}

// answers serves fixed JSON by the request's path and query.
func answers(t *testing.T, by map[string]string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.URL.EscapedPath()
		if r.URL.RawQuery != "" {
			key += "?" + r.URL.RawQuery
		}
		body, ok := by[key]
		if !ok {
			t.Logf("unexpected request %s", key)
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(strings.ReplaceAll(body, "SERVER", "http://"+r.Host)))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestForgePushFiles(t *testing.T) {
	ctx := context.Background()
	push := Push{Before: shaA, After: shaB, Files: []string{"from/payload"}, Listed: true}
	partial := Push{Before: shaA, After: shaB, Files: []string{"from/payload"}}

	gitlabPath := "/projects/acme%2Fshop/repository/compare?from=" + shaA + "&straight=true&to=" + shaB
	giteaBack := "/repos/acme/shop/compare/" + shaB + "..." + shaA
	giteaForth := "/repos/acme/shop/compare/" + shaA + "..." + shaB
	bitbucketPath := "/repositories/acme/shop/diffstat/" + shaB + ".." + shaA + "?topic=false&pagelen=500"

	cases := []struct {
		name, provider string
		push           Push
		answers        map[string]string
		files          []string
		ok, fails      bool
	}{
		{name: "gitlab compares, even with a whole list", provider: GitLab, push: push,
			answers: map[string]string{gitlabPath: `{"compare_timeout":false,"diffs":[{"old_path":"a","new_path":"b"},{"old_path":"c","new_path":"c"}]}`},
			files:   []string{"a", "b", "c"}, ok: true},
		{name: "gitlab gives up", provider: GitLab, push: partial,
			answers: map[string]string{gitlabPath: `{"compare_timeout":true,"diffs":[]}`}},
		{name: "gitlab error", provider: GitLab, push: partial, answers: map[string]string{}, fails: true},
		{name: "gitea takes a whole list after checking for a force push", provider: Gitea, push: push,
			answers: map[string]string{giteaBack: `{"total_commits":0,"commits":[]}`},
			files:   []string{"from/payload"}, ok: true},
		{name: "gitea force push", provider: Gitea, push: push,
			answers: map[string]string{giteaBack: `{"total_commits":1,"commits":[{"files":[{"filename":"x"}]}]}`}},
		{name: "gitea compares when the list is short", provider: Gitea, push: partial,
			answers: map[string]string{
				giteaBack:  `{"total_commits":0,"commits":[]}`,
				giteaForth: `{"total_commits":2,"commits":[{"files":[{"filename":"api/a"}]},{"files":[{"filename":"web/b"}]}]}`,
			},
			files: []string{"api/a", "web/b"}, ok: true},
		{name: "forgejo lists files together too", provider: Gitea, push: partial,
			answers: map[string]string{
				giteaBack:  `{"total_commits":0,"commits":[]}`,
				giteaForth: `{"total_commits":1,"commits":[{}],"files":[{"filename":"api/a"}]}`,
			},
			files: []string{"api/a"}, ok: true},
		{name: "a gitea too old to list files", provider: Gitea, push: partial,
			answers: map[string]string{
				giteaBack:  `{"total_commits":0,"commits":[]}`,
				giteaForth: `{"total_commits":1,"commits":[{}]}`,
			}},
		{name: "bitbucket follows the pages", provider: Bitbucket, push: partial,
			answers: map[string]string{
				bitbucketPath: `{"values":[{"old":{"path":"a"},"new":{"path":"b"}},{"old":null,"new":{"path":"c"}}],"next":"SERVER/page2"}`,
				"/page2":      `{"values":[{"old":{"path":"d"},"new":null}]}`,
			},
			files: []string{"a", "b", "c", "d"}, ok: true},
		{name: "bitbucket never follows a link elsewhere", provider: Bitbucket, push: partial,
			answers: map[string]string{bitbucketPath: `{"values":[],"next":"https://elsewhere.example.com/x"}`}},
		{name: "a new branch has nothing to compare", provider: GitLab, push: Push{Before: zeros, After: shaB}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			srv := answers(t, c.answers)
			f := &Forge{Provider: c.provider, Base: srv.URL, API: srv.URL, Token: "t"}
			files, ok, err := f.PushFiles(ctx, "acme/shop", c.push)
			slices.Sort(files)
			if ok != c.ok || (err != nil) != c.fails || (c.ok && !slices.Equal(files, c.files)) {
				t.Errorf("files %q ok %v err %v; want %q %v", files, ok, err, c.files, c.ok)
			}
		})
	}

	// Without a token only the delivery's own whole list will do.
	var none *Forge
	if files, ok, err := none.PushFiles(ctx, "acme/shop", push); err != nil || !ok || !slices.Equal(files, push.Files) {
		t.Errorf("no token: %q %v %v", files, ok, err)
	}
	if _, ok, _ := none.PushFiles(ctx, "acme/shop", partial); ok {
		t.Error("no token: a partial list counted")
	}
}

func TestForgeRequestFiles(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		provider string
		answers  map[string]string
	}{
		{GitLab, map[string]string{
			"/projects/acme%2Fshop/merge_requests/7/diffs?per_page=100&page=1": `[{"old_path":"api/a","new_path":"api/a"}]`,
			"/projects/acme%2Fshop/merge_requests/7/diffs?per_page=100&page=2": `[{"old_path":"web/b","new_path":"web/c"}]`,
			"/projects/acme%2Fshop/merge_requests/7/diffs?per_page=100&page=3": `[]`,
		}},
		{Gitea, map[string]string{
			"/repos/acme/shop/pulls/7/files?limit=50&page=1": `[{"filename":"api/a"},{"filename":"web/c","previous_filename":"web/b"}]`,
			"/repos/acme/shop/pulls/7/files?limit=50&page=2": `[]`,
		}},
		{Bitbucket, map[string]string{
			"/repositories/acme/shop/pullrequests/7/diffstat?pagelen=500": `{"values":[{"old":{"path":"api/a"},"new":{"path":"api/a"}},{"old":{"path":"web/b"},"new":{"path":"web/c"}}]}`,
		}},
	}
	for _, c := range cases {
		t.Run(c.provider, func(t *testing.T) {
			srv := answers(t, c.answers)
			f := &Forge{Provider: c.provider, Base: srv.URL, API: srv.URL, Token: "t"}
			files, err := f.RequestFiles(ctx, "acme/shop", 7)
			slices.Sort(files)
			if err != nil || !slices.Equal(files, []string{"api/a", "web/b", "web/c"}) {
				t.Errorf("files %q, %v", files, err)
			}
		})
	}
}

func TestGitHubChanges(t *testing.T) {
	ctx := context.Background()
	compare := "/repos/acme/shop/compare/" + shaA + "..." + shaB + "?per_page=1"
	for _, c := range []struct {
		name, answer string
		files        []string
		partial      bool
	}{
		{"ahead", `{"status":"ahead","files":[{"filename":"api/a","previous_filename":"api/old"}]}`, []string{"api/a", "api/old"}, false},
		{"force pushed", `{"status":"diverged","files":[{"filename":"api/a"}]}`, nil, true},
		{"rolled back", `{"status":"behind","files":[]}`, nil, true},
		{"too many", `{"status":"ahead","files":[` + strings.Repeat(`{"filename":"a"},`, 299) + `{"filename":"b"}]}`, nil, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			client := &StatusClient{API: answers(t, map[string]string{compare: c.answer}).URL}
			files, err := client.Compare(ctx, "", "acme", "shop", shaA, shaB)
			if errors.Is(err, ErrPartialChanges) != c.partial || (!c.partial && (err != nil || !slices.Equal(files, c.files))) {
				t.Errorf("files %q, %v", files, err)
			}
		})
	}

	full := `[` + strings.Repeat(`{"filename":"a"},`, 99) + `{"filename":"a"}]`
	client := &StatusClient{API: answers(t, map[string]string{
		"/repos/acme/shop/pulls/3/files?per_page=100&page=1": full,
		"/repos/acme/shop/pulls/3/files?per_page=100&page=2": `[{"filename":"z"}]`,
		"/repos/acme/shop/commits/" + shaB + "?per_page=1":   `{"sha":"` + shaB + `","commit":{"message":"Tidy [skip ci]"}}`,
	}).URL}
	files, err := client.PullRequestFiles(ctx, "", "acme", "shop", 3)
	if err != nil || len(files) != 101 || files[100] != "z" {
		t.Errorf("pull request files: %d, %v", len(files), err)
	}
	if msg, err := client.CommitMessage(ctx, "", "acme", "shop", shaB); err != nil || msg != "Tidy [skip ci]" {
		t.Errorf("message %q, %v", msg, err)
	}
}

func TestRequestState(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		provider, path, open, closed string
	}{
		{GitHub, "/repos/acme/shop/pulls/7", `{"state":"open","head":{"sha":"` + shaA + `"}}`, `{"state":"closed","head":{"sha":"` + shaA + `"}}`},
		{GitLab, "/projects/acme%2Fshop/merge_requests/7", `{"state":"opened","sha":"` + shaA + `"}`, `{"state":"merged","sha":"` + shaA + `"}`},
		{Gitea, "/repos/acme/shop/pulls/7", `{"state":"open","head":{"sha":"` + shaA + `"}}`, `{"state":"closed","head":{"sha":"` + shaA + `"}}`},
		{Bitbucket, "/repositories/acme/shop/pullrequests/7", `{"state":"OPEN","source":{"commit":{"hash":"` + shaA[:12] + `"}}}`,
			`{"state":"DECLINED","source":{"commit":{"hash":"` + shaA[:12] + `"}}}`},
	} {
		for answer, closed := range map[string]bool{c.open: false, c.closed: true} {
			srv := answers(t, map[string]string{c.path: answer})
			ask := func() (RequestState, error) {
				if c.provider == GitHub {
					return (&StatusClient{API: srv.URL}).PullRequest(ctx, "t", "acme", "shop", 7)
				}
				return (&Forge{Provider: c.provider, Base: srv.URL, API: srv.URL, Token: "t"}).Request(ctx, "acme/shop", 7)
			}
			got, err := ask()
			if err != nil || got.Closed != closed || !got.At(shaA) || got.At(shaB) {
				t.Errorf("%s %s: %+v, %v", c.provider, answer, got, err)
			}
		}
	}
}
