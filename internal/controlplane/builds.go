package controlplane

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"google.golang.org/protobuf/proto"

	agentv1 "github.com/Disdemon/Slipway/gen/go/slipway/agent/v1"
	"github.com/Disdemon/Slipway/internal/gitsource"
	"github.com/Disdemon/Slipway/internal/state"
)

// maxBuildsListed bounds one build history listing.
const maxBuildsListed = 100

// HooksPath is where GitHub webhooks are served, followed by a webhook ID.
const HooksPath = "/hooks/github/"

func invalidArg(format string, args ...any) error {
	return &invalidArgError{fmt.Errorf(format, args...)}
}

// resolve finds the commit at the head of a source's branch.
func (cp *ControlPlane) resolve(ctx context.Context, git state.GitSource, token string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	sha, err := cp.resolveBranch(ctx, git.Repository, git.Branch, token)
	if err != nil {
		return "", invalidArg("read branch %s of %s: %v", git.Branch, git.Repository, err)
	}
	return sha, nil
}

// needsBuild reports whether a change to a service built from git should
// build its branch: it is new to git, its source changed, or it has no image
// yet and no build under way, or its last build did not succeed.
func needsBuild(existing *state.Service, git state.GitSource) bool {
	if existing == nil || existing.Git == nil || *existing.Git != git {
		return true
	}
	if existing.Build.Status.Active() {
		return false
	}
	return existing.Spec.Image == "" || existing.Build.Status == state.BuildFailed || existing.Build.Status == state.BuildCanceled
}

// prepareGit normalizes a git source and, if the change will build, resolves
// the commit to build before anything is saved, so a wrong repository or
// branch is refused at once.
func (cp *ControlPlane) prepareGit(ctx context.Context, project, env, name string, opts *state.ServiceOptions) (string, error) {
	if opts.Git == nil {
		return "", nil
	}
	git, err := opts.Git.Normalized()
	if err != nil {
		return "", &invalidArgError{err}
	}
	opts.Git = &git
	var existing *state.Service
	cur, err := cp.store.GetService(ctx, project, env, name)
	switch {
	case err == nil:
		existing = &cur
	case !errors.Is(err, state.ErrNotFound):
		return "", err
	}
	if git.Uploaded() {
		return cp.prepareUpload(existing, git, name, opts.Upload)
	}
	if !needsBuild(existing, git) {
		return "", nil
	}
	var token string
	if opts.GitToken != nil {
		token = strings.TrimSpace(*opts.GitToken)
	}
	if token == "" {
		var id string
		if existing != nil && opts.GitToken == nil {
			id = existing.ID
		}
		if token, err = cp.gitToken(ctx, id, git); err != nil {
			return "", err
		}
	}
	return cp.resolve(ctx, git, token)
}

// prepareUpload is prepareGit for a service built from uploaded source: the
// digest to build, if it is to build. Without a digest it builds the source
// it last built, if it must build at all.
func (cp *ControlPlane) prepareUpload(existing *state.Service, git state.GitSource, name, digest string) (string, error) {
	wasUploaded := existing != nil && existing.Git != nil && existing.Git.Uploaded()
	switch {
	case digest == "" && !wasUploaded:
		return "", invalidArg("%s is built from uploaded source: run slip up where its slipway.toml is", name)
	case digest == "" && !needsBuild(existing, git):
		return "", nil
	case digest == "":
		if digest = existing.Build.Commit; !state.ValidDigest(digest) {
			return "", invalidArg("%s has no uploaded source to build: run slip up where its slipway.toml is", name)
		}
	case !state.ValidDigest(digest):
		return "", invalidArg("upload %q is not the SHA-256 of an uploaded source", digest)
	}
	if !cp.sources.Has(digest) {
		return "", invalidArg("the source %s was not uploaded, or is gone: run slip up again", digest[:12])
	}
	if wasUploaded && existing.Build.Commit == digest && !needsBuild(existing, git) {
		return "", nil
	}
	return digest, nil
}

