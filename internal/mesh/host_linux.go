//go:build linux

package mesh

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"net/netip"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.zx2c4.com/wireguard/wgctrl"
	"golang.zx2c4.com/wireguard/wgctrl/wgtypes"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
)

// Supported reports whether this system can join the mesh.
const Supported = true

func (r *Reconciler) host(ctx context.Context, m *agentv1.Mesh) error {
	if err := r.checkOverlap(ctx, m); err != nil {
		return err
	}
	created, err := r.link(ctx, m)
	if err != nil {
		return err
	}
	if err := r.configureDevice(m, created); err != nil {
		return err
	}
	return r.firewall(ctx, m)
}

func (r *Reconciler) run(ctx context.Context, stdin, name string, args ...string) (string, error) {
	if r.Run != nil {
		return r.Run(ctx, stdin, name, args...)
	}
	cmd := exec.CommandContext(ctx, name, args...)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Run(); err != nil {
		return out.String(), fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(out.String()))
	}
	return out.String(), nil
}

// checkOverlap refuses a mesh range that overlaps a network the server is
// already on: its traffic would go the wrong way.
func (r *Reconciler) checkOverlap(ctx context.Context, m *agentv1.Mesh) error {
	mesh, err := netip.ParsePrefix(m.GetCidr())
	if err != nil {
		return err
	}
	out, err := r.run(ctx, "", "ip", "-4", "-o", "route", "show")
	if err != nil {
		return err
	}
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) == 0 || f[0] == "default" {
			continue
		}
		if i := slices.Index(f, "dev"); i >= 0 && i+1 < len(f) && strings.HasPrefix(f[i+1], "dkf") {
			continue // the mesh's own
		}
		dst := f[0]
		if !strings.Contains(dst, "/") {
			dst += "/32"
		}
		p, err := netip.ParsePrefix(dst)
		if err != nil || !p.Overlaps(mesh) {
			continue
		}
		return fmt.Errorf("the mesh range %s overlaps this server's route to %s; start dokd with a --mesh-cidr that no server uses", mesh, p)
	}
	return nil
}

// link makes the WireGuard interface, with the node's address and a route to
// the whole mesh. It reports whether it had to make the interface.
func (r *Reconciler) link(ctx context.Context, m *agentv1.Mesh) (bool, error) {
	created := false
	if _, err := r.run(ctx, "", "ip", "link", "show", "dev", Interface); err != nil {
		if _, err := r.run(ctx, "", "ip", "link", "add", "dev", Interface, "type", "wireguard"); err != nil {
			return false, fmt.Errorf("make the WireGuard interface (does the kernel have WireGuard?): %w", err)
		}
		created = true
		r.Log.Info("mesh interface made", "interface", Interface)
	}
	if _, err := r.run(ctx, "", "ip", "link", "set", "dev", Interface, "mtu", strconv.Itoa(mtu), "up"); err != nil {
		return created, err
	}
	addr := m.GetNodeAddress() + "/32"
	out, err := r.run(ctx, "", "ip", "-4", "-o", "addr", "show", "dev", Interface)
	if err != nil {
		return created, err
	}
	if !slices.Contains(strings.Fields(out), addr) {
		if _, err := r.run(ctx, "", "ip", "-4", "addr", "flush", "dev", Interface); err != nil {
			return created, err
		}
		if _, err := r.run(ctx, "", "ip", "-4", "addr", "add", addr, "dev", Interface); err != nil {
			return created, err
		}
	}
	if _, err := r.run(ctx, "", "ip", "-4", "route", "replace", m.GetCidr(), "dev", Interface); err != nil {
		return created, err
	}
	return created, nil
}

// configureDevice gives the interface its key and peers, when they changed.
// Configuring resets the peers' sessions, so it is not done every pass.
func (r *Reconciler) configureDevice(m *agentv1.Mesh, created bool) error {
	port := int(m.GetListenPort())
	cfg := wgtypes.Config{PrivateKey: &r.Key, ListenPort: &port, ReplacePeers: true}
	var print strings.Builder
	fmt.Fprintf(&print, "%s %d", r.Key.PublicKey(), port)
	ka := keepalive * time.Second
	for _, p := range m.GetPeers() {
		key, err := wgtypes.ParseKey(p.GetPublicKey())
		if err != nil {
			r.Log.Warn("mesh: peer key not valid", "node_id", p.GetNodeId())
			continue
		}
		_, allowed, err := net.ParseCIDR(p.GetCidr())
		if err != nil {
			continue
		}
		peer := wgtypes.PeerConfig{PublicKey: key, ReplaceAllowedIPs: true, AllowedIPs: []net.IPNet{*allowed}, PersistentKeepaliveInterval: &ka}
		if p.GetEndpoint() != "" {
			// Resolved each time: a name may move.
			if ep, err := net.ResolveUDPAddr("udp", p.GetEndpoint()); err == nil {
				peer.Endpoint = ep
			} else {
				r.Log.Warn("mesh: peer address does not resolve", "node_id", p.GetNodeId(), "endpoint", p.GetEndpoint(), "err", err)
			}
		}
		cfg.Peers = append(cfg.Peers, peer)
		fmt.Fprintf(&print, "|%s %s %v", key, allowed, peer.Endpoint)
	}
	if !created && print.String() == r.device {
		return nil
	}
	configure := r.Configure
	if configure == nil {
		configure = func(name string, cfg wgtypes.Config) error {
			c, err := wgctrl.New()
			if err != nil {
				return err
			}
			defer c.Close()
			return c.ConfigureDevice(name, cfg)
		}
	}
	if err := configure(Interface, cfg); err != nil {
		return fmt.Errorf("configure WireGuard: %w", err)
	}
	r.device = print.String()
	r.Log.Info("mesh peers configured", "peers", len(cfg.Peers))
	return nil
}

// firewall applies DokForge's chains when they changed, and puts the jumps to
// them first in the host's chains, where Docker's rules are not.
func (r *Reconciler) firewall(ctx context.Context, m *agentv1.Mesh) error {
	rules := Rules(m, r.Metadata)
	var missing []Jump
	for _, j := range Jumps {
		if _, err := r.run(ctx, "", "iptables", "-w", "-t", j.Table, "-C", j.Chain, "-j", j.Target); err != nil {
			missing = append(missing, j)
		}
	}
	if len(missing) == 0 && rules == r.rules {
		return nil
	}
	if _, err := r.run(ctx, rules, "iptables-restore", "-w", "--noflush"); err != nil {
		return err
	}
	r.rules = rules
	for _, j := range missing {
		if _, err := r.run(ctx, "", "iptables", "-w", "-t", j.Table, "-I", j.Chain, "1", "-j", j.Target); err != nil {
			if j.Chain == "DOCKER-USER" {
				return fmt.Errorf("Docker's DOCKER-USER chain is missing: is Docker running with its iptables firewall? %w", err)
			}
			return err
		}
	}
	r.Log.Info("mesh firewall applied", "networks", len(m.GetNetworks()))
	return nil
}
