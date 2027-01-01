package registry

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/Disdemon/DokForge/internal/imageauth"
	"github.com/Disdemon/DokForge/internal/workload"
)

// ErrNoImage is returned for an image its registry says it does not have.
var ErrNoImage = errors.New("no such image")

var digestRe = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// Digests looks up which version of an image a tag names now, in public
// registries and, with a saved sign-in, private ones.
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
			return errors.New("the registry redirects somewhere DokForge does not follow")
		}
		return nil
	}
	return &Digests{client: &c}
}

// refuseLocal keeps an image's name from reaching dokd's own machine, or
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

// Digest returns the digest of the version image names now. login is the
// saved sign-in for the image, or nil to ask as anyone.
func (d *Digests) Digest(ctx context.Context, image string, login *imageauth.Login) (string, error) {
	host, repo, tag := splitImage(image)
	u := "https://" + host + "/v2/" + repo + "/manifests/" + url.PathEscape(tag)
	auth := ""
	for _, method := range []string{http.MethodHead, http.MethodGet} {
		resp, err := d.ask(ctx, method, u, auth)
		if err != nil {
			return "", fmt.Errorf("ask %s: %w", host, err)
		}
		if resp.StatusCode == http.StatusUnauthorized && auth == "" {
			challenge := resp.Header.Get("Www-Authenticate")
			resp.Body.Close()
			if auth, err = d.authorize(ctx, challenge, "repository:"+repo+":pull", login); err != nil {
				return "", fmt.Errorf("%s: %w", host, err)
			}
			if resp, err = d.ask(ctx, method, u, auth); err != nil {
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
			if login != nil {
				return "", fmt.Errorf("%s says no to %s: the image does not exist, or %s may not read it", host, repo, login.Username)
			}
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

// maxTagPages bounds how much of a long list of tags is read.
const maxTagPages = 400

// maxTagWaits is how often a registry that says too many requests is asked
// again, each time after tagWait; tests shorten it.
const maxTagWaits = 5

var tagWait = 10 * time.Second

// Tags lists the tags an image's repository has, asking as anyone.
func (d *Digests) Tags(ctx context.Context, image string) ([]string, error) {
	host, repo, _ := splitImage(image)
	at, err := url.Parse("https://" + host + "/v2/" + repo + "/tags/list?n=1000")
	if err != nil {
		return nil, err
	}
	var tags []string
	auth, waits := "", 0
	for range maxTagPages {
		resp, err := d.ask(ctx, http.MethodGet, at.String(), auth)
		if err == nil && resp.StatusCode == http.StatusUnauthorized && auth == "" {
			resp.Body.Close()
			if auth, err = d.authorize(ctx, resp.Header.Get("Www-Authenticate"), "repository:"+repo+":pull", nil); err == nil {
				resp, err = d.ask(ctx, http.MethodGet, at.String(), auth)
			}
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %w", host, err)
		}
		// A long list may be more than a registry gives in one go: go on
		// from the same page.
		if resp.StatusCode == http.StatusTooManyRequests && waits < maxTagWaits {
			resp.Body.Close()
			waits++
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(tagWait):
			}
			continue
		}
		var page struct {
			Tags []string `json:"tags"`
		}
		status := resp.StatusCode
		err = json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&page)
		resp.Body.Close()
		if status != http.StatusOK {
			return nil, fmt.Errorf("%s answered %d", host, status)
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %w", host, err)
		}
		tags = append(tags, page.Tags...)
		// The next page, as in </v2/acme/web/tags/list?last=1.2>; rel="next".
		link, ok := strings.CutPrefix(resp.Header.Get("Link"), "<")
		ref, _, closed := strings.Cut(link, ">")
		if !ok || !closed {
			return tags, nil
		}
		next, err := at.Parse(ref)
		if err != nil || next.Scheme != "https" || next.Host != at.Host {
			return nil, fmt.Errorf("%s has the rest of its list somewhere else", host)
		}
		at = next
	}
	return nil, fmt.Errorf("%s has too many tags of %s to read", host, repo)
}

// Ports returns the ports that an image says it answers on, as in 80/tcp. login is as in Digest.
func (d *Digests) Ports(ctx context.Context, image string, login *imageauth.Login) ([]string, error) {
	host, repo, tag := splitImage(image)
	if _, digest, ok := strings.Cut(image, "@"); ok {
		tag = digest
	}
	base := "https://" + host + "/v2/" + repo
	var auth string
	get := func(path string, v any) error {
		resp, err := d.ask(ctx, http.MethodGet, base+path, auth)
		if err == nil && resp.StatusCode == http.StatusUnauthorized && auth == "" {
			resp.Body.Close()
			if auth, err = d.authorize(ctx, resp.Header.Get("Www-Authenticate"), "repository:"+repo+":pull", login); err == nil {
				resp, err = d.ask(ctx, http.MethodGet, base+path, auth)
			}
		}
		if err != nil {
			return fmt.Errorf("%s: %w", host, err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("%s answered %d", host, resp.StatusCode)
		}
		return json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(v)
	}
	var m struct {
		Manifests []struct {
			Digest   string `json:"digest"`
			Platform struct {
				OS   string `json:"os"`
				Arch string `json:"architecture"`
			} `json:"platform"`
		} `json:"manifests"`
		Config struct {
			Digest string `json:"digest"`
		} `json:"config"`
	}
	if err := get("/manifests/"+url.PathEscape(tag), &m); err != nil {
		return nil, err
	}
	// The ports of one platform are those of the others.
	for _, p := range m.Manifests {
		if p.Platform.OS == "linux" && p.Platform.Arch != "unknown" && digestRe.MatchString(p.Digest) {
			if err := get("/manifests/"+p.Digest, &m); err != nil {
				return nil, err
			}
			break
		}
	}
	if !digestRe.MatchString(m.Config.Digest) {
		return nil, fmt.Errorf("%s does not say what %s:%s holds", host, repo, tag)
	}
	var c struct {
		Config struct {
			ExposedPorts map[string]struct{} `json:"ExposedPorts"`
		} `json:"config"`
	}
	if err := get("/blobs/"+m.Config.Digest, &c); err != nil {
		return nil, err
	}
	return slices.Sorted(maps.Keys(c.Config.ExposedPorts)), nil
}

func (d *Digests) ask(ctx context.Context, method, u, auth string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, u, nil)
	if err != nil {
		return nil, err
	}
	for _, t := range manifestTypes {
		req.Header.Add("Accept", t)
	}
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	return d.client.Do(req)
}

var challengeRe = regexp.MustCompile(`(\w+)="([^"]*)"`)

// ErrRefused is returned for a sign-in its registry does not accept.
var ErrRefused = errors.New("the registry does not accept this user name and password")

// SignIn checks a sign-in with its registry: ErrRefused if the registry does
// not accept it, another error if it could not be asked.
func (d *Digests) SignIn(ctx context.Context, login imageauth.Login) error {
	host, _, _ := strings.Cut(login.Address, "/")
	if host == imageauth.DockerHub {
		host = "registry-1.docker.io"
	}
	u := "https://" + host + "/v2/"
	resp, err := d.ask(ctx, http.MethodGet, u, "")
	if err != nil {
		return fmt.Errorf("ask %s: %w", host, err)
	}
	resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
		// It lets anyone in this far, and says no only to private images.
		return nil
	case http.StatusUnauthorized:
	default:
		return fmt.Errorf("%s answered %d, not as a registry of images does", host, resp.StatusCode)
	}
	auth, err := d.authorize(ctx, resp.Header.Get("Www-Authenticate"), "", &login)
	if err != nil {
		return fmt.Errorf("%s: %w", host, err)
	}
	if resp, err = d.ask(ctx, http.MethodGet, u, auth); err != nil {
		return fmt.Errorf("ask %s: %w", host, err)
	}
	resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
		return nil
	case http.StatusUnauthorized, http.StatusForbidden:
		return fmt.Errorf("%s: %w", host, ErrRefused)
	}
	return fmt.Errorf("%s answered %d", host, resp.StatusCode)
}

