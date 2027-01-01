package controlplane

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Disdemon/DokForge/internal/gitsource"
	"github.com/Disdemon/DokForge/internal/state"
)

// This file connects DokForge to GitHub through one GitHub App, made from a
// manifest. See docs/adr/0011-github-app.md.

// AppHookPath is where the GitHub App's webhook deliveries arrive.
const AppHookPath = "/hooks/github-app"

// manifestTTL is how long a manifest's state is accepted: GitHub's code
// lasts an hour too.
const manifestTTL = time.Hour

// githubApp caches what the control plane derives from the stored app.
type githubApp struct {
	mu     sync.Mutex
	appID  int64
	key    *rsa.PrivateKey
	tokens map[int64]appToken
	states map[string]time.Time
}

type appToken struct {
	token   string
	expires time.Time
	writes  bool // it may push
}

// errNoApp means DokForge has no GitHub App, or it is not installed where
// it is needed.
var errNoApp = errors.New("no GitHub App")

// GitHubInfo is the state of the GitHub connection, as the dashboard shows
// it.
type GitHubInfo struct {
	Connected     bool                 `json:"connected"`
	App           *state.GitHubApp     `json:"app,omitempty"`
	Installations []state.Installation `json:"installations"`
	// InstallURL installs the app on another account.
	InstallURL string `json:"install_url,omitempty"`
	// WebhookURL is where GitHub delivers the app's events.
	WebhookURL string `json:"webhook_url,omitempty"`
	// Blocked, if not empty, says why the app cannot be made yet.
	Blocked string `json:"blocked,omitempty"`
}

// GitHub returns the state of the GitHub connection.
func (cp *ControlPlane) GitHub(ctx context.Context) (GitHubInfo, error) {
	info := GitHubInfo{Installations: []state.Installation{}}
	if cp.PublicURL() == "" {
		info.Blocked = "GitHub needs to reach DokForge: start dokd with --public-url set to the address of its webhook listener"
	} else {
		info.WebhookURL = cp.PublicURL() + AppHookPath
	}
	app, err := cp.store.GitHubApp(ctx)
	if errors.Is(err, state.ErrNotFound) {
		return info, nil
	}
	if err != nil {
		return info, err
	}
	info.Connected, info.App, info.Blocked = true, &app, ""
	info.InstallURL = gitsource.InstallURL(cp.githubWeb, app.Slug)
	if info.Installations, err = cp.store.ListInstallations(ctx); err != nil {
		return info, err
	}
	if info.Installations == nil {
		info.Installations = []state.Installation{}
	}
	return info, nil
}

// GitHubManifestForm is what the dashboard posts to GitHub to make the app.
type GitHubManifestForm struct {
	// URL is where the browser posts the form.
	URL string `json:"url"`
	// Manifest is the form's one field, manifest.
	Manifest string `json:"manifest"`
}

// GitHubManifest makes the manifest of DokForge's GitHub App. origin is the
// dashboard's address, where GitHub sends the browser back; org, if not
// empty, is the organization to make the app under. With writes, it may push
// the branches of the AI's code fixes.
func (cp *ControlPlane) GitHubManifest(ctx context.Context, origin, org string, writes bool) (GitHubManifestForm, error) {
	info, err := cp.GitHub(ctx)
	switch {
	case err != nil:
		return GitHubManifestForm{}, err
	case info.Connected:
		return GitHubManifestForm{}, invalidArg("DokForge already has a GitHub App, %s; disconnect it first", info.App.Name)
	case info.Blocked != "":
		return GitHubManifestForm{}, invalidArg("%s", info.Blocked)
	}
	u, err := url.Parse(origin)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || strings.Trim(u.Path, "/") != "" || u.RawQuery != "" {
		return GitHubManifestForm{}, invalidArg("origin %q must be the dashboard's address, such as https://dok.example.com", origin)
	}
	org = strings.TrimSpace(org)
	if org != "" && !githubLoginRe(org) {
		return GitHubManifestForm{}, invalidArg("%q is not a GitHub organization name", org)
	}
	home := u.Scheme + "://" + u.Host
	name := "DokForge " + strings.TrimPrefix(strings.TrimPrefix(cp.PublicURL(), "https://"), "http://")
	if r := []rune(name); len(r) > 34 {
		name = string(r[:34]) // GitHub's limit; the name can be changed on GitHub's page
	}
	m := gitsource.NewAppManifest(name, home, cp.PublicURL()+AppHookPath, home+"/settings/github", writes)
	body, err := json.Marshal(m)
	if err != nil {
		return GitHubManifestForm{}, err
	}
	st, err := cp.newManifestState()
	if err != nil {
		return GitHubManifestForm{}, err
	}
	return GitHubManifestForm{URL: gitsource.ManifestURL(cp.githubWeb, org, st), Manifest: string(body)}, nil
}

