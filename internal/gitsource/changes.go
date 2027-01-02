package gitsource

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// What changed, asked of a host's API, for the services that watch paths:
// where a delivery does not say, or not all of it. See
// docs/adr/0050-watch-paths.md.
//
// Every function here lists all the files or fails: a list cut short would
// look like paths that did not change. ErrPartialChanges means the host did
// not give them all.
var ErrPartialChanges = errors.New("the host did not list every changed file")

const (
	// githubCompareFiles is the most files GitHub's comparison names.
	githubCompareFiles = 300
	// githubRequestFiles is the most files GitHub lists for a pull request.
	githubRequestFiles = 3000
	// maxChangedFiles is where DokForge stops counting on other hosts, which
	// have limits of their own that they do not always state.
	maxChangedFiles = 1000
	maxFilePages    = 100
)

// Compare lists the files that differ between two commits of owner/repo,
// when to is ahead of from: a force push that dropped commits cannot be told
// from GitHub's comparison, so it fails.
func (c *StatusClient) Compare(ctx context.Context, token, owner, repo, from, to string) ([]string, error) {
	var out struct {
		Status string       `json:"status"`
		Files  []githubFile `json:"files"`
	}
	path := fmt.Sprintf("/repos/%s/%s/compare/%s...%s?per_page=1", url.PathEscape(owner), url.PathEscape(repo),
		url.PathEscape(from), url.PathEscape(to))
	if err := c.call(ctx, http.MethodGet, path, token, nil, &out); err != nil {
		return nil, err
	}
	if (out.Status != "ahead" && out.Status != "identical") || len(out.Files) >= githubCompareFiles {
		return nil, ErrPartialChanges
	}
	return githubNames(out.Files), nil
}

// PullRequestFiles lists the files pull request number of owner/repo changes
// against its base branch.
func (c *StatusClient) PullRequestFiles(ctx context.Context, token, owner, repo string, number int) ([]string, error) {
	var all []githubFile
	for page := 1; page <= githubRequestFiles/100; page++ {
		var files []githubFile
		path := fmt.Sprintf("/repos/%s/%s/pulls/%d/files?per_page=100&page=%d", url.PathEscape(owner), url.PathEscape(repo), number, page)
		if err := c.call(ctx, http.MethodGet, path, token, nil, &files); err != nil {
			return nil, err
		}
		all = append(all, files...)
		if len(files) < 100 {
			return githubNames(all), nil
		}
	}
	return nil, ErrPartialChanges
}

// CommitMessage is the message of a commit of owner/repo.
func (c *StatusClient) CommitMessage(ctx context.Context, token, owner, repo, sha string) (string, error) {
	var out struct {
		Commit struct {
			Message string `json:"message"`
		} `json:"commit"`
	}
	path := fmt.Sprintf("/repos/%s/%s/commits/%s?per_page=1", url.PathEscape(owner), url.PathEscape(repo), url.PathEscape(sha))
	err := c.call(ctx, http.MethodGet, path, token, nil, &out)
	return out.Commit.Message, err
}

type githubFile struct {
	Filename string `json:"filename"`
	Previous string `json:"previous_filename"`
}

func githubNames(files []githubFile) []string {
	out := []string{}
	for _, f := range files {
		out = append(out, f.Filename)
		if f.Previous != "" {
			out = append(out, f.Previous)
		}
	}
	return out
}

// PushFiles lists the files a push changed in repo; ok is false when they
// cannot all be known, and the push should then be built. f is nil without a
// token for the host: then only a delivery's own whole list will do.
//
// With a token, GitLab and Bitbucket compare the two commits, which also
// covers a force push. Gitea's and Forgejo's comparison starts at the merge
// base, so it first checks that the push dropped no commits, and then takes
// the delivery's list if it is whole.
func (f *Forge) PushFiles(ctx context.Context, repo string, p Push) (files []string, ok bool, err error) {
	if f == nil {
		return p.Files, p.Listed, nil
	}
	if noCommit(p.Before) || noCommit(p.After) {
		return nil, false, nil
	}
	if f.Provider == Gitea {
		back, err := f.giteaCompare(ctx, repo, p.After, p.Before)
		if err != nil {
			return nil, false, err
		}
		if back.TotalCommits > 0 {
			return nil, false, nil // a force push
		}
		if p.Listed {
			return p.Files, true, nil
		}
	}
	files, err = f.compare(ctx, repo, p.Before, p.After)
	if errors.Is(err, ErrPartialChanges) {
		return nil, false, nil
	}
	return files, err == nil, err
}

