package mesh

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"

	"golang.zx2c4.com/wireguard/wgctrl/wgtypes"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/docker"
)

// Docker is what the reconciler needs of Docker. *docker.Client implements
// it.
type Docker interface {
	ListNetworks(ctx context.Context, labels map[string]string) ([]docker.Network, error)
	RemoveNetwork(ctx context.Context, name string) error
}

// Reconciler keeps a node's part of the mesh in step with its desired state:
// the WireGuard interface and its peers, the firewall, the DNS server, and
// the removal of environments' networks no longer wanted. The workload
// reconciler makes the networks, and the edge proxy joins them. See
// docs/adr/0016-mesh.md.
type Reconciler struct {
	Desired func() *agentv1.Mesh
	NodeID  string
	Key     wgtypes.Key
	Docker  Docker
	// Firewall is Docker's firewall backend; the mesh needs iptables.
	Firewall string
	DNS      *DNS
	// Metadata lets containers reach the cloud's metadata address.
	Metadata bool
	Log      *slog.Logger
	// Labels mark the networks the workload reconciler makes for the mesh.
	Labels map[string]string
	// Wake asks for another pass straight away; nil waits for the next.
	Wake func()
	// Run runs a command with stdin and returns its output; nil runs it.
	Run func(ctx context.Context, stdin, name string, args ...string) (string, error)
	// Configure configures a WireGuard interface; nil uses wgctrl.
	Configure func(name string, cfg wgtypes.Config) error

	mu     sync.Mutex
	rules  string // last applied
	device string // last configured, as a fingerprint
	ready  bool
}

// Ready reports whether the node's part of the mesh has been set up,
// firewall included. Until it has, workloads stay off mesh networks: Docker
// does not protect those, the mesh's firewall does.
func (r *Reconciler) Ready() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.ready
}

// Reconcile sets up the node's part of the mesh. Without a mesh in the
// desired state it does nothing.
func (r *Reconciler) Reconcile(ctx context.Context) error {
	m := r.Desired()
	if m == nil {
		return nil
	}
	if strings.HasPrefix(r.Firewall, "nftables") {
		return errors.New("mesh: Docker uses its nftables firewall backend; the mesh needs the default, iptables")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.DNS.Update(m)
	if err := r.host(ctx, m); err != nil {
		return fmt.Errorf("mesh: %w", err)
	}
	if err := r.DNS.Listen(m.GetNodeAddress()); err != nil {
		return fmt.Errorf("mesh DNS: %w", err)
	}
	if !r.ready {
		r.Log.Info("mesh ready", "address", m.GetNodeAddress(), "peers", len(m.GetPeers()))
	}
	r.ready = true
	return nil
}

// Cleanup removes the mesh networks of environments that left the node,
// after their containers have gone and the edge proxy has left them. One
// that still has containers attached goes in a later pass. If a network that
// is wanted does not exist yet, it asks for another pass: that one may have
// been waiting for the subnet of one removed here.
func (r *Reconciler) Cleanup(ctx context.Context) error {
	m := r.Desired()
	if m == nil || r.Docker == nil || !r.Ready() {
		return nil
	}
	nets, err := r.Docker.ListNetworks(ctx, r.Labels)
	if err != nil {
		return fmt.Errorf("mesh: list networks: %w", err)
	}
	wanted := map[string]bool{}
	for _, n := range m.GetNetworks() {
		wanted[n.GetName()] = true
	}
	missing, removed := len(wanted), false
	for _, n := range nets {
		if wanted[n.Name] {
			missing--
			continue
		}
		if err := r.Docker.RemoveNetwork(ctx, n.Name); err != nil {
			r.Log.Debug("mesh network not removed yet", "network", n.Name, "err", err)
			continue
		}
		r.Log.Info("mesh network removed", "network", n.Name)
		removed = true
	}
	if removed && missing > 0 && r.Wake != nil {
		r.Wake()
	}
	return nil
}
