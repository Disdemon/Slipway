package docker

import (
	"context"
	"net/http"
	"net/url"
	"strings"
)

// SwarmService is a service of the swarm that a server may be part of.
type SwarmService struct {
	Spec struct {
		Name   string            `json:"Name"`
		Labels map[string]string `json:"Labels"`
	} `json:"Spec"`
}

// SwarmServices lists the swarm's services; none on a server that is not one
// of its managers.
func (c *Client) SwarmServices(ctx context.Context) ([]SwarmService, error) {
	var out []SwarmService
	err := c.do(ctx, http.MethodGet, "/services", nil, nil, &out)
	if err != nil && strings.Contains(err.Error(), "swarm") {
		return nil, nil
	}
	return out, err
}

// SetRestartPolicy changes when Docker starts a container again.
func (c *Client) SetRestartPolicy(ctx context.Context, id string, p RestartPolicy) error {
	return c.do(ctx, http.MethodPost, "/containers/"+url.PathEscape(id)+"/update", nil, map[string]any{"RestartPolicy": p}, nil)
}
