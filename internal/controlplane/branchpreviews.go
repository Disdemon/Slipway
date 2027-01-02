package controlplane

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/Disdemon/DokForge/internal/gitsource"
	"github.com/Disdemon/DokForge/internal/pathfilter"
	"github.com/Disdemon/DokForge/internal/registry"
	"github.com/Disdemon/DokForge/internal/state"
)

// Previews somebody asks for, of a branch or of an image, beside those of
// pull requests. See docs/adr/0105-branch-and-image-previews.md.

// PreviewOf asks for a preview: of Branch of the repository Service is built
// from, or of Image in Service's place.
type PreviewOf struct {
	Service string `json:"service"`
	Branch  string `json:"branch,omitempty"`
	Image   string `json:"image,omitempty"`
}

// PreviewMade is a preview somebody asked for.
type PreviewMade struct {
	Preview state.Preview `json:"preview"`
	// Created is false when there was one, which is now up to date.
	Created bool `json:"created"`
	// Building names the services being built, and Notes say what was not
	// copied, did not resolve or did not build.
	Building []string `json:"building"`
	Notes    []string `json:"notes"`
}

// CreatePreview makes a preview of a branch or an image, or brings the one
// there is up to date.
func (cp *ControlPlane) CreatePreview(ctx context.Context, project string, of PreviewOf) (PreviewMade, error) {
	of.Branch, of.Image = strings.TrimSpace(of.Branch), strings.TrimSpace(of.Image)
	if (of.Branch == "") == (of.Image == "") {
		return PreviewMade{}, invalidArg("name a branch or an image to preview")
	}
	settings := cp.previewSettings(ctx, project)
	if settings == nil {
		return PreviewMade{}, invalidArg("previews are off for project %s: turn them on in its settings first", project)
	}
	svc, err := cp.store.GetService(ctx, project, cmp.Or(settings.Base, state.DefaultEnvironment), of.Service)
	if err != nil {
		return PreviewMade{}, storeErr(err)
	}
	req := state.PreviewRequest{Project: project}
	if of.Image != "" {
		req.Kind, req.Service, req.Image = state.PreviewImage, svc.Name, of.Image
		if req.Digest, err = cp.newestOf(ctx, of.Image); err != nil {
			return PreviewMade{}, err
		}
	} else {
		if svc.Git == nil || svc.Git.Uploaded() {
			return PreviewMade{}, invalidArg("%s is not built from a repository, so it has no branches: preview an image instead", svc.Name)
		}
		git := *svc.Git
		git.Branch = of.Branch
		if git, err = git.Normalized(); err != nil {
			return PreviewMade{}, &invalidArgError{err}
		}
		turn, done := cp.inTurn(ctx, git.Repository, turnWait)
		defer done()
		ctx = turn
		token, err := cp.gitToken(ctx, svc.ID, git)
		if err != nil {
			return PreviewMade{}, err
		}
		commit, err := cp.resolve(ctx, git, token)
		if err != nil {
			return PreviewMade{}, err
		}
		req.Kind, req.RepoURL, req.Branch, req.Commit = state.PreviewBranch, git.Repository, git.Branch, commit
	}
	sync, err := cp.SyncPreview(ctx, req)
	if err != nil {
		return PreviewMade{}, err
	}
	out := PreviewMade{Preview: sync.Preview, Created: sync.Created, Building: []string{}, Notes: append([]string{}, sync.Skipped...)}
	for _, b := range sync.Build {
		out.Building = append(out.Building, b.Name)
	}
	return out, nil
}

// newestOf is the digest an image's tag has now, or empty when DokForge cannot
// look it up: the server may reach a registry it does not.
func (cp *ControlPlane) newestOf(ctx context.Context, image string) (string, error) {
	if strings.Contains(image, "@") {
		return "", nil
	}
	ctx, cancel := context.WithTimeout(ctx, imageLookup)
	defer cancel()
	digest, err := cp.imageDigest(ctx, image)
	if errors.Is(err, registry.ErrNoImage) {
		return "", invalidArg("%v", err)
	}
	if err != nil {
		cp.log.Info("previewing an image DokForge could not look up", "image", image, "err", err)
		return "", nil
	}
	return digest, nil
}

// BranchList is the branches of the repository a service is built from.
type BranchList struct {
	Branches []string `json:"branches"`
	// Default is the one the repository starts on.
	Default string `json:"default,omitempty"`
}