// githubLoginRe checks a GitHub user or organization name.
func githubLoginRe(s string) bool {
	if len(s) > 39 || strings.HasPrefix(s, "-") || strings.HasSuffix(s, "-") {
		return false
	}
	for _, r := range s {
		if !(r == '-' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z') {
			return false
		}
	}
	return s != ""
}

func (cp *ControlPlane) newManifestState() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	st := hex.EncodeToString(b[:])
	cp.gh.mu.Lock()
	defer cp.gh.mu.Unlock()
	now := cp.now()
	for k, exp := range cp.gh.states {
		if now.After(exp) {
			delete(cp.gh.states, k)
		}
	}
	cp.gh.states[st] = now.Add(manifestTTL)
	return st, nil
}

// takeManifestState checks a state GitHub sent back, once.
func (cp *ControlPlane) takeManifestState(st string) bool {
	cp.gh.mu.Lock()
	defer cp.gh.mu.Unlock()
	exp, ok := cp.gh.states[st]
	delete(cp.gh.states, st)
	return ok && !cp.now().After(exp)
}

// GitHubConnect finishes making the app: GitHub sent the browser back with
// code and the state from GitHubManifest.
func (cp *ControlPlane) GitHubConnect(ctx context.Context, code, st string) (GitHubInfo, error) {
	if !cp.takeManifestState(st) {
		return GitHubInfo{}, invalidArg("this GitHub App was not started from this DokForge, or it took over an hour; create it again")
	}
	if code == "" {
		return GitHubInfo{}, invalidArg("GitHub sent no code")
	}
	creds, err := cp.github.ConvertManifest(ctx, code)
	if err != nil {
		return GitHubInfo{}, invalidArg("finish making the GitHub App: %v", err)
	}
	if _, err := gitsource.ParseAppKey(creds.PEM); err != nil {
		return GitHubInfo{}, invalidArg("the GitHub App's key: %v", err)
	}
	app := state.GitHubApp{
		AppID: creds.ID, Slug: creds.Slug, Name: creds.Name, HTMLURL: creds.HTMLURL, Owner: creds.Owner.Login,
		ClientID: creds.ClientID, ClientSecret: creds.ClientSecret, PrivateKey: creds.PEM, WebhookSecret: creds.WebhookSecret,
		CreatedAt: cp.now(),
	}
	if err := cp.store.SaveGitHubApp(ctx, app); err != nil {
		return GitHubInfo{}, storeErr(err)
	}
	cp.log.Info("GitHub App connected", "app", app.Slug, "owner", app.Owner)
	cp.emit(EventSettings, "", "", "")
	return cp.GitHub(ctx)
}

// GitHubInstalled records an installation GitHub sent the browser back
// with, after checking with GitHub that it is the app's.
func (cp *ControlPlane) GitHubInstalled(ctx context.Context, id int64) (GitHubInfo, error) {
	jwt, err := cp.appJWT(ctx)
	if errors.Is(err, errNoApp) {
		return GitHubInfo{}, invalidArg("DokForge has no GitHub App; connect GitHub first")
	}
	if err != nil {
		return GitHubInfo{}, err
	}
	inst, err := cp.github.GetInstallation(ctx, jwt, id)
	if errors.Is(err, gitsource.ErrNotFound) {
		return GitHubInfo{}, invalidArg("installation %d is not one of this GitHub App's", id)
	}
	if err != nil {
		return GitHubInfo{}, fmt.Errorf("look up the installation on GitHub: %w", err)
	}
	if err := cp.saveInstallation(ctx, inst); err != nil {
		return GitHubInfo{}, err
	}
	return cp.GitHub(ctx)
}

