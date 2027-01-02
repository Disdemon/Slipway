package controlplane

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/backup"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/workload"
)

// Moving an app over from the other platform on its server with one press: the
// old one stops, its data is copied once more, and its domains come here. If
// anything goes wrong, the old one runs again. See
// docs/adr/0137-moving-an-app-over.md.

// The steps of a move.
const (
	oldStepCheck  = "check"
	oldStepTry    = "try" // the first copy, while the old one runs
	oldStepStop   = "stop"
	oldStepCopy   = "copy"
	oldStepStart  = "start"
	oldStepSwitch = "switch"
	oldStepEnd    = "end"  // it came over, and only the old one has to hear it
	oldStepBack   = "back" // after it was done
)

const (
	// oldLease is how long an old app stays stopped when its server hears
	// nothing more, and oldHold how often it does.
	oldLease = 10 * time.Minute
	oldHold  = time.Minute
	// oldLook is how long a server may take to look at domains.
	oldLook = 2 * time.Minute
	// oldTries is how often starting an old app is tried while its server
	// says that it does not work.
	oldTries = 3
)

// How long a move waits; tests shorten it.
var (
	// oldPoll is how often it is looked whether the next step can begin.
	oldPoll = 2 * time.Second
	// oldStop is how long a server may take to stop or start an app.
	oldStop = 3 * time.Minute
	// oldReady is how long the apps here may take to start with the new data,
	// and oldSettle how long to run well once they did.
	oldReady  = 15 * time.Minute
	oldSettle = 3 * time.Minute
	// oldArrive is how long the domains may take to lead here, and oldSilent
	// how long the old platform may go on to answer them for a stopped app.
	oldArrive = 90 * time.Second
	oldSilent = 30 * time.Second
)

// OldGroup is apps and databases that share something, so that they move over
// together.
type OldGroup struct {
	Project     string            `json:"project"`
	Environment string            `json:"environment"`
	Services    []OldGroupService `json:"services"`
	// Hosts are the domains that come along, and Jobs the cron jobs that are
	// off here, each as service/name.
	Hosts []string `json:"hosts"`
	Jobs  []string `json:"jobs"`
	// Here is that it moved already.
	Here bool `json:"here,omitempty"`
	// Why says why it cannot move now, and Warnings what to know before.
	Why      string   `json:"why,omitempty"`
	Warnings []string `json:"warnings,omitempty"`
	// Move is its last one.
	Move *state.OldMove `json:"move,omitempty"`
}

// OldGroupService is a service of an OldGroup.
type OldGroupService struct {
	Name     string `json:"name"`
	Database bool   `json:"database,omitempty"`
	// Data is that it has some to copy, and CopiedAt when that last was.
	Data     bool       `json:"data,omitempty"`
	CopiedAt *time.Time `json:"copied_at,omitempty"`
}

// oldGroup is an OldGroup with what it is made of.
type oldGroup struct {
	OldGroup
	services []state.Service
	origins  map[string]state.Origin // by the service's ID
	// split are hosts of which another old app answers some paths.
	split []string
}

// data are the services whose data is copied, of them only the new ones if new
// is set: those that never were.
func (g oldGroup) data(new bool) []state.Service {
	return slices.DeleteFunc(slices.Clone(g.services), func(s state.Service) bool {
		return !copies(s) || new && g.origins[s.ID].CopiedAt != nil
	})
}

// apps are the services that are no databases.
func (g oldGroup) apps() []state.Service {
	return slices.DeleteFunc(slices.Clone(g.services), func(s state.Service) bool { return s.Database != nil })
}

// copies reports whether a service has data that CopyOld copies.
func copies(s state.Service) bool {
	return s.Database != nil && !s.Database.KeepsFiles() || s.Database == nil && len(s.Spec.Volumes) > 0
}

// oldMoves are the moves this dokd sees to, by the server: one at a time.
type oldMoves struct {
	mu sync.Mutex
	on map[string]*oldMoving
}

type oldMoving struct {
	move state.OldMove // as it began, without its ID if it is new
	ctx  context.Context
	stop context.CancelCauseFunc
	// over is that the app came over, and nothing undoes that any more.
	over bool
}

func (m *oldMoving) busy() error {
	return &conflictMessage{fmt.Sprintf("%s is moving over on this server right now. Wait until that is done, or stop it", m.move.Services[0])}
}

// of reports whether it is about a service.
func (m *oldMoving) of(project, env, service string) bool {
	return m.move.Project == project && environmentMatches(m.move.Environment, env) && slices.Contains(m.move.Services, service)
}

// get is the move on a server, or nil.
func (o *oldMoves) get(node string) *oldMoving {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.on[node]
}

// begin takes the server for a move, before that is in the database: whoever
// looks for moves that nobody sees to must not find it.
func (o *oldMoves) begin(ctx context.Context, m state.OldMove) (context.Context, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if on := o.on[m.NodeID]; on != nil {
		return nil, on.busy()
	}
	if o.on == nil {
		o.on = map[string]*oldMoving{}
	}
	ctx, stop := context.WithCancelCause(context.WithoutCancel(ctx))
	o.on[m.NodeID] = &oldMoving{move: m, ctx: ctx, stop: stop}
	return ctx, nil
}

// settle has the move on a server not be undone any more, unless somebody
// stopped it: that is the error then.
func (o *oldMoves) settle(node string) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	on := o.on[node]
	if on == nil {
		return nil
	}
	if err := context.Cause(on.ctx); err != nil {
		return err
	}
	on.over = true
	return nil
}

// stopped stops the move on a server, unless it is too late for that.
func (o *oldMoves) stopped(node string) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	on := o.on[node]
	if on == nil || on.over {
		return false
	}
	on.stop(errStopped)
	return true
}

// over reports whether the move on a server cannot be undone any more.
func (o *oldMoves) over(node string) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.on[node] != nil && o.on[node].over
}

func (o *oldMoves) end(node string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if on := o.on[node]; on != nil {
		on.stop(nil)
	}
	delete(o.on, node)
}

// any is a move on any server, or nil.
func (o *oldMoves) any() *oldMoving {
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, m := range o.on {
		return m
	}
	return nil
}

