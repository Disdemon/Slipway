package controlplane

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"net"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Disdemon/DokForge/internal/cloudflare"
	"github.com/Disdemon/DokForge/internal/compose"
	"github.com/Disdemon/DokForge/internal/movein"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/workload"
)

// Moving in from another platform. See docs/adr/0104-moving-in.md.

const (
	// moveInKept is how long what was read stays, in memory only: it has the
	// old server's secrets.
	moveInKept = time.Hour
	// maxMoveIns is how many stay at once; the oldest goes first.
	maxMoveIns = 4
	// moveInTimeout bounds reading a server, and makeTimeout making one
	// environment.
	moveInTimeout = 5 * time.Minute
	makeTimeout   = 30 * time.Minute
	// repoChecks is how many repositories are looked at at once.
	repoChecks = 6
)

// besideAddress is where a platform's panel answers on its own server.
var besideAddress = map[string]string{"dokploy": "http://127.0.0.1:3000", "coolify": "http://127.0.0.1:8000"}

type moveIns struct {
	mu   sync.Mutex
	kept []*moveIn
}

type moveIn struct {
	id     string
	until  time.Time
	survey *movein.Survey
	// node is the one the old platform runs on, if DokForge shares it.
	node string
	// turn has one environment made at a time. made is what became of each
	// item, with turn held: whoever asked may not have seen it.
	turn chan struct{}
	made map[string]MoveInResult
}

func (m *moveIns) add(s *movein.Survey, node string, now time.Time) (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	id := hex.EncodeToString(b[:])
	m.mu.Lock()
	defer m.mu.Unlock()
	m.expire(now)
	if len(m.kept) >= maxMoveIns {
		m.kept = slices.Delete(m.kept, 0, len(m.kept)-maxMoveIns+1)
	}
	m.kept = append(m.kept, &moveIn{id: id, until: now.Add(moveInKept), survey: s, node: node,
		turn: make(chan struct{}, 1), made: map[string]MoveInResult{}})
	time.AfterFunc(moveInKept, func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		m.kept = slices.DeleteFunc(m.kept, func(k *moveIn) bool { return k.id == id })
	})
	return id, nil
}

func (m *moveIns) expire(now time.Time) {
	m.kept = slices.DeleteFunc(m.kept, func(k *moveIn) bool { return !k.until.After(now) })
}

func (m *moveIns) get(id string, now time.Time) *moveIn {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.expire(now)
	for _, k := range m.kept {
		if k.id == id {
			return k
		}
	}
	return nil
}

// MoveInRequest is where to read from. The key is used for that and not kept.
type MoveInRequest struct {
	// Platform is dokploy, coolify or railway, which needs no address.
	Platform string `json:"platform"`
	Address  string `json:"address,omitempty"`
	Key      string `json:"key"`
	// Node is the server DokForge shares with the platform, to read that one.
	// Its data is then copied on the server itself. Platform may be left out,
	// and on the server the dashboard runs on so may Address.
	Node string `json:"node,omitempty"`
}

// MoveInSurvey is what runs on another platform's server, and what DokForge
// would make of it.
type MoveInSurvey struct {
	// ID is what to make it by, for an hour.
	ID string `json:"id"`
	// Node is the server DokForge shares with the platform, if it does.
	Node string `json:"node,omitempty"`
	movein.Survey
}

