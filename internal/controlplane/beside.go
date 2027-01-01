package controlplane

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/backup"
	"github.com/Disdemon/DokForge/internal/beside"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/workload"
)

// Sharing a server with another platform. See
// docs/adr/0120-beside-another-platform.md.

const (
	// portsTimeout is how long the ports may take to change hands.
	portsTimeout = 2 * time.Minute
	// portsReport is how long the node may take to say so by itself.
	portsReport = 30 * time.Second
	// maxBeside bounds the domains a node may report of another platform.
	maxBeside = 1000
)

// copyPoll is how often a node is asked how a copy of files does; tests shorten
// it.
var copyPoll = 2 * time.Second

// NodeBeside is the other platform on a node.
type NodeBeside struct {
	// Platform is dokploy or coolify, and Title its name.
	Platform string `json:"platform"`
	Title    string `json:"title"`
	// Ports is set when DokForge has ports 80 and 443, and the other
	// platform's proxy is stopped.
	Ports bool `json:"ports"`
	// Moving is set while the ports change hands, and Failed says why the last
	// time did not work.
	Moving bool   `json:"moving,omitempty"`
	Failed string `json:"failed,omitempty"`
	// Domains are those of DokForge's on this server while the other one has
	// the ports.
	Domains []BesideDomain `json:"domains"`
	// Others are the domains only the other platform has: nobody reaches them
	// once DokForge has the ports.
	Others []string `json:"others"`
	// PlainHTTP are domains of DokForge's whose visitors come without HTTPS
	// there. DokForge sends them on to HTTPS once it has the ports.
	PlainHTTP []string `json:"plain_http,omitempty"`
	// LostPaths are paths of DokForge's domains that another app there
	// answers, and none here. They come with the domain.
	LostPaths []string `json:"lost_paths,omitempty"`
	// AlsoLost is what else the other proxy does and DokForge's will not.
	AlsoLost []string `json:"also_lost,omitempty"`
	// NewCertificates are domains that need a new certificate when DokForge
	// takes the ports.
	NewCertificates []string `json:"new_certificates,omitempty"`
	// Off is that the other platform is turned off: nothing of it runs.
	Off bool `json:"off,omitempty"`
	// Message is why visitors do not reach DokForge, if they do not.
	Message string `json:"message,omitempty"`
}

// NodeFormer is a platform that was on a node and was deleted.
type NodeFormer struct {
	Platform string `json:"platform"`
	Title    string `json:"title"`
	// Kept is what was left of it on purpose.
	Kept []string `json:"kept"`
}

func nodeFormer(p *agentv1.ProxyStatus) *NodeFormer {
	b := p.GetBeside()
	if !b.GetGone() {
		return nil
	}
	return &NodeFormer{Platform: b.GetPlatform(), Title: platformTitle(b.GetPlatform()), Kept: append([]string{}, b.GetKept()...)}
}

// BesideDomain is a domain on a server shared with another platform.
type BesideDomain struct {
	Host string `json:"host"`
	// Here is that its visitors come to DokForge.
	Here bool `json:"here"`
	// Switched is that someone chose that, and can undo it.
	Switched bool `json:"switched,omitempty"`
	// NoCertificate is that the other platform has none for it, so browsers
	// warn.
	NoCertificate bool `json:"no_certificate,omitempty"`
}

func platformTitle(id string) string {
	for _, p := range beside.Platforms {
		if p.ID == id {
			return p.Title
		}
	}
	return id
}

// cleanBeside keeps what a node reports of the other platform readable.
func cleanBeside(b *agentv1.BesideStatus) {
	if b == nil {
		return
	}
	b.Platform, b.Message = clean(b.GetPlatform()), cleanMessage(b.GetMessage())
	for _, list := range []*[]string{&b.Here, &b.There, &b.Others, &b.WithoutCertificate} {
		*list = (*list)[:min(len(*list), maxBeside)]
		*list = slices.DeleteFunc(*list, func(h string) bool { return state.ValidateDomain(h) != nil })
	}
	for _, list := range []*[]string{&b.PlainHttp, &b.LostPaths, &b.AlsoLost, &b.NewCertificates, &b.Kept} {
		*list = cleanList(*list)
	}
}

// cleanList keeps what a node names readable, and not too much of it.
func cleanList(list []string) []string {
	list = list[:min(len(list), maxBeside)]
	for i := range list {
		list[i] = clean(list[i])
	}
	return list
}