// queueBuild queues a build and tells the node and the commit.
func (cp *ControlPlane) queueBuild(ctx context.Context, svc state.Service, req state.BuildRequest) (state.Build, error) {
	// The same push can arrive twice, through a repository webhook and the
	// GitHub App: a build of the commit under way is enough.
	if svc.Build.Status.Active() && svc.Build.Commit == req.Commit && req.Trigger == state.TriggerPush {
		return state.Build{BuildSummary: svc.Build}, nil
	}
	b, change, err := cp.store.QueueBuild(ctx, svc.ID, req, cp.now())
	if err != nil {
		return state.Build{}, storeErr(err)
	}
	cp.notify(change)
	cp.emit(EventBuild, svc.Project, svc.Environment, svc.Name)
	cp.log.Info("build queued", "service", svc.Label(), "build", b.Number,
		"commit", b.Commit, "trigger", b.Trigger, "node_id", svc.NodeID)
	cp.commitStatus(svc, b.Commit, gitsource.StatusPending, fmt.Sprintf("Building as build #%d", b.Number))
	cp.githubDeployment(svc, b.Number, 0, b.Commit, gitsource.DeploymentStatus{
		State: gitsource.DeployInProgress, Description: fmt.Sprintf("Building as build #%d", b.Number)})
	return b, nil
}

// Build queues a build of a service built from git: of commit, or of the
// head of its branch if commit is empty.
func (cp *ControlPlane) Build(ctx context.Context, project, env, name, commit string) (state.Build, error) {
	svc, err := cp.store.GetService(ctx, project, env, name)
	if err != nil {
		return state.Build{}, err
	}
	if svc.Git == nil {
		return state.Build{}, invalidArg("%s is not built from git; give it a repository with slip run --git", svc.Label())
	}
	if svc.Git.Uploaded() {
		// Built again from the source uploaded last.
		if commit == "" {
			commit = svc.Build.Commit
		}
		if !state.ValidDigest(commit) || !cp.sources.Has(commit) {
			return state.Build{}, invalidArg("%s is built from uploaded source, and that source is gone: run slip up again", svc.Label())
		}
		return cp.queueBuild(ctx, svc, state.BuildRequest{Commit: commit, Trigger: state.TriggerManual})
	}
	if commit == "" {
		token, err := cp.gitToken(ctx, svc.ID, *svc.Git)
		if err != nil {
			return state.Build{}, err
		}
		if commit, err = cp.resolve(ctx, *svc.Git, token); err != nil {
			return state.Build{}, err
		}
	} else if commit = strings.ToLower(strings.TrimSpace(commit)); !state.ValidCommit(commit) {
		return state.Build{}, invalidArg("commit %q must be a full 40-character SHA", commit)
	}
	return cp.queueBuild(ctx, svc, state.BuildRequest{Commit: commit, Trigger: state.TriggerManual})
}

// ListBuilds returns a service's builds, newest first, without logs.
func (cp *ControlPlane) ListBuilds(ctx context.Context, project, env, name string) ([]state.Build, error) {
	return cp.store.ListBuilds(ctx, project, env, name, maxBuildsListed)
}

// GetBuild returns one build with the end of its log.
func (cp *ControlPlane) GetBuild(ctx context.Context, project, env, name string, number int) (state.Build, error) {
	return cp.store.GetBuild(ctx, project, env, name, number)
}

// WebhookInfo is what an operator adds to a repository's webhooks.
type WebhookInfo struct {
	// URL is empty when slipd has no public URL configured; Path is then
	// what goes after it.
	URL         string   `json:"url,omitempty"`
	Path        string   `json:"path"`
	Secret      string   `json:"secret"`
	ContentType string   `json:"content_type"`
	Events      []string `json:"events"`
	// The repository and branch the webhook builds, and whether the service
	// has a token for commit statuses.
	Repository string `json:"repository"`
	Branch     string `json:"branch"`
	TokenSet   bool   `json:"token_set"`
	// ViaApp is true when the GitHub App is installed on the repository's
	// owner: pushes and pull requests arrive without this webhook, and the
	// app reports commit statuses.
	ViaApp bool `json:"via_app"`
}

