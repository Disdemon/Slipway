package reconcile

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/docker"
	"github.com/Disdemon/DokForge/internal/failover"
	"github.com/Disdemon/DokForge/internal/guard"
	"github.com/Disdemon/DokForge/internal/imageauth"
	"github.com/Disdemon/DokForge/internal/sites"
	"github.com/Disdemon/DokForge/internal/workload"
)

// Labels on every container the agent creates. See
// docs/adr/0003-running-workloads-with-docker.md.
const (
	LabelManaged  = "dokforge.managed"
	LabelNode     = "dokforge.node"
	LabelWorkload = "dokforge.workload"
	LabelSpecHash = "dokforge.spec-hash"
	// LabelDeploy is the deploy a container of a workload that runs once is
	// the run of. See docs/adr/0078-services-that-run-once.md.
	LabelDeploy = "dokforge.deploy"
	// LabelDiscard marks a volume that is removed once no desired workload
	// uses it, such as a preview environment's. See
	// docs/adr/0009-preview-environments.md.
	LabelDiscard = "dokforge.discard"
	// LabelMesh marks an environment's mesh network. See
	// docs/adr/0016-mesh.md.
	LabelMesh = "dokforge.mesh"
	// LabelCron marks a container a cron run runs in, and LabelCronRun
	// names its run; reconcile passes leave such containers alone. See
	// docs/adr/0033-cron-jobs.md.
	LabelCron    = "dokforge.cron"
	LabelCronRun = "dokforge.cron-run"
	// LabelNet records a container's mesh network and DNS settings, which
	// Docker fixes when it makes the container: a container made with other
	// settings is replaced like one of an older spec.
	LabelNet = "dokforge.net"
)

// Runtime is the container runtime the reconciler drives. *docker.Client
// implements it.
type Runtime interface {
	ListContainers(ctx context.Context, labels map[string]string) ([]docker.Container, error)
	ImageExists(ctx context.Context, ref string) (bool, error)
	PullImage(ctx context.Context, ref string) error
	PullImageAs(ctx context.Context, ref, auth string) error
	CreateContainer(ctx context.Context, name string, cfg docker.ContainerConfig) (string, error)
	StartContainer(ctx context.Context, id string) error
	StopContainer(ctx context.Context, id string, timeout time.Duration) error
	RemoveContainer(ctx context.Context, id string) error
	ListVolumes(ctx context.Context, labels map[string]string) ([]docker.Volume, error)
	RemoveVolume(ctx context.Context, name string) error
	EnsureNetwork(ctx context.Context, name string, labels map[string]string) error
	ConnectNetwork(ctx context.Context, network, containerID string, aliases []string) error
	ConnectNetworkAt(ctx context.Context, network, containerID, ipv4 string) error
	EnsureMeshNetwork(ctx context.Context, spec docker.NetworkSpec) error
	DisconnectNetwork(ctx context.Context, network, containerID string) error
	InspectContainer(ctx context.Context, id string) (docker.ContainerDetails, error)
	TagImage(ctx context.Context, source, target string) error
	RemoveImage(ctx context.Context, ref string) error
}

// Desired is what a node should run: its workloads and the generation of the
// desired state they came from. Known is false before any state has arrived.
type Desired struct {
	Known bool
	// Doc is the document this was read from.
	Doc        *agentv1.DesiredState
	Generation uint64
	Workloads  []workload.Spec
	// Deploys gives the deploy number of each workload's spec, by name.
	Deploys map[string]uint64
	// Discard names the workloads whose volumes are thrown away once no
	// desired workload uses them.
	Discard map[string]bool
	// Routes are the domains the edge proxy serves.
	Routes []*agentv1.Route
	// StatusDomains are status pages' domains, which dokd serves: the
	// proxy routes them to the dashboard's socket, when it has one.
	StatusDomains []string
	// ACMEEmail is the contact address for certificate authorities.
	ACMEEmail string
	// Certificates are wildcard certificates dokd issued for some routes.
	Certificates []*agentv1.ProxyCertificate
	// NoCertificates are domains the proxy needs no certificate for, and
	// Tunnel is the node's tunnel to Cloudflare, or nil. See
	// docs/adr/0087-cloudflare.md.
	NoCertificates []string
	Tunnel         *agentv1.Tunnel
	// Switched are domains that lead here although the platform DokForge runs
	// beside still has them too.
	Switched []string
	// Mesh is the node's part of the WireGuard mesh; nil without one.
	Mesh *agentv1.Mesh
	// Names gives each workload's service name, domain and mesh network, by
	// workload name.
	Names map[string]WorkloadNames
	// Sources gives, for workloads whose image DokForge built on another
	// server, the registry to pull it from, by workload name.
	Sources map[string]string
	// Logins are the saved registry sign-ins the node's images need.
	Logins []imageauth.Login
	// Hold names the workloads that keep a running container of an older
	// spec for now: replicas waiting their turn in a deploy. See
	// docs/adr/0034-replicas.md.
	Hold map[string]bool
	// Stopped says, by workload, why it is kept stopped: its files are being
	// copied to another server.
	Stopped map[string]string
	// PreDeployStep says what the node does about the pre-deploy command of
	// each workload's deploy, by workload name; absent means nothing.
	PreDeployStep map[string]agentv1.PreDeployStep
	// Waiting says, by workload, what its deploy waits for before anything
	// new of it starts.
	Waiting map[string]string
	// Copies names the workloads that are one of two copies of a database.
	Copies map[string]bool
	// NeedsVolume gives, by workload, the volume that it must not start
	// without.
	NeedsVolume map[string]string
	// OnceDone names the workloads that run once whose deploy has ended.
	OnceDone map[string]bool
	// Sleep is how long each workload that may sleep is idle before it does.
	Sleep map[string]time.Duration
	// HTTPLogs has the edge proxy record the requests to services' domains.
	// See docs/adr/0051-stored-logs.md.
	HTTPLogs bool
}

// WithoutMesh is the desired state with workloads on the shared network,
// for a node whose part of the mesh is not set up.
func (d Desired) WithoutMesh() Desired {
	d.Mesh = nil
	if d.Names != nil {
		names := make(map[string]WorkloadNames, len(d.Names))
		for k, n := range d.Names {
			n.Network = ""
			names[k] = n
		}
		d.Names = names
	}
	return d
}

// WorkloadNames are where a workload is reached from its environment.
type WorkloadNames struct {
	Service, Domain, Network string
	// Subdomains are names below the service's own that lead to it too.
	Subdomains []string
}

// rolloutOrder sorts workloads by name, but rolls out a workload another
// one reaches before it: one whose private name, such as
// gitea-db.shop.internal, is in the other's environment. Rollouts run one at
// a time, and an app's first deploy waits for the database it needs, so the
// database has to come first. A cycle, which no order satisfies, is broken
// at the workload first by name.
func rolloutOrder(workloads []workload.Spec, names map[string]WorkloadNames) []workload.Spec {
	specs := slices.Clone(workloads)
	sort.Slice(specs, func(i, j int) bool { return specs[i].Name < specs[j].Name })
	needs := make([][]int, len(specs)) // needs[i]: the workloads i reaches
	for i, s := range specs {
		for j, t := range specs {
			if i == j {
				continue
			}
			// The private name, which is long and unique; the workload's own
			// name only without one, as a short name can be any value.
			host := t.Name
			if n := names[t.Name]; n.Service != "" && n.Domain != "" {
				host = n.Service + "." + n.Domain
			}
			if envMentions(s.Env, host) {
				needs[i] = append(needs[i], j)
			}
		}
	}
	out := make([]workload.Spec, 0, len(specs))
	state := make([]int, len(specs)) // 0 unseen, 1 visiting, 2 placed
	var visit func(int)
	visit = func(i int) {
		if state[i] != 0 {
			return // placed, or a cycle: broken here
		}
		state[i] = 1
		for _, j := range needs[i] {
			visit(j)
		}
		state[i] = 2
		out = append(out, specs[i])
	}
	for i := range specs {
		visit(i)
	}
	return out
}

