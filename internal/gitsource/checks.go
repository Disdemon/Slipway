package gitsource

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode"
)

// The checks a git host reports on a commit: what Slipway reads before it
// deploys a service that waits for CI. See docs/adr/0052-wait-for-ci.md.

// CheckState is where one check has got to.
type CheckState string

const (
	CheckPending CheckState = "pending"
	CheckPassed  CheckState = "passed"
	CheckFailed  CheckState = "failed"
)

// Check is one status, check run or job reported on a commit.
type Check struct {
	Name  string
	State CheckState
	// URL is where its run can be seen; empty if the host gave none.
	URL string
}

// ErrNoCheckAccess is returned when the token may not read the checks of a
// commit: a GitHub App made before Slipway asked for that permission.
var ErrNoCheckAccess = errors.New("the token may not read this commit's checks")

// OwnStatusPrefix starts the name of every commit status Slipway sets, which
// no gate counts.
const OwnStatusPrefix = "slipway/"

// maxCheckPages bounds the pages read of one list: a thousand checks.
const maxCheckPages = 10

func own(name string) bool { return strings.HasPrefix(name, OwnStatusPrefix) }

// maxCheckName bounds a check's name in runes.
const maxCheckName = 100

// clean bounds what anyone who can set a status on a commit can put in front
// of people: a name without control characters, and a link only to the web.
func clean(checks []Check) []Check {
	for i, c := range checks {
		name := strings.Map(func(r rune) rune {
			if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
				return -1
			}
			return r
		}, c.Name)
		if r := []rune(name); len(r) > maxCheckName {
			name = string(r[:maxCheckName]) + "…"
		}
		u, err := url.Parse(c.URL)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || len(c.URL) > 2000 {
			checks[i].URL = ""
		}
		checks[i].Name = name
	}
	return checks
}

// Checks returns every commit status, check run and unfinished or failed
// check suite of a commit of owner/repo, leaving out Slipway's own statuses.
func (c *StatusClient) Checks(ctx context.Context, token, owner, repo, sha string) ([]Check, error) {
	out, err := c.checks(ctx, token, owner, repo, sha)
	return clean(out), err
}

func (c *StatusClient) checks(ctx context.Context, token, owner, repo, sha string) ([]Check, error) {
	base := fmt.Sprintf("/repos/%s/%s/commits/%s", url.PathEscape(owner), url.PathEscape(repo), url.PathEscape(sha))
	page := func(n int) string { return "?per_page=100&page=" + strconv.Itoa(n) }
	commitPage := fmt.Sprintf("https://github.com/%s/%s/commit/%s/checks", url.PathEscape(owner), url.PathEscape(repo), url.PathEscape(sha))
	var out []Check

	for n := 1; n <= maxCheckPages; n++ {
		var resp struct {
			Statuses []struct {
				Context   string `json:"context"`
				State     string `json:"state"`
				TargetURL string `json:"target_url"`
			} `json:"statuses"`
		}
		if err := c.call(ctx, http.MethodGet, base+"/status"+page(n), token, nil, &resp); err != nil {
			return nil, err
		}
		for _, s := range resp.Statuses {
			if own(s.Context) {
				continue
			}
			st := CheckFailed
			switch s.State {
			case "success":
				st = CheckPassed
			case "pending":
				st = CheckPending
			}
			out = append(out, Check{Name: s.Context, State: st, URL: s.TargetURL})
		}
		if len(resp.Statuses) < 100 {
			break
		}
	}

	for n := 1; n <= maxCheckPages; n++ {
		var resp struct {
			CheckRuns []struct {
				Name       string `json:"name"`
				Status     string `json:"status"`
				Conclusion string `json:"conclusion"`
				HTMLURL    string `json:"html_url"`
				DetailsURL string `json:"details_url"`
			} `json:"check_runs"`
		}
		if err := c.call(ctx, http.MethodGet, base+"/check-runs"+page(n)+"&filter=latest", token, nil, &resp); err != nil {
			return nil, checkAccess(err)
		}
		for _, r := range resp.CheckRuns {
			st := CheckPending
			if r.Status == "completed" {
				st = conclusion(r.Conclusion)
			}
			link := r.HTMLURL
			if link == "" {
				link = r.DetailsURL
			}
			out = append(out, Check{Name: r.Name, State: st, URL: link})
		}
		if len(resp.CheckRuns) < 100 {
			break
		}
	}

	// A check suite says what its runs cannot: a workflow that has jobs still
	// to be made, or one that failed before it made any.
	for n := 1; n <= maxCheckPages; n++ {
		var resp struct {
			Suites []struct {
				Status     string `json:"status"`
				Conclusion string `json:"conclusion"`
				Runs       int    `json:"latest_check_runs_count"`
				App        struct {
					Slug string `json:"slug"`
					Name string `json:"name"`
				} `json:"app"`
			} `json:"check_suites"`
		}
		if err := c.call(ctx, http.MethodGet, base+"/check-suites"+page(n), token, nil, &resp); err != nil {
			return nil, checkAccess(err)
		}
		for _, s := range resp.Suites {
			name := s.App.Name
			switch {
			case s.Status != "completed":
				// Every installed app that may write checks gets a suite,
				// and most never put a run in it.
				if s.Runs > 0 || s.App.Slug == "github-actions" {
					out = append(out, Check{Name: name, State: CheckPending, URL: commitPage})
				}
			case conclusion(s.Conclusion) == CheckFailed:
				out = append(out, Check{Name: name, State: CheckFailed, URL: commitPage})
			}
		}
		if len(resp.Suites) < 100 {
			break
		}
	}
	return out, nil
}

