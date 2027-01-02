package controlplane

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/Disdemon/DokForge/internal/gitsource"
	"github.com/Disdemon/DokForge/internal/state"
)

// Preview environments: a temporary environment per pull request, copied
// from a base environment. See docs/adr/0009-preview-environments.md, and
// branchpreviews.go for those of branches and images.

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
		about := map[string]any{"pr": p.PR}
		if p.Kind != state.PreviewPullRequest {
			reason = fmt.Sprintf("it was not updated for %s", cp.now().Sub(p.UpdatedAt).Round(time.Hour))
			about = map[string]any{"of": p.Of()}
		}
		if err := cp.RemovePreview(ctx, p.Project, p.Environment, reason); err != nil && !errors.Is(err, state.ErrNotFound) {
			errs = append(errs, fmt.Errorf("remove preview %s: %w", p.Label(), err))
			continue
		}
		about["reason"] = reason
		cp.auditSystem(ctx, "preview.expire", p.Project, p.Environment, "", about)
	}
	return errors.Join(errs...)
}

// Run does the control plane's periodic work until ctx ends: it removes
// expired previews, queues scheduled backups, starts cron runs, checks the
// alert rules and deletes what is old. What may wait for another computer, or
// must not be late, has its own loop. It returns once the alerts on their way
// were sent.
func (cp *ControlPlane) Run(ctx context.Context) {
	sending := make(chan struct{})
	go func() { defer close(sending); cp.keep(ctx, cp.alertSendLoop) }()
	defer func() { <-sending }()
	cp.pass(func() { cp.refreshVariables(ctx) })
	go cp.keep(ctx, cp.cronLoop)
	go cp.keep(ctx, cp.pruneLoop)
	go cp.keep(ctx, cp.resumeUpgrade)
	go cp.keep(ctx, cp.checkReleases)
	go cp.keep(ctx, cp.scheduleControlPlaneBackups)
	go cp.keep(ctx, cp.fetchCataloguesLoop)
	go cp.keep(ctx, cp.cloudLoop)
	go cp.keep(ctx, cp.dnsLoop)
	go cp.keep(ctx, cp.cacheLoop)
	go cp.keep(ctx, cp.certLoop)
	go cp.keep(ctx, cp.addressLoop)
	go cp.keep(ctx, cp.runCI)
	go cp.keep(ctx, cp.scanLoop)
	go cp.keep(ctx, cp.secretStoreLoop)
	go cp.keep(ctx, cp.failoverLoop)
	go cp.keep(ctx, cp.careLoop)
	go cp.keep(ctx, cp.resumeOldMoves)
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
	replicas := time.NewTicker(ReplicaInterval)
	defer replicas.Stop()
	alerts := time.NewTicker(AlertInterval)
	defer alerts.Stop()
	uptimeTick := time.NewTicker(UptimeInterval)
	defer uptimeTick.Stop()
	evaluateUptime := func() {
		if err := cp.EvaluateUptime(ctx); err != nil && ctx.Err() == nil {
			cp.log.Error("evaluate uptime checks", "err", err)
		}
	}
	checkAlerts := func() {
		if err := cp.CheckAlerts(ctx); err != nil && ctx.Err() == nil {
			cp.log.Error("check alerts", "err", err)
		}
	}
	cp.pass(sweepPreviews)
	cp.pass(sweepBackups)
	for {
		select {
		case <-ctx.Done():
			return
		case <-previews.C:
			cp.pass(sweepPreviews)
		case <-backups.C:
			cp.pass(sweepBackups)
		case <-replicas.C:
			cp.pass(func() { cp.sweepReplicas(ctx) })
			cp.pass(func() { cp.sweepMoves(ctx) })
			cp.pass(func() { cp.sweepBuilds(ctx) })
			cp.pass(func() { cp.releaseWaiting(ctx) })
			cp.pass(func() { cp.sweepAutoscale(ctx) })
		case <-alerts.C:
			cp.pass(checkAlerts)
		case <-uptimeTick.C:
			cp.pass(evaluateUptime)
		case <-cp.alertNow:
			cp.pass(checkAlerts)
		}
	}
}

