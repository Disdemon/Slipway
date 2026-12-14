package controlplane

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/Disdemon/Slipway/internal/gitsource"
	"github.com/Disdemon/Slipway/internal/state"
)

// Deploying a pushed commit only once its CI passes: a service that asks for
// it has its pushed builds held until the git host reports every check of the
// commit succeeded. Webhooks say when to look; the answer is always read from
// the host. See docs/adr/0052-wait-for-ci.md.

const (
	// CIInterval is how often waiting builds are checked for being due.
	CIInterval = 5 * time.Second
	// ciLookTimeout bounds what one look asks of a git host.
	ciLookTimeout = 20 * time.Second
	// The host is asked every ciPoll at first, then every ciSlowPoll, and
	// every ciAnonymousPoll where there is no token: GitHub then answers 60
	// requests an hour.
	ciPoll          = 30 * time.Second
	ciSlowAfter     = 10 * time.Minute
	ciSlowPoll      = 2 * time.Minute
	ciAnonymousPoll = 5 * time.Minute
	// ciSettle is how long every check must have succeeded, with none added,
	// before the build goes on: one can report before another starts.
	ciSettle = 30 * time.Second
	// ciNoChecks is how long a commit may have no check at all before the
	// wait ends: nothing is going to report.
	ciNoChecks = 10 * time.Minute
)

// SetCIGate turns waiting for CI on or off for a service. A timeout of zero
// keeps the one it has. Turning it off lets a waiting build go.
func (cp *ControlPlane) SetCIGate(ctx context.Context, project, env, name string, wait bool, timeout time.Duration) (ServiceView, error) {
	svc, err := cp.store.SetCIGate(ctx, project, env, name, wait, timeout, cp.now())
	if err != nil {
		return ServiceView{}, storeErr(err)
	}
	if wait {
		cp.refreshHook(svc.Git.Repository)
	} else {
		cp.lookAtCINow()
	}
	cp.emit(EventService, svc.Project, svc.Environment, svc.Name)
	cp.log.Info("wait for CI set", "service", svc.Label(), "on", wait, "limit", svc.Git.CITimeout())
	return cp.view(svc, cp.reports.workloads(svc.NodeID)), nil
}

// lookAtCINow has the waiting builds that are due looked at before the next
// tick.
func (cp *ControlPlane) lookAtCINow() {
	select {
	case cp.ciNow <- struct{}{}:
	default:
	}
}