// busy is an error while an app moves over on a server.
func (o *oldMoves) busy(node string) error {
	if m := o.get(node); m != nil {
		return m.busy()
	}
	return nil
}

// privateName finds a service's name where a text has an address. Too much
// found only has more move over together; too little would leave a database
// behind. So it is one
//   - with a port behind it: u:p@tcp(db:3306)/shop
//   - at the beginning, or after a comma, @ or //: a,db or http://db/
//   - after a word for it: Host=db;Database=x, "host": "db" or --host db
func privateName(name string) *regexp.Regexp {
	host := regexp.QuoteMeta(name) + `(?:\.[a-z0-9-]+)*`
	return regexp.MustCompile(`(?:^|[^\w.-])` + host + `:\d` +
		`|(?:^|,\s*)` + host + `(?:[/?,]|$)` +
		`|(?:@|//)` + host + `(?:[^\w.-]|$)` +
		`|(?:(?i:host|hostaddr|hostname|servers?|source|address|addr|endpoints?|url|uri|brokers?|nodes?)|(?:^|\s)-h)["']?(?:\s*[:=]\s*|\s+)["']?(?:tcp:)?` + host + `(?:[^\w.-]|$)`)
}

// A variable may be nothing but the name of a service, which others are called
// too: DB_HOST=db, KAFKA_BROKERS=kafka or REDIS=redis, but not DB_NAME=db.
var (
	hostVar    = regexp.MustCompile(`(?i)host|server|addr|url|uri|endpoint|dsn`)
	serviceVar = regexp.MustCompile(`(?i)broker|node|upstream|backend|proxy|service|cache|queue|database|redis|valkey|memcache|kafka|rabbit|amqp|nats|mongo|postgres|mysql|maria|clickhouse|elastic|opensearch|meili|typesense|qdrant|minio|smtp|mail|(?:^|_)(?:db|pg|s3)(?:_|$)`)
	nameVar    = regexp.MustCompile(`(?i)(?:name|user|pass|password|driver|connection|client|type|engine|dialect|prefix)$`)
)

func saysHost(variable string) bool {
	return hostVar.MatchString(variable) || serviceVar.MatchString(variable) && !nameVar.MatchString(variable)
}

// needs reports whether a service uses another one over the private network, or
// leads visitors to it. shared are the variables of its environment.
func needs(s, other state.Service, shared map[string]string) bool {
	if slices.Contains(s.Spec.WaitFor, other.Name) {
		return true
	}
	for _, d := range s.Domains {
		if d.Rules != nil && slices.ContainsFunc(d.Rules.Paths, func(p state.PathRoute) bool { return p.Service == other.Name }) {
			return true
		}
	}
	ref, at := "${{"+other.Name+".", sync.OnceValue(func() *regexp.Regexp { return privateName(other.Name) })
	says := func(text string) bool {
		return strings.Contains(text, other.Name) && (strings.Contains(strings.ReplaceAll(text, " ", ""), ref) || at().MatchString(text))
	}
	for _, vars := range []map[string]string{s.Spec.Env, s.Secrets} {
		for k, v := range vars {
			// One of the shared may have another in it.
			for range 3 {
				v = sharedRe.ReplaceAllStringFunc(v, func(ref string) string { return cmp.Or(shared[sharedRe.FindStringSubmatch(ref)[1]], ref) })
			}
			if v == other.Name && !saysHost(k) {
				continue
			}
			if says(v) {
				return true
			}
		}
	}
	// A word at the beginning of these is no address: it is what runs.
	texts := []string{strings.Join(slices.Concat(s.Spec.Entrypoint, s.Spec.Command), " ")}
	if s.Spec.PreDeploy != nil {
		texts = append(texts, s.Spec.PreDeploy.Command)
	}
	return slices.ContainsFunc(texts, func(t string) bool { return says(" " + t) })
}

// sharedVars are the shared variables of an environment, with the secret ones.
func (cp *ControlPlane) sharedVars(ctx context.Context, project, env string) (map[string]string, error) {
	svc, err := cp.store.SharedService(ctx, project, env)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	maps.Copy(out, svc.Spec.Env)
	maps.Copy(out, svc.Secrets)
	return out, nil
}

// OldGroups are what moved in on a shared server, by what moves over together.
func (cp *ControlPlane) OldGroups(ctx context.Context, nodeID string) ([]OldGroup, error) {
	groups, err := cp.oldGroups(ctx, nodeID)
	if err != nil {
		return nil, err
	}
	out := []OldGroup{}
	for _, g := range groups {
		out = append(out, g.OldGroup)
	}
	return out, nil
}