func nodeBeside(p *agentv1.ProxyStatus, switched []string) *NodeBeside {
	b := p.GetBeside()
	if b == nil || b.GetGone() {
		return nil
	}
	out := &NodeBeside{Platform: b.GetPlatform(), Title: platformTitle(b.GetPlatform()), Ports: b.GetPorts(), Domains: []BesideDomain{},
		Others: append([]string{}, b.GetOthers()...), PlainHTTP: b.GetPlainHttp(), LostPaths: b.GetLostPaths(), AlsoLost: b.GetAlsoLost(),
		NewCertificates: b.GetNewCertificates(), Off: b.GetOff(), Message: b.GetMessage()}
	for _, h := range b.GetHere() {
		out.Domains = append(out.Domains, BesideDomain{Host: h, Here: true, Switched: slices.Contains(switched, h),
			NoCertificate: slices.Contains(b.GetWithoutCertificate(), h)})
	}
	for _, h := range b.GetThere() {
		out.Domains = append(out.Domains, BesideDomain{Host: h})
	}
	slices.SortFunc(out.Domains, func(a, b BesideDomain) int { return strings.Compare(a.Host, b.Host) })
	return out
}

// besideNode returns a node that shares its server.
func (cp *ControlPlane) besideNode(ctx context.Context, nodeID string) (NodeStatus, error) {
	n, err := cp.store.GetNode(ctx, nodeID)
	if err != nil {
		return NodeStatus{}, storeErr(err)
	}
	st := cp.nodeStatus(n)
	if st.Beside == nil {
		return NodeStatus{}, invalidArg("DokForge does not share this server with another platform")
	}
	return st, nil
}

// SwitchDomain has the visitors of a domain come to DokForge, or go to the
// other platform on the server again.
func (cp *ControlPlane) SwitchDomain(ctx context.Context, nodeID, host string, here bool) (NodeStatus, error) {
	st, err := cp.besideNode(ctx, nodeID)
	if err != nil {
		return NodeStatus{}, err
	}
	host = strings.ToLower(strings.TrimSpace(host))
	i := slices.IndexFunc(st.Beside.Domains, func(d BesideDomain) bool { return d.Host == host })
	switch {
	case st.Beside.Ports:
		return NodeStatus{}, &conflictMessage{fmt.Sprintf("DokForge has the ports of this server, so every domain leads to it. Give them back to %s first", st.Beside.Title)}
	case i < 0:
		// Also while its app is stopped, as it is for a copy of its files.
		return NodeStatus{}, &conflictMessage{fmt.Sprintf("no app that runs in DokForge on this server has the domain %s. If it is starting, try again in a moment", host)}
	case !here && st.Beside.Domains[i].Here && !st.Beside.Domains[i].Switched:
		return NodeStatus{}, invalidArg("%s does not have the domain %s, so it cannot answer there", st.Beside.Title, host)
	case cp.oldMoves.get(nodeID) != nil:
		return NodeStatus{}, cp.oldMoves.busy(nodeID)
	}
	if !here {
		if err := cp.movedHost(ctx, nodeID, host); err != nil {
			return NodeStatus{}, err
		}
	}
	change, err := cp.store.SwitchDomain(ctx, nodeID, host, here)
	if err != nil {
		return NodeStatus{}, storeErr(err)
	}
	cp.notify(change)
	cp.emitNode(EventNode, nodeID)
	cp.log.Info("domain switched on a shared server", "node_id", nodeID, "domain", host, "here", here)
	n, err := cp.store.GetNode(ctx, nodeID)
	if err != nil {
		return NodeStatus{}, storeErr(err)
	}
	return cp.nodeStatus(n), nil
}

// portMoves are the nodes whose ports change hands now, and why it failed the
// last time.
type portMoves struct {
	mu     sync.Mutex
	moving map[string]bool
	failed map[string]string
}

// begin says whether the node's ports may change hands now.
func (m *portMoves) begin(node string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.moving[node] {
		return false
	}
	if m.moving == nil {
		m.moving, m.failed = map[string]bool{}, map[string]string{}
	}
	m.moving[node] = true
	delete(m.failed, node)
	return true
}

func (m *portMoves) end(node, failed string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.moving, node)
	if failed != "" {
		m.failed[node] = failed
	}
}

// on adds them to what is told of a node.
func (m *portMoves) on(node string, b *NodeBeside) *NodeBeside {
	if b != nil {
		m.mu.Lock()
		defer m.mu.Unlock()
		b.Moving, b.Failed = m.moving[node], m.failed[node]
	}
	return b
}