// envMentions reports a host name in an environment value as a whole name:
// db.shop.internal is in postgres://u@db.shop.internal:5432, but not in
// mydb.shop.internal or db.shop.internal.example.com.
func envMentions(env map[string]string, host string) bool {
	hostChar := func(c byte) bool {
		return c == '.' || c == '-' || c == '_' || '0' <= c && c <= '9' || 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z'
	}
	for _, v := range env {
		for off := 0; ; {
			k := strings.Index(v[off:], host)
			if k < 0 {
				break
			}
			start, end := off+k, off+k+len(host)
			if (start == 0 || !hostChar(v[start-1])) && (end == len(v) || !hostChar(v[end])) {
				return true
			}
			off = start + 1
		}
	}
	return false
}

// Aliases are the DNS names of a workload on its network: its workload
// name, its service name and its name in the environment's domain.
func (n WorkloadNames) Aliases(workload string) []string {
	out := []string{workload}
	if n.Service != "" && n.Service != workload {
		out = append(out, n.Service)
	}
	if n.Service != "" && n.Domain != "" {
		out = append(out, n.Service+"."+n.Domain)
		for _, sub := range n.Subdomains {
			out = append(out, sub+"."+n.Service+"."+n.Domain)
		}
	}
	return out
}

// DesiredFrom converts a desired-state document. A nil document means none
// has arrived yet.
func DesiredFrom(ds *agentv1.DesiredState) Desired {
	if ds == nil {
		return Desired{}
	}
	d := Desired{
		Known:          true,
		Doc:            ds,
		Generation:     ds.GetGeneration(),
		Routes:         ds.GetRoutes(),
		StatusDomains:  ds.GetStatusDomains(),
		ACMEEmail:      ds.GetProxy().GetAcmeEmail(),
		Certificates:   ds.GetProxy().GetCertificates(),
		NoCertificates: ds.GetProxy().GetNoCertificates(),
		Tunnel:         ds.GetProxy().GetTunnel(),
		Switched:       ds.GetProxy().GetSwitched(),
		Mesh:           ds.GetMesh(),
		HTTPLogs:       !ds.GetLogs().GetHttpOff(),
		Logins:         imageauth.FromProto(ds.GetRegistryLogins()),
	}
	for _, w := range ds.GetWorkloads() {
		d.Workloads = append(d.Workloads, workload.FromProto(w))
		if w.GetImageSource() != "" {
			if d.Sources == nil {
				d.Sources = map[string]string{}
			}
			d.Sources[w.GetName()] = w.GetImageSource()
		}
		if w.GetService() != "" || w.GetNetwork() != "" {
			if d.Names == nil {
				d.Names = map[string]WorkloadNames{}
			}
			d.Names[w.GetName()] = WorkloadNames{Service: w.GetService(), Domain: w.GetDomain(), Network: w.GetNetwork(), Subdomains: w.GetSubdomains()}
		}
		if w.GetDeploy() != 0 {
			if d.Deploys == nil {
				d.Deploys = map[string]uint64{}
			}
			d.Deploys[w.GetName()] = w.GetDeploy()
		}
		if w.GetDiscardVolumes() {
			if d.Discard == nil {
				d.Discard = map[string]bool{}
			}
			d.Discard[w.GetName()] = true
		}
		if w.GetStopped() != "" {
			if d.Stopped == nil {
				d.Stopped = map[string]string{}
			}
			d.Stopped[w.GetName()] = w.GetStopped()
		}
		if n := w.GetSleepAfterSeconds(); n != 0 {
			if d.Sleep == nil {
				d.Sleep = map[string]time.Duration{}
			}
			d.Sleep[w.GetName()] = time.Duration(n) * time.Second
		}
		if w.GetHold() {
			if d.Hold == nil {
				d.Hold = map[string]bool{}
			}
			d.Hold[w.GetName()] = true
		}
		if w.GetPreDeployStep() != agentv1.PreDeployStep_PRE_DEPLOY_STEP_UNSPECIFIED {
			if d.PreDeployStep == nil {
				d.PreDeployStep = map[string]agentv1.PreDeployStep{}
			}
			d.PreDeployStep[w.GetName()] = w.GetPreDeployStep()
		}
		if w.GetWaiting() != "" {
			if d.Waiting == nil {
				d.Waiting = map[string]string{}
			}
			d.Waiting[w.GetName()] = w.GetWaiting()
		}
		if w.GetNeedsVolume() != "" {
			if d.NeedsVolume == nil {
				d.NeedsVolume = map[string]string{}
			}
			d.NeedsVolume[w.GetName()] = w.GetNeedsVolume()
		}
		if w.GetCopy() {
			if d.Copies == nil {
				d.Copies = map[string]bool{}
			}
			d.Copies[w.GetName()] = true
		}
		if w.GetOnceDone() {
			if d.OnceDone == nil {
				d.OnceDone = map[string]bool{}
			}
			d.OnceDone[w.GetName()] = true
		}
	}
	return d
}

// Workloads makes the containers on a node match its desired workloads.
type Workloads struct {
	Runtime Runtime
	NodeID  string
	// Desired returns the current desired state.
	Desired func() Desired
	// Network, if set, is the Docker network every workload joins under its
	// name, so the edge proxy can reach it, when it has no mesh network.
	Network string
	// Unprotected makes mesh networks reachable from other nodes by Docker's
	// own rules (Docker 28 and later), leaving the firewall to the mesh.
	Unprotected bool
	// OnStatus, if set, receives the status after every pass.
	OnStatus func(*agentv1.ReportStatusRequest)
	Log      *slog.Logger
	// CgroupParent, if set, returns the cgroup apps' containers go in; see
	// docs/adr/0057-protecting-the-server.md.
	CgroupParent func(context.Context) string
	// MemTotal, if set, returns the server's memory, or 0 if not known.
	MemTotal func(context.Context) int64
	// MemoryCeiling, if set, returns how much memory one app may use at most,
	// or 0 for no ceiling; see docs/adr/0057-protecting-the-server.md.
	MemoryCeiling func(context.Context) int64
	// StopTimeout is how long a container gets to stop before it is killed.
	StopTimeout time.Duration
	// PullTimeout bounds one image pull.
	PullTimeout time.Duration
	// Probe checks a new container's health; HTTPProbe by default.
	Probe func(context.Context, ProbeTarget) error
	// ProbeInterval and MinUptime default to DefaultProbeInterval and
	// DefaultMinUptime.
	ProbeInterval time.Duration
	MinUptime     time.Duration
	// OnSwitch, if set, is called when a new container has passed its health
	// check and is about to replace the old one, so the edge proxy can move
	// traffic to it first.
	OnSwitch func(context.Context) error
	// BeforeRemove, if set, is called with each container about to be
	// removed, once it is stopped, so what it wrote can be kept.
	BeforeRemove func(context.Context, docker.Container)
	// Pauses, if set, are workloads held stopped by something else, which
	// the reconciler leaves alone.
	Pauses *Pauses
	// Watch, if set, follows the containers that serve, to restart those
	// that stop answering and pause those that keep crashing.
	Watch *Watch
	// Sleep, if set, stops idle workloads that may sleep and starts them for
	// their next visitor.
	Sleep *Sleeper
	// Sites, if set, keeps the files of websites without a container, in
	// SitesDir of the proxy's directory.
	Sites *sites.Store
	// TraceDir, if set, is a folder on the host for OpenTelemetry's packages,
	// by a full path, and TraceTo the host name of the edge proxy, which
	// takes what they send; DefaultProxyName when empty.
	TraceDir string
	TraceTo  string
	// TrialsFile, if set, is where the rollouts that have not finished are
	// written down, for an agent that restarts.
	TrialsFile string
	// Wake, if set, runs another pass soon, such as when a pre-deploy
	// command ends.
	Wake func()

	kits sync.Mutex // held while a package in TraceDir is made

	mu sync.Mutex
	// settled is the document of the last pass that finished.
	settled *agentv1.DesiredState
	// serving is the container name that serves each workload.
	serving map[string]string
	// sites is the website each workload has here; it is served while no
	// container is.
	sites map[string]sites.Site
	// failed remembers rollouts that failed, so they are not retried until
	// the desired state changes.
	failed map[string]failure
	// trials are the rollouts that have not finished, by workload.
	trials                    map[string]trial
	trialsRead, trialsUnsaved bool
	// discard is the desired state's Discard, for the containers it creates.
	discard map[string]bool
	// names, sources and mesh are the desired state's, for the containers it
	// creates.
	names   map[string]WorkloadNames
	sources map[string]string
	// needsVolume is the last pass's Desired.NeedsVolume.
	needsVolume map[string]string
	mesh        *agentv1.Mesh
	// addresses caches serving containers' mesh addresses by container name.
	addresses map[string]string
	// captured holds the output of a container that failed its rollout,
	// read before it was removed, until the failure is recorded.
	captured map[string]string
	// watching holds the pre-deploy containers a goroutine waits on.
	watching map[string]bool
	// unstarted remembers, by workload, the deploy whose pre-deploy command
	// could not be started, so it never is.
	unstarted map[string]startFailure
}

