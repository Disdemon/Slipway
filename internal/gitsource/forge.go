package gitsource

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Git hosts besides GitHub. See docs/adr/0035-git-hosts.md.
const (
	GitLab    = "gitlab"
	Gitea     = "gitea" // Gitea and Forgejo
	Bitbucket = "bitbucket"
	GitHub    = "github"
)

// Forge talks to the API of a GitLab, Gitea or Forgejo host, or of
// Bitbucket Cloud, as an access token. A repository is named by its path
// there: group/sub/project, owner/name or workspace/slug.
type Forge struct {
	Provider string
	// Base is the host's web address, such as https://gitlab.com.
	Base  string
	Token string
	HTTP  *http.Client
	// API overrides the API's address, for tests.
	API string
}

func (f *Forge) api() string {
	if f.API != "" {
		return strings.TrimSuffix(f.API, "/")
	}
	switch f.Provider {
	case GitLab:
		return f.Base + "/api/v4"
	case Gitea:
		return f.Base + "/api/v1"
	}
	return "https://api.bitbucket.org/2.0"
}

// Name is the host's name for people.
func (f *Forge) Name() string {
	switch f.Provider {
	case GitLab:
		return "GitLab"
	case Gitea:
		return "Gitea"
	}
	return "Bitbucket"
}

// project is how a repository is named in API paths.
func (f *Forge) project(repo string) string {
	if f.Provider == GitLab {
		return "/projects/" + url.PathEscape(repo)
	}
	if f.Provider == Gitea {
		return "/repos/" + escapePath(repo)
	}
	return "/repositories/" + escapePath(repo)
}

// Account checks the token and returns who it acts as.
func (f *Forge) Account(ctx context.Context, workspace string) (string, error) {
	switch f.Provider {
	case GitLab:
		var u struct {
			Username string `json:"username"`
		}
		err := f.call(ctx, http.MethodGet, "/user", nil, &u)
		return u.Username, err
	case Gitea:
		var u struct {
			Login string `json:"login"`
		}
		err := f.call(ctx, http.MethodGet, "/user", nil, &u)
		return u.Login, err
	}
	// A workspace access token has no user of its own.
	var page struct {
		Values []json.RawMessage `json:"values"`
	}
	err := f.call(ctx, http.MethodGet, "/repositories/"+url.PathEscape(workspace)+"?pagelen=1", nil, &page)
	if err != nil {
		return "", err
	}
	return workspace, nil
}

// Repos lists the repositories the token reaches, most recently changed
// first, at most 1000. A Bitbucket token lists its workspace's.
func (f *Forge) Repos(ctx context.Context, workspace string) ([]Repository, error) {
	var out []Repository
	switch f.Provider {
	case GitLab:
		for page := 1; page <= 10; page++ {
			var items []struct {
				Path       string     `json:"path_with_namespace"`
				HTTPURL    string     `json:"http_url_to_repo"`
				WebURL     string     `json:"web_url"`
				Branch     string     `json:"default_branch"`
				Visibility string     `json:"visibility"`
				Activity   *time.Time `json:"last_activity_at"`
			}
			q := "/projects?membership=true&simple=true&archived=false&order_by=last_activity_at&per_page=100&page=" + strconv.Itoa(page)
			if err := f.call(ctx, http.MethodGet, q, nil, &items); err != nil {
				return nil, err
			}
			for _, p := range items {
				out = append(out, Repository{FullName: p.Path, CloneURL: p.HTTPURL, HTMLURL: p.WebURL, DefaultBranch: p.Branch,
					Private: p.Visibility != "public", PushedAt: p.Activity})
			}
			if len(items) < 100 {
				break
			}
		}
	case Gitea:
		for page := 1; page <= 20; page++ {
			var items []struct {
				FullName string     `json:"full_name"`
				CloneURL string     `json:"clone_url"`
				HTMLURL  string     `json:"html_url"`
				Branch   string     `json:"default_branch"`
				Private  bool       `json:"private"`
				Updated  *time.Time `json:"updated_at"`
				Archived bool       `json:"archived"`
			}
			if err := f.call(ctx, http.MethodGet, "/user/repos?limit=50&page="+strconv.Itoa(page), nil, &items); err != nil {
				return nil, err
			}
			for _, r := range items {
				if !r.Archived {
					out = append(out, Repository{FullName: r.FullName, CloneURL: r.CloneURL, HTMLURL: r.HTMLURL, DefaultBranch: r.Branch,
						Private: r.Private, PushedAt: r.Updated})
				}
			}
			if len(items) < 50 {
				break
			}
		}
	default:
		next := f.api() + "/repositories/" + url.PathEscape(workspace) + "?pagelen=100&sort=-updated_on"
		for page := 0; page < 10 && next != ""; page++ {
			var resp struct {
				Values []struct {
					FullName   string     `json:"full_name"`
					Private    bool       `json:"is_private"`
					Updated    *time.Time `json:"updated_on"`
					MainBranch *struct {
						Name string `json:"name"`
					} `json:"mainbranch"`
					Links struct {
						HTML struct {
							Href string `json:"href"`
						} `json:"html"`
					} `json:"links"`
				} `json:"values"`
				Next string `json:"next"`
			}
			if err := f.callURL(ctx, http.MethodGet, next, nil, &resp); err != nil {
				return nil, err
			}
			for _, r := range resp.Values {
				branch := ""
				if r.MainBranch != nil {
					branch = r.MainBranch.Name
				}
				out = append(out, Repository{FullName: r.FullName, CloneURL: "https://bitbucket.org/" + r.FullName + ".git",
					HTMLURL: r.Links.HTML.Href, DefaultBranch: branch, Private: r.Private, PushedAt: r.Updated})
			}
			next = resp.Next
			if !strings.HasPrefix(next, f.api()+"/") {
				next = "" // only ever follow links to the API itself
			}
		}
	}
	return out, nil
}

