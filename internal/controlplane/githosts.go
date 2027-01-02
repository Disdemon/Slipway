package controlplane

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/Disdemon/DokForge/internal/gitsource"
	"github.com/Disdemon/DokForge/internal/state"
)

// Git hosts besides GitHub: GitLab, Gitea and Forgejo, and Bitbucket Cloud.
// See docs/adr/0035-git-hosts.md.

// GitHooksPath is where a service's webhook takes deliveries from any git
// host, followed by the webhook's ID. HooksPath, GitHub's, still works.
const GitHooksPath = "/hooks/git/"

// ConnectionHooksPath is where the webhooks DokForge adds through a git
// connection deliver, followed by the connection's ID.
const ConnectionHooksPath = "/hooks/git/connections/"

// GitConnectionRequest saves a connection to a git host.
type GitConnectionRequest struct {
	Provider string `json:"provider"`
	// URL is the host's address; gitlab.com and bitbucket.org by default.
	URL       string `json:"url,omitempty"`
	Workspace string `json:"workspace,omitempty"`
	Token     string `json:"token"`
}

// GitConnectionView is a git connection without its secrets.
type GitConnectionView struct {
	state.GitConnection
	// HookURL is where its webhooks deliver; empty if dokd has no public
	// URL, in which case DokForge adds none.
	HookURL string `json:"hook_url,omitempty"`
}

func (cp *ControlPlane) connectionView(c state.GitConnection) GitConnectionView {
	v := GitConnectionView{GitConnection: c}
	if cp.PublicURL() != "" {
		v.HookURL = cp.PublicURL() + ConnectionHooksPath + c.ID
	}
	return v
}

func (cp *ControlPlane) newForge(provider, base, token string) *gitsource.Forge {
	return &gitsource.Forge{Provider: provider, Base: base, Token: token, HTTP: cp.gitHTTP, API: cp.forgeAPI}
}

// GitConnections lists the saved git connections.
func (cp *ControlPlane) GitConnections(ctx context.Context) ([]GitConnectionView, error) {
	all, err := cp.store.GitConnections(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]GitConnectionView, 0, len(all))
	for _, c := range all {
		out = append(out, cp.connectionView(c))
	}
	return out, nil
}

// AddGitConnection checks a token against its host and saves it. Then it
// adds DokForge's webhook to the repositories of the services the connection
// covers, in the background.
func (cp *ControlPlane) AddGitConnection(ctx context.Context, req GitConnectionRequest) (GitConnectionView, error) {
	c, err := state.GitConnection{Provider: req.Provider, BaseURL: req.URL, Workspace: req.Workspace, Token: req.Token}.Normalized()
	if err != nil {
		return GitConnectionView{}, invalidArg("%v", err)
	}
	f := cp.newForge(c.Provider, c.BaseURL, c.Token)
	checkCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if c.Account, err = f.Account(checkCtx, c.Workspace); err != nil {
		return GitConnectionView{}, invalidArg("check the token with %s: %v", c.BaseURL, err)
	}
	secret := make([]byte, 32)
	_, _ = rand.Read(secret)
	c.WebhookSecret, c.CreatedAt = hex.EncodeToString(secret), cp.now()
	if c, err = cp.store.AddGitConnection(ctx, c); err != nil {
		return GitConnectionView{}, storeErr(err)
	}
	cp.log.Info("git host connected", "provider", c.Provider, "url", c.BaseURL, "workspace", c.Workspace, "account", c.Account)
	cp.emit(EventSettings, "", "", "")
	cp.hookConnection(c)
	return cp.connectionView(c), nil
}

// DeleteGitConnection forgets a connection and removes, in the background,
// the webhooks DokForge added through it.
func (cp *ControlPlane) DeleteGitConnection(ctx context.Context, id string) error {
	c, err := cp.store.GitConnection(ctx, id)
	if err != nil {
		return storeErr(err)
	}
	hooks, err := cp.store.DeleteGitConnection(ctx, id)
	if err != nil {
		return storeErr(err)
	}
	cp.log.Info("git host disconnected", "provider", c.Provider, "url", c.BaseURL, "workspace", c.Workspace, "webhooks", len(hooks))
	cp.emit(EventSettings, "", "", "")
	if len(hooks) == 0 {
		return nil
	}
	f := cp.newForge(c.Provider, c.BaseURL, c.Token)
	cp.statusWG.Add(1)
	go cp.pass(func() {
		defer cp.statusWG.Done()
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		for _, h := range hooks {
			if err := f.DeleteHook(ctx, c.RepoPath(h.Repository), h.HookID); err != nil {
				cp.log.Warn("remove webhook", "repository", h.Repository, "err", err)
			}
		}
	})
	return nil
}