// TakePorts has DokForge take ports 80 and 443 from the other platform on a
// server, or give them back. It returns before that begins: whoever asked may
// come through the very proxy that stops.
func (cp *ControlPlane) TakePorts(ctx context.Context, nodeID string, take bool) (NodeStatus, error) {
	st, err := cp.besideNode(ctx, nodeID)
	if err != nil {
		return NodeStatus{}, err
	}
	switch {
	case !st.Connected:
		return NodeStatus{}, unavailableError{"the server is not connected"}
	case st.Beside.Off && !take:
		return NodeStatus{}, &conflictMessage{fmt.Sprintf("%s is turned off, so its proxy would reach nothing. Turn it on first", st.Beside.Title)}
	case st.Beside.Ports == take:
		return NodeStatus{}, &conflictMessage{"the ports are there already"}
	case cp.oldMoves.get(nodeID) != nil:
		return NodeStatus{}, cp.oldMoves.busy(nodeID)
	case !cp.ports.begin(nodeID):
		return NodeStatus{}, &conflictMessage{"the ports are changing hands right now"}
	}
	ctx = context.WithoutCancel(ctx)
	go func() {
		// The answer has to get through first.
		time.Sleep(cp.portsAfter)
		failed := ""
		if !cp.pass(func() {
			if err := cp.takePorts(ctx, nodeID, take); err != nil {
				failed = cleanMessage(err.Error())
				cp.log.Warn("the ports did not change hands on a shared server", "node_id", nodeID, "err", err)
			}
		}) {
			failed = "DokForge made a mistake, which its log describes. Look who has the ports now before you try again"
		}
		cp.ports.end(nodeID, failed)
		cp.emitNode(EventNode, nodeID)
	}()
	st.Beside.Moving, st.Beside.Failed = true, ""
	cp.emitNode(EventNode, nodeID)
	return st, nil
}

// takePorts returns once the ports have changed hands and the node says so.
func (cp *ControlPlane) takePorts(ctx context.Context, nodeID string, take bool) error {
	rep, err := cp.requests.askWithin(ctx, nodeID, &agentv1.WatchRequestsResponse{
		Request: &agentv1.WatchRequestsResponse_TakePorts{TakePorts: &agentv1.TakePortsRequest{Back: !take}}}, portsTimeout)
	if err == nil && rep.GetError() != "" {
		err = errors.New(cleanMessage(rep.GetError()))
	}
	if err != nil {
		return err
	}
	cp.log.Info("ports changed hands on a shared server", "node_id", nodeID, "dokforge", take)
	for end := time.Now().Add(portsReport); cp.reports.last(nodeID).GetProxy().GetBeside().GetPorts() != take && time.Now().Before(end); {
		time.Sleep(200 * time.Millisecond)
	}
	return nil
}