type failure struct {
	hash    string
	deploy  uint64
	message string
	// logs is the end of the failed container's output, kept because the
	// container itself is removed.
	logs string
}

// FailedLogLines is how much of a failed container's output is kept. Every
// report says the end of it, until dokd has settled the deploy: up to
// maxFailedOutput bytes, and maxFailedOutputs for all workloads.
const (
	FailedLogLines   = 300
	maxFailedOutput  = 16 << 10
	maxFailedOutputs = 512 << 10
)

// lastOf is the end of a text, from the start of a line, in at most n bytes.
func lastOf(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = s[len(s)-n:]
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[i+1:]
	}
	return strings.ToValidUTF8(s, "")
}

// LogReader reads a container's output. *docker.Client implements it; a
// Runtime that does not keeps no logs of failed rollouts.
type LogReader interface {
	Logs(ctx context.Context, containerID string, opts docker.LogOptions) (string, error)
}

// FailedLogs returns the end of the output of the container whose rollout
// failed last, and that rollout's deploy number; ok is false if the
// workload's last rollout did not fail.
func (w *Workloads) FailedLogs(name string) (deploy uint64, logs string, ok bool) {
	f, ok := w.failure(name)
	return f.deploy, f.logs, ok
}

// Serving returns the name of the container serving a workload, or "" if
// none passed its health check.
func (w *Workloads) Serving(name string) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.serving[name]
}

func (w *Workloads) setServing(name, container string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.serving == nil {
		w.serving = map[string]string{}
	}
	if container == "" {
		delete(w.serving, name)
	} else {
		w.serving[name] = container
	}
}

// Reconcile makes one pass. A failure on one workload does not stop the
// others; all failures are returned together.
func (w *Workloads) Reconcile(ctx context.Context) error {
	desired := w.Desired()
	if !desired.Known {
		// Never remove anything without knowing what should run.
		return nil
	}
	w.mu.Lock()
	w.discard = desired.Discard
	w.names = desired.Names
	w.sources = desired.Sources
	w.needsVolume = desired.NeedsVolume
	w.mesh = desired.Mesh
	w.mu.Unlock()

	containers, err := w.Runtime.ListContainers(ctx, map[string]string{LabelManaged: "true", LabelNode: w.NodeID})
	if err != nil {
		err = fmt.Errorf("list containers: %w", err)
		// Say why nothing is happening, rather than leave workloads pending.
		if w.OnStatus != nil {
			report := &agentv1.ReportStatusRequest{Generation: desired.Generation}
			for _, spec := range desired.Workloads {
				report.Workloads = append(report.Workloads, &agentv1.WorkloadStatus{
					Name:     spec.Name,
					State:    agentv1.WorkloadState_WORKLOAD_STATE_FAILED,
					Message:  err.Error(),
					SpecHash: spec.Hash(),
				})
			}
			w.OnStatus(report)
		}
		return err
	}
	if w.Network != "" {
		if err := w.Runtime.EnsureNetwork(ctx, w.Network, map[string]string{LabelManaged: "true"}); err != nil {
			return err
		}
	}
	// A workload whose network cannot be made fails; the others go on.
	badNetwork := map[string]error{}
	for _, n := range desired.Mesh.GetNetworks() {
		err := w.Runtime.EnsureMeshNetwork(ctx, docker.NetworkSpec{
			Name: n.GetName(), Subnet: n.GetSubnet(), Bridge: n.GetBridge(), Unprotected: w.Unprotected,
			Labels: map[string]string{LabelManaged: "true", LabelNode: w.NodeID, LabelMesh: "true"},
		})
		if err != nil {
			badNetwork[n.GetName()] = err
		}
	}
	byWorkload := map[string][]docker.Container{}
	for _, c := range containers {
		name := c.Labels[LabelWorkload]
		byWorkload[name] = append(byWorkload[name], c)
	}

	w.loadTrials()
	w.keepTrials()
	runs, err := w.preDeployRuns(ctx)
	if err != nil {
		return err
	}
	specs := rolloutOrder(desired.Workloads, desired.Names)
	routes := firstRoutes(desired.Routes)
	// Before any rollout moves traffic, know what serves every workload, so
	// the proxy configuration a rollout loads leaves the others' routes be.
	for _, spec := range specs {
		w.setServing(spec.Name, w.servingNow(spec, w.proven(spec.Name, byWorkload[spec.Name])))
	}
	w.findSites(specs)

	var errs []error
	report := &agentv1.ReportStatusRequest{Generation: desired.Generation}
	outputs := 0 // bytes of failed containers' output in it
	wanted := map[string]bool{}
	for _, spec := range specs {
		if ctx.Err() != nil {
			return ctx.Err() // the agent is stopping: nothing failed
		}
		wanted[spec.Name] = true
		var st *agentv1.WorkloadStatus
		var err error
		if reason := desired.Stopped[spec.Name]; reason != "" {
			_, routed := routes[spec.Name]
			st, err = w.keepStopped(ctx, spec, reason, routed, byWorkload[spec.Name])
		} else if reason, ok := w.Pauses.Paused(spec.Name); ok {
			st = &agentv1.WorkloadStatus{Name: spec.Name, SpecHash: spec.Hash(),
				State: agentv1.WorkloadState_WORKLOAD_STATE_STOPPED, Message: reason}
		} else if nerr := badNetwork[desired.Names[spec.Name].Network]; nerr != nil {
			st, err = &agentv1.WorkloadStatus{Name: spec.Name, SpecHash: spec.Hash()}, nerr
		} else {
			st, err = w.reconcileOne(ctx, spec, rolloutTurn{deploy: desired.Deploys[spec.Name], hold: desired.Hold[spec.Name],
				step: desired.PreDeployStep[spec.Name], runs: runs[spec.Name], sleep: desired.Sleep[spec.Name],
				waiting: desired.Waiting[spec.Name], done: desired.OnceDone[spec.Name]}, routes[spec.Name], byWorkload[spec.Name])
		}
		if spec.Once == nil { // that it exits is no trouble
			st.Trouble = w.Watch.report(st.GetContainerId())
		}
		st.Sleep = w.Sleep.status(spec.Name)
		st.Address = w.address(ctx, spec.Name, desired.Names[spec.Name].Network)
		if desired.Copies[spec.Name] {
			st.Copy = askCopy(ctx, st.GetAddress())
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("workload %s: %w", spec.Name, err))
			if st.State == agentv1.WorkloadState_WORKLOAD_STATE_UNSPECIFIED {
				st.State = agentv1.WorkloadState_WORKLOAD_STATE_FAILED
			}
			st.Message = err.Error()
		}
		if outputs += len(st.GetFailedOutput()); outputs > maxFailedOutputs {
			st.FailedOutput = ""
		}
		report.Workloads = append(report.Workloads, st)
	}

	if ctx.Err() != nil {
		return ctx.Err()
	}

	// Remove what is no longer wanted. Sorted for predictable logs.
	var unwanted []string
	for name := range byWorkload {
		if !wanted[name] {
			unwanted = append(unwanted, name)
		}
	}
	sort.Strings(unwanted)
	w.mu.Lock()
	for name := range w.serving {
		if !wanted[name] {
			delete(w.serving, name)
		}
	}
	for name := range w.failed {
		if !wanted[name] {
			delete(w.failed, name)
		}
	}
	for name := range w.unstarted {
		if !wanted[name] {
			delete(w.unstarted, name)
		}
	}
	w.mu.Unlock()
	for _, name := range unwanted {
		if err := w.removeAll(ctx, byWorkload[name]); err != nil {
			errs = append(errs, fmt.Errorf("remove workload %s: %w", name, err))
			continue
		}
		w.Log.Info("workload removed", "workload", name)
	}
	w.tidyTrials(wanted)
	if err := w.tidySites(specs); err != nil {
		errs = append(errs, err)
	}
	w.Watch.tidy(wanted, containers)
	w.Sleep.tidy(wanted)
	if err := w.cleanPreDeploys(ctx, desired, runs); err != nil {
		errs = append(errs, err)
	}
	if err := w.removeDiscarded(ctx, wanted); err != nil {
		errs = append(errs, err)
	}

	if w.OnStatus != nil {
		w.OnStatus(report)
	}
	w.mu.Lock()
	w.settled = desired.Doc
	w.mu.Unlock()
	return errors.Join(errs...)
}