// EnsureHook makes sure the repository has DokForge's webhook at hookURL,
// sending pushes and merge or pull requests signed with secret, and returns
// its ID. A webhook already at hookURL is updated rather than added again.
func (f *Forge) EnsureHook(ctx context.Context, repo, hookURL, secret string) (string, error) {
	id, err := f.findHook(ctx, repo, hookURL)
	if err != nil {
		return "", err
	}
	var body any
	switch f.Provider {
	case GitLab:
		body = map[string]any{"url": hookURL, "token": secret, "push_events": true, "merge_requests_events": true,
			"pipeline_events": true, "tag_push_events": false, "enable_ssl_verification": true, "name": "DokForge", "description": "Deploys pushes and previews merge requests"}
	case Gitea:
		body = map[string]any{"type": "gitea", "active": true, "events": []string{"push", "pull_request", "status"},
			"config": map[string]string{"url": hookURL, "content_type": "json", "secret": secret}}
	default:
		body = map[string]any{"description": "DokForge", "url": hookURL, "active": true, "secret": secret,
			"events": []string{"repo:push", "pullrequest:created", "pullrequest:updated", "pullrequest:fulfilled", "pullrequest:rejected",
				"repo:commit_status_created", "repo:commit_status_updated"}}
	}
	path := f.project(repo) + "/hooks"
	var out struct {
		ID  json.Number `json:"id"`
		UID string      `json:"uuid"`
	}
	if id != "" {
		method := http.MethodPut
		if f.Provider == Gitea {
			method = http.MethodPatch
		}
		return id, f.call(ctx, method, path+"/"+url.PathEscape(id), body, nil)
	}
	if err := f.call(ctx, http.MethodPost, path, body, &out); err != nil {
		return "", err
	}
	if out.UID != "" {
		return out.UID, nil
	}
	return out.ID.String(), nil
}

// sameHook reports whether a webhook found at a host is the one for hookURL.
// Its path names the connection, which no other DokForge has. The address before
// it changes when the dashboard gets another: a second webhook beside the old
// one would deploy every push twice.
func sameHook(found, hookURL string) bool {
	if found == hookURL {
		return true
	}
	a, errA := url.Parse(found)
	b, errB := url.Parse(hookURL)
	return errA == nil && errB == nil && len(b.Path) > 1 && a.Path == b.Path
}

