package docker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
)

// containerSpec is what a container was made with.
type containerSpec struct {
	Name       string          `json:"name"`
	Config     json.RawMessage `json:"config"`
	HostConfig json.RawMessage `json:"host_config"`
	// Networks are its aliases on each network it is on.
	Networks map[string][]string `json:"networks"`
	// Addresses are the fixed ones it asked for.
	Addresses map[string]json.RawMessage `json:"addresses,omitempty"`
	// Made is what those networks were made with: a clean-up deletes them too.
	Made map[string]madeNetwork `json:"made,omitempty"`
}

// madeNetwork is what a network was made with. Docker answers with the names it
// takes.
type madeNetwork struct {
	Driver     string
	EnableIPv4 *bool `json:",omitempty"`
	EnableIPv6 bool
	Internal   bool
	Attachable bool
	IPAM       struct {
		Driver  string            `json:",omitempty"`
		Options map[string]string `json:",omitempty"`
		Config  []json.RawMessage `json:",omitempty"`
	}
	Options map[string]string `json:",omitempty"`
	Labels  map[string]string `json:",omitempty"`
}

// builtIn reports whether a network is always there.
func builtIn(network string) bool {
	return network == "bridge" || network == "host" || network == "none"
}

// ContainerSpec is what a container was made with, as Docker tells it, so that
// it can be made again once it is gone.
func (c *Client) ContainerSpec(ctx context.Context, id string) (json.RawMessage, error) {
	var all struct {
		ID              string
		Name            string
		Config          json.RawMessage
		HostConfig      json.RawMessage
		NetworkSettings struct {
			Networks map[string]struct {
				Aliases    []string
				IPAMConfig json.RawMessage
			}
		}
	}
	if err := c.do(ctx, http.MethodGet, "/containers/"+url.PathEscape(id)+"/json", nil, nil, &all); err != nil {
		return nil, err
	}
	spec := containerSpec{
		Name: strings.TrimPrefix(all.Name, "/"), Config: all.Config, HostConfig: all.HostConfig,
		Networks: map[string][]string{}, Addresses: map[string]json.RawMessage{}, Made: map[string]madeNetwork{},
	}
	for n, ep := range all.NetworkSettings.Networks {
		// Docker adds the container's own ID, which a new one does not have.
		spec.Networks[n] = slices.DeleteFunc(ep.Aliases, func(a string) bool { return strings.HasPrefix(all.ID, a) })
		if builtIn(n) {
			continue
		}
		var is struct {
			madeNetwork
			Scope string
		}
		if err := c.do(ctx, http.MethodGet, "/networks/"+url.PathEscape(n), nil, nil, &is); err != nil && !errors.Is(err, ErrNotFound) {
			return nil, fmt.Errorf("inspect network %s: %w", n, err)
		} else if err == nil {
			spec.Made[n] = is.madeNetwork
		}
		// On a swarm's network Docker tells the address it gave as one that was
		// asked for. Something else may have it by the time this is made again.
		if a := string(ep.IPAMConfig); a != "" && a != "null" && a != "{}" && is.Scope != "swarm" {
			spec.Addresses[n] = ep.IPAMConfig
		}
	}
	var err error
	if spec.HostConfig, err = c.joinByName(ctx, all.HostConfig); err != nil {
		return nil, err
	}
	return json.Marshal(spec)
}

// joinByName has a container that is in another one's network name it, as that
// one gets a new ID when it is made again.
func (c *Client) joinByName(ctx context.Context, hostConfig json.RawMessage) (json.RawMessage, error) {
	var mode struct{ NetworkMode string }
	if len(hostConfig) == 0 || json.Unmarshal(hostConfig, &mode) != nil || !strings.HasPrefix(mode.NetworkMode, joins) {
		return hostConfig, nil
	}
	other, err := c.InspectContainer(ctx, strings.TrimPrefix(mode.NetworkMode, joins))
	if errors.Is(err, ErrNotFound) {
		return hostConfig, nil
	} else if err != nil {
		return nil, err
	}
	var all map[string]json.RawMessage
	if err := json.Unmarshal(hostConfig, &all); err != nil {
		return nil, err
	}
	if all["NetworkMode"], err = json.Marshal(joins + strings.TrimPrefix(other.Name, "/")); err != nil {
		return nil, err
	}
	return json.Marshal(all)
}

