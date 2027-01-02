package docker

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

// SwarmService is a service of the swarm that a server may be part of.
type SwarmService struct {
	ID      string `json:"ID"`
	Version struct {
		Index uint64 `json:"Index"`
	} `json:"Version"`
	Spec struct {
		Name         string            `json:"Name"`
		Labels       map[string]string `json:"Labels"`
		TaskTemplate struct {
			ContainerSpec struct {
				Image  string       `json:"Image"`
				Mounts []SwarmMount `json:"Mounts"`
			} `json:"ContainerSpec"`
			Networks []struct {
				Target string `json:"Target"`
			} `json:"Networks"`
		} `json:"TaskTemplate"`
		// Mode is how many run: a number, or one on every server.
		Mode struct {
			Replicated *struct {
				Replicas uint64 `json:"Replicas"`
			} `json:"Replicated"`
		} `json:"Mode"`
	} `json:"Spec"`
}

// SwarmMount is a volume or folder that a service of the swarm has.
type SwarmMount struct {
	Type   string `json:"Type"`
	Source string `json:"Source"`
	Target string `json:"Target"`
}

// SwarmServices lists the swarm's services; none on a server that is not one
// of its managers.
func (c *Client) SwarmServices(ctx context.Context) ([]SwarmService, error) {
	var out []SwarmService
	err := c.do(ctx, http.MethodGet, "/services", nil, nil, &out)
	if noSwarm(err) {
		return nil, nil
	}
	return out, err
}

func noSwarm(err error) bool { return err != nil && strings.Contains(err.Error(), "swarm") }

// offConstraint is one no server meets, which stops a service that runs once on
// each.
const offConstraint = "node.labels.dokforge-runs-it==yes"

// ScaleSwarmService has so many of a service run. One that runs on every
// server stops for 0, and runs again for anything else.
func (c *Client) ScaleSwarmService(ctx context.Context, id string, replicas uint64) error {
	var cur struct {
		Version struct{ Index uint64 }
		Spec    map[string]any
	}
	if err := c.do(ctx, http.MethodGet, "/services/"+url.PathEscape(id), nil, nil, &cur); err != nil {
		return err
	}
	mode, _ := cur.Spec["Mode"].(map[string]any)
	if r, ok := mode["Replicated"].(map[string]any); ok {
		r["Replicas"] = replicas
	} else {
		task, _ := cur.Spec["TaskTemplate"].(map[string]any)
		if task == nil {
			return errors.New("the service says nothing about what it runs")
		}
		place, _ := task["Placement"].(map[string]any)
		if place == nil {
			place = map[string]any{}
		}
		list, _ := place["Constraints"].([]any)
		list = slices.DeleteFunc(slices.Clone(list), func(s any) bool { return s == offConstraint })
		if replicas == 0 {
			list = append(list, offConstraint)
		}
		place["Constraints"] = list
		task["Placement"] = place
	}
	return c.do(ctx, http.MethodPost, "/services/"+url.PathEscape(id)+"/update", url.Values{"version": {strconv.FormatUint(cur.Version.Index, 10)}}, cur.Spec, nil)
}

// RemoveSwarmService deletes a service. One that is gone is not an error.
func (c *Client) RemoveSwarmService(ctx context.Context, id string) error {
	err := c.do(ctx, http.MethodDelete, "/services/"+url.PathEscape(id), nil, nil, nil)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	return err
}

// SwarmServers counts the servers of the swarm: 0 without one, or on a server
// that does not manage it.
func (c *Client) SwarmServers(ctx context.Context) (int, error) {
	var out []json.RawMessage
	err := c.do(ctx, http.MethodGet, "/nodes", nil, nil, &out)
	if noSwarm(err) {
		return 0, nil
	}
	return len(out), err
}

// LeaveSwarm takes the server out of its swarm. It ends the swarm when it was
// its only manager.
func (c *Client) LeaveSwarm(ctx context.Context) error {
	err := c.do(ctx, http.MethodPost, "/swarm/leave", url.Values{"force": {"1"}}, nil, nil)
	if noSwarm(err) && strings.Contains(err.Error(), "not part of") {
		return nil
	}
	return err
}

// PruneBuildCache deletes the cache of Docker's own builder. DokForge builds
// with another one.
func (c *Client) PruneBuildCache(ctx context.Context) error {
	return c.do(ctx, http.MethodPost, "/build/prune", url.Values{"all": {"1"}}, nil, nil)
}

// SetRestartPolicy changes when Docker starts a container again.
func (c *Client) SetRestartPolicy(ctx context.Context, id string, p RestartPolicy) error {
	return c.do(ctx, http.MethodPost, "/containers/"+url.PathEscape(id)+"/update", nil, map[string]any{"RestartPolicy": p}, nil)
}

// SwarmServiceAway reports whether a service runs on another server of the
// swarm than this one.
func (c *Client) SwarmServiceAway(ctx context.Context, id string) (bool, error) {
	var info struct {
		Swarm struct{ NodeID string }
	}
	if err := c.do(ctx, http.MethodGet, "/info", nil, nil, &info); err != nil {
		return false, err
	}
	filter, err := json.Marshal(map[string][]string{"service": {id}, "desired-state": {"running"}})
	if err != nil {
		return false, err
	}
	var tasks []struct {
		NodeID string
		Status struct{ State string }
	}
	err = c.do(ctx, http.MethodGet, "/tasks", url.Values{"filters": {string(filter)}}, nil, &tasks)
	if noSwarm(err) || errors.Is(err, ErrNotFound) {
		return false, nil
	}
	for _, t := range tasks {
		if t.Status.State == "running" && t.NodeID != "" && t.NodeID != info.Swarm.NodeID {
			return true, nil
		}
	}
	return false, err
}
