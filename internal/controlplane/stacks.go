package controlplane

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/Disdemon/DokForge/internal/compose"
	"github.com/Disdemon/DokForge/internal/gitsource"
	"github.com/Disdemon/DokForge/internal/manifest"
	"github.com/Disdemon/DokForge/internal/state"
)

// EventStack is the event kind for a change to a Compose stack.
const EventStack = "stack"

// StackRequest is the file a stack applies: in a repository, or pasted.
type StackRequest struct {
	// Kind is the file's format, state.StackCompose or state.StackDokForge;
	// empty means a Compose file, unless the file in the repository is a
	// .toml file.
	Kind    string
	Git     *state.StackGit
	Content string
	// Uploads, for a pasted dokforge.toml, name the source uploaded for
	// each service built from a folder.
	Uploads map[string]string
	// Variables, if not nil, replaces those a Compose file takes as ${NAME}.
	Variables map[string]string

	// closed leaves out the ports its services open on the server, as what
	// they replace still has them.
	closed bool
}

const maxStackVariables = 512

// StackView is a stack with the services it made that its file no longer
// has: they keep running, for their owner to remove.
type StackView struct {
	state.Stack
	Removed []string `json:"removed"`
	// Update is true when the template it was deployed from has a newer
	// version: see AppUpdate.
	Update bool `json:"update,omitempty"`
	// Failed names the services that were just applied and could not be made
	// or changed. Empty when the stack is only read: its warnings keep why.
	Failed []StackFailure `json:"failed,omitempty"`
	// ContentHidden is true when Content was left out, for a Viewer: people
	// write passwords into these files.
	ContentHidden bool `json:"content_hidden,omitempty"`
}

// StackFailure is a service of a stack's file that is not as the file says.
type StackFailure struct {
	Service string `json:"service"`
	Reason  string `json:"reason"`
}

// PutStack deploys a Compose file or a dokforge.toml into an environment as
// a stack: each of its services becomes a DokForge service, made or changed
// to match the file. Services the file no longer has are left as they are.
// See docs/adr/0019-compose.md and docs/adr/0020-dokforge-toml.md.
func (cp *ControlPlane) PutStack(ctx context.Context, project, env, name string, req StackRequest) (StackView, error) {
	if !state.ValidStackName(name) {
		return StackView{}, invalidArg("stack name %q must be lowercase letters, digits and dashes, at most 32 characters", name)
	}
	if (req.Git == nil) == (strings.TrimSpace(req.Content) == "") {
		return StackView{}, invalidArg("give the file, or the repository it is in, but not both")
	}
	kind := req.Kind
	if kind == "" && req.Git != nil {
		kind = state.StackKindOf(req.Git.Path)
	}
	switch kind = cmp.Or(kind, state.StackCompose); {
	case kind != state.StackCompose && kind != state.StackDokForge:
		return StackView{}, invalidArg("kind %q is not %s or %s", kind, state.StackCompose, state.StackDokForge)
	case len(req.Uploads) > 0 && (kind != state.StackDokForge || req.Git != nil):
		return StackView{}, invalidArg("uploaded source is only for a dokforge.toml applied with dok up, not one in a repository")
	}
	for svc, digest := range req.Uploads {
		if !cp.sources.Has(digest) {
			return StackView{}, invalidArg("the source for %s was not uploaded, or is gone: run dok up again", svc)
		}
	}
	var change []func([]compose.Plan)
	if req.closed {
		change = append(change, func(plans []compose.Plan) {
			for i := range plans {
				plans[i].Spec.Ports = nil
			}
		})
	}
	st := state.Stack{Project: project, Environment: env, Name: name, Kind: kind, Uploads: req.Uploads}
	if err := cp.stackVariables(ctx, &st, req.Variables); err != nil {
		return StackView{}, err
	}
	if req.Git == nil {
		if len(req.Content) > compose.MaxFileSize {
			return StackView{}, invalidArg("the file is larger than %d bytes", compose.MaxFileSize)
		}
		return cp.applyStackWith(ctx, st, req.Content, "", "", nil, change...)
	}
	g, err := req.Git.Normalized()
	if err != nil {
		return StackView{}, &invalidArgError{err}
	}
	if g.Path != "" && state.StackKindOf(g.Path) != kind {
		return StackView{}, invalidArg("%s is not a %s file", g.Path, kindLabel(kind))
	}
	token, err := cp.gitToken(ctx, "", state.GitSource{Repository: g.Repository})
	if err != nil {
		return StackView{}, err
	}
	commit, err := cp.resolve(ctx, state.GitSource{Repository: g.Repository, Branch: g.Branch}, token)
	if err != nil {
		return StackView{}, err
	}
	content, file, err := cp.stackFile(ctx, kind, g, commit, token)
	if err != nil {
		return StackView{}, err
	}
	g.Path = file
	st.Git = &g
	cp.hookRepository(g.Repository)
	return cp.applyStackWith(ctx, st, content, commit, token, nil, change...)
}