// ReadMoveIn reads what runs on a server of another platform.
func (cp *ControlPlane) ReadMoveIn(ctx context.Context, req MoveInRequest) (MoveInSurvey, error) {
	ctx, cancel := context.WithTimeout(ctx, moveInTimeout)
	defer cancel()
	own := false // the platform's dashboard is on the server of DokForge's
	if req.Node != "" {
		n, err := cp.besideNode(ctx, req.Node)
		if err != nil {
			return MoveInSurvey{}, err
		}
		if req.Platform != "" && req.Platform != n.Beside.Platform {
			return MoveInSurvey{}, invalidArg("%s runs on this server, not %s", n.Beside.Title, platformTitle(req.Platform))
		}
		req.Platform = n.Beside.Platform
		if req.Address == "" && n.System != nil && n.System.ControlPlane {
			req.Address, own = besideAddress[req.Platform], true
		}
	}
	s, err := movein.Read(ctx, req.Platform, req.Address, req.Key, nil)
	if err != nil {
		var e *movein.Error
		if errors.As(err, &e) {
			return MoveInSurvey{}, &invalidArgError{err}
		}
		return MoveInSurvey{}, err
	}
	at := ""
	if req.Node != "" {
		if all, err := cp.nodeAddresses(ctx); err == nil {
			at = cmp.Or(all[req.Node].IPv4, all[req.Node].IPv6)
		}
	}
	s.Seen(at, own)
	cp.lookOver(ctx, s)
	id, err := cp.moveIns.add(s, req.Node, cp.now())
	if err != nil {
		return MoveInSurvey{}, err
	}
	items := 0
	for _, p := range s.Projects {
		for _, e := range p.Environments {
			items += len(e.Items)
		}
	}
	cp.log.Info("another platform read", "platform", s.Platform, "version", s.Version, "projects", len(s.Projects), "items", items)
	return MoveInSurvey{ID: id, Node: req.Node, Survey: *s}, nil
}

// lookOver finds out ahead what would go wrong: repositories that cannot be
// read yet, what a Compose file has that DokForge leaves out, and services of
// the same name.
func (cp *ControlPlane) lookOver(ctx context.Context, s *movein.Survey) {
	var wg sync.WaitGroup
	slots := make(chan struct{}, repoChecks)
	look := func(do func()) {
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			do()
		})
	}
	made := map[*movein.Item][]string{}
	var mu sync.Mutex
	for _, p := range s.Projects {
		for _, e := range p.Environments {
			for _, it := range e.Items {
				switch {
				case it.Problem != "":
				case it.Compose != nil:
					look(func() {
						names := cp.lookAtStack(ctx, it)
						mu.Lock()
						made[it] = names
						mu.Unlock()
					})
				case it.Git() != nil:
					look(func() {
						if err := cp.readable(ctx, *it.Git()); err != nil {
							it.Notes = append([]string{err.Error()}, it.Notes...)
						}
					})
				}
			}
		}
	}
	wg.Wait()
	projects := map[string]bool{}
	for _, p := range s.Projects {
		projects[p.Here] = true
	}
	for _, p := range s.Projects {
		for _, e := range p.Environments {
			taken := map[string]bool{}
			for _, it := range e.Items {
				names := made[it]
				if it.Compose == nil {
					names = []string{it.Service}
				}
				i := slices.IndexFunc(names, func(n string) bool { return taken[n] })
				if it.Compose == nil || i < 0 {
					for _, n := range names {
						taken[n] = true
					}
					continue
				}
				// Its services find each other by name, so they keep theirs.
				base := strings.TrimRight((p.Here + "-" + it.Service)[:min(30, len(p.Here)+1+len(it.Service))], "-")
				it.Apart = base
				for n := 2; projects[it.Apart]; n++ {
					it.Apart = fmt.Sprintf("%s-%d", strings.TrimRight(base[:min(len(base), 26)], "-"), n)
				}
				projects[it.Apart] = true
				it.Notes = append(it.Notes, fmt.Sprintf("It goes to a project of its own, %s: another app here has a service %s too.", it.Apart, names[i]))
			}
		}
	}
}

// readable reports in words why a repository cannot be read, if it cannot.
func (cp *ControlPlane) readable(ctx context.Context, git state.GitSource) error {
	ctx, cancel := context.WithTimeout(ctx, lookTimeout)
	defer cancel()
	src, err := git.Normalized()
	if err != nil {
		return fmt.Errorf("DokForge cannot build this: %w.", err) //nolint:staticcheck // shown as a sentence
	}
	token, err := cp.gitToken(ctx, "", src)
	if err == nil {
		_, err = cp.resolve(ctx, src, token)
	}
	if err != nil {
		return fmt.Errorf("DokForge cannot read this repository yet. Connect it under Settings, Git first. (%w)", err) //nolint:staticcheck // shown as a sentence
	}
	return nil
}