func (cp *ControlPlane) saveInstallation(ctx context.Context, inst gitsource.Installation) error {
	err := cp.store.SaveInstallation(ctx, state.Installation{
		ID: inst.ID, Account: inst.Account.Login, AccountType: inst.Account.Type,
		RepositorySelection: inst.RepositorySelection, Suspended: inst.SuspendedAt != nil, CreatedAt: cp.now(),
	})
	if err != nil {
		return storeErr(err)
	}
	cp.forgetToken(inst.ID)
	cp.log.Info("GitHub App installed", "account", inst.Account.Login, "installation", inst.ID, "suspended", inst.SuspendedAt != nil)
	cp.emit(EventSettings, "", "", "")
	return nil
}

// GitHubDisconnect forgets the GitHub App. The app stays on GitHub until
// its owner deletes it there.
func (cp *ControlPlane) GitHubDisconnect(ctx context.Context) error {
	if err := cp.store.DeleteGitHubApp(ctx); err != nil {
		return err
	}
	cp.gh.mu.Lock()
	cp.gh.key, cp.gh.appID, cp.gh.tokens = nil, 0, map[int64]appToken{}
	cp.gh.mu.Unlock()
	cp.log.Info("GitHub App disconnected")
	cp.emit(EventSettings, "", "", "")
	return nil
}

// GitHubRepository is a repository the GitHub App reaches.
type GitHubRepository struct {
	FullName      string     `json:"full_name"`
	URL           string     `json:"url"`
	DefaultBranch string     `json:"default_branch"`
	Private       bool       `json:"private"`
	PushedAt      *time.Time `json:"pushed_at,omitempty"`
}

// GitHubRepositories lists the repositories of every installation, most
// recently pushed first.
func (cp *ControlPlane) GitHubRepositories(ctx context.Context) ([]GitHubRepository, error) {
	insts, err := cp.store.ListInstallations(ctx)
	if err != nil {
		return nil, err
	}
	out := []GitHubRepository{}
	var errs []error
	for _, in := range insts {
		if in.Suspended {
			continue
		}
		token, err := cp.installationToken(ctx, in.ID)
		if err == nil {
			var repos []gitsource.Repository
			if repos, err = cp.github.InstallationRepositories(ctx, token); err == nil {
				for _, r := range repos {
					out = append(out, GitHubRepository{FullName: r.FullName, URL: r.CloneURL, DefaultBranch: r.DefaultBranch,
						Private: r.Private, PushedAt: r.PushedAt})
				}
				continue
			}
		}
		errs = append(errs, fmt.Errorf("%s: %w", in.Account, err))
	}
	if len(out) == 0 && len(errs) > 0 {
		return nil, fmt.Errorf("list repositories on GitHub: %w", errors.Join(errs...))
	}
	slices.SortStableFunc(out, func(a, b GitHubRepository) int {
		switch {
		case a.PushedAt == nil && b.PushedAt == nil:
			return cmp.Compare(strings.ToLower(a.FullName), strings.ToLower(b.FullName))
		case a.PushedAt == nil:
			return 1
		case b.PushedAt == nil:
			return -1
		}
		return b.PushedAt.Compare(*a.PushedAt)
	})
	return out, nil
}

// appJWT signs a token as the app, parsing its key once.
func (cp *ControlPlane) appJWT(ctx context.Context) (string, error) {
	app, err := cp.store.GitHubApp(ctx)
	if errors.Is(err, state.ErrNotFound) {
		return "", errNoApp
	}
	if err != nil {
		return "", err
	}
	cp.gh.mu.Lock()
	key := cp.gh.key
	if key == nil || cp.gh.appID != app.AppID {
		if key, err = gitsource.ParseAppKey(app.PrivateKey); err != nil {
			cp.gh.mu.Unlock()
			return "", err
		}
		cp.gh.key, cp.gh.appID, cp.gh.tokens = key, app.AppID, map[int64]appToken{}
	}
	cp.gh.mu.Unlock()
	return gitsource.AppJWT(app.AppID, key, cp.now())
}