// stackVariables gives a stack the variables asked for, or those it has.
func (cp *ControlPlane) stackVariables(ctx context.Context, st *state.Stack, vars map[string]string) error {
	if st.Kind != state.StackCompose {
		if len(vars) > 0 {
			return invalidArg("variables are for a Compose file; a dokforge.toml names its own")
		}
		return nil
	}
	if vars == nil {
		old, err := cp.store.GetStack(ctx, st.Project, st.Environment, st.Name)
		if errors.Is(err, state.ErrNotFound) {
			return nil
		}
		st.Variables = old.Variables
		return err
	}
	if len(vars) > maxStackVariables {
		return invalidArg("a stack has at most %d variables", maxStackVariables)
	}
	size := 0
	for k, v := range vars {
		if !compose.ValidVariable(k) {
			return invalidArg("%q cannot name a variable of a Compose file: use letters, digits and underscores", k)
		}
		if size += len(k) + len(v); size > compose.MaxFileSize {
			return invalidArg("the variables are larger than %d bytes", compose.MaxFileSize)
		}
	}
	st.Variables = vars
	return nil
}

func kindLabel(kind string) string {
	if kind == state.StackDokForge {
		return manifest.FileName
	}
	return "Compose"
}

// ApplyStack applies a stack's file again: from its branch's head, for one
// in a repository, or as it is.
func (cp *ControlPlane) ApplyStack(ctx context.Context, project, env, name string) (StackView, error) {
	st, err := cp.store.GetStack(ctx, project, env, name)
	if err != nil {
		return StackView{}, err
	}
	if st.Git == nil {
		return cp.applyStack(ctx, st, st.Content, "", "")
	}
	return cp.PutStack(ctx, project, env, name, StackRequest{Kind: st.Kind, Git: st.Git})
}

// stackFile reads a stack's file at a commit: the path it names, or the
// first of the names Compose looks for, or dokforge.toml.
func (cp *ControlPlane) stackFile(ctx context.Context, kind string, g state.StackGit, commit, token string) (content, file string, err error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	names := state.ComposeFileNames
	if kind == state.StackDokForge {
		names = []string{manifest.FileName}
	}
	if g.Path != "" {
		names = []string{g.Path}
	}
	for _, n := range names {
		b, err := cp.readRepoFile(ctx, g.Repository, commit, n, token)
		if err == nil {
			return string(b), n, nil
		}
		if !errors.Is(err, gitsource.ErrNoFile) {
			return "", "", invalidArg("read %s from %s: %v", n, g.Repository, err)
		}
	}
	return "", "", invalidArg("%s has no %s at %s on %s", g.Repository, strings.Join(names, " or "), commit[:min(12, len(commit))], g.Branch)
}

// applyStack applies a stack's file and saves the stack. A file that cannot
// be read fails without changing anything, but is noted on a stack that
// exists.
func (cp *ControlPlane) applyStack(ctx context.Context, st state.Stack, content, commit, token string) (StackView, error) {
	return cp.applyStackWith(ctx, st, content, commit, token, nil)
}

