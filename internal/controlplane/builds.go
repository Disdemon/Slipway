package controlplane

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"
	"time"

	"google.golang.org/protobuf/proto"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/gitsource"
	"github.com/Disdemon/DokForge/internal/pathfilter"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/workload"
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
	if existing == nil || existing.Git == nil || !existing.Git.SameBuild(git) {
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
	var existing *state.Service
	cur, err := cp.store.GetService(ctx, project, env, name)
	switch {
	case err == nil:
		existing = &cur
	case !errors.Is(err, state.ErrNotFound):
		return "", err
	}
	wanted := *opts.Git
	if existing != nil {
		// Waiting for CI is not turned off by a change that says nothing of it,
		// nor is the time limit of its builds.
		wanted = wanted.KeepCIGate(existing.Git).KeepBuildTimeout(existing.Git)
	}
	git, err := wanted.Normalized()
	if err != nil {
		return "", &invalidArgError{err}
	}
	opts.Git = &git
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
		// The token it has is for the repository it was given for, and goes
		// to no other.
		if existing != nil && opts.GitToken == nil && existing.Git != nil && existing.Git.Repository == git.Repository {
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
		return "", invalidArg("%s is built from uploaded source: run dok up where its dokforge.toml is", name)
	case digest == "" && !needsBuild(existing, git):
		return "", nil
	case digest == "":
		if digest = existing.Build.Commit; !state.ValidDigest(digest) {
			return "", invalidArg("%s has no uploaded source to build: run dok up where its dokforge.toml is", name)
		}
	case !state.ValidDigest(digest):
		return "", invalidArg("upload %q is not the SHA-256 of an uploaded source", digest)
	}
	if !cp.sources.Has(digest) {
		return "", invalidArg("the source %s was not uploaded, or is gone: run dok up again", digest[:12])
	}
	if wasUploaded && existing.Build.Commit == digest && !needsBuild(existing, git) {
		return "", nil
	}
	return digest, nil
}

// queueBuild queues a build and tells the node and the commit.
func (cp *ControlPlane) queueBuild(ctx context.Context, svc state.Service, req state.BuildRequest) (state.Build, error) {
	// The same push can arrive twice, through a repository webhook and the
	// GitHub App: a build of the commit under way is enough. The deliveries
	// take turns, so the service is as the first left it.
	if svc.Build.Status.Active() && svc.Build.Commit == req.Commit && req.Trigger == state.TriggerPush {
		return state.Build{BuildSummary: svc.Build}, nil
	}
	req.Offline = cp.offlineFor(ctx, ReplicaFailover)
	b, change, err := cp.store.QueueBuild(ctx, svc.ID, req, cp.now())
	if err != nil {
		return state.Build{}, storeErr(err)
	}
	cp.notify(change)
	if b.Status == state.BuildWaiting {
		cp.buildHeld(svc, b.Number, b.Commit)
	} else {
		cp.buildQueued(svc, b.Number, b.Commit, b.Trigger)
	}
	return b, nil
}

// buildEnded tells of a build whose place something else took.
func (cp *ControlPlane) buildEnded(svc state.Service, b state.Build) {
	svc = asBuilt(svc, b)
	cp.emit(EventBuild, svc.Project, svc.Environment, svc.Name)
	cp.log.Info("build ended", "service", svc.Label(), "build", b.Number, "commit", b.Commit, "reason", b.Message)
	desc := fmt.Sprintf("Build #%d was not finished: %s", b.Number, b.Message)
	cp.commitStatus(svc, b.Commit, gitsource.StatusSuccess, desc)
	cp.reportBuild(svc, b, gitsource.DeployInactive, desc)
}

// asBuilt is a service with the source a build of it was made from: that is
// where what became of the commit is reported, though the service is built
// from another repository by now.
func asBuilt(svc state.Service, b state.Build) state.Service {
	if b.Source.Repository != "" {
		source := b.Source
		svc.Git = &source
	}
	return svc
}

// buildQueued announces a build that was queued.
func (cp *ControlPlane) buildQueued(svc state.Service, number int, commit, trigger string) {
	cp.emit(EventBuild, svc.Project, svc.Environment, svc.Name)
	cp.log.Info("build queued", "service", svc.Label(), "build", number,
		"commit", commit, "trigger", trigger, "node_id", svc.NodeID)
	cp.commitStatus(svc, commit, gitsource.StatusPending, fmt.Sprintf("Building as build #%d", number))
	cp.githubDeployment(svc, number, commit, true, gitsource.DeploymentStatus{
		State: gitsource.DeployInProgress, Description: fmt.Sprintf("Building as build #%d", number)})
}

