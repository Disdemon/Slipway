package controlplane

import (
	"cmp"
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/Disdemon/DokForge/internal/registry"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/workload"
)

// DeployLinksPath is where a service's deploy link is, followed by its ID
// and secret. See docs/adr/0067-deploy-links.md.
const DeployLinksPath = "/hooks/deploy/"

// A deploy link may be used a few times in a row, then once every so often.
const (
	linkBurst = 5
	linkEvery = 10 * time.Second
)

// imageLookup is how long a registry has to say what a tag names.
const imageLookup = 20 * time.Second

// DeployLinkInfo is a service's deploy link, empty when it has none.
type DeployLinkInfo struct {
	// URL is empty when dokd has no public URL configured; Path is then
	// what goes after it.
	URL       string     `json:"url,omitempty"`
	Path      string     `json:"path,omitempty"`
	CreatedAt *time.Time `json:"created_at,omitempty"`
	UsedAt    *time.Time `json:"used_at,omitempty"`
}

func (cp *ControlPlane) deployLinkInfo(l state.DeployLink) DeployLinkInfo {
	info := DeployLinkInfo{Path: DeployLinksPath + l.ID + "/" + l.Secret, CreatedAt: &l.CreatedAt, UsedAt: l.UsedAt}
	if cp.PublicURL() != "" {
		info.URL = cp.PublicURL() + info.Path
	}
	return info
}

// DeployLink returns a service's deploy link.
func (cp *ControlPlane) DeployLink(ctx context.Context, project, env, name string) (DeployLinkInfo, error) {
	l, err := cp.store.DeployLink(ctx, project, env, name)
	if err != nil || l == nil {
		return DeployLinkInfo{}, storeErr(err)
	}
	return cp.deployLinkInfo(*l), nil
}

// NewDeployLink gives a service a deploy link. The one it had stops working.
func (cp *ControlPlane) NewDeployLink(ctx context.Context, project, env, name string) (DeployLinkInfo, error) {
	l, err := cp.store.NewDeployLink(ctx, project, env, name, cp.now())
	if err != nil {
		return DeployLinkInfo{}, storeErr(err)
	}
	return cp.deployLinkInfo(l), nil
}

// DeleteDeployLink takes a service's deploy link away.
func (cp *ControlPlane) DeleteDeployLink(ctx context.Context, project, env, name string) error {
	return storeErr(cp.store.DeleteDeployLink(ctx, project, env, name))
}

// linkLimiter bounds how often each deploy link is used. Its zero value is
// ready.
type linkLimiter struct {
	mu    sync.Mutex
	links map[string]linkUse
}

type linkUse struct {
	// spent is how much of the burst is used up, as of at.
	spent float64
	at    time.Time
}

// take reports whether a link may be used now, or how long to wait.
func (l *linkLimiter) take(id string, now time.Time) (time.Duration, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.links == nil {
		l.links = map[string]linkUse{}
	}
	u := l.links[id]
	u.spent = max(0, u.spent-float64(now.Sub(u.at))/float64(linkEvery))
	u.at = now
	wait, ok := time.Duration(0), u.spent+1 <= linkBurst
	if ok {
		u.spent++
	} else {
		wait = time.Duration((u.spent + 1 - linkBurst) * float64(linkEvery))
	}
	l.links[id] = u
	return wait, ok
}