// applyStackWith applies a stack's file, giving the services it makes the
// secrets named for them, by service, as a template's generated ones. Each
// change is made to what the file asks for.
func (cp *ControlPlane) applyStackWith(ctx context.Context, st state.Stack, content, commit, token string, secrets map[string]map[string]string, change ...func([]compose.Plan)) (StackView, error) {
	plans, warnings, err := cp.stackPlans(ctx, st, content, commit, token)
	if err != nil {
		return StackView{}, cp.stackFailed(ctx, st, err)
	}
	for _, c := range change {
		c(plans)
	}
	for i, p := range plans {
		if len(secrets[p.Name]) > 0 {
			plans[i].Secrets = maps.Clone(p.Secrets)
			if plans[i].Secrets == nil {
				plans[i].Secrets = map[string]string{}
			}
			maps.Copy(plans[i].Secrets, secrets[p.Name])
		}
	}
	existing, err := cp.store.ListServices(ctx, st.Project, st.Environment)
	if err != nil {
		return StackView{}, err
	}
	byName := map[string]state.Service{}
	for _, s := range existing {
		if environmentMatches(s.Environment, st.Environment) {
			byName[s.Name] = s
		}
	}
	var mine []compose.Plan
	var notMine []StackFailure
	for _, p := range plans {
		if s, ok := byName[p.Name]; ok && s.Stack != st.Name {
			notMine = append(notMine, StackFailure{p.Name, "a service with that name exists that this stack did not make"})
			warnings = append(warnings, fmt.Sprintf("%s: left out: a service named %s exists that this stack did not make; rename one of them", p.From, p.Name))
			continue
		}
		mine = append(mine, p)
	}
	st.Content, st.Commit, st.Error, st.Warnings = content, commit, "", warnings
	st.Services = nil
	for _, p := range mine {
		st.Services = append(st.Services, p.Name)
	}
	saved, err := cp.store.PutStack(ctx, st, cp.now())
	if err != nil {
		return StackView{}, storeErr(err)
	}

	// Databases first, then what runs images, then what is built; a
	// service that refers to one later in the order is tried again.
	slices.SortStableFunc(mine, func(a, b compose.Plan) int { return cmp.Compare(planRank(a), planRank(b)) })
	mine = waitedForFirst(mine)
	var failures []StackFailure
	retry := mine
	for {
		var again []compose.Plan
		failures = failures[:0]
		for _, p := range retry {
			if err := cp.applyPlan(ctx, saved, p, byName); err != nil {
				again = append(again, p)
				failures = append(failures, StackFailure{p.Name, err.Error()})
			}
		}
		if len(again) == 0 || len(again) == len(retry) {
			break // done, or trying again would change nothing
		}
		retry = again
	}
	late := make([]string, 0, len(failures))
	for i, f := range failures {
		late = append(late, fmt.Sprintf("%s: not deployed: %s", retry[i].From, f.Reason))
	}
	late = append(late, cp.missingSecrets(ctx, saved, mine)...)
	if len(late) > 0 {
		saved.Warnings = append(saved.Warnings, late...)
		if saved, err = cp.store.PutStack(ctx, saved, saved.AppliedAt); err != nil {
			return StackView{}, err
		}
	}
	cp.emit(EventStack, saved.Project, saved.Environment, saved.Name)
	cp.log.Info("stack applied", "stack", serviceLabelOf(saved), "commit", commit, "services", len(saved.Services),
		"warnings", len(saved.Warnings))
	v, err := cp.stackView(ctx, saved)
	v.Failed = append(notMine, failures...)
	return v, err
}

// stackPlans reads a stack's file into the services it makes.
func (cp *ControlPlane) stackPlans(ctx context.Context, st state.Stack, content, commit, token string) ([]compose.Plan, []string, error) {
	src := compose.Source{}
	if st.Git != nil {
		repo, dir := st.Git.Repository, st.Git.Dir()
		src = compose.Source{Repository: repo, Branch: st.Git.Branch, Dir: dir,
			ReadFile: func(name string) ([]byte, error) {
				ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
				defer cancel()
				return cp.readRepoFile(ctx, repo, commit, name, token)
			}}
	}
	if st.Kind == state.StackDokForge {
		f, err := manifest.Load([]byte(content))
		if err != nil {
			return nil, nil, invalidArg("%s: %v", manifest.FileName, err)
		}
		if f.Project != "" && f.Project != st.Project {
			return nil, nil, invalidArg("%s is for project %s, not %s", manifest.FileName, f.Project, st.Project)
		}
		plans, warnings := manifest.Translate(f, src, st.Uploads)
		if len(plans) == 0 {
			return nil, nil, invalidArg("%s has no service DokForge can run:\n%s", manifest.FileName, strings.Join(warnings, "\n"))
		}
		return plans, warnings, nil
	}
	vars := map[string]string{}
	if src.ReadFile != nil {
		// Compose reads ${VARIABLES} from the .env file beside the file.
		if b, err := src.ReadFile(path.Join(src.Dir, ".env")); err == nil {
			if vars, err = compose.ParseEnvFile(b); err != nil {
				return nil, nil, invalidArg("the .env file beside the Compose file: %v", err)
			}
		}
	}
	// The stack's own come first, and are the .env file of one without.
	maps.Copy(vars, st.Variables)
	src.Env = vars
	if st.Project != "" {
		there, err := cp.store.ListServices(ctx, st.Project, st.Environment)
		if err != nil && !errors.Is(err, state.ErrNotFound) {
			return nil, nil, storeErr(err)
		}
		src.Volume = func(service, at string) (string, bool) {
			for _, s := range there {
				if s.Name != service || s.Stack != st.Name || !environmentMatches(s.Environment, st.Environment) {
					continue
				}
				for _, v := range s.Spec.Volumes {
					if v.Path == at {
						return v.Name, true
					}
				}
				return "", true
			}
			return "", false
		}
	}
	f, err := compose.Load([]byte(content), vars)
	if err != nil {
		return nil, nil, invalidArg("the Compose file: %v", err)
	}
	plans, warnings := compose.Translate(f, src)
	if len(plans) == 0 {
		return nil, nil, invalidArg("the Compose file has no service DokForge can run:\n%s", strings.Join(warnings, "\n"))
	}
	return plans, warnings, nil
}