// Settled returns the document of the last pass that finished, whatever came
// of it. While that is the current one, no pass is still doing what an older
// one asked for.
func (w *Workloads) Settled() *agentv1.DesiredState {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.settled
}

// rolloutTurn is what the desired state says about a workload's deploy,
// beside its spec.
type rolloutTurn struct {
	deploy uint64
	hold   bool
	step   agentv1.PreDeployStep
	// runs are the workload's pre-deploy containers.
	runs []docker.Container
	// sleep is how long it is idle before it sleeps; 0 for never.
	sleep time.Duration
	// waiting says what the deploy waits for, if anything.
	waiting string
	// done says the deploy of a workload that runs once has ended.
	done bool
}

func (w *Workloads) reconcileOne(ctx context.Context, spec workload.Spec, turn rolloutTurn, r route, existing []docker.Container) (*agentv1.WorkloadStatus, error) {
	deploy, hold := turn.deploy, turn.hold
	hash := spec.Hash()
	st := &agentv1.WorkloadStatus{Name: spec.Name}
	if err := spec.Validate(); err != nil {
		st.SpecHash = hash
		return st, fmt.Errorf("invalid spec, leaving containers as they are: %w", err)
	}

	// A rollout the agent did not see to its end comes first: its container
	// counts for nothing until it has passed its check.
	nk := w.netKey(spec.Name)
	untried, existing, err := w.unfinished(ctx, spec, hash, nk, existing)
	if err != nil {
		w.setServing(spec.Name, w.describeOld(st, existing))
		if f, ok := w.failure(spec.Name); ok && f.hash == hash && f.deploy == deploy {
			w.reportFailure(st, f)
		}
		return st, err
	}

	if spec.Once != nil {
		return w.reconcileOnce(ctx, spec, turn, existing)
	}

	// Off the mesh, containers made for it stay: they still serve, and the
	// mesh may only be down for a moment.
	var current, old []docker.Container
	for _, c := range existing {
		if spec.Site == nil && c.Labels[LabelSpecHash] == hash && (nk == "" || c.Labels[LabelNet] == nk) {
			current = append(current, c)
		} else {
			old = append(old, c)
		}
	}
	if s, ok := w.siteOf(spec.Name); ok && spec.Site != nil && s.Version == hash {
		w.Watch.unserve(spec.Name)
		w.Sleep.drop(spec.Name)
		w.clearFailure(spec.Name)
		w.setServing(spec.Name, "")
		st.SpecHash, st.State = hash, agentv1.WorkloadState_WORKLOAD_STATE_RUNNING
		if w.OnSwitch != nil && slices.ContainsFunc(old, docker.Container.Running) {
			if err := w.OnSwitch(ctx); err != nil {
				return st, err
			}
		}
		return st, w.removeAll(ctx, old)
	}

	// An app that sleeps wakes before it changes: a new version replaces one
	// that runs, and a version that fails leaves one that does.
	if len(current) == 0 || turn.sleep == 0 {
		for _, cs := range [][]docker.Container{current, old} {
			for i := range cs {
				if !w.Sleep.Asleep(spec.Name, cs[i].Name()) {
					continue
				}
				if err := w.Sleep.Rouse(ctx, spec.Name); err != nil {
					w.Log.Warn("sleeping app did not wake", "workload", spec.Name, "err", err)
				} else {
					cs[i].State = "running"
				}
			}
		}
	}
	if turn.sleep == 0 {
		w.Sleep.drop(spec.Name)
	} else if len(current) == 0 {
		w.Sleep.unsettle(spec.Name)
	}

	// A deploy's pre-deploy command comes first: until it has succeeded,
	// nothing new rolls out, and what runs goes on serving.
	if turn.step == agentv1.PreDeployStep_PRE_DEPLOY_STEP_RUN && spec.PreDeploy != nil && turn.waiting == "" {
		st.PreDeploy = w.preDeploy(ctx, spec, deploy, turn.runs)
	}
	blocked, failed := holdForPreDeploy(turn.step, st.PreDeploy, turn.runs)
	if turn.waiting != "" {
		blocked, failed = turn.waiting, turn.step == agentv1.PreDeployStep_PRE_DEPLOY_STEP_FAILED
	}
	if blocked != "" && len(current) == 0 {
		if untried != nil {
			if old, err = w.undo(ctx, spec.Name, append(slices.Clone(old), *untried)); err != nil {
				return st, err
			}
		}
		w.Watch.unserve(spec.Name)
		previous := w.describeOld(st, old)
		w.setServing(spec.Name, previous)
		st.Message = blocked
		if st.State == agentv1.WorkloadState_WORKLOAD_STATE_UNSPECIFIED {
			st.State = agentv1.WorkloadState_WORKLOAD_STATE_STARTING
			if failed {
				st.State = agentv1.WorkloadState_WORKLOAD_STATE_FAILED
			}
		}
		return st, nil
	}

	// The current spec already has a container: keep one, preferring a
	// running one, and clear out the rest.
	if len(current) > 0 {
		keep := current[0]
		for _, c := range current {
			if c.Running() || w.Sleep.Asleep(spec.Name, c.Name()) {
				keep = c
				break
			}
		}
		for _, c := range current {
			if c.ID != keep.ID {
				old = append(old, c)
			}
		}
		w.clearFailure(spec.Name)
		w.setServing(spec.Name, keep.Name())
		st.SpecHash = hash
		st.ContainerId = keep.ID
		network, _ := w.network(spec.Name)
		if turn.sleep != 0 {
			if keep.Running() {
				w.Sleep.started(ctx, spec.Name)
			}
			if w.Sleep.Asleep(spec.Name, keep.Name()) {
				w.Watch.unserve(spec.Name)
				w.Sleep.settle(spec, keep.Name(), network, r, turn.sleep)
				st.State, st.Message = agentv1.WorkloadState_WORKLOAD_STATE_ASLEEP, blocked
				if why := w.Sleep.failure(spec.Name); why != "" {
					st.State, st.Message = agentv1.WorkloadState_WORKLOAD_STATE_FAILED, why
				}
				return st, w.removeAll(ctx, old)
			}
		}
		if done, err := w.lookAfter(ctx, spec, st, &keep); done {
			return st, errors.Join(err, w.removeAll(ctx, old))
		}
		switch {
		case keep.State == "restarting":
			st.State = agentv1.WorkloadState_WORKLOAD_STATE_STARTING
			st.Message = "container is restarting"
		case keep.Running():
			st.State = agentv1.WorkloadState_WORKLOAD_STATE_RUNNING
		default:
			if err := w.Runtime.StartContainer(ctx, keep.ID); err != nil {
				st.State = agentv1.WorkloadState_WORKLOAD_STATE_STOPPED
				return st, fmt.Errorf("start: %w", err)
			}
			w.Log.Info("workload restarted", "workload", spec.Name, "container", short(keep.ID))
			st.State = agentv1.WorkloadState_WORKLOAD_STATE_RUNNING
		}
		if blocked != "" {
			st.Message = blocked
		}
		if err := w.joinNetwork(ctx, spec, keep); err != nil {
			return st, err
		}
		w.Watch.serve(spec, keep.ID, network, r)
		if turn.sleep != 0 {
			w.Sleep.settle(spec, keep.Name(), network, r, turn.sleep)
		}
		return st, w.removeAll(ctx, old)
	}

	w.Watch.unserve(spec.Name)
	// Until a new container passes its health check, an old one that runs
	// still serves the workload.
	previous := w.describeOld(st, old)
	w.setServing(spec.Name, previous)
	if hold && untried == nil && st.State != agentv1.WorkloadState_WORKLOAD_STATE_UNSPECIFIED {
		// A replica waiting for the ones before it to take the deploy.
		st.Message = "waiting for the replicas before it to deploy"
		return st, nil
	}

	if f, ok := w.failure(spec.Name); ok && f.hash == hash && f.deploy == deploy {
		// Tried and failed: wait for a new desired state.
		w.reportFailure(st, f)
		return st, nil
	}

	var id string
	switch {
	case spec.Site != nil:
		err = w.rolloutSite(ctx, spec, hash, old)
	case untried != nil:
		id, err = w.resume(ctx, spec, r, *untried, old)
	default:
		id, err = w.rollout(ctx, spec, hash, r, old)
	}
	if id == "" && err != nil {
		if ctx.Err() != nil {
			return st, err // the agent is stopping: it did not fail
		}
		f := failure{hash: hash, deploy: deploy, message: err.Error()}
		w.mu.Lock()
		f.logs = w.captured[spec.Name]
		delete(w.captured, spec.Name)
		if w.failed == nil {
			w.failed = map[string]failure{}
		}
		w.failed[spec.Name] = f
		w.mu.Unlock()
		w.Log.Warn("rollout failed", "workload", spec.Name, "deploy", deploy, "err", err)
		w.setServing(spec.Name, w.describeOld(st, old))
		w.reportFailure(st, f)
		return st, errors.New(st.Message)
	}
	w.clearFailure(spec.Name)
	st.SpecHash = hash
	st.ContainerId = id
	st.State = agentv1.WorkloadState_WORKLOAD_STATE_RUNNING
	if spec.Site != nil {
		return st, w.removeAll(ctx, slices.DeleteFunc(slices.Clone(old), func(c docker.Container) bool {
			return c.Name() == filesContainer(spec.Name) // it is gone already
		}))
	}
	return st, err
}

