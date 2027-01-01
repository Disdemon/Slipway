package controlplane

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/Disdemon/DokForge/internal/gitsource"
	"github.com/Disdemon/DokForge/internal/pathfilter"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/workload"
)

// Which services a push or a pull request builds: watch paths and skip
// markers. Whatever cannot be told is built. See
// docs/adr/0050-watch-paths.md.

// skippedUnchanged is why a push that changes none of a service's watch
// paths does not build it.
const skippedUnchanged = "no watched files changed"

// changesTimeout bounds everything asked of a git host about one webhook
// delivery, which gives up after about ten seconds. What is not answered by
// then is built. A variable so tests can shorten it.
var changesTimeout = 7 * time.Second

// deliveryTimeout bounds acting on a delivery, which goes on after the host
// that sent it has hung up.
const deliveryTimeout = 2 * time.Minute

type askUntil struct{}

// hookContext is the context a webhook delivery is handled in: not cut short by
// the host hanging up, with one deadline for the questions put to git hosts.
func hookContext(ctx context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), deliveryTimeout)
	return context.WithValue(ctx, askUntil{}, time.Now().Add(changesTimeout)), cancel
}

// asking is the context to ask a git host a question in: it ends at the
// delivery's deadline, however many questions came before.
func asking(ctx context.Context) (context.Context, context.CancelFunc) {
	until, ok := ctx.Value(askUntil{}).(time.Time)
	if !ok {
		until = time.Now().Add(changesTimeout)
	}
	return context.WithDeadline(ctx, until)
}

// changeLists remembers, by the commit compared from, what a delivery's
// services were told changed.
type changeLists map[string]changeList

type changeList struct {
	files []string
	known bool
}

func (c changeLists) since(commit string, ask func() ([]string, bool)) ([]string, bool) {
	l, ok := c[commit]
	if !ok {
		l.files, l.known = ask()
		c[commit] = l
	}
	return l.files, l.known
}

func skippedByMarker(marker string) string { return "the commit message says " + marker }

// SetWatch changes the paths a service watches. Nothing is built by it: they
// apply from the next push.
func (cp *ControlPlane) SetWatch(ctx context.Context, project, env, name string, watch []string) (ServiceView, error) {
	svc, err := cp.store.SetWatch(ctx, project, env, name, watch, cp.now())
	if err != nil {
		return ServiceView{}, storeErr(err)
	}
	cp.emit(EventService, svc.Project, svc.Environment, svc.Name)
	cp.log.Info("watch paths set", "service", svc.Label(), "paths", len(svc.Git.Watch))
	return cp.view(svc, cp.reports.workloads(svc.NodeID)), nil
}

// skipPush records that a commit was not built for svc. It says so on the
// commit only where the commit's content decided it: a skip marker must not
// turn a required check green for code that was never built.
func (cp *ControlPlane) skipPush(ctx context.Context, svc state.Service, commit, branch, title, why string) {
	// A commit that was built, or is being built, keeps what its build said.
	if svc.Build.Commit == commit {
		return
	}
	err := cp.store.RecordSkip(ctx, svc.ID, state.SkippedPush{Commit: commit, Branch: branch, Title: title, Reason: why}, cp.now())
	if err != nil {
		cp.log.Warn("record a skipped push", "service", svc.Label(), "commit", commit, "err", err)
	}
	cp.emit(EventService, svc.Project, svc.Environment, svc.Name)
	cp.log.Info("push skipped", "service", svc.Label(), "commit", commit, "reason", why)
	if why == skippedUnchanged {
		cp.commitStatus(svc, commit, gitsource.StatusSuccess, "Skipped: "+why)
	}
}

