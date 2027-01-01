package docker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
)

// NetworkSpec is a bridge network on a fixed subnet, for the mesh: see
// docs/adr/0016-mesh.md.
type NetworkSpec struct {
	Name   string
	Subnet string
	// Bridge names the Linux bridge, so firewall rules can name it.
	Bridge string
	Labels map[string]string
	// Unprotected lets other hosts reach containers by address, with the
	// firewall left to the caller (Docker 28 and later). Docker's own
	// masquerading is off: the caller masquerades.
	Unprotected bool
}

// Network is a network as Docker lists it.
type Network struct {
	ID     string            `json:"Id"`
	Name   string            `json:"Name"`
	Labels map[string]string `json:"Labels"`
	IPAM   struct {
		Config []struct {
			Subnet  string `json:"Subnet"`
			Gateway string `json:"Gateway,omitempty"`
		} `json:"Config"`
	} `json:"IPAM"`
	Containers map[string]json.RawMessage `json:"Containers"`
}

// Subnet is the network's first subnet.
func (n Network) Subnet() string {
	if len(n.IPAM.Config) == 0 {
		return ""
	}
	return n.IPAM.Config[0].Subnet
}

// EnsureMeshNetwork creates the network, or replaces one of that name on
// another subnet if no container is attached to it.
func (c *Client) EnsureMeshNetwork(ctx context.Context, spec NetworkSpec) error {
	var cur Network
	err := c.do(ctx, http.MethodGet, "/networks/"+url.PathEscape(spec.Name), nil, nil, &cur)
	switch {
	case err == nil && cur.Subnet() == spec.Subnet:
		return nil
	case err == nil:
		if len(cur.Containers) > 0 {
			return fmt.Errorf("network %s is on %s, not %s, and containers are attached to it", spec.Name, cur.Subnet(), spec.Subnet)
		}
		if err := c.RemoveNetwork(ctx, spec.Name); err != nil {
			return fmt.Errorf("remove network %s: %w", spec.Name, err)
		}
	case !errors.Is(err, ErrNotFound):
		return fmt.Errorf("inspect network %s: %w", spec.Name, err)
	}
	prefix, err := netip.ParsePrefix(spec.Subnet)
	if err != nil {
		return err
	}
	opts := map[string]string{
		"com.docker.network.bridge.name":                 spec.Bridge,
		"com.docker.network.bridge.enable_ip_masquerade": "false",
	}
	if spec.Unprotected {
		opts["com.docker.network.bridge.gateway_mode_ipv4"] = "nat-unprotected"
	}
	body := map[string]any{
		"Name": spec.Name, "Driver": "bridge", "Labels": spec.Labels, "Options": opts,
		"IPAM": map[string]any{"Config": []map[string]string{{"Subnet": spec.Subnet, "Gateway": prefix.Addr().Next().String()}}},
	}
	err = c.do(ctx, http.MethodPost, "/networks/create", nil, body, nil)
	if errors.Is(err, ErrConflict) {
		return nil // created in the meantime
	}
	if err != nil {
		return fmt.Errorf("create network %s: %w", spec.Name, err)
	}
	return nil
}

// ListNetworks lists the networks that have every one of the labels.
func (c *Client) ListNetworks(ctx context.Context, labels map[string]string) ([]Network, error) {
	filter := map[string][]string{"label": {}}
	for k, v := range labels {
		filter["label"] = append(filter["label"], k+"="+v)
	}
	raw, err := json.Marshal(filter)
	if err != nil {
		return nil, err
	}
	var out []Network
	if err := c.do(ctx, http.MethodGet, "/networks", url.Values{"filters": {string(raw)}}, nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// DisconnectNetwork detaches a container from a network. Detaching one that
// is not attached is not an error.
func (c *Client) DisconnectNetwork(ctx context.Context, network, containerID string) error {
	body := map[string]any{"Container": containerID, "Force": true}
	err := c.do(ctx, http.MethodPost, "/networks/"+url.PathEscape(network)+"/disconnect", nil, body, nil)
	if err != nil && !errors.Is(err, ErrNotFound) && !strings.Contains(err.Error(), "is not connected") {
		return fmt.Errorf("disconnect %s from network %s: %w", short(containerID), network, err)
	}
	return nil
}

// Engine is what the Docker daemon says about itself.
type Engine struct {
	// Major is its major version, such as 28.
	Major int
	// Firewall is its firewall backend: iptables, or nftables.
	Firewall string
}

// Engine asks the daemon for its version and firewall backend.
func (c *Client) Engine(ctx context.Context) (Engine, error) {
	var v struct {
		Version string `json:"Version"`
	}
	if err := c.do(ctx, http.MethodGet, "/version", nil, nil, &v); err != nil {
		return Engine{}, err
	}
	var info struct {
		FirewallBackend *struct {
			Driver string `json:"Driver"`
		} `json:"FirewallBackend"`
	}
	if err := c.do(ctx, http.MethodGet, "/info", nil, nil, &info); err != nil {
		return Engine{}, err
	}
	e := Engine{Firewall: "iptables"}
	if info.FirewallBackend != nil && info.FirewallBackend.Driver != "" {
		e.Firewall = info.FirewallBackend.Driver
	}
	major, _, _ := strings.Cut(v.Version, ".")
	e.Major, _ = strconv.Atoi(major)
	return e, nil
}
