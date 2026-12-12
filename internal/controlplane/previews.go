package controlplane

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/Disdemon/Slipway/internal/gitsource"
	"github.com/Disdemon/Slipway/internal/state"
)

// Preview environments: a temporary environment per pull request, copied
// from a base environment. See docs/adr/0009-preview-environments.md.

// PreviewSweepInterval is how often expired previews are removed.
const PreviewSweepInterval = time.Minute

// SetPreviewSettings turns previews on for a project, or changes their
// settings. Previews that exist keep running and take the new settings on
// their next update.
func (cp *ControlPlane) SetPreviewSettings(ctx context.Context, project string, settings state.PreviewSettings) (state.Project, error) {
	p, err := cp.store.SetPreviewSettings(ctx, project, &settings)
	if err != nil {
		return state.Project{}, storeErr(err)
	}
	cp.log.Info("previews on", "project", project, "base", p.Previews.Base, "domain", p.Previews.Domain, "ttl", p.Previews.TTL(),
		"max", p.Previews.Max, "overrides", len(p.Previews.Env))
	cp.emit(EventProject, project, "", "")
	return p, nil
}

// DisablePreviews removes a project's previews and turns them off.
func (cp *ControlPlane) DisablePreviews(ctx context.Context, project string) (state.Project, error) {
	for attempt := 0; ; attempt++ {
		previews, err := cp.store.ListPreviews(ctx, project)
		if err != nil {
			return state.Project{}, err
		}
		for _, p := range previews {
			if err := cp.RemovePreview(ctx, p.Project, p.Environment, "previews were turned off for "+project); err != nil && !errors.Is(err, state.ErrNotFound) {
				return state.Project{}, err
			}
		}
		p, err := cp.store.SetPreviewSettings(ctx, project, nil)
		// A pull request may have made a preview in between; remove it too.
		if errors.Is(err, state.ErrConflict) && attempt < 3 {
			continue
		}
		if err != nil {
			return state.Project{}, storeErr(err)
		}
		cp.log.Info("previews off", "project", project)
		cp.emit(EventProject, project, "", "")
		return p, nil
	}
}

// ListPreviews returns a project's previews, or every preview if project is
// empty.
func (cp *ControlPlane) ListPreviews(ctx context.Context, project string) ([]state.Preview, error) {
	return cp.store.ListPreviews(ctx, project)
}

// RemovePreview removes a preview, the environment env of project, and says
// why on its pull request. ErrNotFound if env is not a preview.
func (cp *ControlPlane) RemovePreview(ctx context.Context, project, env, reason string) error {
	if _, err := cp.store.GetPreview(ctx, project, env); err != nil {
		return err
	}
	_, err := cp.DeleteEnvironment(ctx, project, env, reason)
	return err
}

// SweepPreviews removes the previews that have expired.
func (cp *ControlPlane) SweepPreviews(ctx context.Context) error {
	expired, err := cp.store.ExpiredPreviews(ctx, cp.now())
	if err != nil {
		return err
	}
	var errs []error
	for _, p := range expired {
		reason := fmt.Sprintf("nothing was pushed to the pull request for %s", cp.now().Sub(p.UpdatedAt).Round(time.Hour))
		if err := cp.RemovePreview(ctx, p.Project, p.Environment, reason); err != nil && !errors.Is(err, state.ErrNotFound) {
			errs = append(errs, fmt.Errorf("remove preview %s: %w", p.Label(), err))
			continue
		}
		cp.auditSystem(ctx, "preview.expire", p.Project, p.Environment, "", map[string]any{"pr": p.PR, "reason": reason})
	}
	return errors.Join(errs...)
}

