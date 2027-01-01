package gitsource

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

// mine is DokForge's own status in these tests.
func mine(context string) bool { return context == "dokforge/shop/web" }

func wantChecks(t *testing.T, got []Check, want ...Check) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("checks:\n got  %+v\n want %+v", got, want)
	}
}

func TestGitHubChecks(t *testing.T) {
	const base = "/repos/o/r/commits/abc"
	srv := answers(t, map[string]string{
		base + "/status?per_page=100&page=1": `{"statuses":[
			{"context":"ci/build","state":"success","target_url":"https://ci.example.com/1"},
			{"context":"dokforge/tests","state":"success"},
			{"context":"ci/lint","state":"error","target_url":"javascript:alert(1)"},
			{"context":"dokforge/shop/web","state":"pending"}]}`,
		base + "/check-runs?per_page=100&page=1&filter=latest": `{"check_runs":[
			{"name":"test","status":"completed","conclusion":"success","html_url":"https://github.com/o/r/runs/1"},
			{"name":"docs","status":"completed","conclusion":"skipped"},
			{"name":"e2e","status":"in_progress","details_url":"https://ci.example.com/e2e"},
			{"name":"scan\u0007\u202e","status":"completed","conclusion":"timed_out"}]}`,
		base + "/check-suites?per_page=100&page=1": `{"check_suites":[
			{"status":"queued","latest_check_runs_count":0,"app":{"slug":"some-app","name":"Some App"}},
			{"status":"queued","latest_check_runs_count":0,"app":{"slug":"github-actions","name":"GitHub Actions"}},
			{"status":"completed","conclusion":"startup_failure","app":{"slug":"other","name":"Other"}},
			{"status":"completed","conclusion":"success","app":{"slug":"github-actions","name":"GitHub Actions"}}]}`,
	})
	got, err := (&StatusClient{API: srv.URL}).Checks(context.Background(), "t", "o", "r", "abc", mine)
	if err != nil {
		t.Fatal(err)
	}
	suites := "https://github.com/o/r/commit/abc/checks"
	wantChecks(t, got,
		Check{Name: "ci/build", State: CheckPassed, URL: "https://ci.example.com/1"},
		Check{Name: "dokforge/tests", State: CheckPassed},
		Check{Name: "ci/lint", State: CheckFailed},
		Check{Name: "test", State: CheckPassed, URL: "https://github.com/o/r/runs/1"},
		Check{Name: "docs", State: CheckPassed},
		Check{Name: "e2e", State: CheckPending, URL: "https://ci.example.com/e2e"},
		Check{Name: "scan", State: CheckFailed},
		Check{Name: "GitHub Actions", State: CheckPending, URL: suites, Empty: true},
		Check{Name: "Other", State: CheckFailed, URL: suites},
	)
}

