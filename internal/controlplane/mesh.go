package controlplane

import (
	"context"
	"maps"
	"net"
	"net/netip"
	"slices"
	"strconv"

	"google.golang.org/grpc/peer"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/mesh"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/workload"
)

// The WireGuard mesh between nodes. See docs/adr/0016-mesh.md.

// meshInfo records what an agent said about its mesh: its key, and where
// other nodes reach it. Without an endpoint of its own, that is the address
// the agent connects from, or dokd's own address for an agent on dokd's
// server.
func (cp *ControlPlane) meshInfo(ctx context.Context, nodeID string, info *agentv1.NodeInfo) {
	key := info.GetMeshPublicKey()
	if key == "" {
		return
	}
	endpoint := info.GetMeshEndpoint()
	if endpoint == "" {
		endpoint = cp.observedEndpoint(ctx)
	}
	bumped, err := cp.store.SetNodeMesh(ctx, nodeID, key, endpoint, cp.mesh.MaxNodes())
	if err != nil {
		cp.log.Warn("mesh: record the node's key", "node_id", nodeID, "err", err)
		return
	}
	if len(bumped) > 0 {
		cp.log.Info("mesh: node joined or moved", "node_id", nodeID, "endpoint", endpoint)
	}
	for _, id := range bumped {
		cp.hub.notify(id)
	}
}

// observedEndpoint is the WireGuard endpoint of the agent on the other end of
// a call.
func (cp *ControlPlane) observedEndpoint(ctx context.Context) string {
	host := ""
	if p, ok := peer.FromContext(ctx); ok && p.Addr != nil {
		if ap, err := netip.ParseAddrPort(p.Addr.String()); err == nil {
			if a := ap.Addr().Unmap(); !a.IsLoopback() && !a.IsUnspecified() {
				host = a.String()
			}
		}
	}
	if host == "" {
		// The agent is on dokd's own server: others reach it where they
		// reach dokd.
		h, _, err := net.SplitHostPort(cp.agentEndpoint)
		if err != nil || h == "" || h == "localhost" {
			return ""
		}
		if a, err := netip.ParseAddr(h); err == nil && a.IsLoopback() {
			return ""
		}
		host = h
	}
	return net.JoinHostPort(host, strconv.Itoa(cp.meshPort))
}

// fromHere reports whether the other end of a call is on this machine.
func fromHere(ctx context.Context) bool {
	p, ok := peer.FromContext(ctx)
	if !ok || p.Addr == nil {
		return false
	}
	ap, err := netip.ParseAddrPort(p.Addr.String())
	return err == nil && ap.Addr().Unmap().IsLoopback()
}

// meshState adds the mesh to a node's desired state: its peers, and a
// network for each environment it runs, with the names of that environment's
// services on other nodes. Workloads learn their network. passing are the
// services that moved away whose requests the node passes on.
func (cp *ControlPlane) meshState(ctx context.Context, doc *agentv1.DesiredState, services, passing []state.Service) error {
	for i, svc := range nonEmptyImages(services) {
		doc.Workloads[i].Service = svc.MeshName()
		doc.Workloads[i].Domain = state.MeshDomain(svc.Project, svc.Environment)
	}
	if err := cp.failoverState(ctx, doc); err != nil {
		return err
	}
	view, bumped, err := cp.store.NodeMesh(ctx, doc.GetNodeId())
	if err != nil {
		return err
	}
	for _, id := range bumped {
		cp.hub.notify(id)
	}
	if view.Self.Index < 0 {
		return nil
	}
	p := cp.mesh
	m := &agentv1.Mesh{
		Cidr:        p.CIDR(),
		NodeCidr:    p.NodeCIDR(view.Self.Index),
		NodeAddress: p.NodeAddress(view.Self.Index),
		ListenPort:  uint32(cp.meshPort), //nolint:gosec // checked at the start
	}
	for _, n := range view.Nodes {
		m.Peers = append(m.Peers, &agentv1.MeshPeer{NodeId: n.ID, PublicKey: n.Key, Endpoint: n.Endpoint, Cidr: p.NodeCIDR(n.Index)})
	}
	networks := map[string]string{} // environment ID -> network name
	for _, e := range view.Environments {
		net := &agentv1.MeshNetwork{
			Name:   mesh.NetworkName(e.Project, e.Environment),
			Subnet: p.Subnet(view.Self.Index, e.Slot),
			Bridge: mesh.Bridge(e.Slot),
			Domain: state.MeshDomain(e.Project, e.Environment),
		}
		for _, peer := range e.Peers {
			net.PeerSubnets = append(net.PeerSubnets, p.Subnet(peer.Index, peer.Slot))
		}
		for _, r := range e.Remote {
			if a := cp.reports.address(r.NodeID, r.Workload); a != "" {
				net.Records = append(net.Records, &agentv1.MeshRecord{Name: r.Name, Address: a})
				if r.Subdomains {
					net.Records = append(net.Records, &agentv1.MeshRecord{Name: "*." + r.Name, Address: a})
				}
			}
		}
		m.Networks = append(m.Networks, net)
		networks[state.MeshDomain(e.Project, e.Environment)] = net.Name
	}
	for _, w := range doc.Workloads {
		w.Network = networks[w.GetDomain()]
	}
	acmePeers(doc, append(slices.Clone(services), passing...), view, p)
	moveAddresses(doc, view, p)
	m.PublicPorts = publicPorts(services)
	doc.Mesh = m
	return cp.registryState(ctx, doc, view)
}