// Recreate makes a container from what ContainerSpec told, with its image and
// its networks if those are gone too. It does not start it.
func (c *Client) Recreate(ctx context.Context, raw json.RawMessage) (string, error) {
	var spec containerSpec
	if err := json.Unmarshal(raw, &spec); err != nil {
		return "", err
	}
	var image struct{ Image string }
	if err := json.Unmarshal(spec.Config, &image); err != nil {
		return "", err
	}
	if there, err := c.ImageExists(ctx, image.Image); err != nil {
		return "", err
	} else if !there {
		if err := c.PullImage(ctx, image.Image); err != nil {
			return "", fmt.Errorf("get the image %s: %w", image.Image, err)
		}
	}
	body := map[string]any{}
	if err := json.Unmarshal(spec.Config, &body); err != nil {
		return "", err
	}
	body["HostConfig"] = spec.HostConfig
	var mode struct{ NetworkMode string }
	if json.Unmarshal(spec.HostConfig, &mode) == nil && strings.HasPrefix(mode.NetworkMode, joins) {
		// It has those of the container whose network it is in. Docker tells
		// them as its own, and then refuses them.
		for _, k := range []string{"Hostname", "Domainname", "ExposedPorts", "MacAddress"} {
			delete(body, k)
		}
	}
	endpoints := map[string]any{}
	for n := range spec.Networks {
		if _, err := c.networkAgain(ctx, n, spec.Made); err != nil {
			return "", err
		}
		endpoints[n] = spec.endpoint(n)
	}
	body["NetworkingConfig"] = map[string]any{"EndpointsConfig": endpoints}
	var out struct {
		ID string `json:"Id"`
	}
	if err := c.do(ctx, http.MethodPost, "/containers/create", url.Values{"name": {spec.Name}}, body, &out); err != nil {
		return "", fmt.Errorf("make %s again: %w", spec.Name, err)
	}
	return out.ID, nil
}

// Reattach has a stopped container that is still there on its networks again. A
// clean-up of networks alone deletes those that only it had, and Docker looks
// for them by an ID that a new one does not have.
func (c *Client) Reattach(ctx context.Context, id string, raw json.RawMessage) error {
	var spec containerSpec
	if err := json.Unmarshal(raw, &spec); err != nil {
		return err
	}
	var now struct {
		NetworkSettings struct {
			Networks map[string]struct{ NetworkID string }
		}
	}
	if err := c.do(ctx, http.MethodGet, "/containers/"+url.PathEscape(id)+"/json", nil, nil, &now); err != nil {
		return err
	}
	for n := range spec.Networks {
		if builtIn(n) {
			continue
		}
		is, err := c.networkAgain(ctx, n, spec.Made)
		if err != nil {
			return err
		}
		if on, ok := now.NetworkSettings.Networks[n]; ok && (on.NetworkID == "" || on.NetworkID == is) {
			continue
		}
		if err := c.DisconnectNetwork(ctx, n, id); err != nil {
			return err
		}
		body := map[string]any{"Container": id, "EndpointConfig": spec.endpoint(n)}
		if err := c.do(ctx, http.MethodPost, "/networks/"+url.PathEscape(n)+"/connect", nil, body, nil); err != nil {
			return fmt.Errorf("connect %s to network %s: %w", spec.Name, n, err)
		}
	}
	return nil
}

func (s containerSpec) endpoint(network string) map[string]any {
	e := map[string]any{"Aliases": s.Networks[network]}
	if a := s.Addresses[network]; a != nil {
		e["IPAMConfig"] = a
	}
	return e
}

// networkAgain is the ID of a network, which it makes again if it is gone. It
// is empty for one that is gone and of which nothing is known: then Docker says
// so.
func (c *Client) networkAgain(ctx context.Context, name string, made map[string]madeNetwork) (string, error) {
	if builtIn(name) {
		return "", nil
	}
	id := func() (string, error) {
		var is Network
		err := c.do(ctx, http.MethodGet, "/networks/"+url.PathEscape(name), nil, nil, &is)
		return is.ID, err
	}
	is, err := id()
	if !errors.Is(err, ErrNotFound) {
		return is, err
	}
	was, ok := made[name]
	if !ok {
		return "", nil
	}
	body := struct {
		Name string
		madeNetwork
	}{name, was}
	err = c.do(ctx, http.MethodPost, "/networks/create", nil, body, nil)
	if err != nil && !errors.Is(err, ErrConflict) && len(was.IPAM.Config) > 0 {
		// Another network has its addresses by now. Docker gives it others,
		// which is as good unless something asked for one of them.
		body.IPAM.Config = nil
		err = c.do(ctx, http.MethodPost, "/networks/create", nil, body, nil)
	}
	if err != nil && !errors.Is(err, ErrConflict) { // made in the meantime
		return "", fmt.Errorf("make network %s again: %w", name, err)
	}
	return id()
}