// pushFiles lists the files a push changed in svc's repository; ok is false
// when that cannot be told.
func (cp *ControlPlane) pushFiles(ctx context.Context, svc state.Service, push gitsource.Push) (files []string, ok bool) {
	var f *gitsource.Forge
	var path string
	if _, _, onGitHub := svc.Git.GitHubRepo(); !onGitHub {
		f, path = cp.forge(ctx, svc.ID, *svc.Git)
	}
	ctx, cancel := asking(ctx)
	defer cancel()
	files, ok, err := f.PushFiles(ctx, path, push)
	if err != nil {
		cp.log.Warn("list the files a push changed; building it", "repository", svc.Git.Repository, "err", err)
	}
	return files, ok
}

// filesSince lists the files that differ between a commit svc built and a
// later one.
func (cp *ControlPlane) filesSince(ctx context.Context, svc state.Service, from, to string) ([]string, bool) {
	owner, repo, onGitHub := svc.Git.GitHubRepo()
	if !onGitHub {
		return cp.pushFiles(ctx, svc, gitsource.Push{Before: from, After: to})
	}
	ctx, cancel := asking(ctx)
	defer cancel()
	token, err := cp.gitToken(ctx, svc.ID, *svc.Git)
	if err == nil {
		var files []string
		if files, err = cp.github.Compare(ctx, token, owner, repo, from, to); err == nil {
			return files, true
		}
	}
	if !errors.Is(err, gitsource.ErrPartialChanges) {
		cp.log.Warn("compare commits; building", "repository", svc.Git.Repository, "err", err)
	}
	return nil, false
}

// requestFiles lists the files a merge or pull request changes against its
// target branch; ok is false when that cannot be told.
func (cp *ControlPlane) requestFiles(ctx context.Context, svc state.Service, number int) ([]string, bool) {
	ctx, cancel := asking(ctx)
	defer cancel()
	var files []string
	var err error
	if owner, repo, onGitHub := svc.Git.GitHubRepo(); onGitHub {
		var token string
		if token, err = cp.gitToken(ctx, svc.ID, *svc.Git); err == nil {
			files, err = cp.github.PullRequestFiles(ctx, token, owner, repo, number)
		}
	} else {
		f, path := cp.forge(ctx, svc.ID, *svc.Git)
		if f == nil {
			return nil, false
		}
		files, err = f.RequestFiles(ctx, path, number)
	}
	if err != nil {
		cp.log.Warn("list the files of a pull request; building them all", "repository", svc.Git.Repository, "number", number, "err", err)
		return nil, false
	}
	return files, true
}

// previewSettings are a project's preview settings, or nil with previews off.
func (cp *ControlPlane) previewSettings(ctx context.Context, project string) *state.PreviewSettings {
	projects, err := cp.store.ListProjects(ctx)
	if err != nil {
		cp.log.Warn("list projects", "err", err)
		return nil
	}
	for _, p := range projects {
		if p.Name == project {
			return p.Previews
		}
	}
	return nil
}

// requestMarker is the skip marker in the head commit of a merge or pull
// request into a project with previews on, or "". Only GitLab delivers the
// message; other hosts are asked for it.
func (cp *ControlPlane) requestMarker(ctx context.Context, svc state.Service, c *gitsource.Change, head string) string {
	if cp.previewSettings(ctx, svc.Project) == nil {
		return ""
	}
	message := c.HeadMessage
	if message == "" {
		ctx, cancel := asking(ctx)
		defer cancel()
		var err error
		if owner, repo, onGitHub := svc.Git.GitHubRepo(); onGitHub {
			var token string
			if token, err = cp.gitToken(ctx, svc.ID, *svc.Git); err == nil {
				message, err = cp.github.CommitMessage(ctx, token, owner, repo, head)
			}
		} else if f, path := cp.forge(ctx, svc.ID, *svc.Git); f != nil {
			message, err = f.CommitMessage(ctx, path, head)
		}
		if err != nil {
			cp.log.Warn("read a pull request's head commit; previewing it", "commit", head, "err", err)
		}
	}
	return pathfilter.SkipMarker(message)
}

