package docker

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// Event is something that happened to a container.
type Event struct {
	// Action is what happened, such as "die", "oom", "kill" or "start".
	Action string
	// ID is the container's.
	ID string
	// Attributes are the container's labels and the action's own, such as
	// exitCode and signal.
	Attributes map[string]string
	At         time.Time
}

// ContainerEvents calls fn with the given actions on containers that have
// the label (key=value): those Docker remembers since a time, then new ones
// as they happen. It returns when ctx ends or Docker closes the connection.
func (c *Client) ContainerEvents(ctx context.Context, label string, actions []string, since time.Time, fn func(Event)) error {
	filters, err := json.Marshal(map[string][]string{"type": {"container"}, "event": actions, "label": {label}})
	if err != nil {
		return err
	}
	q := url.Values{"filters": {string(filters)}, "since": {strconv.FormatInt(since.Unix(), 10)}}
	req, err := c.newRequest(ctx, http.MethodGet, "/events", q, nil)
	if err != nil {
		return err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("docker events: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return responseError(resp)
	}
	dec := json.NewDecoder(resp.Body)
	for {
		var e struct {
			Action string `json:"Action"`
			Actor  struct {
				ID         string            `json:"ID"`
				Attributes map[string]string `json:"Attributes"`
			} `json:"Actor"`
			TimeNano int64 `json:"timeNano"`
		}
		if err := dec.Decode(&e); err != nil {
			if err == io.EOF {
				return nil
			}
			return fmt.Errorf("docker events: %w", err)
		}
		fn(Event{Action: e.Action, ID: e.Actor.ID, Attributes: e.Actor.Attributes, At: time.Unix(0, e.TimeNano)})
	}
}