// Run does the control plane's periodic work until ctx ends: it removes
// expired previews, queues scheduled backups, starts cron runs, checks the
// alert rules and deletes old metrics, cron runs and uploaded sources.
func (cp *ControlPlane) Run(ctx context.Context) {
	cp.refreshVariables(ctx)
	go cp.resumeUpgrade(ctx)
	go cp.checkReleases(ctx)
	go cp.scheduleControlPlaneBackups(ctx)
	previews := time.NewTicker(PreviewSweepInterval)
	defer previews.Stop()
	backups := time.NewTicker(BackupSweepInterval)
	defer backups.Stop()
	sweepPreviews := func() {
		if err := cp.SweepPreviews(ctx); err != nil && ctx.Err() == nil {
			cp.log.Error("remove expired previews", "err", err)
		}
	}
	sweepBackups := func() {
		if err := cp.SweepBackups(ctx); err != nil && ctx.Err() == nil {
			cp.log.Error("queue scheduled backups", "err", err)
		}
	}
	crons := time.NewTicker(CronInterval)
	defer crons.Stop()
	sweepCron := func() {
		if err := cp.sweepCron(ctx); err != nil && ctx.Err() == nil {
			cp.log.Error("start cron runs", "err", err)
		}
	}
	replicas := time.NewTicker(ReplicaInterval)
	defer replicas.Stop()
	alerts := time.NewTicker(AlertInterval)
	defer alerts.Stop()
	checkAlerts := func() {
		if err := cp.CheckAlerts(ctx); err != nil && ctx.Err() == nil {
			cp.log.Error("check alerts", "err", err)
		}
	}
	prune := time.NewTicker(time.Hour)
	defer prune.Stop()
	pruneObservations := func() {
		if err := cp.pruneObservations(ctx); err != nil && ctx.Err() == nil {
			cp.log.Error("delete old metrics and alerts", "err", err)
		}
		if err := cp.pruneSources(ctx); err != nil && ctx.Err() == nil {
			cp.log.Error("delete uploaded sources", "err", err)
		}
	}
	sweepPreviews()
	sweepBackups()
	sweepCron()
	pruneObservations()
	for {
		select {
		case <-ctx.Done():
			return
		case <-previews.C:
			sweepPreviews()
		case <-backups.C:
			sweepBackups()
		case <-crons.C:
			sweepCron()
		case <-replicas.C:
			cp.sweepReplicas(ctx)
		case <-alerts.C:
			checkAlerts()
		case <-cp.alertNow:
			checkAlerts()
		case <-prune.C:
			pruneObservations()
		}
	}
}

// pullRequestHook handles a pull_request delivery to a service's webhook.
func (cp *ControlPlane) pullRequestHook(ctx context.Context, svc state.Service, body []byte) HookResult {
	var ev gitsource.PullRequestEvent
	if err := json.Unmarshal(body, &ev); err != nil || ev.Number < 1 {
		return HookResult{Status: http.StatusBadRequest, Message: "the payload is not a pull request event"}
	}
	return cp.pullRequest(ctx, svc, ev)
}