// MoveStopTimeout is how long a workload gets to stop before its files are
// copied: databases take a while to write everything out.
const MoveStopTimeout = time.Minute

// keepStopped stops a workload and leaves its containers in place, so that it
// starts again as it was if its move to another server fails.
func (w *Workloads) keepStopped(ctx context.Context, spec workload.Spec, reason string, routed bool, containers []docker.Container) (*agentv1.WorkloadStatus, error) {
	st := &agentv1.WorkloadStatus{Name: spec.Name, SpecHash: spec.Hash(),
		State: agentv1.WorkloadState_WORKLOAD_STATE_STOPPED, Message: reason}
	w.Watch.unserve(spec.Name)
	w.Sleep.drop(spec.Name)
	w.setServing(spec.Name, "")
	// Its visitors get the page that says so before it stops, not an error.
	if routed && w.OnSwitch != nil && slices.ContainsFunc(containers, docker.Container.Running) {
		if err := w.OnSwitch(ctx); err != nil {
			w.Log.Warn("the proxy did not switch before a workload stops", "workload", spec.Name, "err", err)
		}
	}
	for _, c := range containers {
		if !c.Running() {
			continue
		}
		if err := w.Runtime.StopContainer(ctx, c.ID, max(w.StopTimeout, MoveStopTimeout)); err != nil {
			return st, fmt.Errorf("stop: %w", err)
		}
		w.Log.Info("workload stopped to move", "workload", spec.Name, "container", short(c.ID))
	}
	return st, nil
}

// lookAfter does what the watch asks for a workload's container: stop one that
// keeps crashing for a while, or restart one that does not answer. It
// reports whether that is all there is to do in this pass.
func (w *Workloads) lookAfter(ctx context.Context, spec workload.Spec, st *agentv1.WorkloadStatus, keep *docker.Container) (done bool, err error) {
	next := w.Watch.next(keep.ID, keep.Running(), spec.LeftAlone())
	switch next {
	case stepNone:
		return false, nil
	case stepPause:
		if err := w.Runtime.StopContainer(ctx, keep.ID, w.StopTimeout); err != nil {
			return true, fmt.Errorf("stop: %w", err)
		}
		w.Watch.pausedNow(keep.ID)
		w.Log.Warn("workload keeps crashing; stopped for now", "workload", spec.Name, "container", short(keep.ID), "for", CrashPause)
		fallthrough
	case stepHold:
		w.Watch.unserve(spec.Name)
		st.State = agentv1.WorkloadState_WORKLOAD_STATE_FAILED
		st.Message = fmt.Sprintf("it keeps crashing, so it is stopped and tried again every %d minutes", int(CrashPause.Minutes()))
		return true, nil
	}
	w.Log.Warn("workload does not answer; restarting it", "workload", spec.Name, "container", short(keep.ID))
	if err := w.Runtime.StopContainer(ctx, keep.ID, w.StopTimeout); err != nil {
		return true, fmt.Errorf("stop: %w", err)
	}
	w.Watch.restartedNow(keep.ID)
	if _, held := w.Pauses.Paused(spec.Name); held {
		// A volume backup began meanwhile, and starts it when it is done.
		st.State = agentv1.WorkloadState_WORKLOAD_STATE_STOPPED
		return true, nil
	}
	keep.State = "exited" // started again below
	return false, nil
}

// describeOld fills in the status from the old container that still runs,
// if any, and returns its name.
func (w *Workloads) describeOld(st *agentv1.WorkloadStatus, old []docker.Container) string {
	for _, c := range old {
		if c.Running() {
			st.SpecHash = c.Labels[LabelSpecHash]
			st.ContainerId = c.ID
			st.State = agentv1.WorkloadState_WORKLOAD_STATE_RUNNING
			return c.Name()
		}
	}
	st.SpecHash, st.ContainerId, st.State = "", "", agentv1.WorkloadState_WORKLOAD_STATE_UNSPECIFIED
	if s, ok := w.siteOf(st.GetName()); ok {
		st.SpecHash, st.State = s.Version, agentv1.WorkloadState_WORKLOAD_STATE_RUNNING
	}
	return ""
}