// conclusion is how a finished GitHub check counts: skipped and neutral ones
// ran nothing that could fail.
func conclusion(c string) CheckState {
	switch c {
	case "success", "neutral", "skipped":
		return CheckPassed
	}
	return CheckFailed
}

func checkAccess(err error) error {
	if strings.Contains(err.Error(), "403") && strings.Contains(err.Error(), "not accessible") {
		return fmt.Errorf("%w: %w", ErrNoCheckAccess, err)
	}
	return err
}

// Checks returns every commit status of a commit of repo, and on GitLab the
// jobs and pipelines too, leaving out Slipway's own statuses.
func (f *Forge) Checks(ctx context.Context, repo, sha string) ([]Check, error) {
	out, err := f.checks(ctx, repo, sha)
	return clean(out), err
}

func (f *Forge) checks(ctx context.Context, repo, sha string) ([]Check, error) {
	switch f.Provider {
	case GitLab:
		return f.gitlabChecks(ctx, repo, sha)
	case Gitea:
		return f.giteaChecks(ctx, repo, sha)
	}
	return f.bitbucketChecks(ctx, repo, sha)
}

func (f *Forge) gitlabChecks(ctx context.Context, repo, sha string) ([]Check, error) {
	var out []Check
	for n := 1; n <= maxCheckPages; n++ {
		var statuses []struct {
			Name         string `json:"name"`
			Status       string `json:"status"`
			TargetURL    string `json:"target_url"`
			AllowFailure bool   `json:"allow_failure"`
		}
		path := f.project(repo) + "/repository/commits/" + url.PathEscape(sha) + "/statuses?per_page=100&page=" + strconv.Itoa(n)
		if err := f.call(ctx, http.MethodGet, path, nil, &statuses); err != nil {
			return nil, err
		}
		for _, s := range statuses {
			if own(s.Name) {
				continue
			}
			st := gitlabState(s.Status)
			// An optional job nobody started is not one that did not pass.
			if s.Status == "manual" && s.AllowFailure {
				st = CheckPassed
			}
			out = append(out, Check{Name: s.Name, State: st, URL: s.TargetURL})
		}
		if len(statuses) < 100 {
			break
		}
	}

	// Jobs say how CI went. A pipeline adds what no job can: that its
	// configuration was wrong, so none were made. Its own status is not used
	// otherwise, as statuses Slipway sets can be counted into it.
	var pipelines []struct {
		ID     int64  `json:"id"`
		Status string `json:"status"`
		Source string `json:"source"`
		WebURL string `json:"web_url"`
	}
	if err := f.call(ctx, http.MethodGet, f.project(repo)+"/pipelines?per_page=100&sha="+url.QueryEscape(sha), nil, &pipelines); err != nil {
		return nil, err
	}
	jobs := len(out)
	for _, p := range pipelines {
		if p.Source == "external" {
			continue // made of statuses set from outside, listed above
		}
		switch {
		case jobs == 0:
			out = append(out, Check{Name: "pipeline", State: gitlabState(p.Status), URL: p.WebURL})
		case p.Status == "failed":
			var one struct {
				Errors string `json:"yaml_errors"`
			}
			if err := f.call(ctx, http.MethodGet, f.project(repo)+"/pipelines/"+strconv.FormatInt(p.ID, 10), nil, &one); err != nil {
				return nil, err
			}
			if one.Errors != "" {
				out = append(out, Check{Name: "pipeline", State: CheckFailed, URL: p.WebURL})
			}
		}
	}
	return out, nil
}

