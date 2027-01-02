//go:build linux

package mesh

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"golang.zx2c4.com/wireguard/wgctrl/wgtypes"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
)

// fakeHost answers commands like a fresh server: no mesh interface, no
// DokForge chains.
type fakeHost struct {
	routes   string
	link     bool
	addrs    []string
	jumps    map[string]bool
	restored []string
	calls    []string
	configs  []wgtypes.Config
}

func (h *fakeHost) run(_ context.Context, stdin, name string, args ...string) (string, error) {
	cmd := name + " " + strings.Join(args, " ")
	h.calls = append(h.calls, cmd)
	switch {
	case cmd == "ip -4 -o route show":
		return h.routes, nil
	case strings.HasPrefix(cmd, "ip link show"):
		if !h.link {
			return "", errors.New("does not exist")
		}
	case strings.HasPrefix(cmd, "ip link add"):
		h.link = true
	case strings.HasPrefix(cmd, "ip -4 -o addr show"):
		return strings.Join(h.addrs, " "), nil
	case strings.HasPrefix(cmd, "ip -4 addr add"):
		h.addrs = append(h.addrs, args[3])
	case name == "iptables" && slices.Contains(args, "-C"):
		if !h.jumps[args[len(args)-1]] {
			return "", errors.New("no such rule")
		}
	case name == "iptables" && slices.Contains(args, "-I"):
		h.jumps[args[len(args)-1]] = true
	case name == "iptables-restore":
		h.restored = append(h.restored, stdin)
	}
	return "", nil
}

func testMesh() *agentv1.Mesh {
	return &agentv1.Mesh{Cidr: "10.240.0.0/12", NodeCidr: "10.240.0.0/20", NodeAddress: "10.240.0.1", ListenPort: 51820,
		Peers: []*agentv1.MeshPeer{{NodeId: "node-b", PublicKey: "YmJiYmJiYmJiYmJiYmJiYmJiYmJiYmJiYmJiYmJiYmI=", Endpoint: "127.0.0.1:51820", Cidr: "10.240.16.0/20"}}}
}

func TestHostSetUp(t *testing.T) {
	h := &fakeHost{routes: "default via 192.0.2.1 dev eth0\n172.17.0.0/16 dev docker0 proto kernel\n", jumps: map[string]bool{}}
	key, _ := wgtypes.GeneratePrivateKey()
	r := &Reconciler{Key: key, Log: slog.New(slog.DiscardHandler), Run: h.run,
		Configure: func(_ string, cfg wgtypes.Config) error { h.configs = append(h.configs, cfg); return nil }}
	m := testMesh()
	if err := r.host(context.Background(), m); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"ip link add dev dkf-mesh type wireguard",
		"ip link set dev dkf-mesh mtu 1420 up",
		"ip -4 addr add 10.240.0.1/32 dev dkf-mesh",
		"ip -4 route replace 10.240.0.0/12 dev dkf-mesh",
		"iptables -w -t filter -I DOCKER-USER 1 -j DOKFORGE-FWD",
		"iptables -w -t nat -I POSTROUTING 1 -j DOKFORGE-NAT",
	} {
		if !slices.Contains(h.calls, want) {
			t.Errorf("no %q in %q", want, h.calls)
		}
	}
	if len(h.configs) != 1 || len(h.configs[0].Peers) != 1 || h.configs[0].Peers[0].Endpoint.String() != "127.0.0.1:51820" {
		t.Fatalf("configs %+v", h.configs)
	}
	if len(h.restored) != 1 {
		t.Fatalf("restored %d times", len(h.restored))
	}

	// Nothing changed: no reconfiguring, no rewriting the firewall.
	h.calls = nil
	if err := r.host(context.Background(), m); err != nil {
		t.Fatal(err)
	}
	if len(h.configs) != 1 || len(h.restored) != 1 {
		t.Fatalf("redone: %d configs, %d restores", len(h.configs), len(h.restored))
	}

	// A jump went missing, as after iptables was reset: all is applied again.
	h.jumps["DOKFORGE-IN"] = false
	if err := r.host(context.Background(), m); err != nil {
		t.Fatal(err)
	}
	if len(h.restored) != 2 || !h.jumps["DOKFORGE-IN"] {
		t.Fatalf("not reapplied: %d restores", len(h.restored))
	}
}

func TestHostRefusesOverlap(t *testing.T) {
	h := &fakeHost{routes: "10.240.0.0/16 dev ens10 proto kernel scope link src 10.240.0.2\n", jumps: map[string]bool{}}
	r := &Reconciler{Log: slog.New(slog.DiscardHandler), Run: h.run}
	err := r.host(context.Background(), testMesh())
	if err == nil || !strings.Contains(err.Error(), "--mesh-cidr") {
		t.Fatalf("err = %v", err)
	}
	// The mesh's own routes are fine.
	h.routes = "10.240.0.0/12 dev dkf-mesh scope link\n10.240.0.64/26 dev dkf1 proto kernel\n"
	r.Configure = func(string, wgtypes.Config) error { return nil }
	if err := r.host(context.Background(), testMesh()); err != nil {
		t.Fatal(err)
	}
}