// missingSecrets warns about the secrets a file says its services need
// that are not set, the basic auth users it names without a password, and the
// paths it sends to services that are not there.
func (cp *ControlPlane) missingSecrets(ctx context.Context, st state.Stack, plans []compose.Plan) []string {
	var out []string
	for _, p := range plans {
		if len(p.NeedsSecrets) == 0 && !slices.ContainsFunc(p.Domains, func(d state.Domain) bool {
			return d.Rules != nil && len(d.Rules.BasicAuth)+len(d.Rules.Paths) > 0
		}) {
			continue
		}
		svc, err := cp.store.GetService(ctx, st.Project, st.Environment, p.Name)
		if err != nil {
			continue // not made; already warned about
		}
		for _, d := range svc.Domains {
			if d.Rules == nil {
				continue
			}
			for _, x := range d.Rules.Paths {
				if _, err := cp.store.GetService(ctx, st.Project, st.Environment, x.To(svc)); errors.Is(err, state.ErrNotFound) {
					out = append(out, fmt.Sprintf("%s: %s%s answers nobody: there is no service %s in this environment", p.Name, d.Host, x.Path, x.Service))
				}
			}
			for _, u := range d.Rules.BasicAuth {
				if u.Hash == "" {
					out = append(out, fmt.Sprintf("%s: %s cannot sign in to %s until a password is set, in the service's Domains tab", p.Name, u.Username, d.Host))
				}
			}
		}
		for _, k := range p.NeedsSecrets {
			if !slices.Contains(svc.SecretKeys, k) {
				out = append(out, fmt.Sprintf("%s: secret %s is not set: dok env set --secret %s %s=...", p.Name, k, p.Name, k))
			}
		}
	}
	return out
}

func hasKey(m map[string]string, k string) bool {
	_, ok := m[k]
	return ok
}

func planRank(p compose.Plan) int {
	switch {
	case p.Database != nil:
		return 0
	case p.Git == nil:
		return 1
	}
	return 2
}

// waitedForFirst moves the services others wait for before those, so that the
// deploy to wait for is there when theirs is.
func waitedForFirst(plans []compose.Plan) []compose.Plan {
	out := make([]compose.Plan, 0, len(plans))
	seen := map[string]bool{}
	var put func(p compose.Plan)
	put = func(p compose.Plan) {
		if seen[p.Name] {
			return
		}
		seen[p.Name] = true
		for _, name := range p.Spec.WaitFor {
			if i := slices.IndexFunc(plans, func(o compose.Plan) bool { return o.Name == name }); i >= 0 {
				put(plans[i])
			}
		}
		out = append(out, p)
	}
	for _, p := range plans {
		put(p)
	}
	return out
}