// A GitHub App made before DokForge asked to read checks must say so, not
// pass the commit on its statuses alone.
func TestGitHubChecksWithoutAccess(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/status") {
			_, _ = w.Write([]byte(`{"statuses":[]}`))
			return
		}
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"message":"Resource not accessible by integration"}`))
	}))
	defer srv.Close()
	_, err := (&StatusClient{API: srv.URL}).Checks(context.Background(), "t", "o", "r", "abc", mine)
	if !errors.Is(err, ErrNoCheckAccess) {
		t.Fatalf("error = %v, want ErrNoCheckAccess", err)
	}
}

func TestGitLabChecks(t *testing.T) {
	const p = "/projects/o%2Fr"
	statuses := p + "/repository/commits/abc/statuses?per_page=100&page=1"
	pipelines := p + "/pipelines?per_page=100&page=1&sha=abc"
	for _, c := range []struct {
		name    string
		answers map[string]string
		want    []Check
	}{
		{"jobs", map[string]string{
			statuses: `[
				{"name":"build","status":"success","target_url":"https://gitlab.example.com/j/1"},
				{"name":"deploy","status":"manual","allow_failure":true},
				{"name":"approve","status":"manual"},
				{"name":"flaky","status":"failed","allow_failure":true},
				{"name":"dokforge/shop/web","status":"pending"}]`,
			pipelines: `[{"id":1,"status":"failed","source":"external"},{"id":2,"status":"running","source":"push"}]`,
		}, []Check{
			{Name: "build", State: CheckPassed, URL: "https://gitlab.example.com/j/1"},
			{Name: "deploy", State: CheckPassed},
			{Name: "approve", State: CheckPending},
			{Name: "flaky", State: CheckFailed},
		}},
		{"a pipeline with no jobs yet", map[string]string{
			statuses:  `[]`,
			pipelines: `[{"id":2,"status":"created","source":"push","web_url":"https://gitlab.example.com/p/2"}]`,
		}, []Check{{Name: "pipeline", State: CheckPending, URL: "https://gitlab.example.com/p/2"}}},
		{"a broken configuration beside another's status", map[string]string{
			statuses:           `[{"name":"external","status":"success"}]`,
			pipelines:          `[{"id":3,"status":"failed","source":"push"}]`,
			p + "/pipelines/3": `{"yaml_errors":"jobs config should contain at least one visible job"}`,
		}, []Check{{Name: "external", State: CheckPassed}, {Name: "pipeline", State: CheckFailed}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv := answers(t, c.answers)
			got, err := (&Forge{Provider: GitLab, Base: srv.URL, API: srv.URL, Token: "t"}).Checks(context.Background(), "o/r", "abc", mine)
			if err != nil {
				t.Fatal(err)
			}
			wantChecks(t, got, c.want...)
		})
	}
}

func TestGiteaChecks(t *testing.T) {
	srv := answers(t, map[string]string{
		"/repos/o/r/commits/abc/status?limit=50&page=1": `{"statuses":[
			{"context":"ci / build","status":"success","target_url":"/o/r/actions/runs/1"},
			{"context":"ci / skip","status":"skipped"},
			{"context":"ci / slow","status":"pending"},
			{"context":"ci / warn","status":"warning"},
			{"context":"older","state":"success"},
			{"context":"dokforge/shop/web","status":"pending"}]}`,
		"/repos/o/r/commits/abc/status?limit=50&page=2": `{"statuses":[{"context":"last","status":"success"}]}`,
		"/repos/o/r/commits/abc/status?limit=50&page=3": `{"statuses":[]}`,
	})
	got, err := (&Forge{Provider: Gitea, Base: "https://git.example.com", API: srv.URL, Token: "t"}).Checks(context.Background(), "o/r", "abc", mine)
	if err != nil {
		t.Fatal(err)
	}
	wantChecks(t, got,
		Check{Name: "ci / build", State: CheckPassed, URL: "https://git.example.com/o/r/actions/runs/1"},
		Check{Name: "ci / skip", State: CheckPassed},
		Check{Name: "ci / slow", State: CheckPending},
		Check{Name: "ci / warn", State: CheckFailed},
		Check{Name: "older", State: CheckPassed},
		Check{Name: "last", State: CheckPassed},
	)
}

func TestBitbucketChecks(t *testing.T) {
	srv := answers(t, map[string]string{
		"/repositories/o/r/commit/abc/statuses?pagelen=100": `{"values":[
			{"key":"a","name":"Build","state":"SUCCESSFUL","url":"https://ci.example.com/a"},
			{"key":"b","state":"INPROGRESS"},
			{"key":"dokforge/shop/web","state":"INPROGRESS"}],
			"next":"SERVER/repositories/o/r/commit/abc/statuses?page=2"}`,
		"/repositories/o/r/commit/abc/statuses?page=2": `{"values":[{"key":"c","state":"STOPPED"}]}`,
		// A list that goes on elsewhere is not followed, nor taken as whole.
		"/repositories/o/r/commit/def/statuses?pagelen=100": `{"values":[{"key":"c","state":"SUCCESSFUL"}],
			"next":"https://elsewhere.example.com/steal"}`,
	})
	f := &Forge{Provider: Bitbucket, Base: "https://bitbucket.org", API: srv.URL, Token: "t"}
	if got, err := f.Checks(context.Background(), "o/r", "def", mine); err == nil {
		t.Fatalf("read part of a list as all of it: %+v", got)
	}
	got, err := f.Checks(context.Background(), "o/r", "abc", mine)
	if err != nil {
		t.Fatal(err)
	}
	wantChecks(t, got,
		Check{Name: "Build", State: CheckPassed, URL: "https://ci.example.com/a"},
		Check{Name: "b", State: CheckPending},
		Check{Name: "c", State: CheckFailed},
	)
}

// More checks than are read must not look like all of them passed.
func TestTooManyChecks(t *testing.T) {
	full := `{"statuses":[` + strings.Repeat(`{"context":"c","state":"success"},`, 99) + `{"context":"c","state":"success"}]}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(full))
	}))
	defer srv.Close()
	if _, err := (&StatusClient{API: srv.URL}).Checks(context.Background(), "t", "o", "r", "abc", mine); !errors.Is(err, errTooManyChecks) {
		t.Fatalf("error = %v", err)
	}
}