// GitConnectionRepositories lists the repositories a connection's token
// reaches, most recently changed first.
func (cp *ControlPlane) GitConnectionRepositories(ctx context.Context, id string) ([]GitHubRepository, error) {
	c, err := cp.store.GitConnection(ctx, id)
	if err != nil {
		return nil, storeErr(err)
	}
	repos, err := cp.newForge(c.Provider, c.BaseURL, c.Token).Repos(ctx, c.Workspace)
	if err != nil {
		return nil, fmt.Errorf("list repositories on %s: %w", c.BaseURL, err)
	}
	out := make([]GitHubRepository, 0, len(repos))
	for _, r := range repos {
		u := r.CloneURL
		if g, err := (state.GitSource{Repository: u}).Normalized(); err == nil {
			u = g.Repository
		}
		out = append(out, GitHubRepository{FullName: r.FullName, URL: u, DefaultBranch: r.DefaultBranch, Private: r.Private, PushedAt: r.PushedAt})
	}
	return out, nil
}

// hookSecret is the secret of a connection's webhook on one repository:
// someone who can read one repository's webhook cannot sign deliveries for
// another.
func hookSecret(c state.GitConnection, repository string) string {
	mac := hmac.New(sha256.New, []byte(c.WebhookSecret))
	mac.Write([]byte(strings.ToLower(repository)))
	return hex.EncodeToString(mac.Sum(nil))
}

// hookConnection adds the connection's webhook, in the background, to the
// repository of every service it covers.
func (cp *ControlPlane) hookConnection(c state.GitConnection) {
	if cp.PublicURL() == "" {
		return
	}
	cp.statusWG.Add(1)
	go cp.pass(func() {
		defer cp.statusWG.Done()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		repos, err := cp.store.GitRepositories(ctx)
		if err != nil {
			cp.log.Warn("list repositories to add webhooks to", "err", err)
			return
		}
		for _, r := range repos {
			if c.Covers(r) {
				cp.ensureHook(ctx, c, r, false)
			}
		}
	})
}

// hookRepository adds DokForge's webhook, in the background, to a
// repository a connection covers, if it has none yet.
func (cp *ControlPlane) hookRepository(repository string) { cp.hookRepo(repository, false) }

// refreshHook is hookRepository, but also updates a webhook added before, so
// that one from before DokForge read checks sends them too.
func (cp *ControlPlane) refreshHook(repository string) { cp.hookRepo(repository, true) }

func (cp *ControlPlane) hookRepo(repository string, refresh bool) {
	if cp.PublicURL() == "" || repository == "" || repository == state.UploadRepository {
		return
	}
	if _, _, ok := (state.GitSource{Repository: repository}).GitHubRepo(); ok {
		return
	}
	cp.statusWG.Add(1)
	go cp.pass(func() {
		defer cp.statusWG.Done()
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		c, err := cp.store.GitConnectionFor(ctx, repository)
		if err != nil {
			return
		}
		cp.ensureHook(ctx, c, repository, refresh)
	})
}

func (cp *ControlPlane) ensureHook(ctx context.Context, c state.GitConnection, repository string, refresh bool) {
	if _, err := cp.store.ConnectionHook(ctx, c.ID, repository); err == nil && !refresh {
		return // added before
	}
	path := c.RepoPath(repository)
	id, err := cp.newForge(c.Provider, c.BaseURL, c.Token).EnsureHook(ctx, path, cp.PublicURL()+ConnectionHooksPath+c.ID, hookSecret(c, repository))
	if err != nil {
		cp.log.Warn("add webhook", "repository", repository, "err", err)
		return
	}
	if err := cp.store.SaveConnectionHook(ctx, state.ConnectionHook{ConnectionID: c.ID, Repository: repository, HookID: id}); err != nil {
		cp.log.Warn("record webhook", "repository", repository, "err", err)
		return
	}
	cp.log.Info("webhook added", "repository", repository, "host", c.BaseURL)
	cp.auditSystem(ctx, "git.webhook.add", "", "", "", map[string]any{"repository": repository, "connection": c.ID})
}