// cronLoop starts cron runs on their own time: one that is CronLate is missed.
func (cp *ControlPlane) cronLoop(ctx context.Context) {
	cp.every(ctx, CronInterval, func() {
		if err := cp.sweepCron(ctx); err != nil && ctx.Err() == nil {
			cp.log.Error("start cron runs", "err", err)
		}
	})
}

// pruneLoop deletes what is old, which takes a while when much of it is in the
// backup storage.
func (cp *ControlPlane) pruneLoop(ctx context.Context) {
	cp.every(ctx, time.Hour, func() {
		if err := cp.pruneObservations(ctx); err != nil && ctx.Err() == nil {
			cp.log.Error("delete old metrics, history and alerts", "err", err)
		}
		if err := cp.pruneSources(ctx); err != nil && ctx.Err() == nil {
			cp.log.Error("delete uploaded sources", "err", err)
		}
	})
}

// pullRequest makes, updates or removes the preview of svc's project for a
// merge or pull request into the branch svc builds.
func (cp *ControlPlane) pullRequest(ctx context.Context, svc state.Service, c *gitsource.Change) HookResult {
	ignored := func(format string, args ...any) HookResult {
		return HookResult{Status: http.StatusOK, Message: "ignored: " + fmt.Sprintf(format, args...)}
	}
	repository := c.BaseRepo
	if repository == "" {
		return HookResult{Status: http.StatusBadRequest, Message: "the payload names no target repository"}
	}
	if c.BaseBranch != svc.Git.Branch {
		return ignored("pull request #%d is into %s, and %s builds %s", c.Number, c.BaseBranch, svc.Label(), svc.Git.Branch)
	}
	switch c.Action {
	case gitsource.ChangeClose:
		p, err := cp.store.PreviewByPR(ctx, svc.Project, repository, c.Number)
		if errors.Is(err, state.ErrNotFound) {
			return ignored("pull request #%d has no preview", c.Number)
		}
		if err != nil {
			cp.log.Error("look up preview", "err", err)
			return HookResult{Status: http.StatusInternalServerError, Message: "internal error"}
		}
		reason := "the pull request was closed"
		if c.Merged {
			reason = "the pull request was merged"
		}
		if err := cp.RemovePreview(ctx, p.Project, p.Environment, reason); err != nil && !errors.Is(err, state.ErrNotFound) {
			cp.log.Error("remove preview", "preview", p.Label(), "err", err)
			return HookResult{Status: http.StatusInternalServerError, Message: "internal error"}
		}
		cp.auditSystem(ctx, "preview.remove", p.Project, p.Environment, "", map[string]any{"pr": c.Number, "reason": reason})
		return HookResult{Status: http.StatusOK, Message: "removed preview " + p.Label()}
	case gitsource.ChangeOpen, gitsource.ChangeUpdate:
	default:
		return ignored("DokForge acts on pull requests opened, reopened, pushed to and closed, not %q", c.Action)
	}
	if c.FromFork {
		if ok, why := cp.forkAllowed(ctx, svc, c); !ok {
			return ignored("%s", why)
		}
	}
	head := c.HeadSHA
	if !state.ValidCommit(head) && head != "" {
		// Bitbucket names the head by a short hash.
		if f, path := cp.forge(ctx, svc.ID, *svc.Git); f != nil {
			if full, err := f.Commit(ctx, path, head); err == nil {
				head = full
			} else {
				cp.log.Warn("look up a pull request's head commit", "commit", head, "err", err)
			}
		}
	}
	if !state.ValidCommit(head) {
		return HookResult{Status: http.StatusBadRequest, Message: "the pull request has no valid head commit"}
	}
	var have *state.Preview
	if p, err := cp.store.PreviewByPR(ctx, svc.Project, repository, c.Number); err == nil {
		have = &p
		// Bitbucket sends an update for an edit too: the same commit again
		// changes nothing.
		if c.Action == gitsource.ChangeUpdate && p.Commit == head {
			return ignored("pull request #%d is already previewed at %s", c.Number, shortSHA(head))
		}
	}
	if why := cp.requestOver(ctx, svc, have, c, head); why != "" {
		return ignored("%s", why)
	}
	if marker := cp.requestMarker(ctx, svc, c, head); marker != "" {
		why := skippedByMarker(marker)
		cp.skipRequest(ctx, svc, repository, c, head, why)
		return HookResult{Status: http.StatusOK, Message: fmt.Sprintf("skipped pull request #%d for %s: %s", c.Number, svc.Project, why)}
	}
	filter := cp.filterPreview(ctx, svc, have, c.Number, head)
	if filter.nothing {
		return ignored("pull request #%d changes no watched files of %s, so it gets no preview", c.Number, svc.Project)
	}
	sync, err := cp.SyncPreview(ctx, state.PreviewRequest{
		FromBase:   filter.fromBase,
		Keep:       filter.keep,
		Project:    svc.Project,
		RepoURL:    svc.Git.Repository,
		Repository: repository,
		PR:         c.Number,
		Branch:     c.HeadBranch,
		Commit:     head,
		Title:      c.Title,
		URL:        c.URL,
		Author:     c.Author,
	})
	switch {
	case errors.Is(err, state.ErrPreviewLimit):
		return HookResult{Status: http.StatusConflict, Message: err.Error()}
	case errors.Is(err, ErrInvalidArgument):
		if strings.Contains(err.Error(), "previews are off") {
			return ignored("%v; turn them on in the project's settings, or with: dok previews enable --project %s --domain <domain>", err, svc.Project)
		}
		return HookResult{Status: http.StatusConflict, Message: err.Error()}
	case err != nil:
		cp.log.Error("sync preview", "project", svc.Project, "pr", c.Number, "err", err)
		return HookResult{Status: http.StatusInternalServerError, Message: "internal error"}
	}
	verb := "updated"
	if sync.Created {
		verb = "created"
	}
	cp.auditSystem(ctx, "preview."+strings.TrimSuffix(verb, "d"), svc.Project, sync.Preview.Environment, "",
		map[string]any{"pr": c.Number, "commit": head, "author": c.Author, "repository": repository})
	return HookResult{Status: http.StatusAccepted, Message: cp.synced(ctx, verb, sync, filter, head, c.HeadBranch, c.Title)}
}