// plansOf reads a Compose file that moves in, and what DokForge makes of it.
func (cp *ControlPlane) plansOf(ctx context.Context, name string, c movein.Compose) ([]compose.Plan, []string, error) {
	st := state.Stack{Name: name, Kind: state.StackCompose, Variables: c.Variables}
	content, commit, token := c.Content, "", ""
	if c.Git != nil {
		ctx, cancel := context.WithTimeout(ctx, lookTimeout)
		defer cancel()
		g, err := c.Git.Normalized()
		if err != nil {
			return nil, nil, fmt.Errorf("its file cannot be read: %w", err)
		}
		src := state.GitSource{Repository: g.Repository, Branch: g.Branch}
		if token, err = cp.gitToken(ctx, "", src); err == nil {
			if commit, err = cp.resolve(ctx, src, token); err == nil {
				content, _, err = cp.stackFile(ctx, state.StackCompose, g, commit, token)
			}
		}
		if err != nil {
			return nil, nil, fmt.Errorf("its file cannot be read: %w", err)
		}
		st.Git = &g
	}
	return cp.stackPlans(ctx, st, content, commit, token)
}

// lookAtStack notes what DokForge makes of a Compose file, and returns the
// names of its services.
func (cp *ControlPlane) lookAtStack(ctx context.Context, it *movein.Item) []string {
	c := it.Stack(nil)
	if c.Git != nil {
		if err := cp.readable(ctx, state.GitSource{Repository: c.Git.Repository, Branch: c.Git.Branch}); err != nil {
			it.Notes = append([]string{err.Error()}, it.Notes...)
			return nil
		}
	}
	plans, warnings, err := cp.plansOf(ctx, it.Service, c)
	if err != nil {
		it.Problem = strings.ToUpper(err.Error()[:1]) + err.Error()[1:] + "."
		return nil
	}
	var names []string
	for _, p := range plans {
		names = append(names, p.Name)
		for _, v := range p.Spec.Volumes {
			if p.Database == nil && !slices.Contains(it.Data, v.Path) {
				it.Data = append(it.Data, v.Path)
			}
		}
		if p.Database != nil {
			it.Databases = append(it.Databases, movein.StackDatabase{Service: p.Name, Engine: p.Database.Engine})
		}
	}
	it.Notes = append(it.Notes, warnings...)
	return names
}

// MoveInMake is what to make of what was read, one environment at a time.
type MoveInMake struct {
	// Project and Environment are the old ones, by ID.
	Project     string `json:"project"`
	Environment string `json:"environment"`
	// Into is the project here; empty is the name the survey gave.
	Into string `json:"into,omitempty"`
	// Items are the ones to make, by ID; empty is all.
	Items []string `json:"items,omitempty"`
	// FreeAddresses also gives what has a domain one that works at once, to
	// try it before the domain points here.
	FreeAddresses bool `json:"free_addresses,omitempty"`
}

// What became of an item.
const (
	MoveInMade   = "made"
	MoveInExists = "exists"
	MoveInFailed = "failed"
)

// MoveInResult is what became of one.
type MoveInResult struct {
	ID          string `json:"id"`
	Status      string `json:"status"`
	Project     string `json:"project"`
	Environment string `json:"environment"`
	// Service is the one to open.
	Service string `json:"service,omitempty"`
	// Try is an address it answers at now.
	Try string `json:"try,omitempty"`
	// Databases are those of a Compose file, to copy the data into, and
	// Domains the domains it got, with the service that has each.
	Databases []movein.StackDatabase `json:"databases,omitempty"`
	Domains   map[string]string      `json:"domains,omitempty"`
	// Files are the services of a Compose file whose files can be copied from
	// the other platform on the server.
	Files []string `json:"files,omitempty"`
	// Message says why it failed, and Notes what was left out.
	Message string   `json:"message,omitempty"`
	Notes   []string `json:"notes,omitempty"`
}