func (cp *ControlPlane) oldGroups(ctx context.Context, nodeID string) ([]oldGroup, error) {
	st, err := cp.besideNode(ctx, nodeID)
	if err != nil {
		return nil, err
	}
	origins, err := cp.store.OriginsOn(ctx, nodeID)
	if err != nil {
		return nil, err
	}
	all, err := cp.store.ListServices(ctx, "", "")
	if err != nil {
		return nil, err
	}
	moves, err := cp.store.OldMoves(ctx, nodeID)
	if err != nil {
		return nil, err
	}
	all = slices.DeleteFunc(all, func(s state.Service) bool { _, ok := origins[s.ID]; return !ok })
	type place struct{ project, env string }
	shared := map[place]map[string]string{}
	for _, s := range all {
		at := place{s.Project, s.Environment}
		if shared[at] == nil {
			if shared[at], err = cp.sharedVars(ctx, s.Project, s.Environment); err != nil {
				return nil, err
			}
		}
	}
	// Each begins alone, and joins those it shares something with.
	in := make([]int, len(all))
	for i := range in {
		in[i] = i
	}
	for i, a := range all {
		for j, b := range all {
			x, y := origins[a.ID], origins[b.ID]
			if i == j || in[i] == in[j] || a.Project != b.Project || a.Environment != b.Environment ||
				!needs(a, b, shared[place{a.Project, a.Environment}]) && (x.Part == "" || x.Name != y.Name) {
				continue
			}
			from, to := in[j], in[i]
			for k := range in {
				if in[k] == from {
					in[k] = to
				}
			}
		}
	}
	byGroup := map[int]*oldGroup{}
	for i, s := range all {
		g := byGroup[in[i]]
		if g == nil {
			g = &oldGroup{OldGroup: OldGroup{Project: s.Project, Environment: s.Environment, Hosts: []string{}, Jobs: []string{}}, origins: origins}
			byGroup[in[i]] = g
		}
		g.services = append(g.services, s)
	}
	// A database that no app here uses has nothing to move with. Or one does, in
	// a way that nobody can see from here.
	unused := map[place][]string{}
	for _, g := range byGroup {
		if len(g.apps()) == 0 {
			for _, s := range g.services {
				unused[place{s.Project, s.Environment}] = append(unused[place{s.Project, s.Environment}], s.Name)
			}
		}
	}
	out := []oldGroup{}
	for _, g := range byGroup {
		if len(g.apps()) == 0 {
			continue
		}
		if err := cp.fillOldGroup(ctx, st, g, moves); err != nil {
			return nil, err
		}
		if dbs := unused[place{g.Project, g.Environment}]; len(dbs) > 0 && !g.Here {
			slices.Sort(dbs)
			g.Warnings = append(g.Warnings, fmt.Sprintf("No app here seems to use %s, so that data does not come along. If %s does, choose it in the app's settings under \"Wait for other apps\" first.", strings.Join(dbs, ", "), g.Services[0].Name))
		}
		out = append(out, *g)
	}
	slices.SortFunc(out, func(a, b oldGroup) int {
		return cmp.Or(strings.Compare(a.Project, b.Project), strings.Compare(a.Environment, b.Environment), strings.Compare(a.Services[0].Name, b.Services[0].Name))
	})
	return out, nil
}

// fillOldGroup adds what a group is like, and whether it can move.
func (cp *ControlPlane) fillOldGroup(ctx context.Context, st NodeStatus, g *oldGroup, moves []state.OldMove) error {
	// Apps first: they are what people know.
	slices.SortFunc(g.services, func(a, b state.Service) int {
		rank := func(s state.Service) int {
			switch {
			case s.Database != nil:
				return 2
			case len(s.Domains) == 0:
				return 1
			}
			return 0
		}
		return cmp.Or(rank(a)-rank(b), strings.Compare(a.Name, b.Name))
	})
	title := st.Beside.Title
	why := func(format string, args ...any) {
		if g.Why == "" {
			g.Why = fmt.Sprintf(format, args...)
		}
	}
	names := map[string]bool{}
	var here, late []string
	for _, s := range g.services {
		names[s.Name] = true
		o := g.origins[s.ID]
		one := OldGroupService{Name: s.Name, Database: s.Database != nil, Data: copies(s)}
		if one.Data {
			one.CopiedAt = o.CopiedAt
		}
		g.Services = append(g.Services, one)
		if s.Database != nil && s.Database.KeepsFiles() {
			g.Warnings = append(g.Warnings, fmt.Sprintf("The files in %s do not come along by themselves. Bring them over first.", s.Name))
		}
		if s.Database == nil {
			jobs, err := cp.store.ListCronJobs(ctx, s.Project, s.Environment, s.Name)
			if err != nil {
				return err
			}
			for _, j := range jobs {
				if !j.Enabled {
					g.Jobs = append(g.Jobs, s.Name+"/"+j.Name)
				}
			}
		}
		for _, d := range s.Domains {
			i := slices.IndexFunc(st.Beside.Domains, func(b BesideDomain) bool { return b.Host == d.Host })
			switch {
			case st.Beside.Ports || i >= 0 && st.Beside.Domains[i].Switched:
				here = append(here, d.Host)
			case i < 0:
				late = append(late, d.Host)
			case !st.Beside.Domains[i].Here:
				g.Hosts = append(g.Hosts, d.Host)
			}
		}
	}
	slices.Sort(g.Hosts)
	for _, p := range st.Beside.LostPaths {
		if host, _, _ := strings.Cut(p, "/"); slices.Contains(g.Hosts, host) {
			g.split = append(g.split, host)
			g.Warnings = append(g.Warnings, fmt.Sprintf("Another app at %s answers %s. The whole domain comes here, so nobody reaches that app any more.", title, p))
		}
	}
	if i := slices.IndexFunc(moves, func(m state.OldMove) bool {
		return m.Project == g.Project && m.Environment == g.Environment && slices.ContainsFunc(m.Services, func(n string) bool { return names[n] })
	}); i >= 0 {
		g.Move = &moves[i]
	}
	done := g.Move != nil && g.Move.Status == state.OldMoveDone
	g.Here = len(g.Hosts) == 0 && (len(here) > 0 || done)
	on := cp.oldMoves.get(st.ID)
	switch {
	case g.Here:
	case !st.Connected:
		why("the server is not connected")
	case st.Beside.Off:
		why("%s is turned off, so everything there is stopped already", title)
	case st.Beside.Moving:
		why("the ports are changing hands right now")
	case on != nil && !on.of(g.Project, g.Environment, g.services[0].Name):
		why("%s is moving over right now, and one goes after the other", on.move.Services[0])
	case len(here) > 0:
		why("%s comes here already, so copying again would lose what was saved here since. Switch it back first, or switch the others one by one", strings.Join(here, ", "))
	}
	for _, s := range g.services {
		if s.NodeID != "" && s.NodeID != st.ID && copies(s) {
			why("%s runs on another server than the old one. Move it to this server first", s.Name)
		}
		if on != nil {
			continue
		}
		// A deploy that the last try broke is made again by the next.
		tried := s.Deploy.Status == state.DeployFailed && g.Move != nil && g.Move.Status == state.OldMoveFailed && !s.Deploy.MadeAt.Before(g.Move.StartedAt)
		if not, _ := cp.notReady(s); not != "" && !tried {
			why("%s %s", s.Name, not)
		}
		if copies(s) {
			d, err := cp.lastCopy(ctx, s)
			if err != nil {
				return err
			}
			if d.Status == CopyRunning {
				why("the data of %s is being copied right now", s.Name)
			}
		}
	}
	if len(late) > 0 {
		why("%s is not ready on this server yet. Try again in a moment", strings.Join(late, ", "))
	}
	if g.Here {
		g.Why = ""
	}
	return nil
}