// Branches lists the branches a service could be previewed at.
func (cp *ControlPlane) Branches(ctx context.Context, project, env, name string) (BranchList, error) {
	svc, err := cp.store.GetService(ctx, project, env, name)
	if err != nil {
		return BranchList{}, storeErr(err)
	}
	if svc.Git == nil || svc.Git.Uploaded() {
		return BranchList{}, invalidArg("%s is not built from a repository", svc.Label())
	}
	token, err := cp.gitToken(ctx, svc.ID, *svc.Git)
	if err != nil {
		return BranchList{}, err
	}
	names, head, err := cp.branches(ctx, svc.Git.Repository, token)
	if err != nil {
		return BranchList{}, invalidArg("read the branches of %s: %v", svc.Git.Repository, err)
	}
	return BranchList{Branches: append([]string{}, names...), Default: head}, nil
}

// pushPreviews brings the previews of a pushed branch up to date, or removes
// them when the branch is gone. It says nothing about a branch without one.
func (cp *ControlPlane) pushPreviews(ctx context.Context, project, repository string, push gitsource.Push, head headFunc) []HookResult {
	branch, ok := strings.CutPrefix(push.Ref, "refs/heads/")
	if !ok {
		return nil
	}
	previews, err := cp.store.PreviewsOfBranch(ctx, project, repository, branch)
	if err != nil {
		cp.log.Error("look up previews for a push", "err", err)
		return []HookResult{{Status: http.StatusInternalServerError, Message: "internal error"}}
	}
	var out []HookResult
	for _, p := range previews {
		out = append(out, cp.pushPreview(ctx, p, push, head))
	}
	return out
}

func (cp *ControlPlane) pushPreview(ctx context.Context, p state.Preview, push gitsource.Push, now headFunc) HookResult {
	failed := func(what string, err error) HookResult {
		cp.log.Error(what, "preview", p.Label(), "err", err)
		return HookResult{Status: http.StatusInternalServerError, Message: "internal error"}
	}
	head := push.After
	switch {
	case push.Deleted || strings.Trim(head, "0") == "":
		reason := "its branch was deleted"
		if err := cp.RemovePreview(ctx, p.Project, p.Environment, reason); err != nil && !errors.Is(err, state.ErrNotFound) {
			return failed("remove preview", err)
		}
		cp.auditSystem(ctx, "preview.remove", p.Project, p.Environment, "", map[string]any{"branch": p.Branch, "reason": reason})
		return HookResult{Status: http.StatusOK, Message: "removed preview " + p.Label()}
	case !state.ValidCommit(head):
		return HookResult{Status: http.StatusBadRequest, Message: "the push has no valid commit"}
	case p.Commit == head:
		// The webhook of another service of the repository, or a second try.
		return HookResult{Status: http.StatusOK, Message: "ignored: preview " + p.Label() + " is already at " + shortSHA(head)}
	}
	if at := now(""); at != "" && at == p.Commit {
		return HookResult{Status: http.StatusOK, Message: "ignored: " + p.Branch + " is at " + shortSHA(at) + " by now, as preview " + p.Label() + " is"}
	}
	if marker := pathfilter.SkipMarker(push.Message); marker != "" {
		return HookResult{Status: http.StatusOK, Message: "skipped preview " + p.Label() + ": " + skippedByMarker(marker)}
	}
	var filter previewFilter
	if services, err := cp.store.ListServices(ctx, p.Project, p.Environment); err != nil {
		return failed("list a preview's services", err)
	} else if i := slices.IndexFunc(services, func(s state.Service) bool { return s.Git != nil && s.Git.Repository == p.Repository }); i >= 0 {
		filter = cp.filterPreview(ctx, services[i], &p, 0, head)
	}
	sync, err := cp.SyncPreview(ctx, state.PreviewRequest{Kind: state.PreviewBranch, Project: p.Project, RepoURL: p.Repository,
		Branch: p.Branch, Commit: head, Title: push.Title, Keep: filter.keep})
	if errors.Is(err, ErrInvalidArgument) {
		return HookResult{Status: http.StatusConflict, Message: err.Error()}
	}
	if err != nil {
		return failed("sync preview", err)
	}
	cp.auditSystem(ctx, "preview.update", p.Project, p.Environment, "", map[string]any{"branch": p.Branch, "commit": head})
	return HookResult{Status: http.StatusAccepted, Message: cp.synced(ctx, "updated", sync, filter, head, p.Branch, push.Title)}
}