// compare lists the files that differ between two commits.
func (f *Forge) compare(ctx context.Context, repo, from, to string) ([]string, error) {
	switch f.Provider {
	case GitLab:
		var out struct {
			Timeout bool         `json:"compare_timeout"`
			Diffs   []gitlabDiff `json:"diffs"`
		}
		q := url.Values{"from": {from}, "to": {to}, "straight": {"true"}}
		if err := f.call(ctx, http.MethodGet, f.project(repo)+"/repository/compare?"+q.Encode(), nil, &out); err != nil {
			return nil, err
		}
		if out.Timeout || len(out.Diffs) >= maxChangedFiles {
			return nil, ErrPartialChanges
		}
		return gitlabNames(out.Diffs), nil
	case Gitea:
		c, err := f.giteaCompare(ctx, repo, from, to)
		if err != nil {
			return nil, err
		}
		return c.names()
	}
	// Bitbucket names the newer commit first; topic=false compares the two
	// trees.
	return f.diffstat(ctx, fmt.Sprintf("%s/diffstat/%s..%s?topic=false&pagelen=500", f.project(repo), url.PathEscape(to), url.PathEscape(from)))
}

// RequestFiles lists the files merge or pull request number changes against
// its target branch.
func (f *Forge) RequestFiles(ctx context.Context, repo string, number int) ([]string, error) {
	if f.Provider == Bitbucket {
		// It redirects to the diffstat of the request's commits.
		return f.diffstat(ctx, fmt.Sprintf("%s/pullrequests/%d/diffstat?pagelen=500", f.project(repo), number))
	}
	out := []string{}
	for page := 1; page <= maxFilePages; page++ {
		var got []string
		var n int
		if f.Provider == GitLab {
			var diffs []gitlabDiff
			path := fmt.Sprintf("%s/merge_requests/%d/diffs?per_page=100&page=%d", f.project(repo), number, page)
			if err := f.call(ctx, http.MethodGet, path, nil, &diffs); err != nil {
				return nil, err
			}
			got, n = gitlabNames(diffs), len(diffs)
		} else {
			var files []githubFile // Gitea names them as GitHub does
			path := fmt.Sprintf("%s/pulls/%d/files?limit=50&page=%d", f.project(repo), number, page)
			if err := f.call(ctx, http.MethodGet, path, nil, &files); err != nil {
				return nil, err
			}
			for _, file := range files {
				got = append(got, file.Filename)
				if file.Previous != "" {
					got = append(got, file.Previous)
				}
			}
			n = len(files)
		}
		// A server may give fewer a page than asked for, so read until one
		// is empty.
		if n == 0 {
			return out, nil
		}
		out = append(out, got...)
		if len(out) >= maxChangedFiles {
			return nil, ErrPartialChanges
		}
	}
	return nil, ErrPartialChanges
}

// CommitMessage is the message of a commit.
func (f *Forge) CommitMessage(ctx context.Context, repo, rev string) (string, error) {
	path := f.project(repo) + "/commit/" + url.PathEscape(rev)
	switch f.Provider {
	case GitLab:
		path = f.project(repo) + "/repository/commits/" + url.PathEscape(rev)
	case Gitea:
		path = f.project(repo) + "/git/commits/" + url.PathEscape(rev)
	}
	var c struct {
		Message string `json:"message"`
		Commit  struct {
			Message string `json:"message"`
		} `json:"commit"`
	}
	if err := f.call(ctx, http.MethodGet, path, nil, &c); err != nil {
		return "", err
	}
	if f.Provider == Gitea {
		return c.Commit.Message, nil
	}
	return c.Message, nil
}

type gitlabDiff struct {
	Old string `json:"old_path"`
	New string `json:"new_path"`
}

func gitlabNames(diffs []gitlabDiff) []string {
	out := []string{}
	for _, d := range diffs {
		out = append(out, d.New)
		if d.Old != "" && d.Old != d.New {
			out = append(out, d.Old)
		}
	}
	return out
}

// giteaComparison is Gitea's and Forgejo's answer: files by commit, and
// from Forgejo also all together.
type giteaComparison struct {
	TotalCommits int `json:"total_commits"`
	Commits      []struct {
		Files []githubFile `json:"files"`
	} `json:"commits"`
	Files []githubFile `json:"files"`
}

