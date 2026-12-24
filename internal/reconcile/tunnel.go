package reconcile

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/netip"
	"strconv"

	agentv1 "github.com/Disdemon/Slipway/gen/go/slipway/agent/v1"
	"github.com/Disdemon/Slipway/internal/docker"
	"github.com/Disdemon/Slipway/internal/proxy"
	"github.com/Disdemon/Slipway/internal/workload"
)

// The node's tunnel to Cloudflare: a cloudflared container that shares a
// network with the edge proxy and nothing else. See docs/adr/0087-cloudflare.md.

const (
	// DefaultTunnelImage is what connects to Cloudflare.
	DefaultTunnelImage = "cloudflare/cloudflared:2026.12.2"
	// LabelTunnel marks the tunnel's container with its node ID.
	LabelTunnel = "slipway.tunnel"
	// tunnelContainer and tunnelNetwork are the names of the container and of
	// its network. No environment's network can have the same one: a project's
	// name has no underscore.
	tunnelContainer = "slipway-tunnel"
	tunnelNetwork   = "slipway_tunnel"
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
	cs, err := p.Runtime.ListContainers(ctx, map[string]string{LabelManaged: "true", LabelProxy: p.NodeID})
	if err != nil {
		return nil, fmt.Errorf("list containers: %w", err)
	}
	for _, c := range cs {
		var ep struct {
			IPAddress   string
			IPPrefixLen int
		}
		if !c.Running() || json.Unmarshal(c.NetworkSettings.Networks[tunnelNetwork], &ep) != nil {
			continue
		}
		a, err := netip.ParseAddr(ep.IPAddress)
		if err != nil {
			continue
		}
		// Everything in it is believed, so a range Docker would never give a
		// network is not taken.
		if ep.IPPrefixLen < 8 || !a.IsPrivate() {
			return nil, fmt.Errorf("the tunnel's network has the unexpected address %s/%d", ep.IPAddress, ep.IPPrefixLen)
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
	for i, c := range cs {
		if t != nil && keep == nil && c.Labels[LabelSpecHash] == cfg.Labels[LabelSpecHash] {
			keep = &cs[i]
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
	if ok, err := p.tunnelImage(ctx, cfg.Image); err != nil || !ok {
		return err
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

// tunnelImage reports whether the node has the tunnel's image. If not, it gets
// it while the proxy goes on: a deploy waits for the proxy's passes, and must
// not wait for this. A later pass finds the image, or why there is none.
func (p *Proxy) tunnelImage(ctx context.Context, image string) (bool, error) {
	select {
	case err := <-p.pulled:
		p.pulled = nil
		if err != nil {
			return false, err
		}
	default:
		if p.pulled != nil {
			return false, nil
		}
	}
	if ok, err := p.Runtime.ImageExists(ctx, image); err != nil || ok {
		return ok, err
	}
	done := make(chan error, 1)
	p.pulled = done
	go func() { done <- p.pull(context.WithoutCancel(ctx), image) }()
	return false, nil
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
	sum := sha256.Sum256(append([]byte("slipway.tunnel.v1\n"), raw...))
	cfg.Labels[LabelSpecHash] = hex.EncodeToString(sum[:])
	return cfg
}