func (w *Workloads) reportFailure(st *agentv1.WorkloadStatus, f failure) {
	st.FailedSpecHash = f.hash
	st.FailedDeploy = f.deploy
	st.FailedMessage = f.message
	st.FailedOutput = lastOf(f.logs, maxFailedOutput)
	st.Message = "deploy failed: " + f.message
	if st.State == agentv1.WorkloadState_WORKLOAD_STATE_UNSPECIFIED {
		st.State = agentv1.WorkloadState_WORKLOAD_STATE_FAILED
	}
}

func (w *Workloads) failure(name string) (failure, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	f, ok := w.failed[name]
	return f, ok
}

func (w *Workloads) clearFailure(name string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.failed, name)
}

// servingNow is the container that serves a workload, or would once it wakes.
func (w *Workloads) servingNow(spec workload.Spec, containers []docker.Container) string {
	for _, c := range containers {
		if w.Sleep.Asleep(spec.Name, c.Name()) {
			return c.Name()
		}
	}
	return servingContainer(spec.Hash(), containers)
}

// servingContainer picks the container that serves a workload: one running
// the desired spec, or else one still running an older spec.
func servingContainer(hash string, containers []docker.Container) string {
	fallback := ""
	for _, c := range containers {
		if !c.Running() {
			continue
		}
		if c.Labels[LabelSpecHash] == hash {
			return c.Name()
		}
		if fallback == "" {
			fallback = c.Name()
		}
	}
	return fallback
}

// firstRoutes returns each workload's first route by domain, which default
// health checks use.
func firstRoutes(routes []*agentv1.Route) map[string]route {
	out := map[string]route{}
	for _, r := range routes {
		// A service's other replicas on the node serve the same route.
		for _, name := range append([]string{r.GetWorkload()}, r.GetLocalWorkloads()...) {
			cur, ok := out[name]
			if !ok || r.GetDomain() < cur.domain {
				out[name] = route{domain: r.GetDomain(), port: int(r.GetPort())}
			}
		}
	}
	return out
}

// removeDiscarded removes the volumes labeled to be thrown away whose
// workload is no longer wanted. A volume still in use, by a container that
// is going away, is tried again on the next pass.
func (w *Workloads) removeDiscarded(ctx context.Context, wanted map[string]bool) error {
	volumes, err := w.Runtime.ListVolumes(ctx, map[string]string{LabelManaged: "true", LabelNode: w.NodeID, LabelDiscard: "true"})
	if err != nil {
		return fmt.Errorf("list volumes: %w", err)
	}
	sort.Slice(volumes, func(i, j int) bool { return volumes[i].Name < volumes[j].Name })
	for _, v := range volumes {
		if wanted[v.Labels[LabelWorkload]] {
			continue
		}
		if err := w.Runtime.RemoveVolume(ctx, v.Name); err != nil {
			w.Log.Warn("volume not removed yet", "volume", v.Name, "err", err)
			continue
		}
		w.Log.Info("volume removed", "volume", v.Name, "workload", v.Labels[LabelWorkload])
	}
	return nil
}

// network is the network a workload's containers join: its mesh network,
// or the shared one without a mesh.
func (w *Workloads) network(name string) (string, WorkloadNames) {
	w.mu.Lock()
	n := w.names[name]
	w.mu.Unlock()
	if n.Network != "" {
		return n.Network, n
	}
	return w.Network, n
}

// netKey sums up the mesh settings a workload's containers are made with,
// or is "" off the mesh.
func (w *Workloads) netKey(name string) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := w.names[name]
	if n.Network == "" || w.mesh == nil {
		return ""
	}
	return n.Network + "|" + w.mesh.GetNodeAddress() + "|" + n.Domain
}

// joinNetwork attaches a container to its network if it is not on it, such
// as a mesh container to the shared network when the mesh is down. It needs
// no restart.
func (w *Workloads) joinNetwork(ctx context.Context, spec workload.Spec, c docker.Container) error {
	network, names := w.network(spec.Name)
	if network == "" || c.OnNetwork(network) {
		return nil
	}
	if err := w.Runtime.ConnectNetwork(ctx, network, c.ID, names.Aliases(spec.Name)); err != nil {
		return err
	}
	w.Log.Info("workload joined network", "workload", spec.Name, "network", network)
	return nil
}

// address is the mesh address of the container serving a workload, or "".
func (w *Workloads) address(ctx context.Context, name, network string) string {
	container := w.Serving(name)
	if network == "" || container == "" {
		return ""
	}
	// It may come back with another address after it slept.
	key := container + "/" + network + "/" + strconv.Itoa(w.Sleep.wakeCount(name))
	w.mu.Lock()
	ip, ok := w.addresses[key]
	w.mu.Unlock()
	if ok {
		return ip
	}
	d, err := w.Runtime.InspectContainer(ctx, container)
	if err != nil {
		return ""
	}
	n, ok := d.NetworkSettings.Networks[network]
	if !ok || n.IPAddress == "" {
		return ""
	}
	w.mu.Lock()
	if w.addresses == nil {
		w.addresses = map[string]string{}
	}
	// Only serving containers are kept.
	for k := range w.addresses {
		if c, _, _ := strings.Cut(k, "/"); w.servingNameLocked(c) == "" {
			delete(w.addresses, k)
		}
	}
	w.addresses[key] = n.IPAddress
	w.mu.Unlock()
	return n.IPAddress
}

// servingNameLocked returns container if it serves some workload. w.mu is
// held.
func (w *Workloads) servingNameLocked(container string) string {
	for _, c := range w.serving {
		if c == container {
			return c
		}
	}
	return ""
}

func (w *Workloads) ensureImage(ctx context.Context, name, image string) error {
	w.mu.Lock()
	source := w.sources[name]
	w.mu.Unlock()
	return w.EnsureImage(ctx, image, source)
}

// EnsureImage pulls an image the node lacks. source is the registry that has
// it when DokForge built it on another server.
func (w *Workloads) EnsureImage(ctx context.Context, image, source string) error {
	ok, err := w.Runtime.ImageExists(ctx, image)
	if err != nil {
		return fmt.Errorf("inspect image: %w", err)
	}
	if ok {
		return nil
	}
	pullCtx := ctx
	if w.PullTimeout > 0 {
		var cancel context.CancelFunc
		pullCtx, cancel = context.WithTimeout(ctx, w.PullTimeout)
		defer cancel()
	}
	if base, ok := failover.BaseImage(image); ok {
		return w.makeFailoverImage(pullCtx, image, base)
	}
	if !workload.IsBuiltImage(image) {
		return w.pull(pullCtx, image)
	}
	// Built on another server: from its builder's registry, under the name
	// DokForge gave it. See docs/adr/0017-registry.md.
	if source == "" {
		return fmt.Errorf("image %s is not on this server, and no registry has it: the server that built it is gone or is not on the mesh. Build the service again with dok deploy", image)
	}
	remote := source + "/" + strings.TrimPrefix(image, workload.BuiltImageRegistry+"/")
	w.Log.Info("pulling image", "image", remote)
	if err := w.Runtime.PullImage(pullCtx, remote); err != nil {
		return fmt.Errorf("from the builder's registry: %w", err)
	}
	if err := w.Runtime.TagImage(ctx, remote, image); err != nil {
		return err
	}
	if err := w.Runtime.RemoveImage(ctx, remote); err != nil {
		w.Log.Warn("remove the registry tag", "image", remote, "err", err)
	}
	return nil
}