// GitConnectionHook handles a delivery to a connection's webhook. A push
// builds the services of every project that build the pushed branch; a merge
// or pull request makes, updates or removes the preview of every project
// built from its target branch.
func (cp *ControlPlane) GitConnectionHook(ctx context.Context, id string, h http.Header, body []byte) HookResult {
	ctx, cancel := hookContext(ctx)
	defer cancel()
	denied := HookResult{Status: http.StatusUnauthorized, Message: "unknown connection, or wrong signature"}
	c, err := cp.store.GitConnection(ctx, id)
	if errors.Is(err, state.ErrNotFound) {
		return HookResult{Status: http.StatusNotFound, Message: denied.Message}
	}
	if err != nil {
		cp.log.Error("look up git connection", "err", err)
		return HookResult{Status: http.StatusInternalServerError, Message: "internal error"}
	}
	if gitsource.HookProvider(h) != c.Provider {
		return denied
	}
	// The secret depends on the repository, so read which one first.
	hook, err := gitsource.ParseHook(c.Provider, h, body)
	if err != nil {
		return HookResult{Status: http.StatusBadRequest, Message: err.Error()}
	}
	repository := ""
	switch {
	case hook.Checked != nil:
		repository = hook.Checked.Repository
	case hook.Change != nil:
		repository = hook.Change.BaseRepoURL
	case len(hook.Pushes) > 0:
		repository = hook.Pushes[0].Repository
	}
	g, err := state.GitSource{Repository: repository}.Normalized()
	if repository != "" && (err != nil || !c.Covers(g.Repository)) {
		return denied
	}
	if repository == "" {
		// Nothing to act on, and nothing to sign it with but the
		// connection's own secret.
		if !gitsource.VerifyHook(c.Provider, c.WebhookSecret, h, body) {
			return denied
		}
		return HookResult{Status: http.StatusOK, Message: "ignored: " + cmpOr(hook.Ignored, "nothing to do")}
	}
	if !gitsource.VerifyHook(c.Provider, hookSecret(c, g.Repository), h, body) {
		cp.log.Warn("git connection delivery with a wrong signature", "connection", c.ID, "repository", g.Repository)
		return denied
	}
	return cp.dispatchHook(ctx, "", g.Repository, nil, hook)
}

// GitHook handles one delivery to a service's webhook from any git host. A
// push queues a build of the pushed commit for every service of the project,
// outside previews, that builds the pushed branch of the repository; a merge
// or pull request into the service's branch makes, updates or removes its
// preview when the project has previews on.
func (cp *ControlPlane) GitHook(ctx context.Context, webhookID string, h http.Header, body []byte) HookResult {
	ctx, cancel := hookContext(ctx)
	defer cancel()
	denied := HookResult{Status: http.StatusUnauthorized, Message: "unknown webhook, or wrong signature"}
	svc, secret, err := cp.store.ServiceByWebhook(ctx, webhookID)
	if errors.Is(err, state.ErrNotFound) {
		return HookResult{Status: http.StatusNotFound, Message: denied.Message}
	}
	if err != nil {
		cp.log.Error("look up webhook", "err", err)
		return HookResult{Status: http.StatusInternalServerError, Message: "internal error"}
	}
	provider := gitsource.HookProvider(h)
	if !gitsource.VerifyHook(provider, secret, h, body) {
		cp.log.Warn("webhook with a wrong signature", "service", svc.Label(), "provider", provider)
		return denied
	}
	hook, err := gitsource.ParseHook(provider, h, body)
	if err != nil {
		return HookResult{Status: http.StatusBadRequest, Message: err.Error()}
	}
	return cp.dispatchHook(ctx, svc.Project, svc.Git.Repository, &svc, hook)
}

// The kinds of webhooks DokForge takes deliveries to.
const (
	HookService    = "service"
	HookConnection = "connection"
	HookApp        = "app"
)

// KnowsHook reports whether there is such a webhook here, before a delivery
// to it is read. When it cannot tell, it says so.
func (cp *ControlPlane) KnowsHook(ctx context.Context, kind, id string) bool {
	var err error
	switch kind {
	case HookService:
		_, _, err = cp.store.ServiceByWebhook(ctx, id)
	case HookConnection:
		_, err = cp.store.GitConnection(ctx, id)
	default:
		_, err = cp.store.GitHubApp(ctx)
	}
	return !errors.Is(err, state.ErrNotFound)
}

// dispatchHook acts on a delivery about repository: for project, or every
// project if it is empty. svc, if set, is the service whose webhook took it.
func (cp *ControlPlane) dispatchHook(ctx context.Context, project, repository string, svc *state.Service, hook gitsource.Hook) HookResult {
	switch {
	case hook.Ping:
		return HookResult{Status: http.StatusOK, Message: "pong"}
	case hook.Ignored != "":
		return HookResult{Status: http.StatusOK, Message: "ignored: " + hook.Ignored}
	case hook.Checked != nil:
		// A service's webhook speaks of its own repository, whatever the
		// payload names.
		return cp.checksChanged(ctx, repository, hook.Checked)
	}
	ctx, done := cp.deliveryTurn(ctx, repository)
	defer done()
	if hook.Change != nil {
		if svc != nil {
			return cp.pullRequest(ctx, *svc, hook.Change)
		}
		return cp.changeForAll(ctx, repository, hook.Change)
	}
	var results []HookResult
	for _, p := range hook.Pushes {
		// A service's webhook builds its own repository, whatever the
		// payload names.
		if svc == nil {
			if g, err := (state.GitSource{Repository: p.Repository}).Normalized(); err == nil {
				repository = g.Repository
			}
		}
		results = append(results, cp.pushHook(ctx, project, repository, p))
	}
	if len(results) == 0 {
		return HookResult{Status: http.StatusOK, Message: "ignored: the delivery has no push"}
	}
	return mergeResults(results)
}