// pullRequest makes, updates or removes the preview of svc's project for a
// pull request into the branch svc builds.
func (cp *ControlPlane) pullRequest(ctx context.Context, svc state.Service, ev gitsource.PullRequestEvent) HookResult {
	ignored := func(format string, args ...any) HookResult {
		return HookResult{Status: http.StatusOK, Message: "ignored: " + fmt.Sprintf(format, args...)}
	}
	pr := ev.PullRequest
	repository := pr.Base.Repo.FullName
	if base := strings.TrimPrefix(pr.Base.Ref, "refs/heads/"); base != svc.Git.Branch {
		return ignored("pull request #%d is into %s, and %s builds %s", ev.Number, base, svc.Label(), svc.Git.Branch)
	}
	switch ev.Action {
	case "closed":
		p, err := cp.store.PreviewByPR(ctx, svc.Project, repository, ev.Number)
		if errors.Is(err, state.ErrNotFound) {
			return ignored("pull request #%d has no preview", ev.Number)
		}
		if err != nil {
			cp.log.Error("look up preview", "err", err)
			return HookResult{Status: http.StatusInternalServerError, Message: "internal error"}
		}
		reason := "the pull request was closed"
		if pr.Merged {
			reason = "the pull request was merged"
		}
		if err := cp.RemovePreview(ctx, p.Project, p.Environment, reason); err != nil && !errors.Is(err, state.ErrNotFound) {
			cp.log.Error("remove preview", "preview", p.Label(), "err", err)
			return HookResult{Status: http.StatusInternalServerError, Message: "internal error"}
		}
		cp.auditSystem(ctx, "preview.remove", p.Project, p.Environment, "", map[string]any{"pr": ev.Number, "reason": reason})
		return HookResult{Status: http.StatusOK, Message: "removed preview " + p.Label()}
	case "opened", "reopened", "synchronize":
	default:
		return ignored("Slipway acts on pull requests opened, reopened, pushed to and closed, not %q", ev.Action)
	}
	if ev.FromFork() {
		if ok, why := cp.forkAllowed(ctx, ev); !ok {
			return ignored("%s", why)
		}
	}
	if !state.ValidCommit(pr.Head.SHA) {
		return HookResult{Status: http.StatusBadRequest, Message: "the pull request has no valid head commit"}
	}
	sync, err := cp.SyncPreview(ctx, state.PreviewRequest{
		Project:    svc.Project,
		RepoURL:    svc.Git.Repository,
		Repository: repository,
		PR:         ev.Number,
		Branch:     strings.TrimPrefix(pr.Head.Ref, "refs/heads/"),
		Commit:     pr.Head.SHA,
		Title:      pr.Title,
		URL:        pr.HTMLURL,
		Author:     pr.User.Login,
	})
	switch {
	case errors.Is(err, state.ErrPreviewLimit):
		return HookResult{Status: http.StatusConflict, Message: err.Error()}
	case errors.Is(err, ErrInvalidArgument):
		if strings.Contains(err.Error(), "previews are off") {
			return ignored("%v; turn them on with: slip previews enable --project %s --domain <domain>", err, svc.Project)
		}
		return HookResult{Status: http.StatusConflict, Message: err.Error()}
	case err != nil:
		cp.log.Error("sync preview", "project", svc.Project, "pr", ev.Number, "err", err)
		return HookResult{Status: http.StatusInternalServerError, Message: "internal error"}
	}
	verb := "updated"
	if sync.Created {
		verb = "created"
	}
	cp.auditSystem(ctx, "preview."+strings.TrimSuffix(verb, "d"), svc.Project, sync.Preview.Environment, "",
		map[string]any{"pr": ev.Number, "commit": pr.Head.SHA, "author": pr.User.Login, "repository": repository})
	msg := fmt.Sprintf("%s preview %s", verb, sync.Preview.Label())
	if len(sync.Build) > 0 {
		var names []string
		for _, b := range sync.Build {
			names = append(names, b.Name)
		}
		msg += "; building " + strings.Join(names, ", ")
	}
	return HookResult{Status: http.StatusAccepted, Message: msg}
}

// SyncPreview makes or updates a pull request's preview, builds its services
// from the pull request's repository and updates its pull request comment.
func (cp *ControlPlane) SyncPreview(ctx context.Context, req state.PreviewRequest) (state.PreviewSync, error) {
	sync, err := cp.store.SyncPreview(ctx, req, cp.now())
	if err != nil {
		return sync, storeErr(err)
	}
	cp.notify(sync.Change)
	cp.emit(EventProject, req.Project, sync.Preview.Environment, "")
	cp.log.Info("preview set", "preview", sync.Preview.Label(), "pr", req.PR, "commit", req.Commit,
		"created", sync.Created, "services", len(sync.Services), "builds", len(sync.Build), "skipped", len(sync.Skipped))
	var errs []string
	for _, svc := range sync.Build {
		if _, err := cp.queueBuild(ctx, svc, state.BuildRequest{Commit: req.Commit, Trigger: state.TriggerPreview, Title: req.Title}); err != nil {
			cp.log.Warn("preview build not queued", "service", svc.Label(), "err", err)
			errs = append(errs, fmt.Sprintf("%s was not built: %v", svc.Name, err))
		}
	}
	cp.previewComment(sync.Preview, &sync, strings.Join(append(sync.Skipped, errs...), "\n"))
	return sync, nil
}