// moving is an item on its way in.
type moving struct {
	it      *movein.Item
	res     *MoveInResult
	project string
	env     string
	// services are those it made, by the name its addresses know them by.
	services map[string]string
	// guarded are the hosts of each of them that not everyone may open there,
	// with what keeps them out. It does not come along, so they do not either.
	guarded map[string]map[string]string
	// node is the server the old one is on, if DokForge shares it, and
	// platform what runs there.
	node, platform string
}

// MakeMoveIn makes what was read of one environment. What exists already
// stays as it is, so that it can be asked again after a failure. It goes on when
// whoever asked closes the page: half made, an app would have no domains, and
// nothing would say where its data is.
func (cp *ControlPlane) MakeMoveIn(ctx context.Context, id string, req MoveInMake) ([]MoveInResult, error) {
	kept := cp.moveIns.get(id, cp.now())
	if kept == nil {
		return nil, invalidArg("what was read is gone after an hour, or when DokForge restarts: read the old server again")
	}
	s := kept.survey
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	select {
	case kept.turn <- struct{}{}:
		defer func() { <-kept.turn }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), makeTimeout)
	defer cancel()
	var env *movein.Environment
	into := req.Into
	for _, p := range s.Projects {
		for _, e := range p.Environments {
			if p.ID == req.Project && e.ID == req.Environment {
				env, into = e, cmp.Or(into, p.Here)
			}
		}
	}
	if env == nil {
		return nil, invalidArg("there is no environment %q in what was read", req.Environment)
	}
	if !state.ValidProjectName(into) {
		return nil, invalidArg("project name %q must be lowercase letters, digits and dashes, at most 30 characters", into)
	}
	var items []*moving
	for _, it := range env.Items {
		if len(req.Items) > 0 && !slices.Contains(req.Items, it.ID) {
			continue
		}
		m := &moving{it: it, project: into, env: env.Here, node: kept.node, platform: s.Platform, services: map[string]string{}}
		if it.Apart != "" {
			m.project = it.Apart
		}
		if it.Elsewhere != "" {
			m.node = "" // its data and its ports are on another server
		}
		m.res = &MoveInResult{ID: it.ID, Project: m.project, Environment: m.env}
		if it.Problem != "" {
			m.res.Status, m.res.Message = MoveInFailed, it.Problem
		}
		items = append(items, m)
	}
	have := map[string]map[string]state.Service{}
	for _, m := range items {
		if m.res.Status != "" || have[m.project] != nil {
			continue
		}
		if err := cp.moveInPlace(ctx, m.project, m.env, env.Shared); err != nil {
			return nil, err
		}
		services, err := cp.environmentServices(ctx, m.project, m.env)
		if err != nil {
			return nil, storeErr(err)
		}
		have[m.project] = map[string]state.Service{}
		for _, svc := range services {
			have[m.project][svc.Name] = svc
		}
	}

	// What the others can refer to: what is made now, and what was before.
	places := map[string]map[string]movein.Place{}
	for _, it := range env.Items {
		if it.Kind == movein.KindCompose || it.Apart != "" {
			continue
		}
		chosen := slices.ContainsFunc(items, func(m *moving) bool { return m.it == it && m.res.Status == "" })
		if _, there := have[into][it.Service]; !there && !chosen {
			continue
		}
		if places[into] == nil {
			places[into] = map[string]movein.Place{}
		}
		for _, h := range it.Hosts {
			places[into][h] = it.Place()
		}
	}

	// One that refers to another made later is tried again. When two refer to
	// each other, they get each other's name written out.
	left := slices.DeleteFunc(slices.Clone(items), func(m *moving) bool { return m.res.Status != "" })
	var each []*moving
	for len(left) > 0 {
		var again []*moving
		for _, m := range left {
			if err := cp.moveInOne(ctx, m, places[m.project], have[m.project], each); err != nil {
				m.res.Message = err.Error()
				again = append(again, m)
			}
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
		}
		if len(again) == len(left) {
			if each == nil {
				each = left
				continue
			}
			for _, m := range again {
				m.res.Status = MoveInFailed
			}
			break
		}
		left = again
	}
	cp.moveInAddresses(ctx, items, req.FreeAddresses)
	out := make([]MoveInResult, 0, len(items))
	failed := 0
	for _, m := range items {
		if m.res.Status != MoveInFailed {
			m.res.Message = ""
		} else {
			failed++
		}
		if was, ok := kept.made[m.it.ID]; ok && m.res.Status == MoveInExists && was.Project == m.project {
			was.Status = MoveInExists
			*m.res = was
		}
		if m.res.Status == MoveInMade {
			kept.made[m.it.ID] = *m.res
		}
		out = append(out, *m.res)
	}
	cp.log.Info("moved in", "platform", s.Platform, "project", into, "environment", env.Here, "items", len(items), "failed", failed)
	return out, nil
}

