package controlplane

import (
	"cmp"
	"context"
	"errors"
	"slices"

	"github.com/Disdemon/Slipway/internal/state"
	"github.com/Disdemon/Slipway/templates"
)

// Templates: apps deployed in a step from a built-in slipway.toml. See
// docs/adr/0021-templates.md.

// TemplateRequest is what deploying a template takes.
type TemplateRequest struct {
	// Stack names the stack; empty is the template's name.
	Stack  string
	Inputs map[string]string
}

// TemplateDeploy is a deployed template: its stack, what to do next, and
// the generated credentials the person needs, shown this once.
type TemplateDeploy struct {
	Stack       StackView              `json:"stack"`
	Notes       string                 `json:"notes"`
	Credentials []templates.Credential `json:"credentials"`
}

// Templates lists the built-in templates.
func (cp *ControlPlane) Templates() ([]templates.Template, error) {
	return templates.All()
}

// Template returns one template.
func (cp *ControlPlane) Template(name string) (templates.Template, error) {
	t, err := templates.Get(name)
	if errors.Is(err, templates.ErrNotFound) {
		return t, ErrNotFound
	}
	return t, err
}

// DeployTemplate deploys a template into an environment, as a stack of
// its rendered slipway.toml whose services get the secrets it generates.
// A template is deployed once per environment: its services have fixed
// names.
func (cp *ControlPlane) DeployTemplate(ctx context.Context, project, env, name string, req TemplateRequest) (TemplateDeploy, error) {
	t, err := cp.Template(name)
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
	st := state.Stack{Project: project, Environment: env, Name: stack, Kind: state.StackSlipway}
	view, err := cp.applyStackWith(ctx, st, r.Content, "", "", r.Secrets)
	if err != nil {
		return TemplateDeploy{}, err
	}
	cp.log.Info("template deployed", "template", t.Name, "stack", serviceLabelOf(view.Stack))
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
