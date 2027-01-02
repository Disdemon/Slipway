package controlplane

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/Disdemon/DokForge/internal/compose"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/templates"
)

// Updates of apps deployed from a template, when the template has a newer
// version. See docs/adr/0083-app-updates.md.

// AppUpdate is what updating an app would do.
type AppUpdate struct {
	// Title is the app's, and Revision names exactly this update: updating
	// takes it back, so nobody makes one they did not see.
	Title    string `json:"title"`
	Revision string `json:"revision"`
	// Asks are the inputs the template has now that nobody has given.
	Asks []templates.Input `json:"asks"`
	// Services are those that change, in the order they are deployed.
	Services []AppUpdateService `json:"services"`
	// Notes are what the template changed that an update leaves to people.
	Notes []string `json:"notes"`
}

// AppUpdateService is what an update does to one service.
type AppUpdateService struct {
	Name string `json:"name"`
	// New is a service or database the template did not have before, and
	// Runs what it runs.
	New  bool   `json:"new,omitempty"`
	Runs string `json:"runs,omitempty"`
	state.UpdateChanges
}

// appUpdate is an update worked out.
type appUpdate struct {
	template templates.Template
	content  string
	inputs   map[string]string
	asks     []templates.Input
	// was and now are the template's services by name; order is that of now.
	was, now map[string]compose.Plan
	order    []compose.Plan
	secrets  map[string]map[string]string
}