// applyPlan makes or changes one of a stack's services. What the file does
// not say stays as it was: the node it is pinned to, its domains, its
// health check, its pre-deploy command, its config files, whether it runs
// once, is a website without a container or its old version stops first and whom it waits for when the file has
// none, and its secrets.
func (cp *ControlPlane) applyPlan(ctx context.Context, st state.Stack, p compose.Plan, existing map[string]state.Service) error {
	opts := state.ServiceOptions{Git: p.Git, Database: p.Database, InitialSecrets: p.Secrets, StackID: st.ID, Domains: p.Domains,
		PinnedNode: p.Node, Upload: p.Upload, BuildVars: p.BuildVars}
	spec := p.Spec
	ex, ok := existing[p.Name]
	// A file that says nothing about watch paths keeps the service's; an
	// empty list removes them.
	if ok && opts.Git != nil && opts.Git.Watch == nil && ex.Git != nil {
		git := *opts.Git
		git.Watch = ex.Git.Watch
		opts.Git = &git
	}
	if ok {
		opts.PinnedNode = cmp.Or(p.Node, ex.PinnedNode)
		if opts.Domains == nil {
			opts.Domains = ex.Domains
		}
		if spec.Health == nil {
			spec.Health = ex.Spec.Health
		}
		if spec.PreDeploy == nil {
			spec.PreDeploy = ex.Spec.PreDeploy
		}
		if spec.Once == nil && !p.KeepRunning {
			spec.Once = ex.Spec.Once
		}
		if spec.Site == nil && !p.RunContainer {
			spec.Site = ex.Spec.Site
		}
		if spec.Trace == nil && !p.NoTrace {
			spec.Trace = ex.Spec.Trace
		}
		if !spec.StopFirst && !p.StartFirst {
			spec.StopFirst = ex.Spec.StopFirst
		}
		if spec.WaitFor == nil {
			spec.WaitFor = ex.Spec.WaitFor
		}
		if spec.Files == nil && spec.Name == ex.Name && len(ex.Spec.Files) > 0 {
			spec.Files = ex.Spec.Files
			spec.Env = maps.Clone(spec.Env)
			if spec.Env == nil {
				spec.Env = map[string]string{}
			}
			for _, f := range ex.Spec.Files {
				if v, ok := ex.Spec.Env[f.Variable]; ok && !hasKey(spec.Env, f.Variable) {
					spec.Env[f.Variable] = v
				}
			}
		}
		if ex.Autoscale != nil {
			if p.FixedReplicas {
				view, err := cp.SetAutoscale(ctx, st.Project, st.Environment, p.Name, nil)
				if err != nil {
					return err
				}
				ex = view.Service
			} else {
				p.Replicas = 0
			}
		}
		// Fewer replicas first: the new spec may only allow one.
		if p.Replicas > 0 && p.Replicas < ex.Replicas {
			if _, err := cp.ScaleService(ctx, st.Project, st.Environment, p.Name, p.Replicas); err != nil {
				return err
			}
		}
	}
	// A Compose file says where paths lead and nothing of a domain's other
	// rules, so its password and the rest stay.
	opts.Domains = slices.Clone(opts.Domains)
	for i, d := range opts.Domains {
		if paths, ok := p.Paths[d.Host]; ok {
			rules := &state.EdgeRules{}
			if j := slices.IndexFunc(ex.Domains, func(o state.Domain) bool { return o.Host == d.Host }); j >= 0 && ex.Domains[j].Rules != nil {
				rules = ex.Domains[j].Rules.Clone()
			}
			rules.Paths = paths
			opts.Domains[i].Rules = rules
		}
	}
	if p.SleepAfter != nil && *p.SleepAfter != 0 && len(opts.Domains) == 0 {
		return &invalidArgError{fmt.Errorf("%s cannot sleep: it has no domain, so nobody could wake it", p.Name)}
	}
	if _, err := cp.PutService(ctx, st.Project, st.Environment, spec, opts); err != nil {
		return err
	}
	if p.Replicas > 0 && (!ok || p.Replicas > ex.Replicas) {
		if _, err := cp.ScaleService(ctx, st.Project, st.Environment, p.Name, p.Replicas); err != nil {
			return err
		}
	}
	if p.Autoscale != nil && (ex.Autoscale == nil || *ex.Autoscale != *p.Autoscale) {
		if _, err := cp.SetAutoscale(ctx, st.Project, st.Environment, p.Name, p.Autoscale); err != nil {
			return err
		}
	}
	if p.SleepAfter != nil && *p.SleepAfter != ex.SleepAfter {
		if _, err := cp.SetSleep(ctx, st.Project, st.Environment, p.Name, *p.SleepAfter); err != nil {
			return err
		}
	}
	return nil
}

// stackFailed notes why a file could not be applied on a stack that exists,
// and returns err.
func (cp *ControlPlane) stackFailed(ctx context.Context, st state.Stack, err error) error {
	cur, gerr := cp.store.GetStack(ctx, st.Project, st.Environment, st.Name)
	if gerr != nil {
		return err
	}
	cur.Error = err.Error()
	if _, perr := cp.store.PutStack(ctx, cur, cp.now()); perr != nil {
		cp.log.Warn("note a stack's error", "stack", serviceLabelOf(cur), "err", perr)
	}
	cp.emit(EventStack, cur.Project, cur.Environment, cur.Name)
	return err
}