// synced says what a push did to a preview, and notes on the services it left
// alone why it did.
func (cp *ControlPlane) synced(ctx context.Context, verb string, sync state.PreviewSync, filter previewFilter, head, branch, title string) string {
	msg := fmt.Sprintf("%s preview %s", verb, sync.Preview.Label())
	var unbuilt []string
	for _, s := range sync.Services {
		// One whose build values changed is built all the same.
		built := slices.ContainsFunc(sync.Build, func(b state.Service) bool { return b.Name == s.Name })
		if !built && (slices.Contains(filter.fromBase, s.Name) || slices.Contains(filter.keep, s.Name)) {
			cp.skipPush(ctx, s, head, branch, title, skippedUnchanged)
			unbuilt = append(unbuilt, s.Name)
		}
	}
	if len(sync.Build) > 0 {
		var names []string
		for _, b := range sync.Build {
			names = append(names, b.Name)
		}
		msg += "; building " + strings.Join(names, ", ")
	}
	if len(unbuilt) > 0 {
		msg += "; skipped " + strings.Join(unbuilt, ", ") + ": " + skippedUnchanged
	}
	return msg
}

// SyncPreview makes or updates a preview, builds its services from the
// repository it is of, and updates its pull request comment if it has one.
func (cp *ControlPlane) SyncPreview(ctx context.Context, req state.PreviewRequest) (state.PreviewSync, error) {
	sync, err := cp.store.SyncPreview(ctx, req, cp.now())
	if err != nil {
		return sync, storeErr(err)
	}
	cp.notify(sync.Change)
	cp.emit(EventProject, req.Project, sync.Preview.Environment, "")
	cp.log.Info("preview set", "preview", sync.Preview.Label(), "of", sync.Preview.Of(), "commit", req.Commit,
		"created", sync.Created, "services", len(sync.Services), "builds", len(sync.Build), "skipped", len(sync.Skipped))
	var errs []string
	for _, svc := range sync.Build {
		if _, err := cp.queueBuild(ctx, svc, state.BuildRequest{Commit: req.Commit, Trigger: state.TriggerPreview, Title: req.Title}); err != nil {
			cp.log.Warn("preview build not queued", "service", svc.Label(), "err", err)
			errs = append(errs, fmt.Sprintf("%s was not built: %v", svc.Name, err))
		}
	}
	sync.Skipped = append(sync.Skipped, errs...)
	cp.previewComment(sync.Preview, &sync, strings.Join(sync.Skipped, "\n"))
	return sync, nil
}

