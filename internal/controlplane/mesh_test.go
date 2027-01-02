package controlplane

import (
	"context"
	"crypto/x509"
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/jointoken"
	"github.com/Disdemon/DokForge/internal/pki"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/workload"
)

const (
	keyA = "YWFhYWFhYWFhYWFhYWFhYWFhYWFhYWFhYWFhYWFhYWE="
	keyB = "YmJiYmJiYmJiYmJiYmJiYmJiYmJiYmJiYmJiYmJiYmI="
)

func enrollTestNode(t *testing.T, cp *ControlPlane, id string) {
	t.Helper()
	ctx := context.Background()
	now := time.Now()
	if err := cp.store.AddJoinToken(ctx, state.JoinToken{ID: "tok-" + id, SecretHash: jointoken.HashSecret("s"), CreatedAt: now,
		ExpiresAt: now.Add(time.Hour), UsesLeft: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.store.EnrollNode(ctx, "tok-"+id, "s", now, state.Node{ID: id, EnrolledAt: now}); err != nil {
		t.Fatal(err)
	}
}

func fromAddr(addr string) context.Context {
	return peer.NewContext(context.Background(), &peer.Peer{Addr: &net.TCPAddr{IP: net.ParseIP(addr), Port: 40000}})
}

func TestMeshState(t *testing.T) {
	cp := newControlPlane(t, nil)
	ctx := context.Background()
	enrollTestNode(t, cp, "node-a")
	enrollTestNode(t, cp, "node-b")
	// node-a is on dokd's server; node-b dials in from its own address.
	cp.meshInfo(fromAddr("127.0.0.1"), "node-a", &agentv1.NodeInfo{MeshPublicKey: keyA})
	cp.meshInfo(fromAddr("203.0.113.2"), "node-b", &agentv1.NodeInfo{MeshPublicKey: keyB})

	for _, s := range []struct{ name, node string }{{"web", "node-a"}, {"db", "node-b"}} {
		if _, err := cp.PutService(ctx, "default", "", workload.Spec{Name: s.name, Image: "nginx:1.27"}, state.ServiceOptions{PinnedNode: s.node}); err != nil {
			t.Fatal(err)
		}
	}
	docFor := func(id string) *agentv1.DesiredState {
		t.Helper()
		node, services, err := cp.store.NodeServices(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		doc := desiredState(node, services, nil, nil, "")
		if err := cp.meshState(ctx, doc, services, nil); err != nil {
			t.Fatal(err)
		}
		return doc
	}
	docFor("node-b") // gives node-b its network, so node-a sees it

	// node-b serves db at an address: node-a is told.
	genA := mustNode(t, cp, "node-a").Generation
	report := &agentv1.ReportStatusRequest{Workloads: []*agentv1.WorkloadStatus{{Name: "default-db", Address: "10.240.16.66"}}}
	before := cp.reports.addressesOf("node-b")
	cp.reports.set("node-b", report, time.Now())
	cp.meshAddressesChanged(ctx, "node-b", before)
	if g := mustNode(t, cp, "node-a").Generation; g <= genA {
		t.Fatalf("node-a not told of db's address: generation %d", g)
	}

	doc := docFor("node-a")
	m := doc.GetMesh()
	if m.GetCidr() != "10.240.0.0/12" || m.GetNodeCidr() != "10.240.0.0/20" || m.GetNodeAddress() != "10.240.0.1" || m.GetListenPort() != 51820 {
		t.Fatalf("mesh %v", m)
	}
	if p := m.GetPeers(); len(p) != 1 || p[0].GetPublicKey() != keyB || p[0].GetEndpoint() != "203.0.113.2:51820" || p[0].GetCidr() != "10.240.16.0/20" {
		t.Fatalf("peers %v", p)
	}
	n := m.GetNetworks()
	if len(n) != 1 || n[0].GetName() != "dokforge-default" || n[0].GetSubnet() != "10.240.0.64/26" || n[0].GetBridge() != "dkf1" ||
		n[0].GetDomain() != "default.internal" || !slices.Equal(n[0].GetPeerSubnets(), []string{"10.240.16.64/26"}) {
		t.Fatalf("networks %v", n)
	}
	if r := n[0].GetRecords(); len(r) != 1 || r[0].GetName() != "db" || r[0].GetAddress() != "10.240.16.66" {
		t.Fatalf("records %v", r)
	}
	if w := doc.GetWorkloads(); len(w) != 1 || w[0].GetService() != "web" || w[0].GetDomain() != "default.internal" || w[0].GetNetwork() != "dokforge-default" {
		t.Fatalf("workloads %v", w)
	}
	if env := doc.GetWorkloads()[0].GetEnv(); env["DOKFORGE_PRIVATE_HOST"] != "web.default.internal" {
		t.Fatalf("private host %q", env["DOKFORGE_PRIVATE_HOST"])
	}

	// node-b's view: node-a is reached where agents reach dokd.
	if p := docFor("node-b").GetMesh().GetPeers(); len(p) != 1 || p[0].GetEndpoint() != "panel.example.com:51820" {
		t.Fatalf("node-b peers %v", p)
	}
}

func TestMeshStateWithoutKey(t *testing.T) {
	cp := newControlPlane(t, nil)
	ctx := context.Background()
	enrollTestNode(t, cp, "node-a")
	if _, err := cp.PutService(ctx, "default", "", workload.Spec{Name: "web", Image: "nginx:1.27"}, state.ServiceOptions{}); err != nil {
		t.Fatal(err)
	}
	node, services, _ := cp.store.NodeServices(ctx, "node-a")
	doc := desiredState(node, services, nil, nil, "")
	if err := cp.meshState(ctx, doc, services, nil); err != nil {
		t.Fatal(err)
	}
	if doc.GetMesh() != nil || doc.GetWorkloads()[0].GetNetwork() != "" || doc.GetWorkloads()[0].GetService() != "web" {
		t.Fatalf("without a key: %v", doc)
	}
}

func TestCleanMeshInfo(t *testing.T) {
	for _, c := range []struct {
		in       *agentv1.NodeInfo
		key, end string
	}{
		{&agentv1.NodeInfo{MeshPublicKey: keyA, MeshEndpoint: "203.0.113.9:51820"}, keyA, "203.0.113.9:51820"},
		{&agentv1.NodeInfo{MeshPublicKey: "c2hvcnQ=", MeshEndpoint: "no-port"}, "", ""},
		{&agentv1.NodeInfo{MeshEndpoint: "[2001:db8::1]:51820"}, "", "[2001:db8::1]:51820"},
		{&agentv1.NodeInfo{MeshEndpoint: "host:99999"}, "", ""},
	} {
		got := cleanMeshInfo(c.in)
		if got.GetMeshPublicKey() != c.key || got.GetMeshEndpoint() != c.end {
			t.Errorf("%v: got %v", c.in, got)
		}
	}
}

func mustNode(t *testing.T, cp *ControlPlane, id string) state.Node {
	t.Helper()
	n, err := cp.store.GetNode(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func TestRegistryState(t *testing.T) {
	cp := newControlPlane(t, nil)
	ctx := context.Background()
	enrollTestNode(t, cp, "node-a")
	enrollTestNode(t, cp, "node-b")
	cp.meshInfo(fromAddr("203.0.113.1"), "node-a", &agentv1.NodeInfo{MeshPublicKey: keyA})
	cp.meshInfo(fromAddr("203.0.113.2"), "node-b", &agentv1.NodeInfo{MeshPublicKey: keyB})
	if _, _, err := cp.store.SetBuilder(ctx, "node-a", &state.BuilderSettings{}); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	svc, _, err := cp.store.PutService(ctx, "default", "", workload.Spec{Name: "site"},
		state.ServiceOptions{PinnedNode: "node-b", Git: &state.GitSource{Repository: "https://github.com/acme/site"}}, now)
	if err != nil {
		t.Fatal(err)
	}
	b, _, err := cp.store.QueueBuild(ctx, svc.ID, state.BuildRequest{Commit: strings.Repeat("1", 40), Trigger: state.TriggerManual}, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cp.store.UpdateBuild(ctx, "node-a", "default-site", b.Number, state.BuildUpdate{Status: state.BuildSucceeded}, now); err != nil {
		t.Fatal(err)
	}

	docFor := func(id string) *agentv1.DesiredState {
		t.Helper()
		node, services, err := cp.store.NodeServices(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		doc := desiredState(node, services, nil, nil, "")
		if err := cp.meshState(ctx, doc, services, nil); err != nil {
			t.Fatal(err)
		}
		return doc
	}
	// node-b runs the image node-a built, from node-a's registry.
	w := docFor("node-b").GetWorkloads()
	if len(w) != 1 || w[0].GetImage() != b.Image || w[0].GetImageSource() != "10.240.0.1:5443" {
		t.Fatalf("workloads %v", w)
	}
	// node-a's registry keeps it.
	if keep := docFor("node-a").GetBuilder().GetKeepImages(); !slices.Equal(keep, []string{b.Image}) {
		t.Fatalf("keep %v", keep)
	}
	// And is told whose images may stay at all.
	if names := docFor("node-a").GetBuilder().GetExisting().GetNames(); !slices.Equal(names, []string{"default-site"}) {
		t.Fatalf("existing %v", names)
	}

	// Only a builder gets a registry certificate, for its mesh address.
	agents := &agentService{cp: cp}
	_, csr, err := pki.NewNodeKey()
	if err != nil {
		t.Fatal(err)
	}
	resp, err := agents.IssueRegistryCertificate(context.WithValue(ctx, nodeIDKey{}, "node-a"), &agentv1.IssueRegistryCertificateRequest{CsrDer: csr})
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(resp.GetCertificateDer())
	if err != nil || len(cert.IPAddresses) != 1 || cert.IPAddresses[0].String() != "10.240.0.1" || cert.ExtKeyUsage[0] != x509.ExtKeyUsageServerAuth {
		t.Fatalf("certificate %+v, %v", cert, err)
	}
	if _, err := agents.IssueRegistryCertificate(context.WithValue(ctx, nodeIDKey{}, "node-b"), &agentv1.IssueRegistryCertificateRequest{CsrDer: csr}); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("not a builder: %v", err)
	}
}