func TestCheckHooks(t *testing.T) {
	const gh = `"repository":{"clone_url":"https://github.com/o/r.git"}`
	for _, c := range []struct {
		name, provider, header, event, body string
		repository                          string // empty: ignored
	}{
		{"github status", GitHub, "X-GitHub-Event", "status", `{"sha":"ABC","context":"ci",` + gh + `}`, "https://github.com/o/r.git"},
		{"github own status", GitHub, "X-GitHub-Event", "status", `{"sha":"abc","context":"dokforge/p/web",` + gh + `}`, ""},
		{"a user's status under dokforge/", GitHub, "X-GitHub-Event", "status", `{"sha":"abc","context":"dokforge/tests",` + gh + `}`, "https://github.com/o/r.git"},
		{"github check run", GitHub, "X-GitHub-Event", "check_run", `{"check_run":{"head_sha":"abc"},` + gh + `}`, "https://github.com/o/r.git"},
		{"github check suite", GitHub, "X-GitHub-Event", "check_suite", `{"check_suite":{"head_sha":"abc"},"repository":{"full_name":"o/r"}}`, "https://github.com/o/r.git"},
		{"gitlab pipeline", GitLab, "X-Gitlab-Event", "Pipeline Hook", `{"object_attributes":{"sha":"abc"},"project":{"git_http_url":"https://gitlab.com/o/r.git"}}`, "https://gitlab.com/o/r.git"},
		{"gitea status", Gitea, "X-Gitea-Event", "status", `{"sha":"abc","context":"ci","repository":{"clone_url":"https://git.example.com/o/r.git"}}`, "https://git.example.com/o/r.git"},
		{"forgejo status", Gitea, "X-Forgejo-Event", "status", `{"sha":"abc","context":"ci","repository":{"clone_url":"https://git.example.com/o/r.git"}}`, "https://git.example.com/o/r.git"},
		{"bitbucket status", Bitbucket, "X-Event-Key", "repo:commit_status_updated", `{"repository":{"full_name":"o/r"},"commit_status":{"key":"ci","links":{"commit":{"href":"https://api.bitbucket.org/2.0/repositories/o/r/commit/abc"}}}}`, "https://bitbucket.org/o/r.git"},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := http.Header{}
			h.Set(c.header, c.event)
			hook, err := ParseHook(c.provider, h, []byte(c.body))
			if err != nil {
				t.Fatal(err)
			}
			switch {
			case c.repository == "":
				if hook.Checked != nil {
					t.Fatalf("acted on %+v", hook.Checked)
				}
			case hook.Checked == nil || *hook.Checked != (CheckedCommit{Repository: c.repository, Commit: "abc"}):
				t.Fatalf("checked = %+v", hook.Checked)
			}
		})
	}
}
