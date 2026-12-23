package registry

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/Disdemon/Slipway/internal/workload"
)

// ErrNoImage is returned for an image its registry says it does not have.
var ErrNoImage = errors.New("no such image")

var digestRe = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// Digests looks up which version of an image a tag names now, in public
// registries: the ones servers pull from.
type Digests struct{ client *http.Client }

// NewDigests returns a Digests. A nil client is the one to use outside tests.
func NewDigests(client *http.Client) *Digests {
	if client == nil {
		d := &net.Dialer{Timeout: 10 * time.Second, Control: refuseLocal}
		client = &http.Client{
			Transport: &http.Transport{DialContext: d.DialContext, TLSHandshakeTimeout: 10 * time.Second, Proxy: http.ProxyFromEnvironment},
		}
	}
	c := *client
	c.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if req.URL.Scheme != "https" || len(via) > 5 {
			return errors.New("the registry redirects somewhere Slipway does not follow")
		}
		return nil
	}
	return &Digests{client: &c}
}

// refuseLocal keeps an image's name from reaching slipd's own machine, or
// the address where a cloud keeps a server's credentials.
func refuseLocal(_, address string, _ syscall.RawConn) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return err
	}
	if ip := ap.Addr().Unmap(); !ip.IsGlobalUnicast() {
		return fmt.Errorf("%s is not an address of a registry", ip)
	}
	return nil
}

// Digest returns the digest of the version image names now.
func (d *Digests) Digest(ctx context.Context, image string) (string, error) {
	host, repo, tag := splitImage(image)
	u := "https://" + host + "/v2/" + repo + "/manifests/" + url.PathEscape(tag)
	token := ""
	for _, method := range []string{http.MethodHead, http.MethodGet} {
		resp, err := d.ask(ctx, method, u, token)
		if err != nil {
			return "", fmt.Errorf("ask %s: %w", host, err)
		}
		if resp.StatusCode == http.StatusUnauthorized && token == "" {
			challenge := resp.Header.Get("Www-Authenticate")
			resp.Body.Close()
			if token, err = d.token(ctx, challenge, repo); err != nil {
				return "", fmt.Errorf("%s: %w", host, err)
			}
			if resp, err = d.ask(ctx, method, u, token); err != nil {
				return "", fmt.Errorf("ask %s: %w", host, err)
			}
		}
		digest := resp.Header.Get("Docker-Content-Digest")
		body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		resp.Body.Close()
		switch {
		case resp.StatusCode == http.StatusNotFound:
			return "", fmt.Errorf("%w: %s has no %s:%s", ErrNoImage, host, repo, tag)
		case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
			return "", fmt.Errorf("%s says no to %s: the image does not exist or is private", host, repo)
		case resp.StatusCode == http.StatusTooManyRequests:
			return "", fmt.Errorf("%s says too many requests; try again later", host)
		case resp.StatusCode != http.StatusOK && method == http.MethodGet:
			return "", fmt.Errorf("%s answered %d", host, resp.StatusCode)
		case resp.StatusCode != http.StatusOK || err != nil:
			continue
		case digestRe.MatchString(digest):
			return digest, nil
		case method == http.MethodGet:
			sum := sha256.Sum256(body)
			return "sha256:" + hex.EncodeToString(sum[:]), nil
		}
	}
	return "", fmt.Errorf("%s did not say which version %s:%s is", host, repo, tag)
}

func (d *Digests) ask(ctx context.Context, method, u, token string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, u, nil)
	if err != nil {
		return nil, err
	}
	for _, t := range manifestTypes {
		req.Header.Add("Accept", t)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	return d.client.Do(req)
}

var challengeRe = regexp.MustCompile(`(\w+)="([^"]*)"`)

// token gets the token a registry gives anyone who asks, to read a public
// repository.
func (d *Digests) token(ctx context.Context, challenge, repo string) (string, error) {
	scheme, rest, _ := strings.Cut(challenge, " ")
	p := map[string]string{}
	for _, m := range challengeRe.FindAllStringSubmatch(rest, -1) {
		p[strings.ToLower(m[1])] = m[2]
	}
	realm, err := url.Parse(p["realm"])
	if !strings.EqualFold(scheme, "bearer") || err != nil || realm.Scheme != "https" {
		return "", errors.New("the registry wants a sign-in")
	}
	q := realm.Query()
	if p["service"] != "" {
		q.Set("service", p["service"])
	}
	q.Set("scope", "repository:"+repo+":pull")
	realm.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, realm.String(), nil)
	if err != nil {
		return "", err
	}
	resp, err := d.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var out struct {
		Token  string `json:"token"`
		Access string `json:"access_token"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out) != nil || out.Token+out.Access == "" {
		return "", errors.New("the image does not exist or is private")
	}
	if out.Token == "" {
		out.Token = out.Access
	}
	return out.Token, nil
}

// splitImage splits an image into its registry's host, repository and tag,
// as Docker reads it.
func splitImage(image string) (host, repo, tag string) {
	image, _, _ = strings.Cut(image, "@")
	repo = workload.NormalizeImage(image)
	i := strings.LastIndex(repo, ":")
	repo, tag = repo[:i], repo[i+1:]
	host, rest, ok := strings.Cut(repo, "/")
	if !ok || !strings.ContainsAny(host, ".:") && host != "localhost" {
		host, rest = "docker.io", repo
	}
	if host == "docker.io" || host == "index.docker.io" || host == "registry-1.docker.io" {
		host = "registry-1.docker.io"
		if !strings.Contains(rest, "/") {
			rest = "library/" + rest
		}
	}
	return host, rest, tag
}
