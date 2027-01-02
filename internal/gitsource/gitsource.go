// Package gitsource talks to git hosts for dokd: it resolves a branch to its
// commit over git's smart HTTP protocol, checks GitHub webhook signatures and
// reads their events, sets GitHub commit statuses and keeps a pull request
// comment up to date. See docs/adr/0007-builds-from-git.md and
// docs/adr/0009-preview-environments.md.
package gitsource

import (
	"bufio"
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Disdemon/DokForge/internal/netguard"
)

// ErrAccess is returned when a repository does not exist or needs a token
// that was not given or does not work. Git hosts don't tell the two apart.
var ErrAccess = errors.New("the repository does not exist, or it is private and needs a token with read access")

// DefaultClient is used when a nil client is given. A Developer names the
// repository, and its answers are shown, so it reaches nothing on dokd's own
// machine.
var DefaultClient = &http.Client{Timeout: 30 * time.Second, Transport: netguard.Transport(netguard.NoLocal), CheckRedirect: netguard.StayHTTPS}

// ResolveBranch returns the commit a branch points to, as `git ls-remote`
// would. token, if not empty, is sent as the password: of the user
// x-access-token, which GitHub, GitLab, Gitea and Forgejo accept for access
// tokens, or of x-token-auth on Bitbucket.
func ResolveBranch(ctx context.Context, hc *http.Client, repo, branch, token string) (string, error) {
	refs, _, err := readRefs(ctx, hc, repo, token)
	if err != nil {
		return "", err
	}
	sha, ok := refs["refs/heads/"+branch]
	if !ok {
		return "", fmt.Errorf("branch %s does not exist in %s", branch, repo)
	}
	return sha, nil
}

// DefaultBranch returns the branch a repository starts on.
func DefaultBranch(ctx context.Context, hc *http.Client, repo, token string) (string, error) {
	refs, head, err := readRefs(ctx, hc, repo, token)
	switch {
	case err != nil:
		return "", err
	case len(refs) == 0:
		return "", fmt.Errorf("%s has nothing in it yet", repo)
	case head == "":
		return "", fmt.Errorf("%s does not say which branch it starts on", repo)
	}
	return head, nil
}

