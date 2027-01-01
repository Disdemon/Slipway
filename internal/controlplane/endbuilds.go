package controlplane

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/Disdemon/DokForge/internal/gitsource"
	"github.com/Disdemon/DokForge/internal/state"
)

// Ending builds that do not end, and leaving out webhook deliveries that come
// too late. See docs/adr/0128-ending-builds.md.

// CancelBuild ends a build that has not finished.
func (cp *ControlPlane) CancelBuild(ctx context.Context, project, env, name string, number int) (state.Build, error) {
	svc, b, change, err := cp.store.CancelBuild(ctx, project, env, name, number, cp.now())
	if err != nil {
		return state.Build{}, storeErr(err)
	}
	cp.notify(change)
	cp.emit(EventBuild, svc.Project, svc.Environment, svc.Name)
	cp.log.Info("build canceled", "service", svc.Label(), "build", b.Number, "reason", b.Message)
	// Who did it is not for the commit, which others can read.
	desc := fmt.Sprintf("Build #%d was canceled", b.Number)
	cp.commitStatus(svc, b.Commit, gitsource.StatusFailure, desc)
	cp.reportBuild(svc, b, gitsource.DeployInactive, desc)
	cp.releaseWaiting(ctx)
	b.Log = ""
	return b, nil
}

// SetBuildTimeout sets how long a build of a service may take, from the next
// one on.
func (cp *ControlPlane) SetBuildTimeout(ctx context.Context, project, env, name string, timeout time.Duration) (ServiceView, error) {
	svc, err := cp.store.SetBuildTimeout(ctx, project, env, name, timeout, cp.now())
	if err != nil {
		return ServiceView{}, storeErr(err)
	}
	cp.emit(EventService, svc.Project, svc.Environment, svc.Name)
	cp.log.Info("build time limit set", "service", svc.Label(), "limit", svc.Git.BuildTimeout())
	return cp.view(svc, cp.reports.workloads(svc.NodeID)), nil
}

// offlineFor are the servers that have not been connected for a while.
func (cp *ControlPlane) offlineFor(ctx context.Context, while time.Duration) []string {
	nodes, err := cp.store.ListNodes(ctx)
	if err != nil {
		cp.log.Warn("list servers", "err", err)
		return nil
	}
	return cp.offlineAmong(nodes, while)
}

// sweepBuilds moves the builds of servers that are gone to others, and ends
// those that would not end.
func (cp *ControlPlane) sweepBuilds(ctx context.Context) {
	swept, err := cp.store.SweepBuilds(ctx, state.OfflineBuilders{
		Offline: cp.offlineFor(ctx, ReplicaFailover),
		Gone:    cp.offlineFor(ctx, state.BuildGiveUp),
	}, cp.now())
	if err != nil {
		cp.log.Warn("look after the builds", "err", err)
	}
	for _, s := range swept {
		cp.notify(s.Change)
		cp.emit(EventBuild, s.Service.Project, s.Service.Environment, s.Service.Name)
		switch {
		case s.Build.Status == state.BuildFailed:
			cp.buildFailed(s.Service, s.Build)
		case s.MovedTo != "":
			cp.log.Info("build moved to another server", "service", s.Service.Label(), "build", s.Build.Number, "node_id", s.MovedTo)
		}
	}
}

// headFunc asks where a pushed branch is now, with the token of a service, or
// with the connection's for "". It is empty when the branch is where the push
// put it, or when the host does not say.
type headFunc func(serviceID string) string

// headOf asks the host at most once whether a branch moved on since a push:
// deliveries can arrive late, out of order, or again when somebody re-sends
// one.
func (cp *ControlPlane) headOf(ctx context.Context, repository string, push gitsource.Push) headFunc {
	var once sync.Once
	var head string
	return func(serviceID string) string {
		once.Do(func() {
			branch, ok := strings.CutPrefix(push.Ref, "refs/heads/")
			if !ok {
				return
			}
			ctx, cancel := asking(ctx)
			defer cancel()
			token, err := cp.gitToken(ctx, serviceID, state.GitSource{Repository: repository})
			if err == nil {
				head, err = cp.resolveBranch(ctx, repository, branch, token)
			}
			if err != nil {
				cp.log.Warn("ask where a pushed branch is; taking the push as the newest", "repository", repository, "branch", branch, "err", err)
				head = ""
			}
			// The commit before the push is the host not having caught up with
			// its own push.
			if head == push.After || head == push.Before {
				head = ""
			}
		})
		return head
	}
}

// outdated reports whether a push is old news to a service: the branch is at
// head by now, and the service had a build of that, or had one of the pushed
// commit already. A late push whose commits nothing built yet is not: the
// newer one may have been skipped.
func (cp *ControlPlane) outdated(ctx context.Context, svc state.Service, commit, head string) bool {
	if head == "" {
		return false
	}
	if svc.Build.Commit == head {
		return true
	}
	builds, err := cp.store.ListBuilds(ctx, svc.Project, svc.Environment, svc.Name, maxBuildsListed)
	if err != nil {
		cp.log.Warn("list builds", "service", svc.Label(), "err", err)
		return false
	}
	for _, b := range builds {
		if b.Commit == commit || b.Commit == head {
			return true
		}
	}
	return false
}

// requestOver says why a delivery about a pull request comes too late to act
// on, or "": the request was closed since, or its preview is newer.
func (cp *ControlPlane) requestOver(ctx context.Context, svc state.Service, have *state.Preview, c *gitsource.Change, head string) string {
	if cp.previewSettings(ctx, svc.Project) == nil {
		return ""
	}
	ctx, cancel := asking(ctx)
	defer cancel()
	var now gitsource.RequestState
	var err error
	if owner, repo, onGitHub := svc.Git.GitHubRepo(); onGitHub {
		var token string
		if token, err = cp.gitToken(ctx, svc.ID, *svc.Git); err == nil {
			now, err = cp.github.PullRequest(ctx, token, owner, repo, c.Number)
		}
	} else {
		f, path := cp.forge(ctx, svc.ID, *svc.Git)
		if f == nil {
			return ""
		}
		now, err = f.Request(ctx, path, c.Number)
	}
	switch {
	case err != nil:
		cp.log.Warn("ask whether a pull request is open; taking it that it is", "repository", svc.Git.Repository, "number", c.Number, "err", err)
	case now.Closed:
		return fmt.Sprintf("pull request #%d is closed by now", c.Number)
	case have != nil && !now.At(head) && now.At(have.Commit):
		return fmt.Sprintf("pull request #%d is at %s by now, as its preview is", c.Number, shortSHA(have.Commit))
	}
	return ""
}