var tagRe = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]{0,127}$`)

// DeployLinkResult answers a use of a deploy link.
type DeployLinkResult struct {
	Status int `json:"-"`
	// RetryAfter is set when the link was used too often.
	RetryAfter time.Duration `json:"-"`
	Error      string        `json:"error,omitempty"`
	Message    string        `json:"message,omitempty"`
	Service    string        `json:"service,omitempty"`
	Build      int           `json:"build,omitempty"`
	Deploy     int           `json:"deploy,omitempty"`
}

// UseDeployLink deploys the service a link belongs to: the newest commit of
// its branch, or the newest version of its image. tag, for an image, is the
// tag to deploy instead of the one it runs.
func (cp *ControlPlane) UseDeployLink(ctx context.Context, id, secret, tag, address string) DeployLinkResult {
	svc, link, err := cp.store.ServiceByDeployLink(ctx, id)
	if err != nil && !errors.Is(err, state.ErrNotFound) {
		cp.log.Error("look up a deploy link", "err", err)
		return DeployLinkResult{Status: http.StatusInternalServerError, Error: "internal error"}
	}
	if err != nil || subtle.ConstantTimeCompare([]byte(link.Secret), []byte(secret)) != 1 {
		return DeployLinkResult{Status: http.StatusNotFound, Error: "this deploy link does not exist, or was replaced"}
	}
	if wait, ok := cp.linkUses.take(id, cp.now()); !ok {
		return DeployLinkResult{Status: http.StatusTooManyRequests, RetryAfter: wait, Service: svc.Name,
			Error: "this deploy link was used too often; try again in a moment"}
	}
	ctx = state.WithActor(ctx, state.Actor{Name: "deploy link", Address: address})
	res := DeployLinkResult{Status: http.StatusAccepted, Service: svc.Name}
	if svc.Git != nil {
		var b state.Build
		if tag != "" {
			err = invalidArg("%s is built from git: a tag is only for a service that runs an image", svc.Name)
		} else if b, err = cp.build(ctx, svc, "", state.TriggerLink); err == nil {
			res.Build, res.Message = b.Number, fmt.Sprintf("Building %s, then deploying it.", svc.Name)
		}
	} else {
		var v ServiceView
		if v, err = cp.DeployNewest(ctx, svc.Project, svc.Environment, svc.Name, tag); err == nil {
			res.Deploy, res.Message = v.Deploy.Number, fmt.Sprintf("Deploying %s.", v.Spec.Image)
		}
	}
	cp.RecordAudit(ctx, state.AuditEntry{ActorKind: state.ActorSystem, Actor: "deploy link", Address: address, Action: "service.deploy_link.use",
		Project: svc.Project, Environment: svc.Environment, Target: svc.Name,
		Details: auditDetails(map[string]any{"tag": tag, "build": res.Build, "deploy": res.Deploy, "error": errText(err)})})
	if err != nil {
		cp.log.Warn("deploy link", "service", svc.Label(), "err", err)
		out := DeployLinkResult{Service: svc.Name, Error: err.Error()}
		switch {
		case errors.Is(err, ErrInvalidArgument), errors.Is(err, ErrNotFound):
			out.Status = http.StatusBadRequest
		case errors.Is(err, ErrConflict):
			out.Status = http.StatusConflict
		case errors.Is(err, ErrUnavailable):
			out.Status = http.StatusServiceUnavailable
		default:
			out.Status, out.Error = http.StatusBadGateway, "DokForge could not find out what to deploy; its log says why"
		}
		return out
	}
	if err := cp.store.DeployLinkUsed(ctx, id, cp.now()); err != nil {
		cp.log.Warn("note the use of a deploy link", "err", err)
	}
	cp.emit(EventService, svc.Project, svc.Environment, svc.Name)
	return res
}

// DeployNewest deploys a service that runs an image again, with the version
// its tag names now, or with another tag of the same image. A server uses
// the copy of an image it has, so DokForge asks the registry which version
// that is and deploys exactly that one, on every replica.
func (cp *ControlPlane) DeployNewest(ctx context.Context, project, env, name, tag string) (ServiceView, error) {
	svc, err := cp.store.GetService(ctx, project, env, name)
	switch {
	case err != nil:
		return ServiceView{}, storeErr(err)
	case svc.Git != nil:
		return ServiceView{}, invalidArg("%s is built from git; build it instead", svc.Label())
	case svc.Database != nil:
		return ServiceView{}, invalidArg("%s is a database: DokForge picks its image", svc.Label())
	case tag != "" && !tagRe.MatchString(tag):
		return ServiceView{}, invalidArg("%q is not a tag of an image", tag)
	}
	next := state.ImageVersion{From: svc.Spec.Image, Image: svc.Spec.Image}
	if tag != "" {
		next.Image = workload.ImageRepository(next.Image) + ":" + tag
	}
	if !strings.Contains(next.Image, "@") {
		lookCtx, cancel := context.WithTimeout(ctx, imageLookup)
		defer cancel()
		digest, err := cp.imageDigest(lookCtx, next.Image)
		switch {
		case err == nil:
			next.Digest = digest
		case errors.Is(err, registry.ErrNoImage):
			return ServiceView{}, invalidArg("%v", err)
		case workload.NormalizeImage(next.Image) != workload.NormalizeImage(svc.Spec.Image):
			// A tag it did not run before is pulled anyway, perhaps from a
			// registry only the server reaches.
			cp.log.Info("deploying a tag DokForge could not look up", "image", next.Image, "err", err)
		default:
			return ServiceView{}, unavailableError{fmt.Sprintf("DokForge could not look up the newest %s: %v. Give every version a tag of its own, and deploy that tag", next.Image, err)}
		}
	}
	svc, change, err := cp.store.DeployImage(ctx, project, env, name, next, cp.now())
	if err != nil {
		return ServiceView{}, storeErr(err)
	}
	cp.changed(svc, change)
	cp.log.Info("image deployed", "service", svc.Label(), "image", svc.Spec.PinnedImage(), "deploy", svc.Deploy.Number,
		"by", cmp.Or(state.ActorFrom(ctx).Name, "dokd"))
	return cp.view(svc, cp.reports.workloads(svc.NodeID)), nil
}