// skipRequest leaves a merge or pull request's preview as it is, or unmade,
// for a head commit that says to.
func (cp *ControlPlane) skipRequest(ctx context.Context, svc state.Service, repository string, c *gitsource.Change, head, why string) {
	p, err := cp.store.PreviewByPR(ctx, svc.Project, repository, c.Number)
	if err != nil {
		if !errors.Is(err, state.ErrNotFound) {
			cp.log.Warn("look up preview", "err", err)
		}
		return
	}
	services, err := cp.store.ListServices(ctx, p.Project, p.Environment)
	if err != nil {
		cp.log.Warn("list a preview's services", "preview", p.Label(), "err", err)
		return
	}
	for _, s := range services {
		if s.Git != nil && s.Git.Repository == svc.Git.Repository {
			cp.skipPush(ctx, s, head, c.HeadBranch, c.Title, why)
		}
	}
}

// previewFilter is which of a preview's services from the request's
// repository are not built: see state.PreviewRequest.
type previewFilter struct {
	fromBase, keep []string
	// nothing means a new preview would only copy the base environment.
	nothing bool
}

// filterPreview decides what a preview of svc's repository builds, from the
// watch paths of the base environment's services. have is the preview if
// there is one, and number that of its merge or pull request, or 0.
func (cp *ControlPlane) filterPreview(ctx context.Context, svc state.Service, have *state.Preview, number int, head string) previewFilter {
	var out previewFilter
	settings := cp.previewSettings(ctx, svc.Project)
	if settings == nil {
		return out
	}
	base, err := cp.store.ListServices(ctx, svc.Project, cmpOr(settings.Base, state.DefaultEnvironment))
	if err != nil {
		return out // SyncPreview says what is wrong
	}
	base = slices.DeleteFunc(base, func(s state.Service) bool { return s.Git == nil || s.Git.Repository != svc.Git.Repository })
	if !slices.ContainsFunc(base, func(s state.Service) bool { return len(s.Git.Watch) > 0 }) {
		return out
	}

	current := map[string]state.Service{}
	exists := have != nil
	if p := have; exists {
		services, err := cp.store.ListServices(ctx, p.Project, p.Environment)
		if err != nil {
			cp.log.Warn("list a preview's services", "preview", p.Label(), "err", err)
		}
		for _, s := range services {
			current[s.Name] = s
		}
	}
	var files []string
	known := false
	if number > 0 {
		files, known = cp.requestFiles(ctx, svc, number)
	}
	changes := changeLists{}
	for _, b := range base {
		if len(b.Git.Watch) == 0 {
			continue
		}
		if known && b.Spec.Image != "" && !pathfilter.Matches(b.Git.Watch, files) {
			out.fromBase = append(out.fromBase, b.Name)
		}
		// Where the preview has a build of its own, build again only if the
		// commits since it touch the paths. That goes for one running the
		// base's image too, as its build values may not allow it to.
		// A commit held by CI is not built yet, so it is not left at that.
		if cur, ok := current[b.Name]; ok && runsOwnBuild(cur) && !heldByCI(cur) {
			since, ok := changes.since(cur.Build.Commit, func() ([]string, bool) {
				return cp.filesSince(ctx, cur, cur.Build.Commit, head)
			})
			if ok && !pathfilter.Matches(b.Git.Watch, since) {
				out.keep = append(out.keep, b.Name)
			}
		}
	}
	out.nothing = !exists && len(base) > 0 && len(out.fromBase) == len(base)
	return out
}

// runsOwnBuild reports whether a preview service runs an image of its own
// build, the last one or the one before a build under way, not the base's.
func runsOwnBuild(s state.Service) bool {
	if s.Git == nil || s.Build.Commit == "" || s.Spec.Image == "" {
		return false
	}
	return s.Build.Status.Active() ||
		s.Build.Status == state.BuildSucceeded && s.Spec.Image == workload.BuiltImage(s.WorkloadName(), s.Build.Number, s.Build.Commit)
}
