package gitsource

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// This file is the GitHub App side of the GitHub API: creating the app from
// a manifest, signing in as it, installation tokens, the repositories an
// installation reaches, collaborator permissions and deployments. See
// docs/adr/0011-github-app.md.

// AppCredentials are what GitHub returns when it creates an app from a
// manifest. The private key, client secret and webhook secret are secrets.
type AppCredentials struct {
	ID            int64  `json:"id"`
	Slug          string `json:"slug"`
	Name          string `json:"name"`
	HTMLURL       string `json:"html_url"`
	ClientID      string `json:"client_id"`
	ClientSecret  string `json:"client_secret"`
	WebhookSecret string `json:"webhook_secret"`
	PEM           string `json:"pem"`
	Owner         struct {
		Login string `json:"login"`
	} `json:"owner"`
}

// AppManifest is the manifest of the app DokForge asks GitHub to create.
type AppManifest struct {
	Name           string            `json:"name"`
	URL            string            `json:"url"`
	HookAttributes map[string]any    `json:"hook_attributes"`
	RedirectURL    string            `json:"redirect_url"`
	SetupURL       string            `json:"setup_url"`
	Public         bool              `json:"public"`
	Permissions    map[string]string `json:"default_permissions"`
	Events         []string          `json:"default_events"`
}

// NewAppManifest returns the manifest of an app named name, whose webhook
// goes to hookURL and which sends people back to returnURL once it is made
// and once it is installed. It asks only for what DokForge uses: reading code
// and checks, writing commit statuses, deployments and pull request comments,
// and push, pull request and check events. With writes it may also push
// branches, for the pull requests the AI's fixes come in.
func NewAppManifest(name, homeURL, hookURL, returnURL string, writes bool) AppManifest {
	contents := "read"
	if writes {
		contents = "write"
	}
	return AppManifest{
		Name:           name,
		URL:            homeURL,
		HookAttributes: map[string]any{"url": hookURL, "active": true},
		RedirectURL:    returnURL,
		SetupURL:       returnURL,
		Public:         false,
		Permissions: map[string]string{
			"contents":      contents,
			"metadata":      "read",
			"statuses":      "write",
			"checks":        "read",
			"deployments":   "write",
			"pull_requests": "write",
		},
		Events: []string{"push", "pull_request", "status", "check_run", "check_suite"},
	}
}

// ManifestURL is where a browser posts a manifest to create the app, under
// a personal account, or under organization org if it is not empty. web is
// GitHub's address, https://github.com when empty.
func ManifestURL(web, org, state string) string {
	if web == "" {
		web = "https://github.com"
	}
	web = strings.TrimSuffix(web, "/")
	q := url.Values{"state": {state}}.Encode()
	if org != "" {
		return fmt.Sprintf("%s/organizations/%s/settings/apps/new?%s", web, url.PathEscape(org), q)
	}
	return web + "/settings/apps/new?" + q
}

// InstallURL is where an app's owner installs it on an account.
func InstallURL(web, slug string) string {
	if web == "" {
		web = "https://github.com"
	}
	return fmt.Sprintf("%s/apps/%s/installations/new", strings.TrimSuffix(web, "/"), url.PathEscape(slug))
}

// ConvertManifest finishes creating an app: GitHub sent the browser back
// with code, which it trades once for the app's credentials.
func (c *StatusClient) ConvertManifest(ctx context.Context, code string) (AppCredentials, error) {
	var out AppCredentials
	err := c.call(ctx, http.MethodPost, "/app-manifests/"+url.PathEscape(code)+"/conversions", "", nil, &out)
	if errors.Is(err, errGone) {
		return out, errors.New("GitHub no longer knows this code; it lasts an hour and works once. Create the app again")
	}
	if err == nil && (out.ID == 0 || out.PEM == "" || out.WebhookSecret == "") {
		err = errors.New("GitHub's answer has no app ID, private key or webhook secret")
	}
	return out, err
}

// ParseAppKey reads an app's private key, as GitHub gives it in PEM.
func ParseAppKey(pemText string) (*rsa.PrivateKey, error) {
	block, _ := pem.Decode([]byte(pemText))
	if block == nil {
		return nil, errors.New("the app's private key is not PEM")
	}
	if k, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		return k, nil
	}
	k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("read the app's private key: %w", err)
	}
	rk, ok := k.(*rsa.PrivateKey)
	if !ok {
		return nil, errors.New("the app's private key is not an RSA key")
	}
	return rk, nil
}