// moveInPlace makes the project and environment, with the shared variables
// it does not have yet.
func (cp *ControlPlane) moveInPlace(ctx context.Context, project, env string, shared map[string]string) error {
	if _, err := cp.store.ListServices(ctx, project, ""); errors.Is(err, state.ErrNotFound) {
		if _, err := cp.CreateProject(ctx, project); err != nil {
			return err
		}
	} else if err != nil {
		return storeErr(err)
	}
	cur, err := cp.Shared(ctx, project, env)
	if errors.Is(err, state.ErrNotFound) || errors.Is(err, ErrNotFound) {
		if _, err := cp.CreateEnvironment(ctx, project, env, ""); err != nil {
			return err
		}
		cur, err = cp.Shared(ctx, project, env)
	}
	if err != nil {
		return err
	}
	change := state.EnvChange{Env: maps.Clone(cur.Env), Secrets: map[string]*string{}}
	if change.Env == nil {
		change.Env = map[string]string{}
	}
	added := false
	for k, v := range shared {
		if _, ok := cur.Env[k]; ok || slices.Contains(cur.SecretKeys, k) {
			continue
		}
		added = true
		if movein.Secret(k, v) {
			change.Secrets[k] = &v
		} else {
			change.Env[k] = v
		}
	}
	if !added {
		return nil
	}
	_, err = cp.SetShared(ctx, project, env, change)
	return err
}

// moveInOne makes an item without its addresses. The private host names of
// those in each are written out, as they are not there yet.
func (cp *ControlPlane) moveInOne(ctx context.Context, m *moving, places map[string]movein.Place, have map[string]state.Service, each []*moving) error {
	it := m.it
	if it.Compose != nil {
		return cp.moveInStack(ctx, m, places)
	}
	m.services[""], m.res.Service = it.Service, it.Service
	if _, ok := have[it.Service]; ok {
		m.res.Status = MoveInExists
		return nil
	}
	svc := it.Recreate(places)
	for _, o := range each {
		if o.project != m.project || o.it.Compose != nil {
			continue
		}
		ref := "${{" + o.it.Service + "." + state.VarPrivateHost + "}}"
		host := state.Service{Project: o.project, Environment: o.env, Name: o.it.Service}.PrivateHost()
		for _, vars := range []map[string]string{svc.Spec.Env, svc.Options.InitialSecrets} {
			for k, v := range vars {
				vars[k] = strings.ReplaceAll(v, ref, host)
			}
		}
	}
	if m.node != "" {
		// Its data is on that server.
		if svc.Options.Database != nil || len(svc.Spec.Volumes) > 0 {
			svc.Options.PinnedNode = m.node
		}
		if len(svc.Spec.Ports) > 0 {
			m.note("its open port %s was left out: the old one has it. Add it once that one is stopped", hostPorts(svc.Spec.Ports))
			svc.Spec.Ports = nil
		}
	}
	_, err := cp.PutService(ctx, m.project, m.env, svc.Spec, svc.Options)
	if err != nil && len(svc.Spec.Ports) > 0 {
		// Another app here may have the port already.
		open := svc.Spec.Ports
		svc.Spec.Ports = nil
		if _, again := cp.PutService(ctx, m.project, m.env, svc.Spec, svc.Options); again == nil {
			m.note("its open port %s was left out: %v", hostPorts(open), err)
			err = nil
		}
	}
	if err != nil {
		return err
	}
	m.res.Status = MoveInMade
	cp.besideOrigin(ctx, m, it.Service, "")
	if svc.Replicas > 1 {
		if _, err := cp.ScaleService(ctx, m.project, m.env, it.Service, svc.Replicas); err != nil {
			m.note("it runs one replica, not %d: %v", svc.Replicas, err)
		}
	}
	cp.moveInJobs(ctx, m)
	return nil
}