// previewToken finds a git token that can write to a preview's pull request:
// that of a service of its project built from the same GitHub repository.
func (cp *ControlPlane) previewToken(ctx context.Context, p state.Preview) (token, owner, repo string) {
	services, err := cp.store.ListServices(ctx, p.Project, "")
	if err != nil {
		return "", "", ""
	}
	for _, svc := range services {
		if svc.Git == nil || !svc.GitTokenSet {
			continue
		}
		o, r, ok := svc.Git.GitHubRepo()
		if !ok || !strings.EqualFold(o+"/"+r, p.Repository) {
			continue
		}
		if token, err = cp.store.GitToken(ctx, svc.ID); err == nil && token != "" {
			return token, o, r
		}
	}
	// Otherwise the GitHub App's, if it is installed on the repository's
	// owner.
	if o, r, ok := strings.Cut(p.Repository, "/"); ok {
		if token, err = cp.appTokenFor(ctx, o); err == nil {
			return token, o, r
		}
	}
	return "", "", ""
}

// previewComment writes a preview's pull request comment in the background,
// when the project has a token for the repository. With sync nil, the preview
// is gone and note says why.
func (cp *ControlPlane) previewComment(p state.Preview, sync *state.PreviewSync, note string) {
	cp.statusWG.Add(1)
	go func() {
		defer cp.statusWG.Done()
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		token, owner, repo := cp.previewToken(ctx, p)
		if token == "" {
			return
		}
		// One comment per preview: write them one at a time, and read its ID
		// afresh under the lock.
		cp.commentMu.Lock()
		defer cp.commentMu.Unlock()
		id := p.CommentID
		if sync != nil {
			cur, err := cp.store.GetPreview(ctx, p.Project, p.Environment)
			if err != nil {
				return // removed meanwhile
			}
			id = cur.CommentID
		}
		var body string
		if sync == nil {
			if id == 0 {
				return
			}
			body = fmt.Sprintf("**Slipway preview** `%s`\n\n%s", p.Label(), note)
		} else {
			body = previewCommentBody(*sync, note)
		}
		newID, err := cp.github.Comment(ctx, token, owner, repo, p.PR, id, body)
		if err != nil {
			cp.log.Warn("write preview comment", "preview", p.Label(), "pr", p.PR, "err", err)
			return
		}
		if sync != nil && newID != id {
			if err := cp.store.SetPreviewComment(ctx, p.Project, p.Environment, newID); err != nil && !errors.Is(err, state.ErrNotFound) {
				cp.log.Warn("record preview comment", "preview", p.Label(), "err", err)
			}
		}
	}()
}

// previewCommentBody is the pull request comment for a preview.
func previewCommentBody(sync state.PreviewSync, note string) string {
	p := sync.Preview
	var b strings.Builder
	fmt.Fprintf(&b, "**Slipway preview** `%s` of commit %s\n\n", p.Label(), shortSHA(p.Commit))
	b.WriteString("| Service | URL |\n|---|---|\n")
	for _, svc := range sync.Services {
		url := "—"
		if len(svc.Domains) > 0 {
			url = "https://" + svc.Domains[0].Host
		}
		fmt.Fprintf(&b, "| %s | %s |\n", svc.Name, url)
	}
	fmt.Fprintf(&b, "\nEach service's build and deploy show in the checks below. The preview is removed when this pull request closes, or %s after the last push (%s).\n",
		p.ExpiresAt.Sub(p.UpdatedAt).Round(time.Hour), p.ExpiresAt.UTC().Format("2 Jan 15:04 UTC"))
	fmt.Fprintf(&b, "\nIt is a copy of %s without its secrets, with the variables set for previews.\n", cmp.Or(sync.Base, state.DefaultEnvironment))
	if note != "" {
		b.WriteString("\n> " + strings.ReplaceAll(note, "\n", "\n> ") + "\n")
	}
	return b.String()
}

func shortSHA(s string) string {
	if len(s) > 12 {
		return s[:12]
	}
	return s
}