func (f *Forge) giteaCompare(ctx context.Context, repo, from, to string) (giteaComparison, error) {
	var out giteaComparison
	err := f.call(ctx, http.MethodGet, f.project(repo)+"/compare/"+url.PathEscape(from)+"..."+url.PathEscape(to), nil, &out)
	return out, err
}

func (c giteaComparison) names() ([]string, error) {
	if len(c.Commits) < c.TotalCommits {
		return nil, ErrPartialChanges
	}
	out := githubNames(c.Files)
	for _, commit := range c.Commits {
		// A server too old to list a commit's files leaves them out.
		if commit.Files == nil && len(c.Files) == 0 {
			return nil, ErrPartialChanges
		}
		out = append(out, githubNames(commit.Files)...)
	}
	if len(out) >= maxChangedFiles {
		return nil, ErrPartialChanges
	}
	return out, nil
}

// diffstat reads Bitbucket's paged list of changed files.
func (f *Forge) diffstat(ctx context.Context, path string) ([]string, error) {
	type file struct {
		Path string `json:"path"`
	}
	out := []string{}
	next := f.api() + path
	for page := 0; page < maxFilePages; page++ {
		var resp struct {
			Values []struct {
				Old *file `json:"old"`
				New *file `json:"new"`
			} `json:"values"`
			Next string `json:"next"`
		}
		if err := f.callURL(ctx, http.MethodGet, next, nil, &resp); err != nil {
			return nil, err
		}
		for _, v := range resp.Values {
			if v.New != nil {
				out = append(out, v.New.Path)
			}
			if v.Old != nil && (v.New == nil || v.Old.Path != v.New.Path) {
				out = append(out, v.Old.Path)
			}
		}
		if len(out) >= maxChangedFiles {
			return nil, ErrPartialChanges
		}
		if resp.Next == "" {
			return out, nil
		}
		// Only ever follow links to the API itself, with the token.
		if !strings.HasPrefix(resp.Next, f.api()+"/") {
			return nil, ErrPartialChanges
		}
		next = resp.Next
	}
	return nil, fmt.Errorf("%w: more than %s pages", ErrPartialChanges, strconv.Itoa(maxFilePages))
}

// RequestState is how a merge or pull request is now.
type RequestState struct {
	// Closed is true once it is closed or merged.
	Closed bool
	// Head is its newest commit: a short hash on Bitbucket, empty if the host
	// does not say.
	Head string
}

// At reports whether the request's newest commit is commit.
func (r RequestState) At(commit string) bool {
	return r.Head != "" && strings.HasPrefix(commit, r.Head)
}

// PullRequest asks how a pull request of owner/repo is now.
func (c *StatusClient) PullRequest(ctx context.Context, token, owner, repo string, number int) (RequestState, error) {
	var out pullState
	path := fmt.Sprintf("/repos/%s/%s/pulls/%d", url.PathEscape(owner), url.PathEscape(repo), number)
	err := c.call(ctx, http.MethodGet, path, token, nil, &out)
	return out.state(), err
}

// pullState is a pull request as GitHub and Gitea describe it.
type pullState struct {
	State string `json:"state"`
	Head  struct {
		SHA string `json:"sha"`
	} `json:"head"`
}

func (p pullState) state() RequestState {
	return RequestState{Closed: p.State == "closed", Head: p.Head.SHA}
}

// Request asks how a merge or pull request of the repository is now.
func (f *Forge) Request(ctx context.Context, repo string, number int) (RequestState, error) {
	switch f.Provider {
	case GitLab:
		var out struct {
			State string `json:"state"`
			SHA   string `json:"sha"`
		}
		err := f.call(ctx, http.MethodGet, fmt.Sprintf("%s/merge_requests/%d", f.project(repo), number), nil, &out)
		return RequestState{Closed: out.State == "closed" || out.State == "merged", Head: out.SHA}, err
	case Gitea:
		var out pullState
		err := f.call(ctx, http.MethodGet, fmt.Sprintf("%s/pulls/%d", f.project(repo), number), nil, &out)
		return out.state(), err
	}
	var out struct {
		State  string `json:"state"`
		Source struct {
			Commit struct {
				Hash string `json:"hash"`
			} `json:"commit"`
		} `json:"source"`
	}
	err := f.call(ctx, http.MethodGet, fmt.Sprintf("%s/pullrequests/%d", f.project(repo), number), nil, &out)
	return RequestState{Closed: out.State == "MERGED" || out.State == "DECLINED" || out.State == "SUPERSEDED", Head: out.Source.Commit.Hash}, err
}