// installationToken returns a token that acts as an installation, reusing
// one until five minutes before it expires.
func (cp *ControlPlane) installationToken(ctx context.Context, id int64) (string, error) {
	jwt, err := cp.appJWT(ctx)
	if err != nil {
		return "", err
	}
	cp.gh.mu.Lock()
	t, ok := cp.gh.tokens[id]
	cp.gh.mu.Unlock()
	if ok && cp.now().Add(5*time.Minute).Before(t.expires) {
		return t.token, nil
	}
	made, err := cp.github.InstallationToken(ctx, jwt, id)
	if err != nil {
		return "", err
	}
	cp.gh.mu.Lock()
	cp.gh.tokens[id] = appToken{token: made.Token, expires: made.ExpiresAt, writes: made.Permissions["contents"] == "write"}
	cp.gh.mu.Unlock()
	return made.Token, nil
}

func (cp *ControlPlane) forgetToken(id int64) {
	cp.gh.mu.Lock()
	delete(cp.gh.tokens, id)
	cp.gh.mu.Unlock()
}

// appTokenFor returns an installation token for a GitHub account, or
// errNoApp if the app is not installed there.
func (cp *ControlPlane) appTokenFor(ctx context.Context, account string) (string, error) {
	in, err := cp.store.InstallationFor(ctx, account)
	if errors.Is(err, state.ErrNotFound) {
		return "", errNoApp
	}
	if err != nil {
		return "", err
	}
	return cp.installationToken(ctx, in.ID)
}

// gitToken returns the token to reach a repository with: the service's own
// token if it has one (serviceID may be empty for a service not yet made),
// otherwise the GitHub App's for the repository's owner, or that of the git
// connection that covers the repository, otherwise "".
func (cp *ControlPlane) gitToken(ctx context.Context, serviceID string, git state.GitSource) (string, error) {
	if serviceID != "" {
		token, err := cp.store.GitToken(ctx, serviceID, git.Repository)
		if err != nil || token != "" {
			return token, err
		}
	}
	owner, _, ok := git.GitHubRepo()
	if !ok {
		c, err := cp.store.GitConnectionFor(ctx, git.Repository)
		if errors.Is(err, state.ErrNotFound) {
			return "", nil
		}
		return c.Token, err
	}
	token, err := cp.appTokenFor(ctx, owner)
	if errors.Is(err, errNoApp) {
		return "", nil
	}
	if err != nil {
		// Public repositories still work without a token.
		cp.log.Warn("GitHub App token", "account", owner, "err", err)
		return "", nil
	}
	return token, nil
}

// GitHubAppHook handles one delivery to the GitHub App's webhook.
func (cp *ControlPlane) GitHubAppHook(ctx context.Context, event, signature string, body []byte) HookResult {
	ctx, cancel := hookContext(ctx)
	defer cancel()
	app, err := cp.store.GitHubApp(ctx)
	if errors.Is(err, state.ErrNotFound) {
		return HookResult{Status: http.StatusNotFound, Message: "DokForge has no GitHub App, or the signature is wrong"}
	}
	if err != nil {
		cp.log.Error("look up GitHub App", "err", err)
		return HookResult{Status: http.StatusInternalServerError, Message: "internal error"}
	}
	if !gitsource.VerifySignature(app.WebhookSecret, body, signature) {
		cp.log.Warn("GitHub App delivery with a wrong signature")
		return HookResult{Status: http.StatusUnauthorized, Message: "DokForge has no GitHub App, or the signature is wrong"}
	}
	switch event {
	case "ping":
		return HookResult{Status: http.StatusOK, Message: "pong"}
	case "installation":
		return cp.installationHook(ctx, body)
	case "push":
		return cp.appPushHook(ctx, body)
	case "pull_request":
		return cp.appPullRequestHook(ctx, body)
	case "status", "check_run", "check_suite":
		hook, err := gitsource.ParseHook(gitsource.GitHub, http.Header{"X-Github-Event": {event}}, body)
		if err != nil {
			return HookResult{Status: http.StatusBadRequest, Message: err.Error()}
		}
		if hook.Checked == nil {
			return HookResult{Status: http.StatusOK, Message: "ignored: " + hook.Ignored}
		}
		repository := hook.Checked.Repository
		if g, err := (state.GitSource{Repository: repository}).Normalized(); err == nil {
			repository = g.Repository
		}
		return cp.checksChanged(ctx, repository, hook.Checked)
	}
	return HookResult{Status: http.StatusOK, Message: fmt.Sprintf("ignored: DokForge acts on push and pull_request events, not %q", event)}
}