// notReady says what keeps a service from being used, or nothing, and whether
// that will not pass by itself.
func (cp *ControlPlane) notReady(s state.Service) (why string, final bool) {
	switch {
	case s.Deploy.Status == state.DeployFailed:
		return "does not run here: its last deploy failed" + because(s.Deploy.Message), true
	case s.NodeID == "":
		return "waits for a server", false
	case s.Spec.Image == "" && s.Spec.Site == nil:
		return "was not built here yet", false
	case s.Deploy.Status != state.DeploySucceeded:
		return "is still starting here", false
	case s.Spec.Once != nil || s.Spec.Site != nil:
		return "", false // it did its work, or is only files
	}
	statuses := []*WorkloadStatus{}
	if s.Replicas > 1 {
		for _, r := range cp.replicaStatuses(s) {
			if !r.Leaving {
				statuses = append(statuses, r.Status)
			}
		}
	} else {
		statuses = append(statuses, cp.view(s, cp.reports.workloads(s.NodeID)).Status)
	}
	for _, st := range statuses {
		switch {
		case st == nil || !st.Current || st.State == "starting":
			return "is still starting here", false
		case st.Trouble != nil && st.Trouble.Ongoing:
			return "does not run well here. " + st.Trouble.Text, false
		case st.State != "running" && st.State != "asleep":
			return "does not run here" + because(st.Message), false
		}
	}
	return "", false
}

func because(message string) string {
	if message == "" {
		return ""
	}
	return ": " + message
}

// errStopped is that somebody stopped a move.
var errStopped = errors.New("stopped")

// MoveOld moves a service over with all it shares something with, and returns
// once that began. jobs turns their cron jobs on at the end.
func (cp *ControlPlane) MoveOld(ctx context.Context, nodeID, project, env, service string, jobs bool) (OldGroup, error) {
	g, err := cp.oldGroupOf(ctx, nodeID, project, env, service)
	switch {
	case err != nil:
		return OldGroup{}, err
	case g.Here:
		return OldGroup{}, &conflictMessage{service + " is here already"}
	case g.Why != "":
		return OldGroup{}, &conflictMessage{"it cannot move over now: " + g.Why}
	}
	m := state.OldMove{NodeID: nodeID, Project: g.Project, Environment: g.Environment, Status: state.OldMoveRunning, Step: oldStepCheck,
		Hosts: g.Hosts, StartedAt: cp.now()}
	for _, s := range g.services {
		m.Services = append(m.Services, s.Name)
		if s.Database == nil {
			o := g.origins[s.ID]
			m.Apps = append(m.Apps, state.OldMoveApp{Service: s.Name, Name: o.Name, Part: o.Part})
		}
	}
	run, err := cp.oldMoves.begin(ctx, m)
	if err != nil {
		return OldGroup{}, err
	}
	if m, err = cp.store.AddOldMove(ctx, m); err != nil {
		cp.oldMoves.end(nodeID)
		return OldGroup{}, storeErr(err)
	}
	if !jobs {
		g.Jobs = nil
	}
	cp.log.Info("an app moves over from the other platform", "node_id", nodeID, "services", m.Services, "domains", m.Hosts)
	out := g.OldGroup
	out.Move = &m
	cp.runOldMove(run, m, func(ctx context.Context, m *state.OldMove) error { return cp.moveOver(ctx, g, m) })
	return out, nil
}

func (cp *ControlPlane) oldGroupOf(ctx context.Context, nodeID, project, env, service string) (oldGroup, error) {
	groups, err := cp.oldGroups(ctx, nodeID)
	if err != nil {
		return oldGroup{}, err
	}
	for _, g := range groups {
		if g.Project == project && environmentMatches(g.Environment, env) && slices.ContainsFunc(g.services, func(s state.Service) bool { return s.Name == service }) {
			return g, nil
		}
	}
	return oldGroup{}, fmt.Errorf("%s did not move in from the other platform on this server: %w", service, ErrNotFound)
}

// BackOld stops the move of a service, or undoes the one that is done: the old
// apps start, and the domains lead to them. What was saved here stays here.
func (cp *ControlPlane) BackOld(ctx context.Context, nodeID, project, env, service string) (OldGroup, error) {
	g, err := cp.oldGroupOf(ctx, nodeID, project, env, service)
	if err != nil {
		return OldGroup{}, err
	}
	st, err := cp.besideNode(ctx, nodeID)
	if err != nil {
		return OldGroup{}, err
	}
	on := cp.oldMoves.get(nodeID)
	switch {
	case on != nil && on.of(g.Project, g.Environment, service):
		if !cp.oldMoves.stopped(nodeID) {
			return OldGroup{}, &conflictMessage{service + " came over already, and only its old one still has to stay stopped. Go back once that is so"}
		}
		return g.OldGroup, nil
	case on != nil:
		return OldGroup{}, on.busy()
	case g.Move == nil:
		return OldGroup{}, &conflictMessage{service + " did not move over, so there is nothing to undo"}
	case g.Move.Status != state.OldMoveDone:
		return OldGroup{}, &conflictMessage{service + " is not moving, and did not"}
	case st.Beside.Ports && len(g.Move.Hosts) > 0:
		return OldGroup{}, &conflictMessage{fmt.Sprintf("DokForge has the ports of this server, so every domain leads to it. Give them back to %s first", st.Beside.Title)}
	case st.Beside.Off:
		return OldGroup{}, &conflictMessage{st.Beside.Title + " is turned off. Turn it on first"}
	case !st.Connected:
		return OldGroup{}, unavailableError{"the server is not connected"}
	}
	m := *g.Move
	m.Status, m.Step, m.Message, m.FinishedAt = state.OldMoveUndoing, oldStepBack, "", nil
	run, err := cp.oldMoves.begin(ctx, m)
	if err != nil {
		return OldGroup{}, err
	}
	if err := cp.store.SaveOldMove(ctx, m); err != nil {
		cp.oldMoves.end(nodeID)
		return OldGroup{}, storeErr(err)
	}
	cp.log.Info("an app goes back to the other platform", "node_id", nodeID, "services", m.Services)
	cp.runOldMove(run, m, nil)
	g.Move = &m
	return g.OldGroup, nil
}