// gitlabState is how a job or pipeline status of GitLab counts.
func gitlabState(s string) CheckState {
	switch s {
	case "success", "skipped":
		return CheckPassed
	case "failed", "canceled":
		return CheckFailed
	}
	// created, waiting_for_resource, preparing, pending, running, manual,
	// scheduled and canceling: not done.
	return CheckPending
}

func (f *Forge) giteaChecks(ctx context.Context, repo, sha string) ([]Check, error) {
	var out []Check
	for n := 1; n <= maxCheckPages; n++ {
		var resp struct {
			Statuses []struct {
				Context string `json:"context"`
				// Gitea and Forgejo name it status.
				Status    string `json:"status"`
				State     string `json:"state"`
				TargetURL string `json:"target_url"`
			} `json:"statuses"`
		}
		path := f.project(repo) + "/commits/" + url.PathEscape(sha) + "/status?limit=50&page=" + strconv.Itoa(n)
		if err := f.call(ctx, http.MethodGet, path, nil, &resp); err != nil {
			return nil, err
		}
		for _, s := range resp.Statuses {
			if own(s.Context) {
				continue
			}
			st := CheckFailed
			switch cmpState(s.Status, s.State) {
			case "success", "skipped":
				st = CheckPassed
			case "pending":
				st = CheckPending
			}
			link := s.TargetURL
			if strings.HasPrefix(link, "/") {
				link = f.Base + link // Gitea Actions gives a path
			}
			out = append(out, Check{Name: s.Context, State: st, URL: link})
		}
		if len(resp.Statuses) < 50 {
			break
		}
	}
	return out, nil
}

func cmpState(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func (f *Forge) bitbucketChecks(ctx context.Context, repo, sha string) ([]Check, error) {
	var out []Check
	next := f.api() + f.project(repo) + "/commit/" + url.PathEscape(sha) + "/statuses?pagelen=100"
	for n := 0; n < maxCheckPages && next != ""; n++ {
		var resp struct {
			Values []struct {
				Key   string `json:"key"`
				Name  string `json:"name"`
				State string `json:"state"`
				URL   string `json:"url"`
			} `json:"values"`
			Next string `json:"next"`
		}
		if err := f.callURL(ctx, http.MethodGet, next, nil, &resp); err != nil {
			return nil, err
		}
		for _, s := range resp.Values {
			if own(s.Key) || own(s.Name) {
				continue
			}
			st := CheckFailed
			switch s.State {
			case "SUCCESSFUL":
				st = CheckPassed
			case "INPROGRESS":
				st = CheckPending
			}
			name := s.Name
			if name == "" {
				name = s.Key
			}
			out = append(out, Check{Name: name, State: st, URL: s.URL})
		}
		next = resp.Next
		if !strings.HasPrefix(next, f.api()+"/") {
			next = "" // only ever follow links to the API itself
		}
	}
	return out, nil
}