// oldApp is where a service's data is at the other platform on its server, or
// nil when it cannot be copied from there.
func (cp *ControlPlane) oldApp(ctx context.Context, svc state.Service) (*state.Origin, error) {
	o, err := cp.store.OriginOf(ctx, svc.ID)
	if errors.Is(err, state.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if svc.Database != nil && svc.Database.KeepsFiles() || svc.Database == nil && len(svc.Spec.Volumes) == 0 {
		return nil, nil
	}
	return &o, nil
}

// askOld asks a node about an app of the other platform on it.
func (cp *ControlPlane) askOld(ctx context.Context, node string, req *agentv1.OldAppRequest) (*agentv1.OldAppReply, error) {
	return cp.askOldWithin(ctx, node, req, RequestTimeout)
}

func (cp *ControlPlane) askOldWithin(ctx context.Context, node string, req *agentv1.OldAppRequest, within time.Duration) (*agentv1.OldAppReply, error) {
	rep, err := cp.requests.askWithin(ctx, node, &agentv1.WatchRequestsResponse{Request: &agentv1.WatchRequestsResponse_OldApp{OldApp: req}}, within)
	if err != nil {
		return nil, err
	}
	if rep.GetError() != "" {
		return nil, &oldSaid{cleanMessage(rep.GetError())}
	}
	if rep.GetOldApp() == nil {
		return nil, errOldAgent
	}
	return rep.GetOldApp(), nil
}

// CopyOld replaces a service's data with that of the app it was at the other
// platform on its server: a database's through its own tools, another
// service's as files. It returns once the copy has begun.
func (cp *ControlPlane) CopyOld(ctx context.Context, project, env, name string) (DataCopy, error) {
	svc, err := cp.store.GetService(ctx, project, env, name)
	if err != nil {
		return DataCopy{}, storeErr(err)
	}
	if on := cp.oldMoves.get(svc.NodeID); on != nil && on.of(svc.Project, svc.Environment, svc.Name) {
		return DataCopy{}, on.busy()
	}
	return cp.copyOld(ctx, project, env, name)
}

func (cp *ControlPlane) copyOld(ctx context.Context, project, env, name string) (DataCopy, error) {
	svc, err := cp.store.GetService(ctx, project, env, name)
	if err != nil {
		return DataCopy{}, storeErr(err)
	}
	o, err := cp.oldApp(ctx, svc)
	switch {
	case err != nil:
		return DataCopy{}, err
	case o == nil:
		return DataCopy{}, invalidArg("%s has no data at another platform on its server", name)
	case svc.NodeID != o.NodeID:
		return DataCopy{}, &conflictMessage{fmt.Sprintf("%s runs on another server than the old one. Move it to that server first", name)}
	}
	title := platformTitle(o.Platform)
	req := func(a agentv1.OldAppRequest_Action) *agentv1.OldAppRequest {
		return &agentv1.OldAppRequest{Action: a, Name: o.Name, Part: o.Part, Workload: svc.WorkloadName()}
	}
	if svc.Database != nil {
		return cp.startCopy(ctx, svc, title, cp.noted(svc, func(ctx context.Context) (string, string) {
			at, err := cp.askOld(ctx, o.NodeID, req(agentv1.OldAppRequest_ACTION_REACH))
			if err != nil {
				return CopyFailed, "Nothing here changed: " + err.Error()
			}
			defer func() {
				leave := req(agentv1.OldAppRequest_ACTION_LEAVE)
				leave.Network = at.GetNetwork()
				if _, err := cp.askOld(context.WithoutCancel(ctx), o.NodeID, leave); err != nil {
					cp.log.Warn("a database is still on the other platform's network", "service", svc.Label(), "err", err)
				}
			}()
			// It has the old one's credentials.
			command, input, err := backup.CopyCommand(svc.Database.Engine, backup.Source{Host: at.GetAddress(), Port: svc.Database.Port()})
			if err != nil {
				return CopyFailed, err.Error()
			}
			return cp.copyData(ctx, svc, command, input, "")
		}))
	}
	copying := req(agentv1.OldAppRequest_ACTION_COPY)
	w := svc.Workload()
	for i, v := range svc.Spec.Volumes {
		copying.Folders = append(copying.Folders, &agentv1.OldFolder{Path: v.Path, Volume: workload.DockerVolumeName(w.Volumes[i].Name)})
	}
	return cp.startCopy(ctx, svc, title, cp.noted(svc, func(ctx context.Context) (string, string) {
		if _, err := cp.askOld(ctx, o.NodeID, copying); err != nil {
			return CopyFailed, "Nothing here changed: " + err.Error()
		}
		t := time.NewTicker(copyPoll)
		defer t.Stop()
		for lost := 0; ; {
			select {
			case <-ctx.Done():
				return CopyFailed, "It takes longer than " + fmt.Sprint(int(copyTimeout.Hours())) + " hours."
			case <-t.C:
			}
			p, err := cp.askOld(ctx, o.NodeID, req(agentv1.OldAppRequest_ACTION_PROGRESS))
			switch {
			case err != nil:
				// The server may be back in a moment.
				if lost++; lost > 60 {
					return CopyFailed, "The server does not say how it went: " + err.Error() + ". Copy them again."
				}
			case p.GetState() == CopyRunning:
				lost = 0
			case p.GetState() == CopySucceeded:
				return CopySucceeded, cleanMessage(p.GetMessage())
			default:
				return CopyFailed, cmp.Or(cleanMessage(p.GetMessage()), "The server's agent restarted meanwhile. Copy them again.")
			}
		}
	}))
}

// noted remembers that the data came over, for when the other platform is
// deleted.
func (cp *ControlPlane) noted(svc state.Service, run func(context.Context) (string, string)) func(context.Context) (string, string) {
	return func(ctx context.Context) (string, string) {
		status, message := run(ctx)
		if status == CopySucceeded {
			if err := cp.store.SetCopied(context.WithoutCancel(ctx), svc.ID, message, cp.now()); err != nil {
				cp.log.Warn("that the data was copied is not kept", "service", svc.Label(), "err", err)
			}
		}
		return status, message
	}
}

// besideOrigin records what a service was at the other platform on its server.
func (cp *ControlPlane) besideOrigin(ctx context.Context, m *moving, service, part string) {
	if m.node == "" || len(m.it.Hosts) == 0 {
		return
	}
	svc, err := cp.store.GetService(ctx, m.project, m.env, service)
	if err == nil {
		err = cp.store.SetOrigin(ctx, svc.ID, state.Origin{NodeID: m.node, Platform: m.platform, Name: m.it.Hosts[0], Part: part}, cp.now())
	}
	if err != nil {
		cp.log.Warn("where a service came from is not kept", "service", service, "err", err)
		return
	}
	if (svc.Database != nil || len(svc.Spec.Volumes) > 0) && svc.NodeID != m.node {
		m.note("%s started on another server, so its data cannot be copied yet. Move it to the server the old one is on first", service)
	}
}