// pull gets an image from its own registry, signed in if there is a saved
// sign-in for it. See docs/adr/0071-registry-sign-ins.md.
func (w *Workloads) pull(ctx context.Context, image string) error {
	login, ok := imageauth.For(w.Desired().Logins, image)
	if !ok {
		w.Log.Info("pulling image", "image", image)
		err := w.Runtime.PullImage(ctx, image)
		if imageauth.Denied(err) {
			return fmt.Errorf("%s refused this image. If it is private, sign in to %[1]s in Settings → Registries and deploy again. If not, check its name (%[2]w)",
				imageauth.Host(image), err)
		}
		return err
	}
	w.Log.Info("pulling image", "image", image, "registry", login.Address, "username", login.Username)
	err := w.Runtime.PullImageAs(ctx, image, login.Header())
	if !imageauth.Denied(err) {
		return err
	}
	// A password that no longer works must not stop a public image.
	if w.Runtime.PullImage(ctx, image) == nil {
		w.Log.Warn("the registry refused the saved sign-in, but gave the image to anyone", "image", image, "registry", login.Address, "err", err)
		return nil
	}
	return fmt.Errorf("%s refused this image to %s, the user of the saved sign-in. Save a new password in Settings → Registries and deploy again, or check the image's name (%w)",
		imageauth.Host(image), login.Username, err)
}

// removeAll stops each container gracefully, then removes it.
func (w *Workloads) removeAll(ctx context.Context, containers []docker.Container) error {
	var errs []error
	for _, c := range containers {
		if c.Running() {
			if err := w.Runtime.StopContainer(ctx, c.ID, w.StopTimeout); err != nil {
				w.Log.Warn("stop container", "container", short(c.ID), "err", err)
			}
		}
		if w.BeforeRemove != nil {
			w.BeforeRemove(ctx, c)
		}
		if err := w.Runtime.RemoveContainer(ctx, c.ID); err != nil {
			errs = append(errs, fmt.Errorf("remove container %s: %w", short(c.ID), err))
		}
	}
	return errors.Join(errs...)
}

// What keeps one app from taking its server down. See
// docs/adr/0057-protecting-the-server.md.
const (
	// AppPidsLimit is how many processes and threads an app may have: far
	// more than one needs, and few enough that others can still start some.
	AppPidsLimit = 4096
	// AppOomScore has the kernel kill apps before DokForge, Docker and SSH
	// when the server runs out of memory, whichever uses more.
	AppOomScore = 500
)

// reservedShares is a container's CPU weight for the CPU reserved for it.
// Docker gives every other one 1024, which counts as a tenth of a core here:
// an app that reserves a whole core gets ten times as much as one that
// reserves none, when both want all they can get.
func reservedShares(millis int64) int64 {
	if millis == 0 {
		return 0 // Docker's default
	}
	return min(max(millis*1024/100, 1024), 262144)
}

// oomScore is an app's score when the kernel looks for something to kill: a
// thousandth of the server's memory a point. An app's reserved memory does
// not count against it, so others are killed first.
func oomScore(reserved, total int64) int {
	if reserved <= 0 || total <= 0 {
		return AppOomScore
	}
	return max(AppOomScore-int(1000*min(reserved, total)/total), 100)
}

// capMemory keeps an app from filling the memory of all apps, unless it was
// promised more. It may still use all of the server's swap, as without a limit.
func (w *Workloads) capMemory(cfg *docker.ContainerConfig, spec workload.Spec) {
	if w.MemoryCeiling == nil {
		return
	}
	ceiling := w.MemoryCeiling(context.Background())
	if ceiling <= 0 || spec.MemoryReserved > ceiling || (spec.MemoryBytes > 0 && spec.MemoryBytes <= ceiling) {
		return
	}
	cfg.HostConfig.Memory, cfg.HostConfig.MemorySwap = ceiling, -1
	if spec.MemoryBytes == 0 {
		cfg.Labels[guard.LabelCeiling] = "true"
	}
}

func (w *Workloads) containerConfig(spec workload.Spec, image, hash string) docker.ContainerConfig {
	cfg := docker.ContainerConfig{
		Image: image,
		Cmd:   spec.Command,

		Entrypoint: spec.Entrypoint,
		User:       spec.User,
		Labels: map[string]string{
			LabelManaged:  "true",
			LabelNode:     w.NodeID,
			LabelWorkload: spec.Name,
			LabelSpecHash: hash,
		},
		HostConfig: docker.HostConfig{
			RestartPolicy: docker.RestartPolicy{Name: "unless-stopped"},
			Memory:        spec.MemoryBytes,
			NanoCPUs:      spec.CPUMillis * 1_000_000,
			PidsLimit:     AppPidsLimit,
			OomScoreAdj:   AppOomScore,

			MemoryReservation: spec.MemoryReserved,
			CPUShares:         reservedShares(spec.CPUReserved),
		},
	}
	if c := spec.Normalized().Container; c != nil {
		cfg.WorkingDir, cfg.Hostname = c.WorkDir, c.Hostname
		for _, name := range slices.Sorted(maps.Keys(c.Hosts)) {
			cfg.HostConfig.ExtraHosts = append(cfg.HostConfig.ExtraHosts, name+":"+c.Hosts[name])
		}
		for _, name := range slices.Sorted(maps.Keys(c.Limits)) {
			cfg.HostConfig.Ulimits = append(cfg.HostConfig.Ulimits, docker.Ulimit{Name: name, Soft: c.Limits[name].Soft, Hard: c.Limits[name].Hard})
		}
		if c.NoNewPrivileges {
			cfg.HostConfig.SecurityOpt = []string{"no-new-privileges:true"}
		}
		cfg.HostConfig.CapDrop, cfg.HostConfig.CapAdd = c.DropCapabilities, c.KeepCapabilities
	}
	if w.CgroupParent != nil {
		cfg.HostConfig.CgroupParent = w.CgroupParent(context.Background())
	}
	if spec.MemoryReserved > 0 && w.MemTotal != nil {
		cfg.HostConfig.OomScoreAdj = oomScore(spec.MemoryReserved, w.MemTotal(context.Background()))
	}
	w.capMemory(&cfg, spec)
	if network, names := w.network(spec.Name); network != "" {
		cfg.HostConfig.NetworkMode = network
		cfg.NetworkingConfig = &docker.NetworkingConfig{EndpointsConfig: map[string]docker.EndpointSettings{
			network: {Aliases: names.Aliases(spec.Name)},
		}}
		// On the mesh, names of the environment's services on other nodes
		// come from the agent's DNS server; the rest it forwards.
		w.mu.Lock()
		m := w.mesh
		w.mu.Unlock()
		if key := w.netKey(spec.Name); key != "" {
			cfg.HostConfig.DNS = []string{m.GetNodeAddress()}
			cfg.HostConfig.DNSSearch = []string{names.Domain}
			cfg.Labels[LabelNet] = key
		}
	}
	for k, v := range spec.ContainerEnv() {
		cfg.Env = append(cfg.Env, k+"="+v)
	}
	sort.Strings(cfg.Env)
	for _, f := range spec.Files {
		cfg.Files = append(cfg.Files, docker.File{Path: f.Path, Content: spec.Env[f.Variable]})
	}

	for _, p := range spec.Normalized().Ports {
		key := strconv.Itoa(p.ContainerPort) + "/" + p.Protocol
		if cfg.ExposedPorts == nil {
			cfg.ExposedPorts = map[string]struct{}{}
			cfg.HostConfig.PortBindings = map[string][]docker.PortBinding{}
		}
		cfg.ExposedPorts[key] = struct{}{}
		cfg.HostConfig.PortBindings[key] = append(cfg.HostConfig.PortBindings[key],
			docker.PortBinding{HostIP: p.HostIP, HostPort: strconv.Itoa(p.HostPort)})
	}
	w.mu.Lock()
	discard := w.discard[spec.Name]
	w.mu.Unlock()
	for _, v := range spec.Volumes {
		m := docker.Mount{
			Type:     "volume",
			Source:   workload.DockerVolumeName(v.Name),
			Target:   v.Path,
			ReadOnly: v.ReadOnly,
		}
		if discard {
			// Docker creates the volume with these labels on first use.
			m.VolumeOptions = &docker.VolumeOptions{Labels: map[string]string{
				LabelManaged: "true", LabelNode: w.NodeID, LabelWorkload: spec.Name, LabelDiscard: "true",
			}}
		}
		cfg.HostConfig.Mounts = append(cfg.HostConfig.Mounts, m)
	}
	return cfg
}