// Webhook returns the webhook settings of a service built from git. One
// webhook per repository is enough: a push builds every service of the
// project that builds the pushed branch.
func (cp *ControlPlane) Webhook(ctx context.Context, project, env, name string) (WebhookInfo, error) {
	svc, err := cp.store.GetService(ctx, project, env, name)
	if err != nil {
		return WebhookInfo{}, err
	}
	if svc.Git == nil {
		return WebhookInfo{}, invalidArg("%s is not built from git", svc.Label())
	}
	id, secret, err := cp.store.Webhook(ctx, svc.ID)
	if err != nil {
		return WebhookInfo{}, err
	}
	info := WebhookInfo{Path: HooksPath + id, Secret: secret, ContentType: "application/json", Events: []string{"push", "pull_request"},
		Repository: svc.Git.Repository, Branch: svc.Git.Branch, TokenSet: svc.GitTokenSet}
	if cp.publicURL != "" {
		info.URL = cp.publicURL + info.Path
	}
	if owner, _, ok := svc.Git.GitHubRepo(); ok {
		_, err := cp.store.InstallationFor(ctx, owner)
		info.ViaApp = err == nil
	}
	return info, nil
}

// HookResult is the answer to a webhook delivery.
type HookResult struct {
	Status  int    `json:"-"`
	Message string `json:"message"`
	Build   int    `json:"build,omitempty"`
}

// GitHubHook handles one GitHub webhook delivery. A push queues a build of
// the pushed commit for every service of the project, outside previews, that
// builds the pushed branch of the repository; a pull request into the
// service's branch makes, updates or removes its preview when the project has
// previews on.
func (cp *ControlPlane) GitHubHook(ctx context.Context, webhookID, event, signature string, body []byte) HookResult {
	svc, secret, err := cp.store.ServiceByWebhook(ctx, webhookID)
	if errors.Is(err, state.ErrNotFound) {
		return HookResult{Status: http.StatusNotFound, Message: "unknown webhook, or wrong signature"}
	}
	if err != nil {
		cp.log.Error("look up webhook", "err", err)
		return HookResult{Status: http.StatusInternalServerError, Message: "internal error"}
	}
	if !gitsource.VerifySignature(secret, body, signature) {
		cp.log.Warn("webhook with a wrong signature", "service", svc.Label())
		return HookResult{Status: http.StatusUnauthorized, Message: "unknown webhook, or wrong signature"}
	}
	switch event {
	case "ping":
		return HookResult{Status: http.StatusOK, Message: "pong"}
	case "push":
	case "pull_request":
		return cp.pullRequestHook(ctx, svc, body)
	default:
		return HookResult{Status: http.StatusOK, Message: fmt.Sprintf("ignored: Slipway acts on push and pull_request events, not %q", event)}
	}
	var push gitsource.PushEvent
	if err := json.Unmarshal(body, &push); err != nil {
		return HookResult{Status: http.StatusBadRequest, Message: "the payload is not a push event"}
	}
	return cp.pushHook(ctx, svc.Project, svc.Git.Repository, push)
}