// update works out how a stack differs from its template as it is now; nil
// means it does not, or was not made from one that is still there. given
// are inputs to add to those it was deployed with.
func (cp *ControlPlane) update(ctx context.Context, st state.Stack, given map[string]string) (*appUpdate, error) {
	if st.Template == nil {
		return nil, nil
	}
	t, err := cp.Template(ctx, st.Template.Name, st.Template.Catalogue)
	if errors.Is(err, ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	existing, err := cp.environmentServices(ctx, st.Project, st.Environment)
	if err != nil {
		return nil, storeErr(err)
	}
	u := &appUpdate{template: t, inputs: map[string]string{}}
	filled := map[string]string{}
	for _, in := range t.Inputs {
		v := strings.TrimSpace(given[in.Key])
		if in.Kind == templates.KindSecret {
			// It is not kept with the inputs, but in the services that have it.
			if filled[in.Key] = v; v == "" && !in.Optional {
				filled[in.Key] = in.Placeholder()
				if !hasSecret(t, in, existing) {
					u.asks = append(u.asks, in)
				}
			}
			continue
		}
		if v == "" {
			v = st.Template.Inputs[in.Key]
		}
		if v != "" {
			u.inputs[in.Key], filled[in.Key] = v, v
			continue
		}
		if in.Default == "" && !in.Optional {
			u.asks = append(u.asks, in)
			filled[in.Key] = in.Placeholder()
		}
	}
	r, err := t.Render(filled)
	if err != nil {
		return nil, &invalidArgError{err}
	}
	if r.Content == st.Content {
		return nil, nil
	}
	was, _, err := cp.stackPlans(ctx, st, st.Content, "", "")
	if err != nil {
		return nil, err
	}
	now, _, err := cp.stackPlans(ctx, st, r.Content, "", "")
	if err != nil {
		return nil, err
	}
	u.content, u.secrets = r.Content, r.Secrets
	u.was, u.now = plansByName(was), plansByName(now)
	if reflect.DeepEqual(u.was, u.now) {
		return nil, nil // written another way
	}
	slices.SortStableFunc(now, func(a, b compose.Plan) int { return planRank(a) - planRank(b) })
	u.order = waitedForFirst(now)
	return u, nil
}

// hasSecret reports whether every service that gets a secret input has a
// value for it.
func hasSecret(t templates.Template, in templates.Input, services []state.Service) bool {
	for name, keys := range t.Generate {
		for k, spec := range keys {
			if spec != "input:"+in.Key {
				continue
			}
			if !slices.ContainsFunc(services, func(s state.Service) bool {
				_, plain := s.Spec.Env[k]
				return s.Name == name && (plain || slices.Contains(s.SecretKeys, k))
			}) {
				return false
			}
		}
	}
	return true
}

func plansByName(plans []compose.Plan) map[string]compose.Plan {
	out := map[string]compose.Plan{}
	for _, p := range plans {
		out[p.Name] = p
	}
	return out
}

// spec is what the update changes in a service both versions have.
func (u *appUpdate) spec(name string) state.SpecUpdate {
	return state.SpecUpdate{From: u.was[name].Spec, To: u.now[name].Spec, Secrets: u.secrets[name]}
}

// revision names the update: the template's file, and how the app is.
func (u *appUpdate) revision(services []AppUpdateService) string {
	h := sha256.New()
	fmt.Fprintf(h, "%s\n%v", u.template.File, services)
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// view says what the update does to the services there are.
func (cp *ControlPlane) updateView(ctx context.Context, st state.Stack, u *appUpdate) (AppUpdate, error) {
	out := AppUpdate{Title: u.template.Title, Asks: u.asks, Services: []AppUpdateService{}, Notes: []string{}}
	if out.Asks == nil {
		out.Asks = []templates.Input{}
	}
	existing, err := cp.environmentServices(ctx, st.Project, st.Environment)
	if err != nil {
		return out, storeErr(err)
	}
	note := func(format string, args ...any) { out.Notes = append(out.Notes, fmt.Sprintf(format, args...)) }
	for _, p := range u.order {
		i := slices.IndexFunc(existing, func(s state.Service) bool { return s.Name == p.Name })
		was, had := u.was[p.Name]
		switch {
		case i < 0 && had:
			note("%s is not there any more, so the update leaves it out.", p.Name)
			continue
		case i < 0:
			runs := p.Spec.Image
			if p.Git != nil {
				runs = p.Git.Repository
			}
			if p.Database != nil {
				runs = strings.TrimSpace(engineTitle(p.Database.Engine) + " " + p.Database.Version)
			}
			out.Services = append(out.Services, AppUpdateService{Name: p.Name, New: true, Runs: runs,
				UpdateChanges: state.UpdateChanges{Changes: []state.HeldChange{}, Kept: []state.HeldChange{}}})
			continue
		case existing[i].Stack != st.Name || !had:
			note("The new version has a service %s, and one of that name is there already, so the update leaves it out.", p.Name)
			continue
		}
		if p.Database != nil {
			if was.Database == nil || *was.Database != *p.Database {
				if old := existing[i].Database; old == nil || old.Engine != p.Database.Engine || old.Version != p.Database.Version {
					has := "as it is"
					if old != nil {
						has = strings.TrimSpace("on " + engineTitle(old.Engine) + " " + old.Version)
					}
					note("The database %s stays %s. The new version is made for %s %s, and DokForge has not tried it with yours: see if the app's own release notes say that it works. An update never moves a database's data to another version.",
						p.Name, has, engineTitle(p.Database.Engine), p.Database.Version)
				}
			}
			continue
		}
		if was.Git != nil && p.Git != nil && (was.Git.Repository != p.Git.Repository || was.Git.Branch != p.Git.Branch) {
			note("%s is built from %s, branch %s, now. Change that in its Settings.", p.Name, p.Git.Repository, p.Git.Branch)
		}
		for _, d := range p.Domains {
			for _, o := range was.Domains {
				if o.Host == d.Host && o.Port != d.Port {
					note("%s answers on port %d now, not %d. Change that in the Domains tab of %s once it is updated.", d.Host, d.Port, o.Port, p.Name)
				}
			}
			if !slices.ContainsFunc(was.Domains, func(o state.Domain) bool { return o.Host == d.Host }) {
				note("%s should answer at %s too, on port %d. Add it in its Domains tab.", p.Name, d.Host, d.Port)
			}
		}
		if !reflect.DeepEqual(was.Paths, p.Paths) {
			note("Which paths of %s's domain lead where has changed. Look at its Domains tab after the update.", p.Name)
		}
		changes, err := cp.store.PreviewUpdate(ctx, st.Project, st.Environment, p.Name, u.spec(p.Name))
		if err != nil {
			return out, storeErr(err)
		}
		if len(changes.Changes)+len(changes.Kept) > 0 {
			out.Services = append(out.Services, AppUpdateService{Name: p.Name, UpdateChanges: changes})
		}
	}
	for _, name := range st.Services {
		if _, ok := u.now[name]; ok || !slices.ContainsFunc(existing, func(s state.Service) bool { return s.Name == name && s.Stack == st.Name }) {
			continue
		}
		note("The app no longer uses %s. It keeps running until you remove it.", name)
	}
	out.Revision = u.revision(out.Services)
	return out, nil
}

// engineTitle is what people call a database engine.
func engineTitle(engine string) string {
	switch engine {
	case "postgres":
		return "Postgres"
	case "mysql":
		return "MySQL"
	case "mariadb":
		return "MariaDB"
	case "mongodb":
		return "MongoDB"
	case "redis":
		return "Redis"
	case "garage":
		return "File storage"
	}
	return engine
}

// AppUpdate says what updating a stack to its template as it is now does.
func (cp *ControlPlane) AppUpdate(ctx context.Context, project, env, name string) (AppUpdate, error) {
	st, err := cp.store.GetStack(ctx, project, env, name)
	if err != nil {
		return AppUpdate{}, storeErr(err)
	}
	u, err := cp.update(ctx, st, nil)
	if err != nil {
		return AppUpdate{}, err
	}
	if u == nil {
		return AppUpdate{}, ErrNotFound
	}
	return cp.updateView(ctx, st, u)
}

// UpdateApp updates a stack to its template as it is now. The template's own
// changes are made and nothing else: what somebody has set otherwise since
// stays. When a service cannot be changed the stack stays at the version it
// had, so updating again goes on from there.
func (cp *ControlPlane) UpdateApp(ctx context.Context, project, env, name, revision string, given map[string]string) (StackView, error) {
	st, err := cp.store.GetStack(ctx, project, env, name)
	if err != nil {
		return StackView{}, storeErr(err)
	}
	// The preview is of the inputs known then.
	before, err := cp.update(ctx, st, nil)
	if err != nil {
		return StackView{}, err
	}
	if before == nil {
		return StackView{}, invalidArg("%s is up to date", name)
	}
	seen, err := cp.updateView(ctx, st, before)
	if err != nil {
		return StackView{}, err
	}
	if seen.Revision != revision {
		return StackView{}, fmt.Errorf("%w: something changed since you looked at this update; look at it again", ErrConflict)
	}
	u, err := cp.update(ctx, st, given)
	if err != nil {
		return StackView{}, err
	}
	if u == nil {
		return StackView{}, fmt.Errorf("%w: the template was changed just now; look at the update again", ErrConflict)
	}
	if len(u.asks) > 0 {
		return StackView{}, invalidArg("give %s (%s)", strings.ToLower(u.asks[0].Label), u.asks[0].Key)
	}
	changing := map[string]AppUpdateService{}
	for _, s := range seen.Services {
		changing[s.Name] = s
	}
	message := "update " + u.template.Title
	var failed []string
	services := slices.Clone(st.Services)
	for _, p := range u.order {
		s, ok := changing[p.Name]
		switch {
		case !ok || !s.New && len(s.Changes) == 0:
			continue
		case s.New:
			p.Secrets = u.secrets[p.Name]
			err = cp.applyPlan(ctx, st, p, nil)
			if err == nil {
				services = append(services, p.Name)
			}
		default:
			svc, change, uerr := cp.store.UpdateFromTemplate(ctx, project, env, p.Name, message, u.spec(p.Name), cp.now())
			_, err = cp.serviceChanged(svc, change, uerr, "service updated with its app")
		}
		if err != nil {
			failed = append(failed, fmt.Sprintf("%s: not updated: %v", p.Name, err))
		}
	}
	st.Warnings, st.Error = failed, ""
	if len(failed) == 0 {
		st.Content, st.Template = u.content, &state.StackTemplate{Name: u.template.Name, Title: u.template.Title,
			Catalogue: u.template.Catalogue, Inputs: u.inputs}
		// One the app no longer uses is not the stack's any more: it shows
		// as removed.
		services = slices.DeleteFunc(services, func(n string) bool { _, ok := u.now[n]; return !ok })
	}
	st.Services = services
	saved, err := cp.store.PutStack(ctx, st, cp.now())
	if err != nil {
		return StackView{}, storeErr(err)
	}
	cp.emit(EventStack, saved.Project, saved.Environment, saved.Name)
	cp.log.Info("app updated", "stack", serviceLabelOf(saved), "template", u.template.Name, "failed", len(failed))
	return cp.stackView(ctx, saved)
}