// previewToken finds a git token that can write to a preview's pull request:
// that of a service of its project built from the same GitHub repository.
func (cp *ControlPlane) previewToken(ctx context.Context, p state.Preview) (token, owner, repo string) {
	services, err := cp.store.ListServices(ctx, p.Project, "")
	if err != nil {
		return "", "", ""
	}
	onGitHub := false
	for _, svc := range services {
		if svc.Git == nil {
			continue
		}
		o, r, ok := svc.Git.GitHubRepo()
		if !ok || !strings.EqualFold(o+"/"+r, p.Repository) {
			continue
		}
		onGitHub = true
		if !svc.GitTokenSet {
			continue
		}
		if token, err = cp.store.GitToken(ctx, svc.ID, svc.Git.Repository); err == nil && token != "" {
			return token, o, r
		}
	}
	// Otherwise the GitHub App's, if it is installed on the repository's
	// owner: only for a repository on GitHub, as another host's can have
	// the same path.
	if o, r, ok := strings.Cut(p.Repository, "/"); ok && onGitHub {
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
	if p.Kind != state.PreviewPullRequest {
		return
	}
	cp.statusWG.Add(1)
	go cp.pass(func() {
		defer cp.statusWG.Done()
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		token, owner, repo := cp.previewToken(ctx, p)
		var f *gitsource.Forge
		var path string
		if token == "" {
			if f, path = cp.previewForge(ctx, p); f == nil {
				return
			}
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
			body = fmt.Sprintf("**DokForge preview** `%s`\n\n%s", p.Label(), note)
		} else {
			body = previewCommentBody(*sync, note)
		}
		var newID int64
		var err error
		if f != nil {
			newID, err = f.Comment(ctx, path, p.PR, id, body)
		} else {
			newID, err = cp.github.Comment(ctx, token, owner, repo, p.PR, id, body)
		}
		if err != nil {
			cp.log.Warn("write preview comment", "preview", p.Label(), "pr", p.PR, "err", err)
			return
		}
		if sync != nil && newID != id {
			if err := cp.store.SetPreviewComment(ctx, p.Project, p.Environment, newID); err != nil && !errors.Is(err, state.ErrNotFound) {
				cp.log.Warn("record preview comment", "preview", p.Label(), "err", err)
			}
		}
	})
}

// previewCommentBody is the pull request comment for a preview.
func previewCommentBody(sync state.PreviewSync, note string) string {
	p := sync.Preview
	var b strings.Builder
	fmt.Fprintf(&b, "**DokForge preview** `%s` of commit %s\n\n", p.Label(), shortSHA(p.Commit))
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