// findHook returns the ID of the repository's webhook for hookURL, or "".
func (f *Forge) findHook(ctx context.Context, repo, hookURL string) (string, error) {
	path := f.project(repo) + "/hooks"
	switch f.Provider {
	case GitLab:
		var hooks []struct {
			ID  int64  `json:"id"`
			URL string `json:"url"`
		}
		if err := f.call(ctx, http.MethodGet, path+"?per_page=100", nil, &hooks); err != nil {
			return "", err
		}
		for _, h := range hooks {
			if sameHook(h.URL, hookURL) {
				return strconv.FormatInt(h.ID, 10), nil
			}
		}
	case Gitea:
		var hooks []struct {
			ID     int64             `json:"id"`
			Config map[string]string `json:"config"`
		}
		if err := f.call(ctx, http.MethodGet, path+"?limit=50", nil, &hooks); err != nil {
			return "", err
		}
		for _, h := range hooks {
			if sameHook(h.Config["url"], hookURL) {
				return strconv.FormatInt(h.ID, 10), nil
			}
		}
	default:
		var page struct {
			Values []struct {
				UID string `json:"uuid"`
				URL string `json:"url"`
			} `json:"values"`
		}
		if err := f.call(ctx, http.MethodGet, path+"?pagelen=100", nil, &page); err != nil {
			return "", err
		}
		for _, h := range page.Values {
			if sameHook(h.URL, hookURL) {
				return h.UID, nil
			}
		}
	}
	return "", nil
}

// DeleteHook removes a webhook; one already gone is not an error.
func (f *Forge) DeleteHook(ctx context.Context, repo, id string) error {
	err := f.call(ctx, http.MethodDelete, f.project(repo)+"/hooks/"+url.PathEscape(id), nil, nil)
	if errors.Is(err, errGone) {
		return nil
	}
	return err
}

// SetStatus sets a commit status. ref is the branch, which Bitbucket and
// GitLab use to show it on a merge or pull request; target is where the
// status links to.
func (f *Forge) SetStatus(ctx context.Context, repo, sha, ref, target string, st Status) error {
	desc := st.Description
	if r := []rune(desc); len(r) > 250 {
		desc = string(r[:249]) + "…"
	}
	path := f.project(repo)
	switch f.Provider {
	case GitLab:
		state := map[string]string{StatusPending: "running", StatusSuccess: "success", StatusFailure: "failed", StatusError: "failed"}[st.State]
		body := map[string]string{"state": state, "name": st.Context, "description": desc, "ref": ref}
		if target != "" {
			body["target_url"] = target
		}
		err := f.call(ctx, http.MethodPost, path+"/statuses/"+url.PathEscape(sha), body, nil)
		if err != nil && strings.Contains(err.Error(), "Cannot transition status") {
			return nil // GitLab keeps a status in the state it is already in
		}
		return err
	case Gitea:
		body := map[string]string{"state": st.State, "context": st.Context, "description": desc}
		if target != "" {
			body["target_url"] = target
		}
		return f.call(ctx, http.MethodPost, path+"/statuses/"+url.PathEscape(sha), body, nil)
	}
	state := map[string]string{StatusPending: "INPROGRESS", StatusSuccess: "SUCCESSFUL", StatusFailure: "FAILED", StatusError: "FAILED"}[st.State]
	key := st.Context
	if len(key) > 40 {
		key = key[:40]
	}
	body := map[string]string{"key": key, "name": st.Context, "state": state, "description": desc, "refname": ref, "url": target}
	if target == "" {
		body["url"] = f.Base + "/" + repo + "/commits/" + sha
	}
	return f.call(ctx, http.MethodPost, path+"/commit/"+url.PathEscape(sha)+"/statuses/build", body, nil)
}

// Comment writes a comment on merge or pull request number: it edits the
// comment with ID id, or posts a new one if id is 0 or that comment is gone.
// It returns the comment's ID.
func (f *Forge) Comment(ctx context.Context, repo string, number int, id int64, text string) (int64, error) {
	if r := []rune(text); len(r) > 60000 {
		text = string(r[:60000]) + "…"
	}
	path := f.project(repo)
	var create, edit string
	var body any = map[string]string{"body": text}
	editMethod := http.MethodPut
	switch f.Provider {
	case GitLab:
		create = fmt.Sprintf("%s/merge_requests/%d/notes", path, number)
		edit = fmt.Sprintf("%s/%d", create, id)
	case Gitea:
		create = fmt.Sprintf("%s/issues/%d/comments", path, number)
		edit = fmt.Sprintf("%s/issues/comments/%d", path, id)
		editMethod = http.MethodPatch
	default:
		create = fmt.Sprintf("%s/pullrequests/%d/comments", path, number)
		edit = fmt.Sprintf("%s/%d", create, id)
		body = map[string]any{"content": map[string]string{"raw": text}}
	}
	var out struct {
		ID int64 `json:"id"`
	}
	if id != 0 {
		err := f.call(ctx, editMethod, edit, body, &out)
		if !errors.Is(err, errGone) {
			return id, err
		}
	}
	if err := f.call(ctx, http.MethodPost, create, body, &out); err != nil {
		return 0, err
	}
	return out.ID, nil
}