func (cp *ControlPlane) installationHook(ctx context.Context, body []byte) HookResult {
	var ev gitsource.InstallationEvent
	if err := json.Unmarshal(body, &ev); err != nil || ev.Installation.ID == 0 {
		return HookResult{Status: http.StatusBadRequest, Message: "the payload is not an installation event"}
	}
	switch ev.Action {
	case "deleted":
		if err := cp.store.DeleteInstallation(ctx, ev.Installation.ID); err != nil {
			cp.log.Error("forget installation", "err", err)
			return HookResult{Status: http.StatusInternalServerError, Message: "internal error"}
		}
		cp.forgetToken(ev.Installation.ID)
		cp.log.Info("GitHub App uninstalled", "account", ev.Installation.Account.Login)
		cp.emit(EventSettings, "", "", "")
		return HookResult{Status: http.StatusOK, Message: "forgot the installation on " + ev.Installation.Account.Login}
	case "created", "suspend", "unsuspend", "new_permissions_accepted":
		if ev.Action == "suspend" && ev.Installation.SuspendedAt == nil {
			now := cp.now()
			ev.Installation.SuspendedAt = &now
		}
		if ev.Action == "unsuspend" {
			ev.Installation.SuspendedAt = nil
		}
		if err := cp.saveInstallation(ctx, ev.Installation); err != nil {
			cp.log.Error("record installation", "err", err)
			return HookResult{Status: http.StatusInternalServerError, Message: "internal error"}
		}
		return HookResult{Status: http.StatusOK, Message: "recorded the installation on " + ev.Installation.Account.Login}
	}
	return HookResult{Status: http.StatusOK, Message: fmt.Sprintf("ignored: installation %s", ev.Action)}
}

// repoURL is the URL DokForge stores for a github.com repository.
func repoURL(fullName string) string { return "https://github.com/" + fullName + ".git" }

func (cp *ControlPlane) appPushHook(ctx context.Context, body []byte) HookResult {
	var push gitsource.PushEvent
	if err := json.Unmarshal(body, &push); err != nil || push.Repository.FullName == "" {
		return HookResult{Status: http.StatusBadRequest, Message: "the payload is not a push event"}
	}
	repository := repoURL(push.Repository.FullName)
	ctx, done := cp.deliveryTurn(ctx, repository)
	defer done()
	return cp.pushHook(ctx, "", repository, push.Neutral())
}

func (cp *ControlPlane) appPullRequestHook(ctx context.Context, body []byte) HookResult {
	var ev gitsource.PullRequestEvent
	if err := json.Unmarshal(body, &ev); err != nil || ev.Number < 1 || ev.PullRequest.Base.Repo.FullName == "" {
		return HookResult{Status: http.StatusBadRequest, Message: "the payload is not a pull request event"}
	}
	c, why := ev.Neutral()
	if c == nil {
		return HookResult{Status: http.StatusOK, Message: "ignored: " + why}
	}
	repository := repoURL(ev.PullRequest.Base.Repo.FullName)
	ctx, done := cp.deliveryTurn(ctx, repository)
	defer done()
	return cp.changeForAll(ctx, repository, c)
}

// mergeResults joins the answers for several projects into one: the worst
// status, and every message.
func mergeResults(results []HookResult) HookResult {
	out := HookResult{Status: http.StatusOK}
	var msgs []string
	for _, r := range results {
		out.Status = max(out.Status, r.Status)
		if out.Build == 0 {
			out.Build = r.Build
		}
		msgs = append(msgs, r.Message)
	}
	out.Message = strings.Join(msgs, "; ")
	return out
}

