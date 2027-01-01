package controlplane

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/templates"
)

// Templates: apps deployed in a step from a dokforge.toml, built in or from
// a community catalogue. See docs/adr/0021-templates.md and
// docs/adr/0038-community-templates.md.

// TemplateRequest is what deploying a template takes.
type TemplateRequest struct {
	// Stack names the stack; empty is the template's name.
	Stack  string
	Inputs map[string]string
	// Catalogue, if set, names the community catalogue the template is
	// from.
	Catalogue string
}

// TemplateDeploy is a deployed template: its stack, what to do next, and
// the generated credentials the person needs, shown this once.
type TemplateDeploy struct {
	Stack       StackView              `json:"stack"`
	Notes       string                 `json:"notes"`
	Credentials []templates.Credential `json:"credentials"`
}

// Templates lists the verified templates, then people's own, then the
// community ones from
// the enabled catalogues.
func (cp *ControlPlane) Templates(ctx context.Context) ([]templates.Template, error) {
	all, err := cp.testedTemplates(ctx)
	if err != nil {
		return nil, err
	}
	community, err := cp.communityTemplates(ctx)
	if err != nil {
		return nil, err
	}
	own, err := cp.ownTemplates(ctx)
	if err != nil {
		return nil, err
	}
	return slices.Concat(all, own, community), nil
}

// Template returns one template: a verified one, or with catalogue set, one
// from that community catalogue.
func (cp *ControlPlane) Template(ctx context.Context, name, catalogue string) (templates.Template, error) {
	if catalogue == "" {
		tested, err := cp.testedTemplates(ctx)
		if err != nil {
			return templates.Template{}, err
		}
		for _, t := range tested {
			if t.Name == name {
				return t, nil
			}
		}
		return templates.Template{}, ErrNotFound
	}
	if catalogue == templates.OwnCatalogue {
		saved, err := cp.store.OwnTemplate(ctx, name)
		if err != nil {
			return templates.Template{}, storeErr(err)
		}
		return ownTemplateView(saved)
	}
	community, err := cp.communityTemplates(ctx)
	if err != nil {
		return templates.Template{}, err
	}
	for _, t := range community {
		if t.Catalogue == catalogue && t.Name == name {
			return t, nil
		}
	}
	return templates.Template{}, ErrNotFound
}

// DeployTemplate deploys a template into an environment, as a stack of
// its rendered dokforge.toml whose services get the secrets it generates.
// A template is deployed once per environment: its services have fixed
// names.
func (cp *ControlPlane) DeployTemplate(ctx context.Context, project, env, name string, req TemplateRequest) (TemplateDeploy, error) {
	t, err := cp.Template(ctx, name, req.Catalogue)
	if err != nil {
		return TemplateDeploy{}, err
	}
	r, err := t.Render(req.Inputs)
	if err != nil {
		return TemplateDeploy{}, &invalidArgError{err}
	}
	stack := cmp.Or(req.Stack, t.Name)
	if !state.ValidStackName(stack) {
		return TemplateDeploy{}, invalidArg("stack name %q must be lowercase letters, digits and dashes, at most 32 characters", stack)
	}
	if _, err := cp.store.GetStack(ctx, project, env, stack); err == nil {
		return TemplateDeploy{}, invalidArg("%s already has a stack %s; name this one another way", envLabel(project, env), stack)
	} else if !errors.Is(err, state.ErrNotFound) {
		return TemplateDeploy{}, storeErr(err)
	}
	existing, err := cp.environmentServices(ctx, project, env)
	if err != nil {
		return TemplateDeploy{}, storeErr(err)
	}
	for _, s := range existing {
		if slices.Contains(t.Services, s.Name) || slices.Contains(t.Databases, s.Name) {
			return TemplateDeploy{}, invalidArg("%s already has a service %s, which %s makes; deploy it into another environment or project",
				envLabel(project, env), s.Name, t.Title)
		}
	}
	st := state.Stack{Project: project, Environment: env, Name: stack, Kind: state.StackDokForge,
		Template: &state.StackTemplate{Name: t.Name, Title: t.Title, Catalogue: t.Catalogue, Inputs: map[string]string{}}}
	for k, v := range req.Inputs {
		secret := slices.ContainsFunc(t.Inputs, func(in templates.Input) bool { return in.Key == k && in.Kind == templates.KindSecret })
		if v = strings.TrimSpace(v); v != "" && !secret {
			st.Template.Inputs[k] = v
		}
	}
	view, err := cp.applyStackWith(ctx, st, r.Content, "", "", r.Secrets)
	if err != nil {
		return TemplateDeploy{}, err
	}
	cp.log.Info("template deployed", "template", t.Name, "tier", t.Tier, "catalogue", t.Catalogue, "stack", serviceLabelOf(view.Stack))
	out := TemplateDeploy{Stack: view, Notes: r.Notes, Credentials: r.Shown}
	if out.Credentials == nil {
		out.Credentials = []templates.Credential{}
	}
	return out, nil
}

// envLabel names an environment of a project for messages: shop, or
// shop/staging.
func envLabel(project, env string) string {
	if environmentMatches(env, state.DefaultEnvironment) {
		return project
	}
	return project + "/" + env
}