// authorize answers a registry's challenge: with a token it gives for scope,
// to anyone or to login, or with login itself. It returns the Authorization
// header to ask again with.
func (d *Digests) authorize(ctx context.Context, challenge, scope string, login *imageauth.Login) (string, error) {
	scheme, rest, _ := strings.Cut(challenge, " ")
	p := map[string]string{}
	for _, m := range challengeRe.FindAllStringSubmatch(rest, -1) {
		p[strings.ToLower(m[1])] = m[2]
	}
	if strings.EqualFold(scheme, "basic") && login != nil {
		return "Basic " + base64.StdEncoding.EncodeToString([]byte(login.Username+":"+login.Password)), nil
	}
	realm, err := url.Parse(p["realm"])
	if !strings.EqualFold(scheme, "bearer") || err != nil || realm.Scheme != "https" {
		return "", errors.New("the registry wants a sign-in")
	}
	q := realm.Query()
	if p["service"] != "" {
		q.Set("service", p["service"])
	}
	if scope != "" {
		q.Set("scope", scope)
	}
	realm.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, realm.String(), nil)
	if err != nil {
		return "", err
	}
	if login != nil {
		req.SetBasicAuth(login.Username, login.Password)
	}
	resp, err := d.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	switch {
	case login == nil:
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return "", ErrRefused
	case resp.StatusCode != http.StatusOK:
		return "", fmt.Errorf("its sign-in answered %d", resp.StatusCode)
	}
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
	return "Bearer " + out.Token, nil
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