// Build queues a build of a service built from git: of commit, or of the
// head of its branch if commit is empty.
func (cp *ControlPlane) Build(ctx context.Context, project, env, name, commit string) (state.Build, error) {
	svc, err := cp.store.GetService(ctx, project, env, name)
	if err != nil {
		return state.Build{}, err
	}
	return cp.build(ctx, svc, commit, state.TriggerManual)
}

func (cp *ControlPlane) build(ctx context.Context, svc state.Service, commit, trigger string) (state.Build, error) {
	if svc.Git == nil {
		return state.Build{}, invalidArg("%s is not built from git; give it a repository with dok run --git", svc.Label())
	}
	if svc.Git.Uploaded() {
		// Built again from the source uploaded last.
		if commit == "" {
			commit = svc.Build.Commit
		}
		if !state.ValidDigest(commit) || !cp.sources.Has(commit) {
			return state.Build{}, invalidArg("%s is built from uploaded source, and that source is gone: run dok up again", svc.Label())
		}
		return cp.queueBuild(ctx, svc, state.BuildRequest{Commit: commit, Trigger: trigger})
	}
	if commit == "" {
		turn, done := cp.inTurn(ctx, svc.Git.Repository, turnWait)
		defer done()
		ctx = turn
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
	return cp.queueBuild(ctx, svc, state.BuildRequest{Commit: commit, Trigger: trigger})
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
	// URL is empty when dokd has no public URL configured; Path is then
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
	// Provider is the repository's host, when DokForge knows it: github,
	// gitlab, gitea or bitbucket.
	Provider string `json:"provider,omitempty"`
	// Connection is the address of the git connection that covers the
	// repository, and ViaConnection is true once DokForge added its webhook
	// to the repository: then this one is not needed.
	Connection    string `json:"connection,omitempty"`
	ViaConnection bool   `json:"via_connection"`
}

// providerOfHost names the git host of a repository from its address alone.
func providerOfHost(repository string) string {
	u, err := url.Parse(repository)
	if err != nil {
		return ""
	}
	switch strings.ToLower(u.Host) {
	case "github.com":
		return gitsource.GitHub
	case "gitlab.com":
		return gitsource.GitLab
	case "bitbucket.org":
		return gitsource.Bitbucket
	case "codeberg.org", "gitea.com":
		return gitsource.Gitea
	}
	return ""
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
	events := []string{"push", "pull_request"}
	if _, _, onGitHub := svc.Git.GitHubRepo(); onGitHub && svc.Git.Waits() {
		events = append(events, "status", "check_run", "check_suite")
	}
	info := WebhookInfo{Path: GitHooksPath + id, Secret: secret, ContentType: "application/json", Events: events,
		Repository: svc.Git.Repository, Branch: svc.Git.Branch, TokenSet: svc.GitTokenSet}
	if cp.PublicURL() != "" {
		info.URL = cp.PublicURL() + info.Path
	}
	if owner, _, ok := svc.Git.GitHubRepo(); ok {
		info.Provider = gitsource.GitHub
		_, err := cp.store.InstallationFor(ctx, owner)
		info.ViaApp = err == nil
		return info, nil
	}
	c, err := cp.store.GitConnectionFor(ctx, svc.Git.Repository)
	switch {
	case err == nil:
		info.Provider, info.Connection = c.Provider, c.BaseURL
		_, err := cp.store.ConnectionHook(ctx, c.ID, svc.Git.Repository)
		info.ViaConnection = err == nil
	case !errors.Is(err, state.ErrNotFound):
		return WebhookInfo{}, err
	}
	if info.Provider == "" {
		info.Provider = providerOfHost(svc.Git.Repository)
	}
	return info, nil
}

// HookResult is the answer to a webhook delivery.
type HookResult struct {
	Status  int    `json:"-"`
	Message string `json:"message"`
	Build   int    `json:"build,omitempty"`
}

// heldByCI reports whether a service's last build waits for CI or was refused
// by it: a commit of its changes is not built yet, so whatever a later push
// changes, it is built.
func heldByCI(s state.Service) bool {
	return s.Build.Status == state.BuildWaiting || s.Build.Status == state.BuildCIFailed
}

// pushHook acts on a push to repository: it brings the previews of the pushed
// branch up to date, or removes them with it, and builds what builds it.
func (cp *ControlPlane) pushHook(ctx context.Context, project, repository string, push gitsource.Push) HookResult {
	head := cp.headOf(ctx, repository, push)
	previews := cp.pushPreviews(ctx, project, repository, push, head)
	res := cp.pushServices(ctx, project, repository, push, head)
	if len(previews) == 0 {
		return res
	}
	// That nothing else builds the branch is no news then.
	if !strings.HasPrefix(res.Message, "ignored") {
		previews = append(previews, res)
	}
	return mergeResults(previews)
}

// pushServices queues builds for a push to repository: for every service of
// project, or of every project if project is empty, outside previews, that
// builds the pushed branch. A skip marker in the commit message builds none
// of them, and watch paths leave out those the push does not touch.
func (cp *ControlPlane) pushServices(ctx context.Context, project, repository string, push gitsource.Push, head headFunc) HookResult {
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
	// Stacks first: a changed file can change the services to build. A push
	// that says to be skipped applies none.
	marker := pathfilter.SkipMarker(push.Message)
	var stacks []string
	if marker == "" {
		stacks = cp.pushStacks(ctx, project, repository, branch, push.After, head)
	} else {
		stacks = cp.skippedStacks(ctx, project, repository, branch, skippedByMarker(marker))
	}
	targets, err := cp.store.ServicesForPush(ctx, project, repository, branch)
	if err != nil {
		cp.log.Error("look up services for a push", "err", err)
		return HookResult{Status: http.StatusInternalServerError, Message: "internal error"}
	}
	// A stack's service whose build applying the stack just queued.
	targets = slices.DeleteFunc(targets, func(t state.Service) bool {
		return t.Stack != "" && t.Build.Commit == push.After && t.Build.Status.Active()
	})
	applied := marker == "" && len(stacks) > 0
	if len(targets) == 0 && len(stacks) > 0 {
		status := http.StatusOK
		if applied {
			status = http.StatusAccepted
		}
		return HookResult{Status: status, Message: strings.Join(stacks, "; ")}
	}
	if len(targets) == 0 {
		where := "no service"
		if project != "" {
			where = "no service of " + project
		}
		return HookResult{Status: http.StatusOK, Message: fmt.Sprintf("ignored: %s builds %s", where, branch)}
	}
	var queued, waiting, skipped []string
	var first int
	// What changed is asked once for each commit services were last built
	// from, and only for those that watch.
	changes := changeLists{}
	for _, t := range targets {
		if at := head(t.ID); cp.outdated(ctx, t, push.After, at) {
			skipped = append(skipped, fmt.Sprintf("ignored for %s: %s is at %s by now", t.Label(), branch, shortSHA(at)))
			continue
		}
		why := ""
		switch {
		case marker != "":
			why = skippedByMarker(marker)
		// A service without an image, or whose last build failed, is built
		// whatever changed.
		case len(t.Git.Watch) > 0 && !needsBuild(&t, *t.Git) && !heldByCI(t):
			// Compared with what the service was last built from, not with
			// the previous push: that one may have been skipped or lost.
			files, known := changes.since(t.Build.Commit, func() ([]string, bool) {
				if t.Build.Commit == push.Before {
					return cp.pushFiles(ctx, t, push)
				}
				return cp.filesSince(ctx, t, t.Build.Commit, push.After)
			})
			if known && !pathfilter.Matches(t.Git.Watch, files) {
				why = skippedUnchanged
			}
		}
		if why != "" {
			cp.skipPush(ctx, t, push.After, branch, push.Title, why)
			skipped = append(skipped, fmt.Sprintf("skipped %s: %s", t.Label(), why))
			continue
		}
		b, err := cp.queueBuild(ctx, t, state.BuildRequest{Commit: push.After, Trigger: state.TriggerPush, Title: push.Title})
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
		if b.Status == state.BuildWaiting {
			waiting = append(waiting, fmt.Sprintf("build #%d of %s", b.Number, t.Label()))
		} else {
			queued = append(queued, fmt.Sprintf("build #%d of %s", b.Number, t.Label()))
		}
	}
	if len(queued)+len(waiting) == 0 && len(skipped) < len(targets) {
		return HookResult{Status: http.StatusInternalServerError, Message: "no build was queued"}
	}
	status, messages := http.StatusOK, stacks
	if len(queued) > 0 {
		messages = append(messages, fmt.Sprintf("queued %s at %s", strings.Join(queued, ", "), push.After[:12]))
	}
	if len(waiting) > 0 {
		messages = append(messages, fmt.Sprintf("waiting for CI of %s before %s", push.After[:12], strings.Join(waiting, ", ")))
	}
	if len(queued)+len(waiting) > 0 || applied {
		status = http.StatusAccepted
	}
	return HookResult{Status: status, Build: first, Message: strings.Join(append(messages, skipped...), "; ")}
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
			Status:    st,
			Message:   b.GetMessage(),
			Log:       b.GetLogTail(),
			LogSize:   int64(b.GetLogSize()),
			Variables: b.GetVariables(),
			Site:      foundSite(b.GetSite()),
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
		svc, build := asBuilt(out.Service, out.Build), out.Build
		cp.emit(EventBuild, svc.Project, svc.Environment, svc.Name)
		switch {
		// Not st: a build from an agent too old for its variables is failed
		// though the agent says it succeeded.
		case build.Status == state.BuildFailed:
			cp.buildFailed(svc, build)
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
		cp.releaseWaiting(ctx)
	}
	return errors.Join(errs...)
}

// buildFailed tells of a build that failed.
func (cp *ControlPlane) buildFailed(svc state.Service, build state.Build) {
	cp.log.Warn("build failed", "service", svc.Label(), "build", build.Number, "reason", build.Message)
	desc := fmt.Sprintf("Build #%d failed: %s", build.Number, build.Message)
	cp.commitStatus(svc, build.Commit, gitsource.StatusFailure, desc)
	cp.reportBuild(svc, build, gitsource.DeployFailure, desc)
}

// foundSite is the website a node says a build came to, if it can be one.
func foundSite(p *agentv1.FoundSite) *workload.FoundSite {
	if p == nil {
		return nil
	}
	f := workload.FoundSite{Framework: clean(p.GetFramework()), Folder: p.GetFolder(), Assets: p.GetAssets(), Index: p.GetIndex()}
	if !path.IsAbs(f.Folder) || (workload.Spec{Name: "x", Image: "x", Site: &workload.Site{Folder: f.Folder, Assets: f.Assets}}).Validate() != nil {
		return nil
	}
	return &f
}

func buildKey(b *agentv1.BuildStatus) string {
	return fmt.Sprintf("%s#%d", b.GetWorkload(), b.GetNumber())
}

// deployCommitStatus reports a finished deploy of a build to its commit.
func (cp *ControlPlane) deployCommitStatus(ctx context.Context, svc state.Service, number int, status state.DeployStatus, message string, out state.DeployOutcome) {
	if svc.Git == nil {
		return
	}
	// Deploys it took the place of never came to an end of their own, and
	// neither would what their commits say.
	over, err := cp.store.SupersededBuilds(ctx, svc.ID, number)
	if err != nil {
		cp.log.Warn("look up superseded builds", "service", svc.Label(), "err", err)
	}
	for _, b := range over {
		st, on, desc := gitsource.StatusSuccess, gitsource.DeployInactive, fmt.Sprintf("Deploy #%d was superseded by deploy #%d", b.Deploy, number)
		if b.Image == svc.Spec.Image && status == state.DeploySucceeded {
			on, desc = gitsource.DeploySuccess, fmt.Sprintf("Deployed as deploy #%d", number)
		}
		cp.commitStatus(asBuilt(svc, b), b.Commit, st, desc)
		cp.reportBuild(asBuilt(svc, b), b, on, desc)
	}
	b, err := cp.store.BuildForDeploy(ctx, svc.ID, number)
	if err != nil {
		return // not a build's deploy, such as a rollback
	}
	svc = asBuilt(svc, b)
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
	ds := gitsource.DeploymentStatus{State: st, Description: description}
	if st == gitsource.DeploySuccess {
		ds.EnvironmentURL, ds.AutoInactive = serviceURL(svc), true
	}
	cp.githubDeployment(svc, b.Number, b.Commit, false, ds)
}

// commitStatus sets a commit status in the background, for a service built
// from a repository DokForge has a token for: on GitHub, its own or the GitHub
// App's; elsewhere, its own or its git connection's. Those of one commit
// arrive in order.
func (cp *ControlPlane) commitStatus(svc state.Service, commit, st, description string) {
	if svc.Git == nil || svc.Git.Repository == state.UploadRepository {
		return
	}
	cp.statusWG.Add(1)
	cp.tell("commit "+svc.ID+" "+commit, func() {
		defer cp.statusWG.Done()
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		status := gitsource.Status{State: st, Description: description, Context: statusContext(svc)}
		owner, repo, isGitHub := svc.Git.GitHubRepo()
		var err error
		if !isGitHub {
			err = cp.forgeStatus(ctx, svc, commit, status)
		} else {
			var token string
			token, err = cp.gitToken(ctx, svc.ID, *svc.Git)
			if err != nil || token == "" {
				return
			}
			err = cp.github.Set(ctx, token, owner, repo, commit, status)
		}
		if err != nil {
			cp.log.Warn("set commit status", "service", svc.Label(), "commit", commit, "err", err)
		}
	})
}