func hostPorts(ports []workload.Port) string {
	out := make([]string, len(ports))
	for i, p := range ports {
		out[i] = fmt.Sprint(p.HostPort)
	}
	return strings.Join(out, ", ")
}

func (m *moving) note(format string, args ...any) {
	m.res.Notes = append(m.res.Notes, fmt.Sprintf(format, args...))
}

func (m *moving) guard(service, host, why string) {
	if m.guarded == nil {
		m.guarded = map[string]map[string]string{}
	}
	if m.guarded[service] == nil {
		m.guarded[service] = map[string]string{}
	}
	m.guarded[service][host] = why
}

func (cp *ControlPlane) moveInStack(ctx context.Context, m *moving, places map[string]movein.Place) error {
	it := m.it
	if old, err := cp.store.GetStack(ctx, m.project, m.env, it.Service); err == nil {
		m.res.Status = MoveInExists
		if len(old.Services) > 0 {
			m.res.Service = old.Services[0]
		}
		m.res.Databases = cp.databasesOf(ctx, m, old.Services)
		return nil
	} else if !errors.Is(err, state.ErrNotFound) {
		return storeErr(err)
	}
	c := it.Stack(places)
	plans, _, err := cp.plansOf(ctx, it.Service, c)
	if err != nil {
		return err
	}
	for _, p := range plans {
		for host, why := range p.Guarded {
			m.guard(p.Name, host, why)
		}
	}
	view, err := cp.PutStack(ctx, m.project, m.env, it.Service, StackRequest{Kind: state.StackCompose, Git: c.Git, Content: c.Content, Variables: c.Variables, closed: m.node != ""})
	if err != nil {
		return err
	}
	m.res.Status = MoveInMade
	for _, name := range view.Services {
		m.services[name] = name
		cp.besideOrigin(ctx, m, name, name+it.PartSuffix)
	}
	if len(view.Services) > 0 {
		m.res.Service = view.Services[0]
	}
	if m.node != "" {
		m.res.Files = cp.fileKeepers(ctx, m, view.Services)
		m.note("ports its file opens on the server were left out, as the old one may have them. Apply the file again once that one is stopped")
	}
	m.res.Databases = cp.databasesOf(ctx, m, view.Services)
	for _, w := range view.Warnings {
		if !slices.Contains(it.Notes, w) {
			m.res.Notes = append(m.res.Notes, w)
		}
	}
	cp.moveInJobs(ctx, m)
	return nil
}

// fileKeepers are those of a stack's services that keep files.
func (cp *ControlPlane) fileKeepers(ctx context.Context, m *moving, services []string) []string {
	var out []string
	for _, name := range services {
		if svc, err := cp.store.GetService(ctx, m.project, m.env, name); err == nil && svc.Database == nil && len(svc.Spec.Volumes) > 0 {
			out = append(out, name)
		}
	}
	return out
}