// runOldMove sees a move through on the side that has its server. Without do, or
// if that fails, it is undone.
func (cp *ControlPlane) runOldMove(ctx context.Context, m state.OldMove, do func(context.Context, *state.OldMove) error) {
	cp.emitNode(EventNode, m.NodeID)
	go func() {
		defer cp.emitNode(EventNode, m.NodeID)
		defer cp.oldMoves.end(m.NodeID)
		if do != nil {
			err := errors.New("DokForge made a mistake, which its log describes")
			cp.pass(func() { err = do(ctx, &m) })
			if err == nil {
				return
			}
			if cp.oldMoves.over(m.NodeID) {
				// Its visitors are here, and may have saved something: resumeOldMoves
				// comes back to it.
				cp.log.Error("an app moved over, and that could not be finished", "node_id", m.NodeID, "services", m.Services, "err", err)
				return
			}
			m.Message = ""
			if !errors.Is(err, errStopped) {
				m.Message = cmp.Or(cleanMessage(err.Error()), "it did not work")
				cp.log.Warn("an app did not move over from the other platform", "node_id", m.NodeID, "services", m.Services, "step", m.Step, "err", err)
			}
		}
		// Whatever it was, it goes on until the old apps run.
		cp.pass(func() { cp.undoOldMove(context.WithoutCancel(ctx), &m) })
	}()
}

// saveOldMove keeps how a move goes, and shows it.
func (cp *ControlPlane) saveOldMove(ctx context.Context, m *state.OldMove) error {
	err := cp.store.SaveOldMove(ctx, *m)
	cp.emitNode(EventNode, m.NodeID)
	return err
}

// keepOldMove keeps how a move goes, whatever it takes.
func (cp *ControlPlane) keepOldMove(ctx context.Context, m *state.OldMove) {
	for err := cp.saveOldMove(ctx, m); err != nil && !errors.Is(err, state.ErrNotFound); err = cp.saveOldMove(ctx, m) {
		cp.log.Warn("how a move goes is not kept", "services", m.Services, "err", err)
		time.Sleep(oldPoll)
	}
}

// resumeOldMoves undoes the moves that an earlier dokd did not finish. What a
// copy did that nobody saw end cannot be trusted. Only one that came over
// already is finished.
func (cp *ControlPlane) resumeOldMoves(ctx context.Context) {
	cp.every(ctx, oldHold, func() {
		moves, err := cp.store.OldMoves(ctx, "")
		if err != nil {
			if ctx.Err() == nil {
				cp.log.Warn("look for moves that were not finished", "err", err)
			}
			return
		}
		for _, m := range moves {
			run, err := cp.oldMoves.begin(ctx, m)
			if err != nil {
				continue // it is seen to, or comes next
			}
			// It may have ended since it was read.
			moves, err := cp.store.OldMoves(ctx, "")
			i := slices.IndexFunc(moves, func(now state.OldMove) bool { return now.ID == m.ID })
			if err != nil || i < 0 {
				cp.oldMoves.end(m.NodeID)
				continue
			}
			m = moves[i]
			if m.Status == state.OldMoveRunning && m.Step == oldStepEnd {
				_ = cp.oldMoves.settle(m.NodeID)
				cp.runOldMove(run, m, func(ctx context.Context, m *state.OldMove) error {
					cp.finishOldMove(context.WithoutCancel(ctx), m)
					return nil
				})
				continue
			}
			if m.Status == state.OldMoveRunning {
				m.Message = "DokForge restarted in the middle of it. Nothing was lost: move it again"
			}
			cp.runOldMove(run, m, nil)
		}
	})
}

// moveOver is the move. Until it returns nil, everything can be undone.
func (cp *ControlPlane) moveOver(ctx context.Context, g oldGroup, m *state.OldMove) (err error) {
	defer func() {
		// Why it was stopped says more than what failed for it.
		if why := context.Cause(ctx); err != nil && why != nil && !errors.Is(why, context.Canceled) {
			err = why
		}
	}()
	step := func(name string) error {
		if err := context.Cause(ctx); err != nil {
			return err
		}
		m.Step = name
		return cp.saveOldMove(ctx, m)
	}
	before, err := cp.lookOld(ctx, m)
	if err != nil {
		return err
	}
	cp.leftBehind(ctx, m)

	// A first copy shows that it works, and that the apps run with it, before
	// anything stops.
	if first := slices.DeleteFunc(g.data(true), onlyStopped); len(first) > 0 {
		if err := step(oldStepTry); err != nil {
			return err
		}
		if _, err := cp.copyAllOld(ctx, first); err != nil {
			return err
		}
		if err := cp.startWithData(ctx, g); err != nil {
			return err
		}
	}
	data, release := g.data(false), func() {}
	defer func() { release() }()
	if len(data) > 0 {
		if err := step(oldStepStop); err != nil {
			return err
		}
		if err := cp.haltOld(ctx, m); err != nil {
			return err
		}
		// From here on, the old ones start again by themselves if dokd is gone.
		ctx, release = cp.holdOld(ctx, m)
		if err := cp.silent(ctx, g, m, before); err != nil {
			return err
		}
		if err := step(oldStepCopy); err != nil {
			return err
		}
		notes, err := cp.copyAllOld(ctx, data)
		if err != nil {
			return err
		}
		m.Notes = append(m.Notes, notes...)
		if err := step(oldStepStart); err != nil {
			return err
		}
		if err := cp.startWithData(ctx, g); err != nil {
			return err
		}
		// None of them may have run meanwhile, or what it saved would be lost.
		if _, err := cp.eachOld(ctx, m, agentv1.OldAppRequest_ACTION_HOLD, oldLease); err != nil {
			return err
		}
	}
	if err := step(oldStepSwitch); err != nil {
		return err
	}
	if len(m.Hosts) > 0 {
		if err := cp.switchHosts(ctx, m.NodeID, m.Hosts, true); err != nil {
			return err
		}
		if err := cp.arrived(ctx, m, before); err != nil {
			return err
		}
	}
	if len(data) == 0 {
		// Nothing to copy, so the old ones ran until now and nobody waited.
		if err := step(oldStepStop); err != nil {
			return err
		}
		if err := cp.haltOld(ctx, m); err != nil {
			return err
		}
	}
	if err := context.Cause(ctx); err != nil {
		return err
	}
	if err := cp.oldMoves.settle(m.NodeID); err != nil {
		return err
	}
	// It is done: nothing undoes it from here, or visitors would lose what they
	// saved. Should dokd stop now, the next one goes on from here.
	ctx = context.WithoutCancel(ctx)
	release()
	m.Step, m.Jobs = oldStepEnd, slices.Clone(g.Jobs)
	cp.keepOldMove(ctx, m)
	cp.finishOldMove(ctx, m)
	return nil
}