func short(id string) string {
	if len(id) > 12 {
		return id[:12]
	}
	return strings.TrimSpace(id)
}

// MaxLogLines caps the lines Logs returns, and MaxSearchLines the lines a
// search reads; DefaultSearchLines is what it reads when not told.
const (
	MaxLogLines        = 1000
	MaxSearchLines     = 20_000
	DefaultSearchLines = 5000
)

// Logs answers a request for a workload's recent output: its newest
// container's, and, if its last rollout failed, the failed container's kept
// output. A workload this node does not run is an error.
func (w *Workloads) Logs(ctx context.Context, req *agentv1.LogsRequest) (*agentv1.LogsReply, error) {
	name := req.GetWorkload()
	known := false
	for _, spec := range w.Desired().Workloads {
		known = known || spec.Name == name
	}
	if !known {
		return nil, fmt.Errorf("no workload %q on this node", name)
	}
	reader, ok := w.Runtime.(LogReader)
	if !ok {
		return nil, errors.New("the container runtime cannot read logs")
	}
	lines := int(min(max(req.GetLines(), 1), MaxLogLines))
	opts := docker.LogOptions{Tail: lines}
	if s := req.GetSince(); s != "" {
		since, err := time.Parse(time.RFC3339Nano, s)
		if err != nil {
			return nil, fmt.Errorf("since %q is not an RFC 3339 time", s)
		}
		opts.Since = since
	}
	query := strings.ToLower(strings.TrimSpace(req.GetQuery()))
	if query != "" {
		opts.Tail = int(min(req.GetSearchLines(), MaxSearchLines))
		if opts.Tail == 0 {
			opts.Tail = DefaultSearchLines
		}
	}

	out := &agentv1.LogsReply{}
	if deploy, logs, failed := w.FailedLogs(name); failed {
		out.FailedDeploy, out.FailedLogs = deploy, logs
	}
	cs, err := w.Runtime.ListContainers(ctx, map[string]string{LabelNode: w.NodeID, LabelWorkload: name})
	if err != nil {
		return nil, err
	}
	// The serving container if there is one, else any, preferring one
	// that runs.
	var pick *docker.Container
	serving := w.Serving(name)
	for i := range cs {
		c := &cs[i]
		if serving != "" && slices.Contains(c.Names, "/"+serving) {
			pick = c
			break
		}
		if pick == nil || (!pick.Running() && c.Running()) {
			pick = c
		}
	}
	if pick == nil {
		return out, nil
	}
	logs, err := reader.Logs(ctx, pick.ID, opts)
	if err != nil {
		return nil, err
	}
	out.Logs, out.ContainerState = filterLogs(logs, opts.Since, query, lines), pick.State
	if serving != "" && w.Sleep.Asleep(name, serving) {
		out.ContainerState = "asleep"
	}
	return out, nil
}

// ErrNotRunning is returned for a shell into a workload with no running
// container on this node.
var ErrNotRunning = errors.New("the service has no running container on this server")

// RunningContainer returns the ID of a workload's running container: the
// one serving it, if it runs, else the newest that runs.
func (w *Workloads) RunningContainer(ctx context.Context, name string) (string, error) {
	cs, err := w.Runtime.ListContainers(ctx, map[string]string{LabelNode: w.NodeID, LabelWorkload: name})
	if err != nil {
		return "", err
	}
	serving := w.Serving(name)
	var pick *docker.Container
	for i := range cs {
		c := &cs[i]
		if !c.Running() {
			continue
		}
		if serving != "" && slices.Contains(c.Names, "/"+serving) {
			return c.ID, nil
		}
		if pick == nil || c.Created > pick.Created {
			pick = c
		}
	}
	if pick == nil {
		return "", ErrNotRunning
	}
	return pick.ID, nil
}

// filterLogs keeps the lines after since (Docker's since is inclusive) that
// contain query, and of those the last max. Each line starts with its time.
func filterLogs(logs string, since time.Time, query string, max int) string {
	if since.IsZero() && query == "" {
		return logs
	}
	var kept []string
	for line := range strings.SplitAfterSeq(logs, "\n") {
		if line == "" {
			continue
		}
		if !since.IsZero() {
			stamp, _, _ := strings.Cut(line, " ")
			if t, err := time.Parse(time.RFC3339Nano, stamp); err == nil && !t.After(since) {
				continue
			}
		}
		if query != "" && !strings.Contains(strings.ToLower(line), query) {
			continue
		}
		kept = append(kept, line)
	}
	if len(kept) > max {
		kept = kept[len(kept)-max:]
	}
	return strings.Join(kept, "")
}

// JobConfig returns how to make a container for a one-off run of a desired
// workload, such as a cron run: its image, variables, volumes, network and
// limits, with no published ports, no network names, no health check and no
// restarts. It pulls the image if the node lacks it. With serving, the image
// is that of the container serving the workload, for a run whose new version
// may not be run: see docs/adr/0048-pre-deploy-command.md. The workload is
// read from desired, the state the run was started by, not from the newest.
func (w *Workloads) JobConfig(ctx context.Context, desired Desired, name string, serving bool) (docker.ContainerConfig, error) {
	var spec *workload.Spec
	for _, s := range desired.Workloads {
		if s.Name == name {
			spec = &s
			break
		}
	}
	if spec == nil {
		return docker.ContainerConfig{}, fmt.Errorf("%s is not deployed on this server", name)
	}
	if err := spec.MissingFile(); err != nil {
		return docker.ContainerConfig{}, err
	}
	if serving && spec.Site == nil { // of a website's, none runs
		image, err := w.servingImage(ctx, *spec)
		if err != nil {
			return docker.ContainerConfig{}, err
		}
		return w.jobConfig(*spec, image), nil
	}
	image := workload.NormalizeImage(spec.Image)
	if err := w.ensureImage(ctx, name, image); err != nil {
		return docker.ContainerConfig{}, fmt.Errorf("image %s: %w", image, err)
	}
	return w.jobConfig(*spec, image), nil
}

// servingImage is the image of the container serving a workload, by its ID:
// the name may since have been given to another image, as a tag that was
// pushed again. A container that has stopped still says what ran.
func (w *Workloads) servingImage(ctx context.Context, spec workload.Spec) (string, error) {
	cs, err := w.Runtime.ListContainers(ctx, map[string]string{LabelManaged: "true", LabelNode: w.NodeID, LabelWorkload: spec.Name})
	if err != nil {
		return "", fmt.Errorf("list containers: %w", err)
	}
	if len(cs) == 0 {
		return "", fmt.Errorf("the pre-deploy command of %s has not succeeded, and no earlier version is on this server to run", spec.Name)
	}
	name := w.Serving(spec.Name)
	if name == "" {
		name = servingContainer(spec.Hash(), cs)
	}
	pick := slices.MaxFunc(cs, func(a, b docker.Container) int { return cmp.Compare(a.Created, b.Created) })
	for _, c := range cs {
		if c.Name() == name {
			pick = c
		}
	}
	return cmp.Or(pick.ImageID, pick.Image), nil
}

// jobConfig is JobConfig of a given spec, with its image already here.
func (w *Workloads) jobConfig(spec workload.Spec, image string) docker.ContainerConfig {
	cfg := w.containerConfig(spec, image, "")
	cfg.Labels = map[string]string{LabelNode: w.NodeID}
	cfg.Entrypoint = spec.JobEntrypoint()
	cfg.ExposedPorts, cfg.HostConfig.PortBindings = nil, nil
	cfg.HostConfig.RestartPolicy = docker.RestartPolicy{Name: "no"}
	if cfg.NetworkingConfig != nil {
		for n := range cfg.NetworkingConfig.EndpointsConfig {
			cfg.NetworkingConfig.EndpointsConfig[n] = docker.EndpointSettings{}
		}
	}
	return cfg
}