// AppJWT signs the token an app uses to call the API as itself: RS256,
// issued a minute ago to allow for clock drift, valid for nine minutes.
func AppJWT(appID int64, key *rsa.PrivateKey, now time.Time) (string, error) {
	enc := base64.RawURLEncoding
	header := enc.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	claims, err := json.Marshal(map[string]any{
		"iat": now.Add(-time.Minute).Unix(),
		"exp": now.Add(9 * time.Minute).Unix(),
		"iss": strconv.FormatInt(appID, 10),
	})
	if err != nil {
		return "", err
	}
	signed := header + "." + enc.EncodeToString(claims)
	sum := sha256.Sum256([]byte(signed))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	if err != nil {
		return "", err
	}
	return signed + "." + enc.EncodeToString(sig), nil
}

// Installation is an app's installation on a user or organization.
type Installation struct {
	ID      int64 `json:"id"`
	Account struct {
		Login string `json:"login"`
		Type  string `json:"type"`
	} `json:"account"`
	RepositorySelection string     `json:"repository_selection"`
	SuspendedAt         *time.Time `json:"suspended_at"`
}

// AppHook is where GitHub delivers the app's events; jwt is from AppJWT.
func (c *StatusClient) AppHook(ctx context.Context, jwt string) (string, error) {
	var out struct {
		URL string `json:"url"`
	}
	err := c.call(ctx, http.MethodGet, "/app/hook/config", jwt, nil, &out)
	return out.URL, err
}

// SetAppHook has GitHub deliver the app's events to hookURL from now on; jwt is
// from AppJWT. The webhook's secret stays as it is.
func (c *StatusClient) SetAppHook(ctx context.Context, jwt, hookURL string) error {
	return c.call(ctx, http.MethodPatch, "/app/hook/config", jwt, map[string]string{"url": hookURL}, nil)
}

// GetInstallation returns one of the app's installations; jwt is from
// AppJWT.
func (c *StatusClient) GetInstallation(ctx context.Context, jwt string, id int64) (Installation, error) {
	var out Installation
	err := c.call(ctx, http.MethodGet, fmt.Sprintf("/app/installations/%d", id), jwt, nil, &out)
	if errors.Is(err, errGone) {
		return out, fmt.Errorf("installation %d is not one of this app's: %w", id, ErrNotFound)
	}
	return out, err
}

// ListInstallations returns the app's installations, at most 1000.
func (c *StatusClient) ListInstallations(ctx context.Context, jwt string) ([]Installation, error) {
	var all []Installation
	for page := 1; page <= 10; page++ {
		var out []Installation
		if err := c.call(ctx, http.MethodGet, fmt.Sprintf("/app/installations?per_page=100&page=%d", page), jwt, nil, &out); err != nil {
			return nil, err
		}
		all = append(all, out...)
		if len(out) < 100 {
			break
		}
	}
	return all, nil
}

// ErrNotFound is returned when GitHub has no such thing.
var ErrNotFound = errors.New("not found")

// InstallationToken acts as an installation.
type InstallationToken struct {
	Token     string    `json:"token"`
	ExpiresAt time.Time `json:"expires_at"`
	// Permissions are what it may do, such as contents: write.
	Permissions map[string]string `json:"permissions"`
}

// InstallationToken makes a token that acts as an installation, valid for
// an hour.
func (c *StatusClient) InstallationToken(ctx context.Context, jwt string, id int64) (InstallationToken, error) {
	var out InstallationToken
	err := c.call(ctx, http.MethodPost, fmt.Sprintf("/app/installations/%d/access_tokens", id), jwt, struct{}{}, &out)
	if errors.Is(err, errGone) {
		return InstallationToken{}, fmt.Errorf("installation %d is gone: %w", id, ErrNotFound)
	}
	if err == nil && out.Token == "" {
		err = errors.New("GitHub's answer has no token")
	}
	return out, err
}

// Repository is a repository an installation reaches.
type Repository struct {
	FullName      string     `json:"full_name"`
	CloneURL      string     `json:"clone_url"`
	HTMLURL       string     `json:"html_url"`
	DefaultBranch string     `json:"default_branch"`
	Private       bool       `json:"private"`
	PushedAt      *time.Time `json:"pushed_at,omitempty"`
}