// databasesOf are those of a stack's services that DokForge runs as databases.
func (cp *ControlPlane) databasesOf(ctx context.Context, m *moving, services []string) []movein.StackDatabase {
	var out []movein.StackDatabase
	for _, name := range services {
		if svc, err := cp.store.GetService(ctx, m.project, m.env, name); err == nil && svc.Database != nil {
			out = append(out, movein.StackDatabase{Service: name, Engine: svc.Database.Engine})
		}
	}
	return out
}

// serviceOf is the service made of one a Compose file names, or of an app.
func (m *moving) serviceOf(name string) string {
	if s := m.services[compose.ServiceName(name)]; s != "" {
		return s
	}
	if len(m.services) == 1 {
		for _, s := range m.services {
			return s
		}
	}
	return ""
}

// moveInJobs adds the scheduled commands, turned off: they still run on the
// old server.
func (cp *ControlPlane) moveInJobs(ctx context.Context, m *moving) {
	off := false
	for _, j := range m.it.Jobs {
		name := m.serviceOf(j.Service)
		if name == "" {
			m.note("the schedule %s was left out: there is no service %s", j.Name, j.Service)
			continue
		}
		if _, err := cp.CreateCronJob(ctx, m.project, m.env, name, CronJobRequest{Name: j.Name, Schedule: j.Schedule, Timezone: j.Timezone,
			Command: j.Command, TimeoutSeconds: j.TimeoutSeconds, Enabled: &off}); err != nil {
			m.note("the schedule %s was left out: %v", j.Name, err)
		}
	}
}

// moveInAddresses gives what was made its domains. A path of a domain another
// item answers at becomes a rule of that domain.
func (cp *ControlPlane) moveInAddresses(ctx context.Context, items []*moving, free bool) {
	type owner struct {
		m       *moving
		service string
	}
	owners := map[string]owner{}
	rules := map[string]*state.EdgeRules{}
	add := func(m *moving, service string, a movein.Address) bool {
		if cp.switchesAtOnce(ctx, a.Host) {
			m.note("%s was left out: at Cloudflare it has no record of its own, so DokForge would make one and visitors would be here at once. Add it to %s when you switch", a.Host, service)
			return false
		}
		if _, err := cp.SetServiceDomain(ctx, m.project, m.env, service, state.Domain{Host: a.Host, Port: a.Port}); err != nil {
			m.note("%s was left out: %v", a.Host, err)
			return false
		}
		if len(a.Users) == 0 {
			return true
		}
		// Never open what had a password.
		if _, err := cp.SetDomainRules(ctx, m.project, a.Host, state.EdgeRules{BasicAuth: a.Users}); err != nil {
			_, _ = cp.RemoveServiceDomain(ctx, m.project, m.env, service, a.Host)
			m.note("%s was left out, as its password could not be set: %v", a.Host, err)
			return false
		}
		return true
	}
	for _, m := range items {
		if m.res.Status != MoveInMade {
			continue
		}
		for _, a := range m.it.Addresses {
			if service := m.serviceOf(a.Service); a.Guard != "" && service != "" {
				m.guard(service, a.Host, a.Guard)
			}
		}
	}
	try := func(m *moving, service string, a movein.Address) {
		if len(m.guarded[service]) > 0 {
			return // anyone could open this one
		}
		if f, err := cp.FreeDomain(ctx, m.project, m.env, service); err == nil && f.Host == "" && f.Message != "" {
			m.note("%s", f.Message)
		} else if err == nil && add(m, service, movein.Address{Host: f.Host, Port: a.Port, Users: a.Users}) {
			m.res.Try = "https://" + f.Host
		}
	}
	for _, m := range items {
		if service := m.serviceOf(""); free && m.res.Status == MoveInMade && m.it.Public && service != "" {
			try(m, service, movein.Address{Port: cmp.Or(m.it.PublicPort, cp.portOf(ctx, m, service))})
		}
	}
	// Whole domains first, then the paths of them.
	for _, paths := range []bool{false, true} {
		for _, m := range items {
			if m.res.Status != MoveInMade {
				continue
			}
			for _, a := range m.it.Addresses {
				if (a.Path != "") != paths {
					continue
				}
				service := m.serviceOf(a.Service)
				if service == "" {
					m.note("%s was left out: there is no service %s", a.Host, a.Service)
					continue
				}
				// Nor its paths without a guard: they would come with the rest.
				if why := m.guarded[service][a.Host]; why != "" {
					m.note("%s was left out, as anyone could open it here: it is behind %s there, which does not come along. Protect %s another way, then add the domain", a.Host, why, service)
					continue
				}
				a.Port = cmp.Or(a.Port, cp.portOf(ctx, m, service))
				own, taken := owners[a.Host]
				if !taken {
					added := add(m, service, a)
					if added {
						if m.res.Domains == nil {
							m.res.Domains = map[string]string{}
						}
						m.res.Domains[a.Host] = service
					}
					if free && m.res.Try == "" {
						try(m, service, a)
					}
					if !added {
						continue
					}
					own = owner{m, service}
					owners[a.Host] = own
				}
				if a.Path == "" {
					continue
				}
				if own.m.project != m.project {
					m.note("%s%s was left out: the domain belongs to another project", a.Host, a.Path)
					continue
				}
				if len(a.Users) > 0 && own.m != m {
					m.note("%s%s was left out, as it has a password there, and here a password is for a whole domain. Give %s a domain of its own", a.Host, a.Path, service)
					continue
				}
				if rules[a.Host] == nil {
					cur, err := cp.DomainRules(ctx, m.project, a.Host)
					if err != nil {
						m.note("%s%s was left out: %v", a.Host, a.Path, err)
						continue
					}
					rules[a.Host] = &cur
				}
				next := rules[a.Host].Clone()
				route := state.PathRoute{Path: a.Path, Port: a.Port, Strip: a.Strip}
				if service != own.service {
					route.Service = service
				}
				next.Paths = append(next.Paths, route)
				if _, err := cp.SetDomainRules(ctx, m.project, a.Host, *next); err != nil {
					m.note("%s%s was left out: %v", a.Host, a.Path, err)
					continue
				}
				rules[a.Host] = next
			}
		}
	}
}

