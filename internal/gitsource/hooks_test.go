package gitsource

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"reflect"
	"testing"
)

func header(kv ...string) http.Header {
	h := http.Header{}
	for i := 0; i < len(kv); i += 2 {
		h.Set(kv[i], kv[i+1])
	}
	return h
}

func hexSign(secret string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

func TestHookProvider(t *testing.T) {
	for _, c := range []struct {
		h    http.Header
		want string
	}{
		// Gitea sends GitHub's header too.
		{header("X-Gitea-Event", "push", "X-GitHub-Event", "push"), Gitea},
		{header("X-Forgejo-Event", "push", "X-GitHub-Event", "push"), Gitea},
		{header("X-Gitlab-Event", "Push Hook"), GitLab},
		{header("X-Event-Key", "repo:push"), Bitbucket},
		{header("X-GitHub-Event", "push"), GitHub},
		{header(), ""},
	} {
		if got := HookProvider(c.h); got != c.want {
			t.Errorf("%v: %q, want %q", c.h, got, c.want)
		}
	}
}

func TestVerifyHook(t *testing.T) {
	body := []byte(`{"x":1}`)
	sig := hexSign("s3cret", body)
	for _, c := range []struct {
		name, provider string
		h              http.Header
		want           bool
	}{
		{"gitlab", GitLab, header("X-Gitlab-Token", "s3cret"), true},
		{"gitlab wrong", GitLab, header("X-Gitlab-Token", "nope"), false},
		{"gitlab none", GitLab, header(), false},
		{"gitea", Gitea, header("X-Gitea-Signature", sig), true},
		{"forgejo", Gitea, header("X-Forgejo-Signature", sig), true},
		{"gitea wrong", Gitea, header("X-Gitea-Signature", hexSign("other", body)), false},
		{"gitea empty", Gitea, header("X-Gitea-Signature", ""), false},
		{"bitbucket", Bitbucket, header("X-Hub-Signature", "sha256="+sig), true},
		{"bitbucket bare", Bitbucket, header("X-Hub-Signature", sig), false},
		{"github", GitHub, header("X-Hub-Signature-256", "sha256="+sig), true},
	} {
		if got := VerifyHook(c.provider, "s3cret", c.h, body); got != c.want {
			t.Errorf("%s: %v", c.name, got)
		}
	}
	if VerifyHook(GitLab, "", header("X-Gitlab-Token", ""), body) {
		t.Error("an empty secret verified")
	}
}

func parse(t *testing.T, provider string, h http.Header, body string) Hook {
	t.Helper()
	hook, err := ParseHook(provider, h, []byte(body))
	if err != nil {
		t.Fatal(err)
	}
	return hook
}

func TestParseGitLab(t *testing.T) {
	push := parse(t, GitLab, header("X-Gitlab-Event", "Push Hook"), `{"object_kind":"push","ref":"refs/heads/main",
		"before":"95790bf891e76fee5e1747ab589903a6a1f80f22","after":"da1560886d4f094c3e6c9ef40349f7d38b5d27d7",
		"checkout_sha":"da1560886d4f094c3e6c9ef40349f7d38b5d27d7",
		"project":{"git_http_url":"https://gitlab.example.com/acme/sub/web.git","path_with_namespace":"acme/sub/web"},
		"commits":[{"id":"da1560886d4f094c3e6c9ef40349f7d38b5d27d7","message":"Fix the header\n\nlonger"}]}`)
	want := Push{Repository: "https://gitlab.example.com/acme/sub/web.git", Ref: "refs/heads/main",
		Before: "95790bf891e76fee5e1747ab589903a6a1f80f22", After: "da1560886d4f094c3e6c9ef40349f7d38b5d27d7",
		Title: "Fix the header", Message: "Fix the header\n\nlonger"}
	if len(push.Pushes) != 1 || !reflect.DeepEqual(push.Pushes[0], want) {
		t.Fatalf("push %+v", push)
	}
	del := parse(t, GitLab, header("X-Gitlab-Event", "Push Hook"), `{"ref":"refs/heads/old","after":"0000000000000000000000000000000000000000",
		"checkout_sha":null,"project":{"git_http_url":"https://gitlab.com/acme/web.git"},"commits":[]}`)
	if !del.Pushes[0].Deleted {
		t.Fatalf("delete %+v", del)
	}

	mr := func(action, oldrev string) Hook {
		return parse(t, GitLab, header("X-Gitlab-Event", "Merge Request Hook"), `{"object_kind":"merge_request","user":{"username":"ada"},
			"object_attributes":{"iid":7,"action":"`+action+`","title":"New nav","url":"https://gitlab.com/acme/web/-/merge_requests/7",
			"author_id":42,"source_branch":"nav","target_branch":"main","source_project_id":9,"target_project_id":9,`+oldrev+`
			"last_commit":{"id":"abc"},"source":{"git_http_url":"https://gitlab.com/acme/web.git"},
			"target":{"git_http_url":"https://gitlab.com/acme/web.git","path_with_namespace":"acme/web"}}}`)
	}
	open := mr("open", "")
	if c := open.Change; c == nil || c.Action != ChangeOpen || c.Number != 7 || c.AuthorID != "42" || c.HeadSHA != "abc" ||
		c.BaseRepo != "acme/web" || c.FromFork || c.HeadBranch != "nav" {
		t.Fatalf("open %+v", open.Change)
	}
	if h := mr("update", ""); h.Change != nil || h.Ignored == "" {
		t.Fatalf("an edit without commits: %+v", h)
	}
	if h := mr("update", `"oldrev":"def",`); h.Change == nil || h.Change.Action != ChangeUpdate {
		t.Fatalf("update %+v", h)
	}
	if h := mr("merge", ""); h.Change == nil || h.Change.Action != ChangeClose || !h.Change.Merged {
		t.Fatalf("merge %+v", h)
	}
	if h := mr("approved", ""); h.Change != nil {
		t.Fatalf("approved %+v", h)
	}
}

func TestParseGitea(t *testing.T) {
	push := parse(t, Gitea, header("X-Gitea-Event", "push"), `{"ref":"refs/heads/main","before":"1","after":"5e2f",
		"repository":{"full_name":"acme/web","clone_url":"https://git.example.com/acme/web.git"},
		"head_commit":{"id":"5e2f","message":"Ship it\n"}}`)
	if p := push.Pushes[0]; p.Repository != "https://git.example.com/acme/web.git" || p.After != "5e2f" || p.Title != "Ship it" || p.Deleted {
		t.Fatalf("push %+v", p)
	}
	del := parse(t, Gitea, header("X-Gitea-Event", "push"), `{"ref":"refs/heads/x","after":"0000000000000000000000000000000000000000",
		"repository":{"clone_url":"https://git.example.com/acme/web.git"}}`)
	if !del.Pushes[0].Deleted {
		t.Fatal("a deleted branch")
	}
	pr := func(action string, headRepo int) Hook {
		return parse(t, Gitea, header("X-Gitea-Event", "pull_request"), `{"action":"`+action+`","number":3,
			"pull_request":{"title":"T","html_url":"https://git.example.com/acme/web/pulls/3","merged":false,"user":{"login":"bob"},
			"head":{"ref":"feat","sha":"aaa","repo_id":`+string(rune('0'+headRepo))+`,"repo":{"clone_url":"https://git.example.com/bob/web.git"}},
			"base":{"ref":"main","repo_id":1,"repo":{"full_name":"acme/web","clone_url":"https://git.example.com/acme/web.git"}}}}`)
	}
	if c := pr("opened", 1).Change; c == nil || c.Action != ChangeOpen || c.FromFork || c.Author != "bob" || c.AuthorID != "bob" || c.BaseRepo != "acme/web" {
		t.Fatalf("opened %+v", c)
	}
	if c := pr("synchronized", 2).Change; c == nil || c.Action != ChangeUpdate || !c.FromFork {
		t.Fatalf("synchronized from a fork %+v", c)
	}
	if h := pr("edited", 1); h.Change != nil {
		t.Fatal("edited")
	}
}

func TestParseBitbucket(t *testing.T) {
	push := parse(t, Bitbucket, header("X-Event-Key", "repo:push"), `{"repository":{"full_name":"acme/web"},"push":{"changes":[
		{"new":{"type":"branch","name":"main","target":{"hash":"c0ffee","message":"One\ntwo"}},"old":{"type":"branch","name":"main"}},
		{"new":null,"old":{"type":"branch","name":"gone","target":{"hash":"dead"}}},
		{"new":{"type":"tag","name":"v1","target":{"hash":"beef"}},"old":null}]}}`)
	if len(push.Pushes) != 2 {
		t.Fatalf("pushes %+v", push.Pushes)
	}
	if p := push.Pushes[0]; p.Repository != "https://bitbucket.org/acme/web.git" || p.Ref != "refs/heads/main" || p.After != "c0ffee" || p.Title != "One" {
		t.Fatalf("push %+v", p)
	}
	if p := push.Pushes[1]; !p.Deleted || p.Ref != "refs/heads/gone" {
		t.Fatalf("delete %+v", p)
	}
	pr := func(key, src string) *Change {
		return parse(t, Bitbucket, header("X-Event-Key", key), `{"pullrequest":{"id":12,"title":"T","author":{"nickname":"cy","account_id":"557058:abc"},
			"source":{"branch":{"name":"feat"},"commit":{"hash":"0123456789ab"},"repository":{"full_name":"`+src+`"}},
			"destination":{"branch":{"name":"main"},"commit":{"hash":"x"},"repository":{"full_name":"acme/web"}},
			"links":{"html":{"href":"https://bitbucket.org/acme/web/pull-requests/12"}}}}`).Change
	}
	if c := pr("pullrequest:created", "acme/web"); c.Action != ChangeOpen || c.FromFork || c.AuthorID != "557058:abc" || c.HeadSHA != "0123456789ab" ||
		c.BaseRepoURL != "https://bitbucket.org/acme/web.git" {
		t.Fatalf("created %+v", c)
	}
	if c := pr("pullrequest:updated", "cy/web"); c.Action != ChangeUpdate || !c.FromFork {
		t.Fatalf("updated %+v", c)
	}
	if c := pr("pullrequest:fulfilled", "acme/web"); c.Action != ChangeClose || !c.Merged {
		t.Fatalf("fulfilled %+v", c)
	}
	if c := pr("pullrequest:rejected", "acme/web"); c.Action != ChangeClose || c.Merged {
		t.Fatalf("rejected %+v", c)
	}
}

func TestParseGitHubNeutral(t *testing.T) {
	h := parse(t, GitHub, header("X-GitHub-Event", "pull_request"), `{"action":"synchronize","number":4,"pull_request":{"title":"T",
		"html_url":"u","user":{"login":"ada"},"head":{"ref":"f","sha":"s","repo":{"full_name":"ada/web"}},
		"base":{"ref":"main","repo":{"full_name":"acme/web"}}}}`)
	if c := h.Change; c == nil || c.Action != ChangeUpdate || !c.FromFork || c.BaseRepoURL != "https://github.com/acme/web.git" {
		t.Fatalf("%+v", h.Change)
	}
	if !parse(t, GitHub, header("X-GitHub-Event", "ping"), `{}`).Ping {
		t.Fatal("ping")
	}
}