// finishOldMove does what is left once an app came over: its cron jobs run here,
// and the old one stays stopped for good. It returns once the server said that
// it does.
func (cp *ControlPlane) finishOldMove(ctx context.Context, m *state.OldMove) {
	for _, j := range slices.Clone(m.Jobs) {
		if err := cp.turnJob(ctx, m, j, true); err != nil {
			m.Notes = append(m.Notes, fmt.Sprintf("The cron job %s could not be turned on: %v.", j, err))
			m.Jobs = slices.DeleteFunc(m.Jobs, func(x string) bool { return x == j })
		}
	}
	if err := cp.stopForGood(ctx, m); err != nil {
		m.Notes = append(m.Notes, "Look whether the old one is stopped: "+cleanMessage(err.Error())+".")
	}
	now := cp.now()
	m.Status, m.Step, m.FinishedAt = state.OldMoveDone, "", &now
	cp.keepOldMove(ctx, m)
	cp.auditSystem(ctx, "node.beside.moved", m.Project, m.Environment, m.Services[0], map[string]any{"services": m.Services, "domains": m.Hosts})
	cp.log.Info("an app moved over from the other platform", "node_id", m.NodeID, "services", m.Services)
}

// stopForGood has the old apps of a move stay stopped, however long the server
// takes to answer: unless it hears that, it starts them again. One that runs,
// as the server waited too long or somebody deployed it, is stopped once more.
func (cp *ControlPlane) stopForGood(ctx context.Context, m *state.OldMove) error {
	for tries, wait := 0, oldPoll; ; wait = min(2*wait, 30*time.Second) {
		_, err := cp.eachOld(ctx, m, agentv1.OldAppRequest_ACTION_HOLD, 0)
		if err == nil {
			return nil
		}
		var said *oldSaid
		if errors.As(err, &said) {
			if tries++; tries >= oldTries {
				return err
			}
			if _, err := cp.eachOld(ctx, m, agentv1.OldAppRequest_ACTION_STOP, oldLease); err == nil {
				continue
			}
		}
		if cp.nodeGone(ctx, m.NodeID) {
			return errors.New("its server was removed")
		}
		time.Sleep(wait)
	}
}

func (cp *ControlPlane) nodeGone(ctx context.Context, id string) bool {
	_, err := cp.store.GetNode(ctx, id)
	return errors.Is(err, state.ErrNotFound)
}

// undoOldMove has everything be as before a move: the old apps run first, and
// then their domains lead to them again. It comes back only when that is so, or
// the server says that it cannot be.
func (cp *ControlPlane) undoOldMove(ctx context.Context, m *state.OldMove) {
	back := m.Step == oldStepBack
	m.Status = state.OldMoveUndoing
	cp.keepOldMove(ctx, m)
	var wrong []string
	if m.StoppedAt != nil {
		// One may start only once another does, such as an app behind a VPN. So
		// those that did not are asked again for as long as others start.
		for left := m.Apps; len(left) > 0; {
			var still []state.OldMoveApp
			wrong = nil
			for _, a := range left {
				if err := cp.startOld(ctx, m, a); err != nil {
					cp.log.Error("an old app is still stopped", "app", a.Name, "part", a.Part, "err", err)
					still, wrong = append(still, a), append(wrong, cleanMessage(err.Error()))
				}
			}
			if len(still) == len(left) {
				break
			}
			left = still
		}
	}
	if back && len(wrong) > 0 {
		// Better here than nowhere. Those that did start would do the same work
		// as the ones here.
		if err := cp.stopForGood(ctx, m); err != nil {
			wrong = append(wrong, "Part of it may run there now, so stop it there: "+cleanMessage(err.Error()))
		}
		now := cp.now()
		m.Status, m.Step, m.FinishedAt = state.OldMoveDone, "", &now
		m.Message = "It stays here, as the old one does not start: " + strings.Join(wrong, ". ")
		cp.keepOldMove(ctx, m)
		return
	}
	for err := cp.switchHosts(ctx, m.NodeID, m.Hosts, false); err != nil && !errors.Is(err, state.ErrNotFound); err = cp.switchHosts(ctx, m.NodeID, m.Hosts, false) {
		cp.log.Warn("domains still lead here", "domains", m.Hosts, "err", err)
		time.Sleep(oldPoll)
	}
	for _, j := range m.Jobs {
		if err := cp.turnJob(ctx, m, j, false); err != nil && !errors.Is(err, ErrNotFound) {
			wrong = append(wrong, fmt.Sprintf("the cron job %s is still on here: %v", j, err))
		}
	}
	now := cp.now()
	m.Jobs, m.FinishedAt = nil, &now
	m.Status = state.OldMoveUndone
	if m.Message != "" {
		m.Status = state.OldMoveFailed
	}
	if len(wrong) > 0 {
		m.Status = state.OldMoveFailed
		m.Message = strings.TrimSpace(strings.TrimSuffix(m.Message, ".") + ". Look at the old one: " + strings.Join(wrong, ". "))
		m.Message = strings.TrimPrefix(m.Message, ". ")
	}
	cp.keepOldMove(ctx, m)
	cp.auditSystem(ctx, "node.beside.move_undone", m.Project, m.Environment, m.Services[0], map[string]any{"services": m.Services, "message": m.Message})
}

// oldSaid is what a server said against a request about an old app; any other
// error is that it did not answer.
type oldSaid struct{ msg string }