func (cp *ControlPlane) runCI(ctx context.Context) {
	tick := time.NewTicker(CIInterval)
	defer tick.Stop()
	for {
		if err := cp.SweepCI(ctx); err != nil && ctx.Err() == nil {
			cp.log.Error("look at builds waiting for CI", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-cp.ciNow:
		}
	}
}

// checksChanged takes a webhook delivery about a commit's checks: the builds
// waiting on it are looked at now.
func (cp *ControlPlane) checksChanged(ctx context.Context, repository string, c *gitsource.CheckedCommit) HookResult {
	n, err := cp.store.MarkCIDue(ctx, repository, c.Commit, cp.now())
	if err != nil {
		cp.log.Error("look up builds waiting for CI", "err", err)
		return HookResult{Status: http.StatusInternalServerError, Message: "internal error"}
	}
	if n == 0 {
		return HookResult{Status: http.StatusOK, Message: "ignored: no build waits for the checks of " + shortSHA(c.Commit)}
	}
	cp.lookAtCINow()
	return HookResult{Status: http.StatusAccepted, Message: "looking at the checks of " + shortSHA(c.Commit)}
}

// checkLooks is what a sweep was told about each commit, so that services of
// one repository ask once.
type checkLooks map[string]checkLook

type checkLook struct {
	checks    []gitsource.Check
	anonymous bool
}

// SweepCI looks at the waiting builds that are due: it lets through those
// whose CI passed, and ends those whose CI failed or took too long.
func (cp *ControlPlane) SweepCI(ctx context.Context) error {
	cp.ciMu.Lock()
	defer cp.ciMu.Unlock()
	waiting, err := cp.store.WaitingBuilds(ctx)
	if err != nil {
		return err
	}
	looks := checkLooks{}
	var errs []error
	for _, w := range waiting {
		if ctx.Err() != nil {
			break
		}
		git := w.Service.Git
		if git == nil || !git.Waits() {
			errs = append(errs, cp.letThrough(ctx, w, "waiting for CI was turned off"))
			continue
		}
		now := cp.now()
		if now.Before(w.NextAt) && now.Before(w.Since.Add(git.CITimeout())) {
			continue
		}
		errs = append(errs, cp.lookAtBuild(ctx, w, looks))
	}
	return errors.Join(errs...)
}

// lookAtBuild asks the host about a waiting build's commit and acts on the
// answer. Unlike watch paths, what cannot be told is not deployed.
func (cp *ControlPlane) lookAtBuild(ctx context.Context, w state.WaitingBuild, looks checkLooks) error {
	svc := w.Service
	limit := svc.Git.CITimeout()
	deadline := w.Since.Add(limit)

	key := strings.ToLower(svc.Git.Repository) + "@" + w.Commit
	look, seen := looks[key]
	var lookErr error
	if !seen {
		if look, lookErr = cp.commitChecks(ctx, svc, w.Commit); lookErr == nil {
			looks[key] = look
		}
	}

	now := cp.now()
	late := !now.Before(deadline)
	poll := ciPoll
	switch {
	case look.anonymous:
		poll = ciAnonymousPoll
	case now.Sub(w.Since) >= ciSlowAfter:
		poll = ciSlowPoll
	}
	st := state.CIState{NextAt: now.Add(poll), Message: w.Message, URL: w.URL}
	save := func() error {
		if st.NextAt.After(deadline) && deadline.After(now) {
			st.NextAt = deadline
		}
		if err := cp.store.SetCIState(ctx, svc.ID, w.Number, st); err != nil {
			return err
		}
		if st.Message != w.Message || st.URL != w.URL {
			cp.emit(EventBuild, svc.Project, svc.Environment, svc.Name)
		}
		return nil
	}

	if lookErr != nil {
		cp.log.Warn("read a commit's checks", "service", svc.Label(), "commit", w.Commit, "err", lookErr)
		why := lookErr.Error()
		if late {
			return cp.refuse(ctx, w, fmt.Sprintf("The checks could not be read within %s: %s", limitLabel(limit), why), "")
		}
		st.Message, st.GreenAt, st.Checks = "Could not read the commit's checks: "+why, time.Time{}, 0
		return save()
	}

	var failed, pending *gitsource.Check
	passed := 0
	for i := range look.checks {
		switch c := &look.checks[i]; c.State {
		case gitsource.CheckFailed:
			if failed == nil {
				failed = c
			}
		case gitsource.CheckPending:
			if pending == nil {
				pending = c
			}
		default:
			passed++
		}
	}
	total := len(look.checks)
	switch {
	case failed != nil:
		return cp.refuse(ctx, w, "CI failed: "+failed.Name, failed.URL)
	case pending != nil:
		if late {
			return cp.refuse(ctx, w, fmt.Sprintf("CI did not finish within %s: %s was still running", limitLabel(limit), pending.Name), pending.URL)
		}
		st.Message = fmt.Sprintf("%d of %d checks passed; waiting for %s", passed, total, pending.Name)
		st.URL = pending.URL
		return save()
	case total == 0:
		window := min(ciNoChecks, limit)
		if now.Sub(w.Since) >= window {
			return cp.refuse(ctx, w, fmt.Sprintf("No CI checks were reported for this commit within %s. Deploy it by hand, or stop the service waiting for CI", limitLabel(window)), "")
		}
		st.Message, st.URL = "No checks reported yet", ""
		if end := w.Since.Add(window); st.NextAt.After(end) {
			st.NextAt = end
		}
		return save()
	}
	// Every check succeeded. Make sure that stays so for a moment.
	if !w.GreenAt.IsZero() && w.Checks == total && now.Sub(w.GreenAt) >= ciSettle {
		return cp.letThrough(ctx, w, "CI passed")
	}
	st.GreenAt, st.Checks = w.GreenAt, total
	if w.GreenAt.IsZero() || w.Checks != total {
		st.GreenAt = now
	}
	st.NextAt = st.GreenAt.Add(ciSettle)
	st.Message, st.URL = fmt.Sprintf("All %d checks passed; making sure no more start", total), ""
	// Past the limit too: what was to report has, so this only confirms it.
	if err := cp.store.SetCIState(ctx, svc.ID, w.Number, st); err != nil {
		return err
	}
	cp.emit(EventBuild, svc.Project, svc.Environment, svc.Name)
	return nil
}

func limitLabel(d time.Duration) string {
	s := d.String()
	if strings.HasSuffix(s, "m0s") {
		s = strings.TrimSuffix(s, "0s")
	}
	if strings.HasSuffix(s, "h0m") {
		s = strings.TrimSuffix(s, "0m")
	}
	return s
}

// commitChecks reads a commit's checks from the host of svc's repository.
func (cp *ControlPlane) commitChecks(ctx context.Context, svc state.Service, commit string) (checkLook, error) {
	ctx, cancel := context.WithTimeout(ctx, ciLookTimeout)
	defer cancel()
	var out checkLook
	var err error
	if owner, repo, onGitHub := svc.Git.GitHubRepo(); onGitHub {
		var token string
		if token, err = cp.gitToken(ctx, svc.ID, *svc.Git); err != nil {
			return out, err
		}
		out.anonymous = token == ""
		out.checks, err = cp.github.Checks(ctx, token, owner, repo, commit)
		if errors.Is(err, gitsource.ErrNoCheckAccess) {
			err = errors.New("the GitHub App or token may not read checks; give it read access to Checks on GitHub")
		}
		return out, err
	}
	f, path := cp.forge(ctx, svc.ID, *svc.Git)
	if f == nil {
		return out, errors.New("Slipway has no token to ask the git host; connect the host in Settings")
	}
	out.checks, err = f.Checks(ctx, path, commit)
	return out, err
}

// letThrough gives a waiting build to a builder.
func (cp *ControlPlane) letThrough(ctx context.Context, w state.WaitingBuild, why string) error {
	svc := w.Service
	b, change, ok, err := cp.store.ReleaseBuild(ctx, svc.ID, w.Number, cp.now())
	if errors.Is(err, state.ErrInvalid) {
		// No server builds just now: keep waiting, up to the limit.
		if svc.Git != nil && !cp.now().Before(w.Since.Add(svc.Git.CITimeout())) {
			return cp.refuse(ctx, w, "No server could build it: "+err.Error(), "")
		}
		return cp.store.SetCIState(ctx, svc.ID, w.Number, state.CIState{NextAt: cp.now().Add(ciPoll), Message: err.Error()})
	}
	if err != nil || !ok {
		return err
	}
	cp.notify(change)
	cp.log.Info("held build let through", "service", svc.Label(), "build", b.Number, "commit", b.Commit, "reason", why)
	cp.auditSystem(ctx, "build.ci_passed", svc.Project, svc.Environment, svc.Name,
		map[string]any{"build": b.Number, "commit": b.Commit, "reason": why})
	svc.Build = b.BuildSummary
	cp.buildQueued(svc, b.Number, b.Commit, b.Trigger)
	return nil
}

// refuse ends a waiting build without building it. It is not a failed build or
// deploy: the service keeps running what it ran.
func (cp *ControlPlane) refuse(ctx context.Context, w state.WaitingBuild, message, url string) error {
	svc := w.Service
	ok, err := cp.store.FailCIBuild(ctx, svc.ID, w.Number, message, url, cp.now())
	if err != nil || !ok {
		return err
	}
	cp.emit(EventBuild, svc.Project, svc.Environment, svc.Name)
	cp.log.Info("build not made", "service", svc.Label(), "build", w.Number, "commit", w.Commit, "reason", message)
	cp.auditSystem(ctx, "build.ci_failed", svc.Project, svc.Environment, svc.Name,
		map[string]any{"build": w.Number, "commit": w.Commit, "reason": message})
	cp.commitStatus(svc, w.Commit, gitsource.StatusFailure, "Not deployed: "+message)
	return nil
}

// buildHeld announces a build that waits for CI.
func (cp *ControlPlane) buildHeld(svc state.Service, number int, commit string) {
	cp.emit(EventBuild, svc.Project, svc.Environment, svc.Name)
	cp.log.Info("build waits for CI", "service", svc.Label(), "build", number, "commit", commit, "limit", svc.Git.CITimeout())
	cp.commitStatus(svc, commit, gitsource.StatusPending, fmt.Sprintf("Waiting for CI before build #%d", number))
	cp.lookAtCINow()
}

// pushedKey marks the context of changes a push makes, such as applying a
// slipway.toml of the repository: what they build is a pushed commit.
type pushedKey struct{}

func fromPush(ctx context.Context) context.Context { return context.WithValue(ctx, pushedKey{}, true) }

func isFromPush(ctx context.Context) bool {
	v, _ := ctx.Value(pushedKey{}).(bool)
	return v
}