// changeForAll handles a merge or pull request for every project built from
// its target branch: one service per project stands for its project, as a
// preview copies the whole project.
func (cp *ControlPlane) changeForAll(ctx context.Context, repository string, c *gitsource.Change) HookResult {
	services, err := cp.store.ServicesForPush(ctx, "", repository, c.BaseBranch)
	if err != nil {
		cp.log.Error("look up services for a pull request", "err", err)
		return HookResult{Status: http.StatusInternalServerError, Message: "internal error"}
	}
	seen := map[string]bool{}
	var results []HookResult
	for _, svc := range services {
		if seen[svc.Project] {
			continue
		}
		seen[svc.Project] = true
		results = append(results, cp.pullRequest(ctx, svc, c))
	}
	if len(results) == 0 {
		return HookResult{Status: http.StatusOK, Message: fmt.Sprintf("ignored: no service builds %s of %s", c.BaseBranch, c.BaseRepo)}
	}
	return mergeResults(results)
}

// forge returns a client for the API of the host a repository is on, other
// than GitHub, and the repository's path there: through the connection that
// covers it, or for gitlab.com and bitbucket.org through the service's own
// token. Nil if DokForge has no token for it. The service's own token comes
// first.
func (cp *ControlPlane) forge(ctx context.Context, serviceID string, git state.GitSource) (*gitsource.Forge, string) {
	if _, _, ok := git.GitHubRepo(); ok {
		return nil, ""
	}
	var provider, base, token string
	c, err := cp.store.GitConnectionFor(ctx, git.Repository)
	switch {
	case err == nil:
		provider, base, token = c.Provider, c.BaseURL, c.Token
	case errors.Is(err, state.ErrNotFound):
		u, err := url.Parse(git.Repository)
		if err != nil {
			return nil, ""
		}
		switch strings.ToLower(u.Host) {
		case "gitlab.com":
			provider, base = gitsource.GitLab, "https://gitlab.com"
		case "bitbucket.org":
			provider, base = gitsource.Bitbucket, state.BitbucketURL
		default:
			// A self-hosted GitLab or Gitea is known only through its
			// connection.
			return nil, ""
		}
	default:
		cp.log.Warn("look up git connection", "err", err)
		return nil, ""
	}
	if serviceID != "" {
		if own, err := cp.store.GitToken(ctx, serviceID, git.Repository); err == nil && own != "" {
			token = own
		}
	}
	if token == "" {
		return nil, ""
	}
	return cp.newForge(provider, base, token), state.GitConnection{BaseURL: base}.RepoPath(git.Repository)
}

// dashboardLink is a service's page on the dashboard, or "".
func (cp *ControlPlane) dashboardLink(svc state.Service) string {
	host := cp.dashboardHost()
	if host == "" {
		return ""
	}
	parts := []string{"projects", svc.Project, cmpOr(svc.Environment, state.DefaultEnvironment), "services", svc.Name}
	for i, p := range parts {
		parts[i] = url.PathEscape(p)
	}
	return "https://" + host + "/" + strings.Join(parts, "/")
}

// forgeStatus sets a commit status on a host other than GitHub.
func (cp *ControlPlane) forgeStatus(ctx context.Context, svc state.Service, commit string, st gitsource.Status) error {
	f, path := cp.forge(ctx, svc.ID, *svc.Git)
	if f == nil {
		return nil
	}
	return f.SetStatus(ctx, path, commit, svc.Git.Branch, cp.dashboardLink(svc), st)
}

// previewForge finds a client that can comment on a preview's merge or pull
// request on a host other than GitHub: through a service of its project
// built from the same repository.
func (cp *ControlPlane) previewForge(ctx context.Context, p state.Preview) (*gitsource.Forge, string) {
	services, err := cp.store.ListServices(ctx, p.Project, "")
	if err != nil {
		return nil, ""
	}
	// The preview's own services first: they build its repository.
	slices.SortStableFunc(services, func(a, b state.Service) int {
		ea, eb := a.Environment == p.Environment, b.Environment == p.Environment
		switch {
		case ea && !eb:
			return -1
		case eb && !ea:
			return 1
		}
		return 0
	})
	for _, svc := range services {
		if svc.Git == nil {
			continue
		}
		f, path := cp.forge(ctx, svc.ID, *svc.Git)
		if f != nil && strings.EqualFold(path, p.Repository) {
			return f, path
		}
	}
	return nil, ""
}