func (e *oldSaid) Error() string { return e.msg }

// startOld starts an old app that a move stopped. While its server does not
// answer, it waits for it: the server starts the app itself after a while, but
// only this knows that it does.
func (cp *ControlPlane) startOld(ctx context.Context, m *state.OldMove, a state.OldMoveApp) error {
	for tries, wait := 0, oldPoll; ; wait = min(2*wait, 30*time.Second) {
		rep, err := cp.askOldWithin(ctx, m.NodeID, &agentv1.OldAppRequest{Action: agentv1.OldAppRequest_ACTION_START, Name: a.Name, Part: a.Part, Workload: a.Service}, oldStop)
		if err == nil && rep.GetState() != "started" {
			return errOldAgent
		}
		var said *oldSaid
		if errors.As(err, &said) {
			if tries++; tries >= oldTries {
				return err
			}
		}
		if err == nil {
			return nil
		}
		if cp.nodeGone(ctx, m.NodeID) {
			return errors.New("its server was removed")
		}
		time.Sleep(wait)
	}
}

var errOldAgent = &oldSaid{"the server's agent is too old to do this; upgrade it"}

// eachOld asks a server to do something to all old apps of a move, and returns
// once it did, with what it said about it.
func (cp *ControlPlane) eachOld(ctx context.Context, m *state.OldMove, do agentv1.OldAppRequest_Action, lease time.Duration) (notes []string, err error) {
	errs, says := make([]error, len(m.Apps)), make([]string, len(m.Apps))
	var wg sync.WaitGroup
	for i, a := range m.Apps {
		wg.Go(func() {
			rep, err := cp.askOldWithin(ctx, m.NodeID, &agentv1.OldAppRequest{Action: do, Name: a.Name, Part: a.Part, Workload: a.Service, LeaseSeconds: int64(lease.Seconds())}, oldStop)
			if err == nil && rep.GetState() != "stopped" {
				err = errOldAgent
			}
			errs[i], says[i] = err, cleanMessage(rep.GetMessage())
		})
	}
	wg.Wait()
	// What the server says counts more than that it did not answer.
	for _, err := range errs {
		var said *oldSaid
		if errors.As(err, &said) {
			return nil, err
		}
	}
	return slices.DeleteFunc(says, func(s string) bool { return s == "" }), errors.Join(errs...)
}

func (cp *ControlPlane) haltOld(ctx context.Context, m *state.OldMove) error {
	now := cp.now()
	m.StoppedAt = &now
	// First: should dokd stop now, the next one starts them.
	if err := cp.saveOldMove(ctx, m); err != nil {
		return err
	}
	notes, err := cp.eachOld(ctx, m, agentv1.OldAppRequest_ACTION_STOP, oldLease)
	for _, n := range notes {
		m.Notes = append(m.Notes, strings.TrimSuffix(n, ".")+".")
	}
	return err
}

// holdOld tells the server again and again that the move goes on. The context
// ends when something there started an old app.
func (cp *ControlPlane) holdOld(ctx context.Context, m *state.OldMove) (context.Context, func()) {
	ctx, cancel := context.WithCancelCause(ctx)
	apps := *m // the move goes on to change it
	done := make(chan struct{})
	go func() {
		defer close(done)
		t := time.NewTicker(oldHold)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
			_, err := cp.eachOld(ctx, &apps, agentv1.OldAppRequest_ACTION_HOLD, oldLease)
			var said *oldSaid
			if errors.As(err, &said) {
				cancel(err)
				return
			}
			if err != nil && ctx.Err() == nil {
				cp.log.Warn("the server was not told that a move goes on", "node_id", apps.NodeID, "err", err)
			}
		}
	}()
	return ctx, func() { cancel(nil); <-done }
}

// lookOld looks at the domains of a move as a visitor would, by host.
func (cp *ControlPlane) lookOld(ctx context.Context, m *state.OldMove) (map[string]*agentv1.OldHost, error) {
	out := map[string]*agentv1.OldHost{}
	rep, err := cp.askOldWithin(ctx, m.NodeID, &agentv1.OldAppRequest{Action: agentv1.OldAppRequest_ACTION_ASK, Hosts: m.Hosts}, oldLook)
	if err != nil {
		return nil, err
	}
	for _, h := range rep.GetHosts() {
		out[h.GetHost()] = h
	}
	if rep.GetState() != "asked" {
		return nil, errOldAgent
	}
	return out, nil
}

// silent waits until nobody answers any more for the domains of apps that were
// stopped. If somebody does, something runs there that DokForge did not find, and
// what it saves from now on would be lost.
func (cp *ControlPlane) silent(ctx context.Context, g oldGroup, m *state.OldMove, before map[string]*agentv1.OldHost) error {
	well := func(h *agentv1.OldHost) bool { return h.GetStatus() >= 200 && h.GetStatus() < 300 && !h.GetArrives() }
	for end := time.Now().Add(oldSilent); ; {
		now, err := cp.lookOld(ctx, m)
		if err == nil {
			// A page for an error, a login or a redirect may be the proxy's own.
			i := slices.IndexFunc(m.Hosts, func(h string) bool {
				return well(before[h]) && well(now[h]) && !slices.Contains(g.split, h) && !strings.HasPrefix(h, "*")
			})
			if i < 0 {
				return nil
			}
			err = fmt.Errorf("the old one was stopped, and %s still answers there. Something else runs it, so it was not copied. Stop that there first", m.Hosts[i])
		}
		if time.Now().After(end) {
			return err
		}
		if err := cp.restOld(ctx); err != nil {
			return err
		}
	}
}

// arrived waits until the domains lead here and answer as well as they did
// before.
func (cp *ControlPlane) arrived(ctx context.Context, m *state.OldMove, before map[string]*agentv1.OldHost) error {
	last := errors.New("the domains do not lead here")
	for end := time.Now().Add(oldArrive); time.Now().Before(end); {
		now, err := cp.lookOld(ctx, m)
		if err == nil {
			err = worse(m.Hosts, before, now)
		}
		if err == nil {
			return nil
		}
		last = err
		if err := cp.restOld(ctx); err != nil {
			return err
		}
	}
	return last
}