// registryState says where each image DokForge built is pulled from, and
// which images a builder's registry keeps. See docs/adr/0017-registry.md.
func (cp *ControlPlane) registryState(ctx context.Context, doc *agentv1.DesiredState, view state.MeshView) error {
	index := map[string]int{doc.GetNodeId(): view.Self.Index}
	for _, n := range view.Nodes {
		index[n.ID] = n.Index
	}
	var images []string
	for _, w := range doc.Workloads {
		if workload.IsBuiltImage(w.GetImage()) {
			images = append(images, w.GetImage())
		}
	}
	for _, mv := range doc.Moves {
		if workload.IsBuiltImage(mv.GetImage()) {
			images = append(images, mv.GetImage())
		}
	}
	builders, err := cp.store.BuildNodes(ctx, images)
	if err != nil {
		return err
	}
	for _, w := range doc.Workloads {
		if i, ok := index[builders[w.GetImage()]]; ok {
			w.ImageSource = mesh.RegistryAddress(cp.mesh.NodeAddress(i))
		}
	}
	for _, mv := range doc.Moves {
		if i, ok := index[builders[mv.GetImage()]]; ok {
			mv.ImageSource = mesh.RegistryAddress(cp.mesh.NodeAddress(i))
		}
	}
	if doc.Builder != nil {
		keep, err := cp.store.RegistryKeep(ctx, doc.GetNodeId())
		if err != nil {
			return err
		}
		names, err := cp.store.WorkloadNames(ctx)
		if err != nil {
			return err
		}
		doc.Builder.KeepImages, doc.Builder.Existing = keep, &agentv1.ExistingWorkloads{Names: names}
	}
	return nil
}

// nonEmptyImages are the services desiredState makes workloads of, in the
// same order.
func nonEmptyImages(services []state.Service) []state.Service {
	out := make([]state.Service, 0, len(services))
	for _, svc := range services {
		if svc.Spec.Image != "" {
			out = append(out, svc)
		}
	}
	return out
}

// meshAddressesChanged tells the nodes that share an environment with a node
// when the address of one of its workloads changed, so their DNS follows.
// before are the addresses known until now.
func (cp *ControlPlane) meshAddressesChanged(ctx context.Context, nodeID string, before map[string]string) {
	now := cp.reports.addressesOf(nodeID)
	if maps.Equal(before, now) {
		return
	}
	if err := cp.store.SaveAddresses(ctx, nodeID, now); err != nil {
		cp.log.Warn("mesh: record where workloads are reached", "node_id", nodeID, "err", err)
	}
	ids, err := cp.store.MeshNeighbours(ctx, nodeID)
	if err != nil {
		cp.log.Warn("mesh: find the nodes to tell", "node_id", nodeID, "err", err)
		return
	}
	for _, id := range ids {
		if _, err := cp.UpdateDesiredState(ctx, id); err != nil {
			cp.log.Warn("mesh: tell a node", "node_id", id, "err", err)
		}
	}
}

// refreshVariables deploys services whose variables DokForge changed with an
// upgrade, such as private host names moving to the mesh.
func (cp *ControlPlane) refreshVariables(ctx context.Context) {
	change, err := cp.store.RefreshResolved(ctx, "DokForge updated its variables", cp.now())
	if err != nil {
		cp.log.Error("refresh variables", "err", err)
		return
	}
	if len(change.Nodes) > 0 {
		cp.log.Info("services redeployed with updated variables", "nodes", len(change.Nodes))
	}
	cp.notify(change)
}

// acmePeers gives each route of a service that several nodes serve the edge proxies of
// the other nodes that serve it, by their address on the environment's
// network. See docs/adr/0034-replicas.md.
func acmePeers(doc *agentv1.DesiredState, services []state.Service, view state.MeshView, p mesh.Plan) {
	subnets := map[string]map[string]string{} // mesh domain -> node -> subnet
	for _, e := range view.Environments {
		d := state.MeshDomain(e.Project, e.Environment)
		subnets[d] = map[string]string{}
		for _, peer := range e.Peers {
			subnets[d][peer.NodeID] = p.Subnet(peer.Index, peer.Slot)
		}
	}
	byWorkload := map[string]state.Service{}
	for _, svc := range services {
		if len(servedBy(svc)) > 1 {
			byWorkload[svc.WorkloadName()] = svc
		}
	}
	for _, r := range doc.Routes {
		svc, ok := byWorkload[r.GetWorkload()]
		if !ok {
			continue
		}
		domain := state.MeshDomain(svc.Project, svc.Environment)
		for _, id := range servedBy(svc) {
			if id == doc.GetNodeId() {
				continue
			}
			sub, ok := subnets[domain][id]
			if !ok {
				continue
			}
			if a, err := mesh.ProxyAddress(sub); err == nil && !slices.Contains(r.AcmePeers, a) {
				r.AcmePeers = append(r.AcmePeers, a)
			}
		}
	}
}
