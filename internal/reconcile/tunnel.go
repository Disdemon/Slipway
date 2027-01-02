package reconcile

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/netip"
	"slices"
	"strconv"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/docker"
	"github.com/Disdemon/DokForge/internal/proxy"
	"github.com/Disdemon/DokForge/internal/workload"
)

// The node's tunnel to Cloudflare: a cloudflared container that shares a
// network with the edge proxy and nothing else. See docs/adr/0087-cloudflare.md.

const (
	// DefaultTunnelImage is what connects to Cloudflare.
	DefaultTunnelImage = "cloudflare/cloudflared:2026.12.2"
	// LabelTunnel marks the tunnel's container with its node ID.
	LabelTunnel = "dokforge.tunnel"
	// tunnelContainer and tunnelNetwork are the names of the container and of
	// its network. No environment's network can have the same one: a project's
	// name has no underscore.
	tunnelContainer = "dokforge-tunnel"
	tunnelNetwork   = "dokforge_tunnel"
	// tunnelTarget is the edge proxy's name on that network.
	tunnelTarget = "edge"
	// tunnelMemory is plenty for it.
	tunnelMemory = 256 << 20
)

// joinTunnel puts the edge proxy, container id, on the tunnel's network, and
// takes it off again without a tunnel.
func (p *Proxy) joinTunnel(ctx context.Context, id string, t *agentv1.Tunnel) error {
	d, err := p.Runtime.InspectContainer(ctx, id)
	if err != nil {
		return fmt.Errorf("inspect proxy: %w", err)
	}
	_, joined := d.NetworkSettings.Networks[tunnelNetwork]
	switch {
	case t == nil && joined:
		// First the container, which uses it.
		if err := p.runTunnel(ctx, nil); err != nil {
			return err
		}
		return p.Runtime.DisconnectNetwork(ctx, tunnelNetwork, id)
	case t == nil || joined:
		return nil
	}
	if err := p.Runtime.EnsureNetwork(ctx, tunnelNetwork, map[string]string{LabelManaged: "true"}); err != nil {
		return err
	}
	return p.Runtime.ConnectNetwork(ctx, tunnelNetwork, id, []string{tunnelTarget})
}

// tunnelNetwork returns the range of addresses of the tunnel's network, as
// the running proxy is on it; empty while it is not.
func (p *Proxy) tunnelNetwork(ctx context.Context) ([]string, error) {
	return p.networkOf(ctx, tunnelNetwork)
}

// joinBeside puts the edge proxy, container id, on the network of the other
// platform's proxy while that one has the ports.
func (p *Proxy) joinBeside(ctx context.Context, id string) error {
	if !p.plan.Beside || p.plan.Network == "" {
		return nil
	}
	d, err := p.Runtime.InspectContainer(ctx, id)
	if err != nil {
		return fmt.Errorf("inspect proxy: %w", err)
	}
	if _, joined := d.NetworkSettings.Networks[p.plan.Network]; joined {
		return nil
	}
	return p.Runtime.ConnectNetwork(ctx, p.plan.Network, id, []string{p.plan.Alias})
}

// networkOf returns the range of addresses of a network, as the running proxy
// is on it; empty while it is not.
func (p *Proxy) networkOf(ctx context.Context, name string) ([]string, error) {
	cs, err := p.Runtime.ListContainers(ctx, map[string]string{LabelManaged: "true", LabelProxy: p.NodeID})
	if err != nil {
		return nil, fmt.Errorf("list containers: %w", err)
	}
	for _, c := range cs {
		var ep struct {
			IPAddress   string
			IPPrefixLen int
		}
		if !c.Running() || json.Unmarshal(c.NetworkSettings.Networks[name], &ep) != nil {
			continue
		}
		a, err := netip.ParseAddr(ep.IPAddress)
		if err != nil {
			continue
		}
		// Everything in it is believed, so a range Docker would never give a
		// network is not taken.
		if ep.IPPrefixLen < 8 || !a.IsPrivate() {
			return nil, fmt.Errorf("the network %s has the unexpected address %s/%d", name, ep.IPAddress, ep.IPPrefixLen)
		}
		network, err := a.Prefix(ep.IPPrefixLen)
		if err != nil {
			return nil, err
		}
		return []string{network.String()}, nil
	}
	return nil, nil
}

// runTunnel makes sure the tunnel's container runs with its token, or that
// there is none for a nil t.
func (p *Proxy) runTunnel(ctx context.Context, t *agentv1.Tunnel) error {
	cs, err := p.Runtime.ListContainers(ctx, map[string]string{LabelManaged: "true", LabelTunnel: p.NodeID})
	if err != nil {
		return fmt.Errorf("list containers: %w", err)
	}
	var keep *docker.Container
	cfg := p.tunnelConfig(t)
	if t != nil {
		if i := slices.IndexFunc(cs, func(c docker.Container) bool { return c.Labels[LabelSpecHash] == cfg.Labels[LabelSpecHash] }); i >= 0 {
			keep = &cs[i]
		} else if ok, err := p.fetch(ctx, cfg.Image); err != nil || !ok {
			// The one before goes on until this one's image is here.
			return err
		}
	}
	for _, c := range cs {
		if keep != nil && c.ID == keep.ID {
			continue
		}
		if err := p.Runtime.RemoveContainer(ctx, c.ID); err != nil {
			return fmt.Errorf("remove the tunnel's container: %w", err)
		}
		p.Log.Info("tunnel stopped", "container", short(c.ID))
	}
	if t == nil || keep != nil && keep.Running() {
		return nil
	}
	if keep != nil {
		return p.Runtime.StartContainer(ctx, keep.ID)
	}
	id, err := p.Runtime.CreateContainer(ctx, tunnelContainer, cfg)
	if err != nil {
		return err
	}
	if err := p.Runtime.StartContainer(ctx, id); err != nil {
		if rmErr := p.Runtime.RemoveContainer(ctx, id); rmErr != nil {
			p.Log.Warn("remove a tunnel's container that failed to start", "container", short(id), "err", rmErr)
		}
		return fmt.Errorf("start the tunnel: %w", err)
	}
	p.Log.Info("tunnel started", "container", short(id), "tunnel", t.GetId())
	return nil
}

func (p *Proxy) tunnelConfig(t *agentv1.Tunnel) docker.ContainerConfig {
	image := p.TunnelImage
	if image == "" {
		image = DefaultTunnelImage
	}
	cfg := docker.ContainerConfig{
		Image: workload.NormalizeImage(image),
		Cmd:   []string{"tunnel", "run"},
		Env: []string{
			"NO_AUTOUPDATE=true",
			"TUNNEL_TOKEN=" + t.GetToken(),
			// Where everything goes that comes through it: the proxy decides
			// the rest. Nobody at Cloudflare can change this.
			"TUNNEL_URL=http://" + tunnelTarget + ":" + strconv.Itoa(proxy.TunnelPort),
		},
		Labels: map[string]string{LabelManaged: "true", LabelTunnel: p.NodeID},
		HostConfig: docker.HostConfig{
			RestartPolicy: docker.RestartPolicy{Name: "unless-stopped"},
			NetworkMode:   tunnelNetwork,
			Memory:        tunnelMemory,
			// It only opens connections.
			CapDrop:     []string{"ALL"},
			SecurityOpt: []string{"no-new-privileges:true"},
		},
	}
	raw, _ := json.Marshal(cfg)
	sum := sha256.Sum256(append([]byte("dokforge.tunnel.v1\n"), raw...))
	cfg.Labels[LabelSpecHash] = hex.EncodeToString(sum[:])
	return cfg
}