// Branches returns the names of a repository's branches, in order, and which
// one it starts on.
func Branches(ctx context.Context, hc *http.Client, repo, token string) (names []string, head string, err error) {
	refs, head, err := readRefs(ctx, hc, repo, token)
	if err != nil {
		return nil, "", err
	}
	for ref := range refs {
		if name, ok := strings.CutPrefix(ref, "refs/heads/"); ok {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names, head, nil
}

// readRefs asks a repository for its refs and for the branch it starts on.
func readRefs(ctx context.Context, hc *http.Client, repo, token string) (refs map[string]string, head string, err error) {
	if hc == nil {
		hc = DefaultClient
	}
	refs, err = again(ctx, func() (r map[string]string, err error) {
		r, head, err = readRefsOnce(ctx, hc, repo, token)
		return r, err
	})
	return refs, head, err
}

func readRefsOnce(ctx context.Context, hc *http.Client, repo, token string) (refs map[string]string, head string, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSuffix(repo, "/")+"/info/refs?service=git-upload-pack", nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("User-Agent", "git/dokforge")
	if token != "" {
		req.SetBasicAuth(GitUser(repo), token)
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, "", fmt.Errorf("reach %s: %w", repo, unreached(err))
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusNotFound:
		return nil, "", ErrAccess
	case resp.StatusCode != http.StatusOK:
		return nil, "", refused(repo, resp)
	case resp.Header.Get("Content-Type") != "application/x-git-upload-pack-advertisement":
		return nil, "", fmt.Errorf("%s is not a git repository served over smart HTTP", repo)
	}
	refs, head, err = parseAdvertisement(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return nil, "", fmt.Errorf("read refs of %s: %w", repo, unreached(err))
	}
	return refs, head, nil
}

// GitUser is the user name to send an access token as over git's HTTPS
// protocol.
func GitUser(repo string) string {
	if u, err := url.Parse(repo); err == nil && strings.EqualFold(u.Host, "bitbucket.org") {
		return "x-token-auth"
	}
	return "x-access-token"
}

// parseAdvertisement reads the pkt-lines of an upload-pack ref
// advertisement and returns the refs it lists, and the branch HEAD names.
func parseAdvertisement(r io.Reader) (refs map[string]string, head string, err error) {
	br := bufio.NewReader(r)
	refs = map[string]string{}
	first := true
	flushes := 0
	for flushes < 2 {
		var size [4]byte
		if _, err := io.ReadFull(br, size[:]); err != nil {
			if errors.Is(err, io.EOF) && flushes == 1 {
				return refs, head, nil
			}
			return nil, "", err
		}
		n, err := strconv.ParseUint(string(size[:]), 16, 16)
		if err != nil {
			return nil, "", fmt.Errorf("bad pkt-line length %q", size[:])
		}
		if n == 0 {
			flushes++
			continue
		}
		if n < 4 {
			return nil, "", fmt.Errorf("bad pkt-line length %d", n)
		}
		line := make([]byte, n-4)
		if _, err := io.ReadFull(br, line); err != nil {
			return nil, "", err
		}
		text := strings.TrimSuffix(string(line), "\n")
		if first {
			first = false
			if strings.HasPrefix(text, "# service=") {
				continue
			}
		}
		if i := strings.IndexByte(text, 0); i >= 0 {
			// Capabilities follow the first ref.
			for c := range strings.FieldsSeq(text[i+1:]) {
				if b, ok := strings.CutPrefix(c, "symref=HEAD:refs/heads/"); ok {
					head = b
				}
			}
			text = text[:i]
		}
		sha, name, ok := strings.Cut(text, " ")
		if !ok || len(sha) != 40 || strings.HasSuffix(name, "^{}") {
			continue
		}
		refs[name] = sha
	}
	return refs, head, nil
}

// VerifySignature checks a GitHub webhook's X-Hub-Signature-256 header.
func VerifySignature(secret string, body []byte, header string) bool {
	sig, ok := strings.CutPrefix(header, "sha256=")
	if !ok || secret == "" {
		return false
	}
	got, err := hex.DecodeString(sig)
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return hmac.Equal(got, mac.Sum(nil))
}

// PushEvent is the part of a GitHub push event DokForge reads.
type PushEvent struct {
	Repository struct {
		FullName string `json:"full_name"`
		CloneURL string `json:"clone_url"`
	} `json:"repository"`
	Ref        string `json:"ref"`
	Before     string `json:"before"`
	After      string `json:"after"`
	Created    bool   `json:"created"`
	Deleted    bool   `json:"deleted"`
	Forced     bool   `json:"forced"`
	HeadCommit *struct {
		Message string `json:"message"`
	} `json:"head_commit"`
	Commits []payloadCommit `json:"commits"`
	// TotalCommits is Gitea's and Forgejo's count of the commits pushed.
	TotalCommits int `json:"total_commits"`
}

// Title is the first line of the pushed commit's message.
func (e PushEvent) Title() string {
	if e.HeadCommit == nil {
		return ""
	}
	title, _, _ := strings.Cut(e.HeadCommit.Message, "\n")
	return strings.TrimSpace(title)
}

// PullRequestEvent is the part of a GitHub pull_request event DokForge reads.
type PullRequestEvent struct {
	Action      string `json:"action"`
	Number      int    `json:"number"`
	PullRequest struct {
		Title   string `json:"title"`
		HTMLURL string `json:"html_url"`
		Merged  bool   `json:"merged"`
		User    struct {
			Login string `json:"login"`
		} `json:"user"`
		Head struct {
			Ref  string `json:"ref"`
			SHA  string `json:"sha"`
			Repo *struct {
				FullName string `json:"full_name"`
			} `json:"repo"`
		} `json:"head"`
		Base struct {
			Ref  string `json:"ref"`
			Repo struct {
				FullName string `json:"full_name"`
			} `json:"repo"`
		} `json:"base"`
	} `json:"pull_request"`
}

// FromFork reports whether the pull request's head is in another
// repository than its base, or in one that was deleted.
func (e PullRequestEvent) FromFork() bool {
	head := e.PullRequest.Head.Repo
	return head == nil || !strings.EqualFold(head.FullName, e.PullRequest.Base.Repo.FullName)
}

// Commit status states.
const (
	StatusPending = "pending"
	StatusSuccess = "success"
	StatusFailure = "failure"
	StatusError   = "error"
)

// Status is a commit status.
type Status struct {
	State       string `json:"state"`
	Description string `json:"description,omitempty"`
	Context     string `json:"context"`
}

// StatusClient sets commit statuses and writes pull request comments through
// the GitHub API.
type StatusClient struct {
	// API is the API's base URL; https://api.github.com when empty.
	API  string
	HTTP *http.Client
}

// Set sets a status on a commit of owner/repo.
func (c *StatusClient) Set(ctx context.Context, token, owner, repo, sha string, st Status) error {
	if r := []rune(st.Description); len(r) > 140 {
		st.Description = string(r[:139]) + "…"
	}
	path := fmt.Sprintf("/repos/%s/%s/statuses/%s", url.PathEscape(owner), url.PathEscape(repo), url.PathEscape(sha))
	return c.call(ctx, http.MethodPost, path, token, st, nil)
}

// errGone marks an answer of 404 Not Found.
var errGone = errors.New("not found")

// Comment writes a comment on pull request pr of owner/repo: it edits the
// comment with ID id, or posts a new one if id is 0 or that comment is gone.
// It returns the comment's ID.
func (c *StatusClient) Comment(ctx context.Context, token, owner, repo string, pr int, id int64, body string) (int64, error) {
	if r := []rune(body); len(r) > 60000 {
		body = string(r[:60000]) + "…"
	}
	in := map[string]string{"body": body}
	var out struct {
		ID int64 `json:"id"`
	}
	if id != 0 {
		path := fmt.Sprintf("/repos/%s/%s/issues/comments/%d", url.PathEscape(owner), url.PathEscape(repo), id)
		err := c.call(ctx, http.MethodPatch, path, token, in, &out)
		if !errors.Is(err, errGone) {
			return id, err
		}
	}
	path := fmt.Sprintf("/repos/%s/%s/issues/%d/comments", url.PathEscape(owner), url.PathEscape(repo), pr)
	if err := c.call(ctx, http.MethodPost, path, token, in, &out); err != nil {
		return 0, err
	}
	return out.ID, nil
}

// call makes one GitHub API request with a JSON body, if in is not nil, as
// token, if it is not empty, and decodes the JSON answer into out, if out is
// not nil.
func (c *StatusClient) call(ctx context.Context, method, path, token string, in, out any) error {
	api := c.API
	if api == "" {
		api = "https://api.github.com"
	}
	hc := c.HTTP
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
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimSuffix(api, "/")+path, body)
	if err != nil {
		return err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return fmt.Errorf("GitHub answered %s: %w", resp.Status, errGone)
	}
	if resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		return fmt.Errorf("GitHub answered %s: %s", resp.Status, strings.TrimSpace(string(msg)))
	}
	if out != nil {
		// Lists of changed files carry their patches, so answers get large.
		if err := json.NewDecoder(io.LimitReader(resp.Body, 32<<20)).Decode(out); err != nil {
			return fmt.Errorf("read GitHub's answer: %w", err)
		}
	}
	return nil
}