// InstallationRepositories returns the repositories an installation token
// reaches, at most 1000.
func (c *StatusClient) InstallationRepositories(ctx context.Context, token string) ([]Repository, error) {
	var all []Repository
	for page := 1; page <= 10; page++ {
		var out struct {
			Repositories []Repository `json:"repositories"`
		}
		if err := c.call(ctx, http.MethodGet, fmt.Sprintf("/installation/repositories?per_page=100&page=%d", page), token, nil, &out); err != nil {
			return nil, err
		}
		all = append(all, out.Repositories...)
		if len(out.Repositories) < 100 {
			break
		}
	}
	return all, nil
}

// CanWrite reports whether user may push to owner/repo: their permission
// is write, maintain or admin.
func (c *StatusClient) CanWrite(ctx context.Context, token, owner, repo, user string) (bool, error) {
	var out struct {
		Permission string `json:"permission"`
	}
	path := fmt.Sprintf("/repos/%s/%s/collaborators/%s/permission", url.PathEscape(owner), url.PathEscape(repo), url.PathEscape(user))
	err := c.call(ctx, http.MethodGet, path, token, nil, &out)
	if errors.Is(err, errGone) {
		return false, nil // not a collaborator
	}
	if err != nil {
		return false, err
	}
	switch out.Permission {
	case "admin", "maintain", "write":
		return true, nil
	}
	return false, nil
}

// Deployment is a GitHub deployment of a commit to an environment.
type Deployment struct {
	Ref         string `json:"ref"`
	Environment string `json:"environment"`
	Description string `json:"description,omitempty"`
	// Transient environments, such as previews, go away.
	Transient  bool `json:"transient_environment"`
	Production bool `json:"production_environment"`
}

// CreateDeployment records a deployment and returns its ID. It skips
// GitHub's merge of the default branch and its check of commit statuses:
// DokForge deploys the commit it was given.
func (c *StatusClient) CreateDeployment(ctx context.Context, token, owner, repo string, d Deployment) (int64, error) {
	in := struct {
		Deployment
		AutoMerge        bool     `json:"auto_merge"`
		RequiredContexts []string `json:"required_contexts"`
	}{d, false, []string{}}
	var out struct {
		ID int64 `json:"id"`
	}
	path := fmt.Sprintf("/repos/%s/%s/deployments", url.PathEscape(owner), url.PathEscape(repo))
	if err := c.call(ctx, http.MethodPost, path, token, in, &out); err != nil {
		return 0, err
	}
	if out.ID == 0 {
		return 0, errors.New("GitHub's answer has no deployment ID")
	}
	return out.ID, nil
}

// Deployment states DokForge sets.
const (
	DeployInProgress = "in_progress"
	DeploySuccess    = "success"
	DeployFailure    = "failure"
	DeployInactive   = "inactive"
)

// DeploymentStatus is a deployment's state, with where it can be seen.
type DeploymentStatus struct {
	State          string `json:"state"`
	Description    string `json:"description,omitempty"`
	EnvironmentURL string `json:"environment_url,omitempty"`
	LogURL         string `json:"log_url,omitempty"`
	// AutoInactive marks the environment's earlier deployments inactive
	// when this one succeeds.
	AutoInactive bool `json:"auto_inactive"`
}

// SetDeploymentStatus adds a status to a deployment.
func (c *StatusClient) SetDeploymentStatus(ctx context.Context, token, owner, repo string, id int64, st DeploymentStatus) error {
	if r := []rune(st.Description); len(r) > 140 {
		st.Description = string(r[:139]) + "…"
	}
	path := fmt.Sprintf("/repos/%s/%s/deployments/%d/statuses", url.PathEscape(owner), url.PathEscape(repo), id)
	return c.call(ctx, http.MethodPost, path, token, st, nil)
}

// AppEvent is the part of every app webhook delivery DokForge reads first.
type AppEvent struct {
	Action       string `json:"action"`
	Installation *struct {
		ID int64 `json:"id"`
	} `json:"installation"`
	Repository *struct {
		FullName string `json:"full_name"`
		CloneURL string `json:"clone_url"`
	} `json:"repository"`
}

// InstallationEvent is an installation delivery: created, deleted,
// suspended or unsuspended.
type InstallationEvent struct {
	Action       string       `json:"action"`
	Installation Installation `json:"installation"`
}