func (cp *ControlPlane) stackView(ctx context.Context, st state.Stack) (StackView, error) {
	services, err := cp.store.ListServices(ctx, st.Project, st.Environment)
	if err != nil {
		return StackView{}, err
	}
	v := StackView{Stack: st, Removed: []string{}}
	for _, s := range services {
		if s.Stack == st.Name && environmentMatches(s.Environment, st.Environment) && !slices.Contains(st.Services, s.Name) {
			v.Removed = append(v.Removed, s.Name)
		}
	}
	if u, err := cp.update(ctx, st, nil); err != nil {
		cp.log.Warn("look for a newer version of an app", "stack", serviceLabelOf(st), "err", err)
	} else {
		v.Update = u != nil
	}
	return v, nil
}

// GetStack returns one stack.
func (cp *ControlPlane) GetStack(ctx context.Context, project, env, name string) (StackView, error) {
	st, err := cp.store.GetStack(ctx, project, env, name)
	if err != nil {
		return StackView{}, err
	}
	return cp.stackView(ctx, st)
}

// ListStacks returns the stacks of an environment, or of every environment
// of a project if env is empty.
func (cp *ControlPlane) ListStacks(ctx context.Context, project, env string) ([]StackView, error) {
	stacks, err := cp.store.ListStacks(ctx, project, env)
	if err != nil {
		return nil, err
	}
	out := make([]StackView, 0, len(stacks))
	for _, st := range stacks {
		v, err := cp.stackView(ctx, st)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, nil
}

// DeleteStack forgets a stack. Its services keep running, made by no stack.
func (cp *ControlPlane) DeleteStack(ctx context.Context, project, env, name string) error {
	if err := cp.store.DeleteStack(ctx, project, env, name); err != nil {
		return err
	}
	cp.emit(EventStack, project, env, name)
	cp.log.Info("stack removed", "project", project, "environment", env, "stack", name)
	return nil
}

// skippedStacks says which stacks a skipped push did not apply.
func (cp *ControlPlane) skippedStacks(ctx context.Context, project, repository, branch, why string) []string {
	stacks, err := cp.store.StacksForPush(ctx, project, repository, branch)
	if err != nil {
		cp.log.Error("look up stacks for a push", "err", err)
		return nil
	}
	var out []string
	for _, st := range stacks {
		out = append(out, fmt.Sprintf("did not apply stack %s: %s", serviceLabelOf(st), why))
	}
	return out
}

// pushStacks applies, at the pushed commit, every stack whose file is in
// the pushed branch. It returns what it did, for the hook's answer.
func (cp *ControlPlane) pushStacks(ctx context.Context, project, repository, branch, commit string, head headFunc) []string {
	stacks, err := cp.store.StacksForPush(ctx, project, repository, branch)
	if err != nil {
		cp.log.Error("look up stacks for a push", "err", err)
		return nil
	}
	var done []string
	for _, st := range stacks {
		label := "stack " + serviceLabelOf(st)
		if at := head(""); at != "" && at == st.Commit {
			done = append(done, fmt.Sprintf("ignored for %s: %s is at %s by now", label, branch, shortSHA(at)))
			continue
		}
		token, err := cp.gitToken(ctx, "", state.GitSource{Repository: st.Git.Repository})
		if err == nil {
			var content string
			if content, _, err = cp.stackFile(ctx, st.Kind, *st.Git, commit, token); err == nil {
				_, err = cp.applyStack(fromPush(ctx), st, content, commit, token)
			} else {
				err = cp.stackFailed(ctx, st, err)
			}
		}
		if err != nil {
			cp.log.Warn("apply a stack from a push", "stack", serviceLabelOf(st), "err", err)
			done = append(done, label+" failed: "+err.Error())
			continue
		}
		cp.auditSystem(ctx, "stack.push_apply", st.Project, st.Environment, st.Name,
			map[string]any{"commit": commit, "branch": branch, "repository": repository})
		done = append(done, "applied "+label)
	}
	return done
}

func serviceLabelOf(st state.Stack) string {
	return (state.Service{Project: st.Project, Environment: st.Environment, Name: st.Name}).Label()
}

func environmentMatches(a, b string) bool {
	if a == "" {
		a = state.DefaultEnvironment
	}
	if b == "" {
		b = state.DefaultEnvironment
	}
	return a == b
}
