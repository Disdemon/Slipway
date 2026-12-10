// Package gitsource talks to git hosts for slipd: it resolves a branch to its
// commit over git's smart HTTP protocol, checks GitHub webhook signatures, and
// sets GitHub commit statuses. See docs/adr/0007-builds-from-git.md.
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
	"strconv"
	"strings"
	"time"
)

// ErrAccess is returned when a repository does not exist or needs a token
// that was not given or does not work. Git hosts don't tell the two apart.
var ErrAccess = errors.New("the repository does not exist, or it is private and needs a token with read access")

// DefaultClient is used when a nil client is given.
var DefaultClient = &http.Client{Timeout: 30 * time.Second}

// ResolveBranch returns the commit a branch points to, as `git ls-remote`
// would. token, if not empty, is sent as the password, which GitHub, GitLab
// and Gitea accept for access tokens.
func ResolveBranch(ctx context.Context, hc *http.Client, repo, branch, token string) (string, error) {
	if hc == nil {
		hc = DefaultClient
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSuffix(repo, "/")+"/info/refs?service=git-upload-pack", nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "git/slipway")
	if token != "" {
		req.SetBasicAuth("x-access-token", token)
	}
	resp, err := hc.Do(req)
	if err != nil {
		return "", fmt.Errorf("reach %s: %w", repo, err)
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusNotFound:
		return "", ErrAccess
	case resp.StatusCode != http.StatusOK:
		return "", fmt.Errorf("%s answered %s", repo, resp.Status)
	case resp.Header.Get("Content-Type") != "application/x-git-upload-pack-advertisement":
		return "", fmt.Errorf("%s is not a git repository served over smart HTTP", repo)
	}
	refs, err := parseAdvertisement(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return "", fmt.Errorf("read refs of %s: %w", repo, err)
	}
	sha, ok := refs["refs/heads/"+branch]
	if !ok {
		return "", fmt.Errorf("branch %s does not exist in %s", branch, repo)
	}
	return sha, nil
}

// parseAdvertisement reads the pkt-lines of an upload-pack ref
// advertisement and returns the refs it lists.
func parseAdvertisement(r io.Reader) (map[string]string, error) {
	br := bufio.NewReader(r)
	refs := map[string]string{}
	first := true
	flushes := 0
	for flushes < 2 {
		var size [4]byte
		if _, err := io.ReadFull(br, size[:]); err != nil {
			if errors.Is(err, io.EOF) && flushes == 1 {
				return refs, nil
			}
			return nil, err
		}
		n, err := strconv.ParseUint(string(size[:]), 16, 16)
		if err != nil {
			return nil, fmt.Errorf("bad pkt-line length %q", size[:])
		}
		if n == 0 {
			flushes++
			continue
		}
		if n < 4 {
			return nil, fmt.Errorf("bad pkt-line length %d", n)
		}
		line := make([]byte, n-4)
		if _, err := io.ReadFull(br, line); err != nil {
			return nil, err
		}
		text := strings.TrimSuffix(string(line), "\n")
		if first {
			first = false
			if strings.HasPrefix(text, "# service=") {
				continue
			}
		}
		if i := strings.IndexByte(text, 0); i >= 0 {
			text = text[:i] // capabilities follow the first ref
		}
		sha, name, ok := strings.Cut(text, " ")
		if !ok || len(sha) != 40 || strings.HasSuffix(name, "^{}") {
			continue
		}
		refs[name] = sha
	}
	return refs, nil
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

// PushEvent is the part of a GitHub push event Slipway reads.
type PushEvent struct {
	Ref        string `json:"ref"`
	After      string `json:"after"`
	Deleted    bool   `json:"deleted"`
	HeadCommit *struct {
		Message string `json:"message"`
	} `json:"head_commit"`
}

// Title is the first line of the pushed commit's message.
func (e PushEvent) Title() string {
	if e.HeadCommit == nil {
		return ""
	}
	title, _, _ := strings.Cut(e.HeadCommit.Message, "\n")
	return strings.TrimSpace(title)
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

// StatusClient sets commit statuses through the GitHub API.
type StatusClient struct {
	// API is the API's base URL; https://api.github.com when empty.
	API  string
	HTTP *http.Client
}

// Set sets a status on a commit of owner/repo.
func (c *StatusClient) Set(ctx context.Context, token, owner, repo, sha string, st Status) error {
	api := c.API
	if api == "" {
		api = "https://api.github.com"
	}
	hc := c.HTTP
	if hc == nil {
		hc = DefaultClient
	}
	if r := []rune(st.Description); len(r) > 140 {
		st.Description = string(r[:139]) + "…"
	}
	body, err := json.Marshal(st)
	if err != nil {
		return err
	}
	u := fmt.Sprintf("%s/repos/%s/%s/statuses/%s", strings.TrimSuffix(api, "/"), url.PathEscape(owner), url.PathEscape(repo), url.PathEscape(sha))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("Content-Type", "application/json")
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		return fmt.Errorf("GitHub answered %s: %s", resp.Status, strings.TrimSpace(string(msg)))
	}
	return nil
}