// CanWrite reports whether a user can push to the repository: user is a
// login on Gitea, and the user's ID on GitLab and Bitbucket (account_id).
func (f *Forge) CanWrite(ctx context.Context, repo, user string) (bool, error) {
	switch f.Provider {
	case GitLab:
		var m struct {
			AccessLevel int `json:"access_level"`
		}
		err := f.call(ctx, http.MethodGet, f.project(repo)+"/members/all/"+url.PathEscape(user), nil, &m)
		if errors.Is(err, errGone) {
			return false, nil
		}
		return err == nil && m.AccessLevel >= 30, err // Developer and above push
	case Gitea:
		var p struct {
			Permission string `json:"permission"`
		}
		err := f.call(ctx, http.MethodGet, f.project(repo)+"/collaborators/"+url.PathEscape(user)+"/permission", nil, &p)
		if errors.Is(err, errGone) {
			return false, nil
		}
		return err == nil && (p.Permission == "write" || p.Permission == "admin" || p.Permission == "owner"), err
	}
	// Bitbucket: the effective permissions of the repository's users, which
	// needs a token with admin rights on it.
	ws, slug, _ := strings.Cut(repo, "/")
	var page struct {
		Values []struct {
			Permission string `json:"permission"`
		} `json:"values"`
	}
	q := url.Values{"q": {fmt.Sprintf(`user.account_id="%s"`, strings.ReplaceAll(user, `"`, ""))}}
	path := fmt.Sprintf("/workspaces/%s/permissions/repositories/%s?%s", url.PathEscape(ws), url.PathEscape(slug), q.Encode())
	if err := f.call(ctx, http.MethodGet, path, nil, &page); err != nil {
		return false, err
	}
	for _, v := range page.Values {
		if v.Permission == "write" || v.Permission == "admin" {
			return true, nil
		}
	}
	return false, nil
}

// Commit returns the full hash of a commit given by a short hash or a
// branch: Bitbucket's pull request events carry short ones.
func (f *Forge) Commit(ctx context.Context, repo, rev string) (string, error) {
	var c struct {
		Hash string `json:"hash"`
		ID   string `json:"id"`
		SHA  string `json:"sha"`
	}
	var path string
	switch f.Provider {
	case GitLab:
		path = f.project(repo) + "/repository/commits/" + url.PathEscape(rev)
	case Gitea:
		path = f.project(repo) + "/git/commits/" + url.PathEscape(rev)
	default:
		path = f.project(repo) + "/commit/" + url.PathEscape(rev)
	}
	if err := f.call(ctx, http.MethodGet, path, nil, &c); err != nil {
		return "", err
	}
	for _, h := range []string{c.Hash, c.ID, c.SHA} {
		if len(h) == 40 {
			return h, nil
		}
	}
	return "", fmt.Errorf("%s gave no full commit for %s", f.Name(), rev)
}

func (f *Forge) call(ctx context.Context, method, path string, in, out any) error {
	return f.callURL(ctx, method, f.api()+path, in, out)
}

func (f *Forge) callURL(ctx context.Context, method, target string, in, out any) error {
	hc := f.HTTP
	if hc == nil {
		hc = DefaultClient
	}
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return err
	}
	switch {
	case f.Token == "":
	case f.Provider == GitLab:
		req.Header.Set("PRIVATE-TOKEN", f.Token)
	case f.Provider == Gitea:
		req.Header.Set("Authorization", "token "+f.Token)
	default:
		req.Header.Set("Authorization", "Bearer "+f.Token)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "dokforge")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return fmt.Errorf("%s answered %s: %w", f.Name(), resp.Status, errGone)
	}
	if resp.StatusCode == http.StatusUnauthorized {
		return fmt.Errorf("%s refused the access token (%s): it is wrong, expired or revoked", f.Name(), resp.Status)
	}
	if resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		return fmt.Errorf("%s answered %s: %s", f.Name(), resp.Status, strings.TrimSpace(string(msg)))
	}
	if out != nil {
		dec := json.NewDecoder(io.LimitReader(resp.Body, 8<<20))
		dec.UseNumber()
		if err := dec.Decode(out); err != nil {
			return fmt.Errorf("read %s's answer: %w", f.Name(), err)
		}
	}
	return nil
}