// pushHook queues builds for a push to repository: for every service of
// project, or of every project if project is empty, outside previews, that
// builds the pushed branch.
func (cp *ControlPlane) pushHook(ctx context.Context, project, repository string, push gitsource.PushEvent) HookResult {
	branch, ok := strings.CutPrefix(push.Ref, "refs/heads/")
	if !ok {
		return HookResult{Status: http.StatusOK, Message: fmt.Sprintf("ignored: %s is not a branch", push.Ref)}
	}
	if push.Deleted || strings.Trim(push.After, "0") == "" {
		return HookResult{Status: http.StatusOK, Message: "ignored: the branch was deleted"}
	}
	if !state.ValidCommit(push.After) {
		return HookResult{Status: http.StatusBadRequest, Message: "the push has no valid commit"}
	}
	// Stacks first: a changed file can change the services to build.
	stacks := cp.pushStacks(ctx, project, repository, branch, push.After)
	targets, err := cp.store.ServicesForPush(ctx, project, repository, branch)
	if err != nil {
		cp.log.Error("look up services for a push", "err", err)
		return HookResult{Status: http.StatusInternalServerError, Message: "internal error"}
	}
	// A stack's service whose build applying the stack just queued.
	targets = slices.DeleteFunc(targets, func(t state.Service) bool {
		return t.Stack != "" && t.Build.Commit == push.After && t.Build.Status.Active()
	})
	if len(targets) == 0 && len(stacks) > 0 {
		return HookResult{Status: http.StatusAccepted, Message: strings.Join(stacks, "; ")}
	}
	if len(targets) == 0 {
		where := "no service"
		if project != "" {
			where = "no service of " + project
		}
		return HookResult{Status: http.StatusOK, Message: fmt.Sprintf("ignored: %s builds %s", where, branch)}
	}
	var queued []string
	var first int
	for _, t := range targets {
		b, err := cp.queueBuild(ctx, t, state.BuildRequest{Commit: push.After, Trigger: state.TriggerPush, Title: push.Title()})
		if err != nil {
			if errors.Is(err, ErrInvalidArgument) && len(targets) == 1 {
				return HookResult{Status: http.StatusConflict, Message: err.Error()}
			}
			cp.log.Warn("queue build from webhook", "service", t.Label(), "err", err)
			continue
		}
		if first == 0 {
			first = b.Number
		}
		cp.auditSystem(ctx, "build.push", t.Project, t.Environment, t.Name,
			map[string]any{"build": b.Number, "commit": push.After, "branch": branch, "repository": repository})
		queued = append(queued, fmt.Sprintf("build #%d of %s", b.Number, t.Label()))
	}
	if len(queued) == 0 {
		return HookResult{Status: http.StatusInternalServerError, Message: "no build was queued"}
	}
	return HookResult{Status: http.StatusAccepted, Build: first,
		Message: strings.Join(append(stacks, fmt.Sprintf("queued %s at %s", strings.Join(queued, ", "), push.After[:12])), "; ")}
}

// SetBuilder makes a node a builder, or stops it being one if settings is
// nil.
func (cp *ControlPlane) SetBuilder(ctx context.Context, nodeID string, settings *state.BuilderSettings) (NodeStatus, error) {
	node, change, err := cp.store.SetBuilder(ctx, nodeID, settings)
	if err != nil {
		return NodeStatus{}, storeErr(err)
	}
	cp.notify(change)
	cp.emitNode(EventNode, nodeID)
	if settings != nil {
		cp.log.Info("node is a builder", "node_id", nodeID, "cpu_millis", settings.CPUMillis, "memory_bytes", settings.MemoryBytes)
	} else {
		cp.log.Info("node is no longer a builder", "node_id", nodeID)
	}
	return cp.nodeStatus(node), nil
}

// buildState maps a reported build state to the store's.
func buildState(s agentv1.BuildState) (state.BuildStatus, bool) {
	switch s {
	case agentv1.BuildState_BUILD_STATE_RUNNING:
		return state.BuildRunning, true
	case agentv1.BuildState_BUILD_STATE_SUCCEEDED:
		return state.BuildSucceeded, true
	case agentv1.BuildState_BUILD_STATE_FAILED:
		return state.BuildFailed, true
	}
	return "", false
}

