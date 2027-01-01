package docker

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
)

// ContainerSpec is what a container was made with, as Docker tells it, so that
// it can be made again once it is gone.
func (c *Client) ContainerSpec(ctx context.Context, id string) (json.RawMessage, error) {
	var all struct {
		ID              string
		Name            string
		Config          json.RawMessage
		HostConfig      json.RawMessage
		NetworkSettings struct {
			Networks map[string]struct{ Aliases []string }
		}
	}
	if err := c.do(ctx, http.MethodGet, "/containers/"+url.PathEscape(id)+"/json", nil, nil, &all); err != nil {
		return nil, err
	}
	spec := containerSpec{Name: strings.TrimPrefix(all.Name, "/"), Config: all.Config, HostConfig: all.HostConfig, Networks: map[string][]string{}}
	for n, ep := range all.NetworkSettings.Networks {
		// Docker adds the container's own ID, which a new one does not have.
		spec.Networks[n] = slices.DeleteFunc(ep.Aliases, func(a string) bool { return strings.HasPrefix(all.ID, a) })
	}
	return json.Marshal(spec)
}

type containerSpec struct {
	Name       string              `json:"name"`
	Config     json.RawMessage     `json:"config"`
	HostConfig json.RawMessage     `json:"host_config"`
	Networks   map[string][]string `json:"networks"`
}

// Recreate makes a container from what ContainerSpec told, with its image if
// that is gone too. It does not start it.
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
	endpoints := map[string]any{}
	for n, aliases := range spec.Networks {
		endpoints[n] = map[string]any{"Aliases": aliases}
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