// restOld waits a moment.
func (cp *ControlPlane) restOld(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return context.Cause(ctx)
	case <-time.After(oldPoll):
		return nil
	}
}

// worse says which host does not arrive here, or answers worse than before.
func worse(hosts []string, before, now map[string]*agentv1.OldHost) error {
	for _, h := range hosts {
		was, is := before[h].GetStatus(), now[h].GetStatus()
		fine := was > 0 && was < 400
		switch {
		case !now[h].GetArrives():
			return fmt.Errorf("the requests for %s do not arrive here", h)
		case is == 0:
			return fmt.Errorf("%s does not answer here", h)
		case is >= 500 && was < 500, is == 404 && fine:
			if fine {
				return fmt.Errorf("%s answers with the error %d here, and worked before", h, is)
			}
			return fmt.Errorf("%s answers with the error %d here", h, is)
		}
	}
	return nil
}

// leftBehind notes what belongs to the old apps and did not move in. A move goes
// on without an answer.
func (cp *ControlPlane) leftBehind(ctx context.Context, m *state.OldMove) {
	old, err := cp.OldPlatform(ctx, m.NodeID)
	if err != nil {
		cp.log.Warn("look what stays at the other platform", "node_id", m.NodeID, "err", err)
		return
	}
	parts := map[string]bool{}
	for _, a := range m.Apps {
		if a.Part != "" {
			parts[a.Name] = true
		}
	}
	for _, a := range old.Apps {
		if a.Service == "" && a.Running && parts[a.Name] {
			m.Notes = append(m.Notes, fmt.Sprintf("%s of %s did not move in, and still runs at %s.", a.Part, a.Name, old.Title))
		}
	}
}

// copyAllOld copies the data of services at the same time, and returns what did
// not come along.
func (cp *ControlPlane) copyAllOld(ctx context.Context, services []state.Service) ([]string, error) {
	for _, s := range services {
		if _, err := cp.copyOld(ctx, s.Project, s.Environment, s.Name); err != nil {
			return nil, fmt.Errorf("the data of %s was not copied: %w", s.Name, err)
		}
	}
	for {
		var notes []string
		running := false
		for _, s := range services {
			d, err := cp.lastCopy(ctx, s)
			switch {
			case err != nil:
				return nil, err
			case d.Status == CopyRunning:
				running = true
			case d.Status != CopySucceeded:
				// Without waiting for the others: the old apps are stopped.
				return nil, fmt.Errorf("the data of %s was not copied: %s", s.Name, d.Message)
			case d.Message != "":
				notes = append(notes, s.Name+": "+d.Message)
			}
		}
		if !running {
			return notes, nil
		}
		if err := cp.restOld(ctx); err != nil {
			return nil, err
		}
	}
}

// onlyStopped reports whether the files of a service are a database's, which
// cannot be copied while it runs.
func onlyStopped(s state.Service) bool {
	return s.Database == nil && slices.ContainsFunc(s.Spec.Volumes, func(v workload.Volume) bool { return backup.DatabaseFolder(v.Path) })
}

// startWithData starts the apps of a group anew, so that what they do when they
// start, such as changing the tables, is done to the new data too, and returns
// once all run.
func (cp *ControlPlane) startWithData(ctx context.Context, g oldGroup) error {
	began := map[string]int{}
	for _, s := range g.apps() {
		if s.Spec.Site != nil {
			continue
		}
		v, err := cp.Redeploy(ctx, s.Project, s.Environment, s.Name)
		if err != nil {
			return fmt.Errorf("%s does not start with the copied data: %w", s.Name, err)
		}
		began[s.Name] = v.Deploy.Number
	}
	last := ""
	var started time.Time // when all had
	for end := time.Now().Add(oldReady); time.Now().Before(end) && (started.IsZero() || time.Since(started) < oldSettle); {
		last = ""
		all := true
		for _, s := range g.services {
			s, err := cp.store.GetService(ctx, s.Project, s.Environment, s.Name)
			if err != nil {
				return storeErr(err)
			}
			if s.Deploy.Automatic && s.Deploy.Number > began[s.Name] && began[s.Name] > 0 {
				return fmt.Errorf("%s does not start with the copied data. Its deploy #%d says why", s.Name, began[s.Name])
			}
			why, final := cp.notReady(s)
			if final {
				return fmt.Errorf("with the copied data, %s %s", s.Name, why)
			}
			if why != "" {
				last = s.Name + " " + why
			}
			all = all && s.Deploy.Status == state.DeploySucceeded
		}
		if last == "" {
			return nil
		}
		if !all {
			started = time.Time{}
		} else if started.IsZero() {
			started = time.Now()
		}
		if err := cp.restOld(ctx); err != nil {
			return err
		}
	}
	return fmt.Errorf("with the copied data, %s", last)
}

// switchHosts has the visitors of domains come here, or go back.
func (cp *ControlPlane) switchHosts(ctx context.Context, nodeID string, hosts []string, here bool) error {
	for _, h := range hosts {
		change, err := cp.store.SwitchDomain(ctx, nodeID, h, here)
		if err != nil {
			return err
		}
		cp.notify(change)
	}
	cp.emitNode(EventNode, nodeID)
	return nil
}

// turnJob turns a cron job on or off, which is given as service/name.
func (cp *ControlPlane) turnJob(ctx context.Context, m *state.OldMove, job string, on bool) error {
	service, name, _ := strings.Cut(job, "/")
	_, err := cp.UpdateCronJob(ctx, m.Project, m.Environment, service, name, CronJobPatch{Enabled: &on})
	return err
}

// movedHost says why a domain cannot go back alone: its old app is stopped.
func (cp *ControlPlane) movedHost(ctx context.Context, nodeID, host string) error {
	moves, err := cp.store.OldMoves(ctx, nodeID)
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, m := range moves { // newest first
		for _, h := range m.Hosts {
			if h == host && !seen[h] && m.Status == state.OldMoveDone {
				return &conflictMessage{fmt.Sprintf("%s moved over, and its old app is stopped. Go back with all of %s instead", host, strings.Join(m.Services, ", "))}
			}
			seen[h] = true
		}
	}
	return nil
}