// settleBuilds records what a node reported about its builds, skipping
// statuses it already reported. A build that succeeded deploys.
func (cp *ControlPlane) settleBuilds(ctx context.Context, nodeID string, prev map[string]*agentv1.BuildStatus, req *agentv1.ReportStatusRequest) error {
	var errs []error
	for _, b := range req.GetBuilds() {
		k := buildKey(b)
		if p, ok := prev[k]; ok && proto.Equal(p, b) {
			continue
		}
		st, ok := buildState(b.GetState())
		if !ok {
			continue
		}
		out, err := cp.store.UpdateBuild(ctx, nodeID, b.GetWorkload(), int(b.GetNumber()), state.BuildUpdate{
			Status:  st,
			Message: b.GetMessage(),
			Log:     b.GetLogTail(),
			LogSize: int64(b.GetLogSize()),
		}, cp.now())
		if err != nil {
			errs = append(errs, fmt.Errorf("record build %s: %w", k, err))
			continue
		}
		if !out.Settled {
			cp.events.Publish(Event{Kind: EventBuild, Node: nodeID})
			continue
		}
		cp.notify(out.Change)
		svc, build := out.Service, out.Build
		cp.emit(EventBuild, svc.Project, svc.Environment, svc.Name)
		switch {
		case st == state.BuildFailed:
			cp.log.Warn("build failed", "service", svc.Label(), "build", build.Number, "reason", build.Message)
			cp.commitStatus(svc, build.Commit, gitsource.StatusFailure, fmt.Sprintf("Build #%d failed: %s", build.Number, build.Message))
			cp.reportBuild(svc, build, gitsource.DeployFailure, fmt.Sprintf("Build #%d failed: %s", build.Number, build.Message))
		case out.Deployed:
			cp.log.Info("build succeeded; deploying", "service", svc.Label(), "build", build.Number,
				"deploy", build.Deploy, "image", build.Image)
			cp.commitStatus(svc, build.Commit, gitsource.StatusPending, fmt.Sprintf("Built; deploying as deploy #%d", build.Deploy))
			cp.reportBuild(svc, build, gitsource.DeployInProgress, fmt.Sprintf("Built; deploying as deploy #%d", build.Deploy))
		default:
			cp.log.Info("build succeeded; not deployed", "service", svc.Label(), "build", build.Number,
				"reason", out.NotDeployed)
			cp.commitStatus(svc, build.Commit, gitsource.StatusSuccess, fmt.Sprintf("Built, not deployed: %s", out.NotDeployed))
			cp.reportBuild(svc, build, gitsource.DeployInactive, fmt.Sprintf("Built, not deployed: %s", out.NotDeployed))
		}
	}
	return errors.Join(errs...)
}

func buildKey(b *agentv1.BuildStatus) string {
	return fmt.Sprintf("%s#%d", b.GetWorkload(), b.GetNumber())
}

// deployCommitStatus reports a finished deploy of a build to its commit.
func (cp *ControlPlane) deployCommitStatus(ctx context.Context, svc state.Service, number int, status state.DeployStatus, message string, out state.DeployOutcome) {
	if svc.Git == nil {
		return
	}
	b, err := cp.store.BuildForDeploy(ctx, svc.ID, number)
	if err != nil {
		return // not a build's deploy, such as a rollback
	}
	if status == state.DeploySucceeded {
		desc := fmt.Sprintf("Deployed as deploy #%d", number)
		cp.commitStatus(svc, b.Commit, gitsource.StatusSuccess, desc)
		cp.reportBuild(svc, b, gitsource.DeploySuccess, desc)
		return
	}
	desc := fmt.Sprintf("Deploy #%d failed: %s", number, message)
	if out.RolledBackTo != 0 {
		desc = fmt.Sprintf("Deploy #%d failed and rolled back to #%d: %s", number, out.RolledBackTo, message)
	}
	cp.commitStatus(svc, b.Commit, gitsource.StatusFailure, desc)
	cp.reportBuild(svc, b, gitsource.DeployFailure, desc)
}

// reportBuild sets the state of a build's GitHub deployment, if it has one.
func (cp *ControlPlane) reportBuild(svc state.Service, b state.Build, st, description string) {
	if b.GitHubDeployment == 0 {
		return
	}
	ds := gitsource.DeploymentStatus{State: st, Description: description}
	if st == gitsource.DeploySuccess {
		ds.EnvironmentURL, ds.AutoInactive = serviceURL(svc), true
	}
	cp.githubDeployment(svc, b.Number, b.GitHubDeployment, b.Commit, ds)
}

// commitStatus sets a GitHub commit status in the background, for a service
// with a github.com repository and a token, its own or the GitHub App's.
func (cp *ControlPlane) commitStatus(svc state.Service, commit, st, description string) {
	if svc.Git == nil {
		return
	}
	owner, repo, ok := svc.Git.GitHubRepo()
	if !ok {
		return
	}
	cp.statusWG.Add(1)
	go func() {
		defer cp.statusWG.Done()
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		token, err := cp.gitToken(ctx, svc.ID, *svc.Git)
		if err != nil || token == "" {
			return
		}
		err = cp.github.Set(ctx, token, owner, repo, commit, gitsource.Status{
			State:       st,
			Description: description,
			Context:     "slipway/" + svc.Label(),
		})
		if err != nil {
			cp.log.Warn("set commit status", "service", svc.Label(), "commit", commit, "err", err)
		}
	}()
}
