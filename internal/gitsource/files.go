package gitsource

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
)

// ErrNoFile is returned when a repository has no such file at a commit, or
// it cannot be read without a token.
var ErrNoFile = errors.New("no such file in the repository at that commit, or the repository is private")

// MaxFileSize bounds a file ReadFile reads.
const MaxFileSize = 1 << 20

// rawGitHub serves public GitHub files without the API's rate limit of 60
// requests an hour; tests replace it.
var rawGitHub = "https://raw.githubusercontent.com"

// bitbucketAPI is Bitbucket Cloud's API; tests replace it.
var bitbucketAPI = "https://api.bitbucket.org/2.0"

// ReadFile reads one file of a repository at a commit. A directory is
// ErrNoFile.
func ReadFile(ctx context.Context, hc *http.Client, api, repo, commit, name, token string) ([]byte, error) {
	content, err := readFile(ctx, hc, api, repo, commit, name, token)
	if err == nil && isListing(content, strings.Trim(name, "/")) {
		return nil, ErrNoFile
	}
	return content, err
}

// isListing reports whether content is what the APIs of GitHub and Bitbucket
// answer for a directory, a listing in JSON, rather than a file's content.
func isListing(content []byte, dir string) bool {
	type entry struct {
		Type string `json:"type"`
		Path string `json:"path"`
	}
	var entries []entry
	kinds := []string{"file", "dir", "symlink", "submodule"}
	if json.Unmarshal(content, &entries) != nil {
		var page struct {
			Values []entry `json:"values"`
		}
		if json.Unmarshal(content, &page) != nil {
			return false
		}
		entries, kinds = page.Values, []string{"commit_file", "commit_directory"}
	}
	return len(entries) > 0 && !slices.ContainsFunc(entries, func(e entry) bool {
		return !slices.Contains(kinds, e.Type) || !strings.HasPrefix(e.Path, dir+"/")
	})
}

// readFile reads a file: for github.com,
// through the GitHub API (or the API api names) with a token and from
// raw.githubusercontent.com without one; for bitbucket.org, through its
// API; elsewhere, through the raw file URLs of GitLab and of Gitea and
// Forgejo. token, if not empty, reaches
// private repositories. See docs/adr/0019-compose.md.
func readFile(ctx context.Context, hc *http.Client, api, repo, commit, name, token string) ([]byte, error) {
	if hc == nil {
		hc = DefaultClient
	}
	u, err := url.Parse(repo)
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("repository %q is not a URL", repo)
	}
	repoPath := strings.TrimSuffix(strings.Trim(u.Path, "/"), ".git")
	name = strings.TrimPrefix(name, "/")
	escaped := escapePath(name)
	if strings.EqualFold(u.Host, "github.com") {
		if api == "" {
			api = "https://api.github.com"
		}
		owner, r, ok := strings.Cut(repoPath, "/")
		if !ok {
			return nil, fmt.Errorf("repository %q is not owner/name", repo)
		}
		if token == "" {
			return get(ctx, hc, fmt.Sprintf("%s/%s/%s/%s/%s", rawGitHub, url.PathEscape(owner), url.PathEscape(r),
				url.PathEscape(commit), escaped), func(*http.Request) {})
		}
		target := fmt.Sprintf("%s/repos/%s/%s/contents/%s?ref=%s", strings.TrimSuffix(api, "/"),
			url.PathEscape(owner), url.PathEscape(r), escaped, url.QueryEscape(commit))
		return get(ctx, hc, target, func(req *http.Request) {
			req.Header.Set("Accept", "application/vnd.github.raw+json")
			req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
			if token != "" {
				req.Header.Set("Authorization", "Bearer "+token)
			}
		})
	}
	if strings.EqualFold(u.Host, "bitbucket.org") {
		target := fmt.Sprintf("%s/repositories/%s/src/%s/%s", bitbucketAPI, escapePath(repoPath), url.PathEscape(commit), escaped)
		return get(ctx, hc, target, func(req *http.Request) {
			if token != "" {
				req.Header.Set("Authorization", "Bearer "+token)
			}
		})
	}
	base := u.Scheme + "://" + u.Host + "/" + repoPath
	var last error = ErrNoFile
	for _, target := range []string{
		base + "/-/raw/" + url.PathEscape(commit) + "/" + escaped,      // GitLab
		base + "/raw/commit/" + url.PathEscape(commit) + "/" + escaped, // Gitea, Forgejo
	} {
		content, err := get(ctx, hc, target, func(req *http.Request) {
			if token != "" {
				req.SetBasicAuth("oauth2", token)
			}
		})
		if err == nil {
			return content, nil
		}
		if !errors.Is(err, ErrNoFile) {
			last = err
		}
	}
	return nil, last
}

func escapePath(p string) string {
	parts := strings.Split(p, "/")
	for i, s := range parts {
		parts[i] = url.PathEscape(s)
	}
	return strings.Join(parts, "/")
}

func get(ctx context.Context, hc *http.Client, target string, prepare func(*http.Request)) ([]byte, error) {
	return again(ctx, func() ([]byte, error) { return getOnce(ctx, hc, target, prepare) })
}

func getOnce(ctx context.Context, hc *http.Client, target string, prepare func(*http.Request)) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "dokforge")
	prepare(req)
	resp, err := hc.Do(req)
	if err != nil {
		return nil, unreached(err)
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return nil, ErrNoFile
	case resp.StatusCode != http.StatusOK:
		return nil, refused(req.URL.Host, resp)
	case strings.HasPrefix(resp.Header.Get("Content-Type"), "text/html"):
		// A sign-in page or the host's own 404 page, not the file.
		return nil, ErrNoFile
	}
	content, err := io.ReadAll(io.LimitReader(resp.Body, MaxFileSize+1))
	if err != nil {
		return nil, unreached(err)
	}
	if len(content) > MaxFileSize {
		return nil, fmt.Errorf("the file is larger than %d bytes", MaxFileSize)
	}
	return content, nil
}
