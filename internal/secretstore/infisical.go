// Package secretstore reads secrets from an outside secret store. See
// docs/adr/0108-outside-secret-stores.md.
package secretstore

import (
	"bytes"
	"context"
	"crypto/sha256"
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
	"sync"
	"time"

	"github.com/Disdemon/DokForge/internal/netguard"
)

const (
	timeout = 20 * time.Second
	maxBody = 8 << 20
)

// Source says which secrets to read, and as whom.
type Source struct {
	Address, ProjectID, Environment, Path string
	ClientID, ClientSecret                string
}

// Infisical reads secrets from Infisical, in its cloud or on a server of
// one's own.
type Infisical struct {
	// HTTP must not follow redirects: requests carry the credentials.
	HTTP *http.Client
	Now  func() time.Time

	mu     sync.Mutex
	tokens map[[sha256.Size]byte]token
}

type token struct {
	value string
	until time.Time
}

// New returns a client for Infisical.
func New() *Infisical {
	return &Infisical{Now: time.Now, HTTP: &http.Client{
		Timeout:       timeout,
		Transport:     netguard.Transport(netguard.NoMetadata),
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

var slugRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,100}$`)

// Clean checks a source, and returns it as it is kept.
func Clean(s Source) (Source, error) {
	for _, v := range []*string{&s.Address, &s.ProjectID, &s.Environment, &s.Path, &s.ClientID, &s.ClientSecret} {
		*v = strings.TrimSpace(*v)
	}
	if !strings.Contains(s.Address, "://") {
		s.Address = "https://" + s.Address
	}
	u, err := url.Parse(s.Address)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Scheme != "https" && u.Scheme != "http" {
		return s, errors.New("the address is that of Infisical's dashboard, such as https://app.infisical.com")
	}
	if u.Scheme == "http" && !private(u.Hostname()) {
		return s, errors.New("the address needs https: your secrets would cross the internet for all to read")
	}
	// Taken from the browser it may have a page behind it.
	s.Address = u.Scheme + "://" + strings.ToLower(u.Host)
	switch {
	case !slugRe.MatchString(s.ProjectID):
		return s, errors.New("give the project's ID, from the project's settings in Infisical")
	case !slugRe.MatchString(s.Environment):
		return s, errors.New("give the environment's slug, such as prod")
	case s.ClientID == "" || len(s.ClientID) > 200:
		return s, errors.New("give the machine identity's client ID")
	case s.ClientSecret == "" || len(s.ClientSecret) > 500:
		return s, errors.New("give the machine identity's client secret")
	case len(s.Path) > 500 || strings.ContainsAny(s.Path, "\x00\n"):
		return s, errors.New("the folder is a path, such as /web")
	}
	s.Path = "/" + strings.Trim(s.Path, "/")
	return s, nil
}

// private reports whether a host is in one's own network.
func private(host string) bool {
	if ip, err := netip.ParseAddr(host); err == nil {
		return ip.IsLoopback() || ip.IsPrivate()
	}
	return host == "localhost" || net.ParseIP(host) == nil && !strings.Contains(host, ".")
}

type statusError struct {
	code int
	text string
}

func (e statusError) Error() string { return e.text }

// Fetch returns the secrets of a source, by name. Imported ones count, unless
// the folder has one of the same name; of two imports the later wins, as with
// Infisical's own tools.
func (c *Infisical) Fetch(ctx context.Context, s Source) (map[string]string, error) {
	key := sha256.Sum256([]byte(s.Address + "\x00" + s.ClientID + "\x00" + s.ClientSecret))
	for retry := false; ; retry = true {
		tok, cached, err := c.token(ctx, key, s)
		if err != nil {
			return nil, err
		}
		found, err := c.list(ctx, s, tok)
		var se statusError
		if errors.As(err, &se) && se.code == http.StatusUnauthorized && cached && !retry {
			c.mu.Lock()
			delete(c.tokens, key)
			c.mu.Unlock()
			continue
		}
		return found, err
	}
}

func (c *Infisical) token(ctx context.Context, key [sha256.Size]byte, s Source) (string, bool, error) {
	c.mu.Lock()
	t := c.tokens[key]
	c.mu.Unlock()
	if t.value != "" && c.Now().Before(t.until) {
		return t.value, true, nil
	}
	body, err := json.Marshal(map[string]string{"clientId": s.ClientID, "clientSecret": s.ClientSecret})
	if err != nil {
		return "", false, err
	}
	var out struct {
		AccessToken string  `json:"accessToken"`
		ExpiresIn   float64 `json:"expiresIn"`
	}
	err = c.do(ctx, http.MethodPost, s.Address+"/api/v1/auth/universal-auth/login", "", body, &out)
	var se statusError
	if errors.As(err, &se) && se.code >= 400 && se.code < 500 && se.code != http.StatusTooManyRequests {
		return "", false, errors.New("Infisical refused the client ID and client secret. Check both, and that Universal Auth is on for the machine identity")
	}
	if err != nil {
		return "", false, err
	}
	if out.AccessToken == "" {
		return "", false, errors.New("this address does not answer as Infisical does")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.tokens == nil || len(c.tokens) > 1000 {
		c.tokens = map[[sha256.Size]byte]token{}
	}
	// Renewed well before its end, and at least once a day.
	life := min(time.Duration(out.ExpiresIn)*time.Second*9/10, 24*time.Hour)
	c.tokens[key] = token{out.AccessToken, c.Now().Add(life)}
	return out.AccessToken, false, nil
}

type secret struct {
	Key    string `json:"secretKey"`
	Value  string `json:"secretValue"`
	Hidden bool   `json:"secretValueHidden"`
	Type   string `json:"type"`
}

func (c *Infisical) list(ctx context.Context, s Source, tok string) (map[string]string, error) {
	q := url.Values{"projectId": {s.ProjectID}, "environment": {s.Environment}, "secretPath": {s.Path},
		"expandSecretReferences": {"true"}, "includeImports": {"true"}, "viewSecretValue": {"true"}}
	var out struct {
		Secrets *[]secret `json:"secrets"`
		Imports []struct {
			Secrets []secret `json:"secrets"`
		} `json:"imports"`
	}
	err := c.do(ctx, http.MethodGet, s.Address+"/api/v4/secrets?"+q.Encode(), tok, nil, &out)
	var se statusError
	if errors.As(err, &se) {
		switch se.code {
		case http.StatusForbidden:
			err = fmt.Errorf("the machine identity may not read %s of this project. Give it a role there that can", s.Environment)
		case http.StatusNotFound:
			err = fmt.Errorf("Infisical has no such project, environment %s or folder %s, or is too old for this", s.Environment, s.Path)
		case http.StatusBadRequest, http.StatusUnprocessableEntity:
			err = errors.New("Infisical does not know this project ID or environment")
		}
	}
	if err != nil {
		return nil, err
	}
	if out.Secrets == nil {
		return nil, errors.New("this address does not answer as Infisical does")
	}
	found := map[string]string{}
	add := func(list []secret) error {
		for _, x := range list {
			if x.Hidden {
				return errors.New("the machine identity may see the names of the secrets, but not their values. Give it a role that can read them")
			}
			if _, has := found[x.Key]; !has && x.Type != "personal" {
				found[x.Key] = x.Value
			}
		}
		return nil
	}
	if err := add(*out.Secrets); err != nil {
		return nil, err
	}
	for i := len(out.Imports) - 1; i >= 0; i-- {
		if err := add(out.Imports[i].Secrets); err != nil {
			return nil, err
		}
	}
	return found, nil
}

// do sends a request. Its errors never have what the address answered, so
// that this is no way to read what is inside dokd's network.
func (c *Infisical) do(ctx context.Context, method, at, tok string, body []byte, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, at, bytes.NewReader(body))
	if err != nil {
		return errors.New("the address cannot be used")
	}
	req.Header.Set("User-Agent", "dokforge")
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return fmt.Errorf("%s cannot be reached: %w", req.URL.Host, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return fmt.Errorf("%s stopped answering", req.URL.Host)
	}
	switch {
	case resp.StatusCode == http.StatusTooManyRequests:
		return statusError{resp.StatusCode, "Infisical has had too many requests, and is asked again later"}
	case resp.StatusCode/100 == 3:
		return statusError{resp.StatusCode, req.URL.Host + " sends requests on to another address. Give that one"}
	case resp.StatusCode != http.StatusOK:
		return statusError{resp.StatusCode, fmt.Sprintf("%s answered %d %s", req.URL.Host, resp.StatusCode, http.StatusText(resp.StatusCode))}
	case len(raw) > maxBody:
		return errors.New("that is more than 8 MB of secrets")
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return errors.New("this address does not answer as Infisical does")
	}
	return nil
}