// forkAllowed reports whether a merge or pull request from a fork may have
// a preview: its author must be able to write to the target repository,
// which DokForge checks through the GitHub App or the git connection that
// covers the repository. why says what was decided.
func (cp *ControlPlane) forkAllowed(ctx context.Context, svc state.Service, c *gitsource.Change) (ok bool, why string) {
	user, repo := cmpOr(c.Author, c.AuthorID), c.BaseRepo
	if owner, name, isGitHub := svc.Git.GitHubRepo(); isGitHub {
		token, err := cp.appTokenFor(ctx, owner)
		if errors.Is(err, errNoApp) {
			return false, fmt.Sprintf("pull request #%d comes from a fork, and previews run with your environment variables; "+
				"connect the GitHub App so DokForge can check that its author can write to the repository", c.Number)
		}
		if err == nil {
			ok, err = cp.github.CanWrite(ctx, token, owner, name, c.AuthorID)
		}
		if err != nil {
			cp.log.Warn("check a fork author's permission", "user", user, "err", err)
			return false, fmt.Sprintf("pull request #%d comes from a fork, and DokForge could not check that %s can write to %s", c.Number, user, repo)
		}
	} else {
		f, path := cp.forge(ctx, svc.ID, *svc.Git)
		if f == nil {
			return false, fmt.Sprintf("#%d comes from a fork, and previews run with your environment variables; "+
				"connect the git host in Settings so DokForge can check that its author can write to the repository", c.Number)
		}
		var err error
		if ok, err = f.CanWrite(ctx, path, c.AuthorID); err != nil {
			cp.log.Warn("check a fork author's permission", "user", user, "err", err)
			return false, fmt.Sprintf("#%d comes from a fork, and DokForge could not check that %s can write to %s", c.Number, user, path)
		}
	}
	if !ok {
		return false, fmt.Sprintf("#%d comes from a fork, and %s cannot write to %s", c.Number, user, repo)
	}
	return true, ""
}

// githubDeployment reports a build to GitHub's Deployments API, through the
// GitHub App only. With create it makes the deployment first, for build number
// of svc, and records it; without, a build that has none is left alone. It
// runs in the background, after what was told of the build before.
func (cp *ControlPlane) githubDeployment(svc state.Service, number int, commit string, create bool, st gitsource.DeploymentStatus) {
	if svc.Git == nil {
		return
	}
	owner, repo, ok := svc.Git.GitHubRepo()
	if !ok {
		return
	}
	cp.statusWG.Add(1)
	cp.tell(fmt.Sprintf("build %s %d", svc.ID, number), func() {
		defer cp.statusWG.Done()
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		token, err := cp.appTokenFor(ctx, owner)
		if err != nil {
			if !errors.Is(err, errNoApp) {
				cp.log.Warn("GitHub App token", "account", owner, "err", err)
			}
			return
		}
		id, err := cp.store.BuildGitHubDeployment(ctx, svc.ID, number)
		if err != nil || id == 0 && !create {
			return // the build is gone, or was not reported
		}
		if id == 0 {
			id, err = cp.github.CreateDeployment(ctx, token, owner, repo, gitsource.Deployment{
				Ref:         commit,
				Environment: svc.Label(),
				Description: fmt.Sprintf("DokForge build #%d", number),
				Transient:   svc.Preview,
				Production:  svc.Environment == "" || svc.Environment == "production",
			})
			if err == nil {
				err = cp.store.SetBuildGitHubDeployment(ctx, svc.ID, number, id)
			}
			if err != nil {
				cp.log.Warn("create GitHub deployment", "service", svc.Label(), "build", number, "err", err)
				return
			}
		}
		if err := cp.github.SetDeploymentStatus(ctx, token, owner, repo, id, st); err != nil {
			cp.log.Warn("set GitHub deployment status", "service", svc.Label(), "deployment", id, "err", err)
		}
	})
}

// serviceURL is a service's first public address, if it has one.
func serviceURL(svc state.Service) string {
	if len(svc.Domains) == 0 {
		return ""
	}
	return "https://" + svc.Domains[0].Host
}