// switchesAtOnce reports whether giving a service this domain would move its
// visitors here: DokForge keeps the records of the domains at Cloudflare, and
// this one works there through a wildcard, which a record of its own beats. A
// record somebody else made is left alone. When in doubt, it does.
func (cp *ControlPlane) switchesAtOnce(ctx context.Context, host string) bool {
	c, err := cp.dnsClient(ctx)
	if err != nil || c == nil {
		return err != nil
	}
	zones, err := cp.zones(ctx, c)
	if err != nil {
		return true
	}
	zone, ok := cloudflare.ZoneFor(zones, host)
	if !ok {
		return false
	}
	own, err := c.Records(ctx, zone.ID, host)
	if err != nil {
		return true
	}
	if slices.ContainsFunc(own, func(r cloudflare.Record) bool { return r.Type == "A" || r.Type == "AAAA" || r.Type == "CNAME" }) {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, lookupTimeout)
	defer cancel()
	ips, err := cp.lookupHost(ctx, host)
	var missing *net.DNSError
	if errors.As(err, &missing) && missing.IsNotFound {
		return false
	}
	return err != nil || len(ips) > 0
}

// portOf is where a service whose address names no port most likely answers.
func (cp *ControlPlane) portOf(ctx context.Context, m *moving, service string) int {
	svc, err := cp.store.GetService(ctx, m.project, m.env, service)
	if err == nil {
		if len(svc.Domains) > 0 {
			return svc.Domains[0].Port
		}
		if len(svc.Spec.Ports) > 0 {
			return svc.Spec.Ports[0].ContainerPort
		}
		if svc.Spec.Image != "" {
			if look, err := cp.LookAtImage(ctx, svc.Spec.Image); err == nil && look.Port > 0 {
				return look.Port
			}
		}
	}
	return state.DefaultDomainPort
}
