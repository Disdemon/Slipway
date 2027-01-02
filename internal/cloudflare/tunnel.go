package cloudflare

import (
	"context"
	"net/http"
	"net/url"
	"time"
)

// Tunnels, the cache, and changes of several records at once. See
// docs/adr/0087-cloudflare.md.

// MaxPurge is how many host names one call of Purge takes.
const MaxPurge = 100

// Purge empties Cloudflare's cache of the hosts, which are in the zone.
func (c *Client) Purge(ctx context.Context, zoneID string, hosts []string) error {
	return c.do(ctx, http.MethodPost, "/zones/"+url.PathEscape(zoneID)+"/purge_cache", map[string]any{"hosts": hosts}, nil)
}

// Replace deletes records of a zone and creates others in their place, all or
// nothing. It returns the created ones with their IDs.
func (c *Client) Replace(ctx context.Context, zoneID string, remove []string, add []Record) ([]Record, error) {
	deletes := make([]map[string]string, len(remove))
	for i, id := range remove {
		deletes[i] = map[string]string{"id": id}
	}
	posts := make([]Record, len(add))
	for i, r := range add {
		if posts[i] = r; r.TTL == 0 {
			posts[i].TTL = 1 // automatic
		}
	}
	var out struct {
		Posts []Record `json:"posts"`
	}
	err := c.do(ctx, http.MethodPost, "/zones/"+url.PathEscape(zoneID)+"/dns_records/batch", map[string]any{"deletes": deletes, "posts": posts}, &out)
	if err == nil && len(out.Posts) != len(add) {
		return nil, &Error{Message: "it did not say which records it made"}
	}
	return out.Posts, err
}

// Tunnel is a tunnel as Cloudflare knows it.
type Tunnel struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Status is inactive, before it first connects, healthy, degraded or
	// down.
	Status    string     `json:"status"`
	DeletedAt *time.Time `json:"deleted_at"`
}

// Up reports whether visitors get through it.
func (t Tunnel) Up() bool { return t.Status == "healthy" || t.Status == "degraded" }

func tunnels(account string) string { return "/accounts/" + url.PathEscape(account) + "/cfd_tunnel" }

// CreateTunnel makes a tunnel that is configured where it runs, and not at
// Cloudflare.
func (c *Client) CreateTunnel(ctx context.Context, account, name string) (Tunnel, error) {
	var out Tunnel
	err := c.do(ctx, http.MethodPost, tunnels(account), map[string]string{"name": name, "config_src": "local"}, &out)
	if err == nil && out.ID == "" {
		err = &Error{Message: "it did not say which tunnel it made"}
	}
	return out, err
}

// MayTunnel asks whether the token may use an account's tunnels. Cloudflare
// has no way to ask what a token may do, so it asks for one tunnel.
func (c *Client) MayTunnel(ctx context.Context, account string) (bool, error) {
	err := c.do(ctx, http.MethodGet, tunnels(account)+"?per_page=1&is_deleted=false", nil, nil)
	if e, ok := err.(*Error); ok && (e.Status == http.StatusUnauthorized || e.Status == http.StatusForbidden) {
		return false, nil
	}
	return err == nil, err
}

// TunnelToken returns what cloudflared signs in with.
func (c *Client) TunnelToken(ctx context.Context, account, id string) (string, error) {
	var out string
	err := c.do(ctx, http.MethodGet, tunnels(account)+"/"+url.PathEscape(id)+"/token", nil, &out)
	if err == nil && out == "" {
		err = &Error{Message: "it gave no token for the tunnel"}
	}
	return out, err
}

// Tunnel looks a tunnel up. One that was deleted is an Error with status 404.
func (c *Client) Tunnel(ctx context.Context, account, id string) (Tunnel, error) {
	var out Tunnel
	err := c.do(ctx, http.MethodGet, tunnels(account)+"/"+url.PathEscape(id), nil, &out)
	if err == nil && out.DeletedAt != nil {
		err = &Error{Status: http.StatusNotFound, Message: "the tunnel was deleted"}
	}
	return out, err
}

// DeleteTunnel ends a tunnel's connections and deletes it. One that is already
// gone is not an error.
func (c *Client) DeleteTunnel(ctx context.Context, account, id string) error {
	path := tunnels(account) + "/" + url.PathEscape(id)
	if err := c.do(ctx, http.MethodDelete, path+"/connections", nil, nil); err != nil && !NotFound(err) {
		return err
	}
	if err := c.do(ctx, http.MethodDelete, path, nil, nil); err != nil && !NotFound(err) {
		return err
	}
	return nil
}

// NotFound reports whether Cloudflare says that there is no such thing.
func NotFound(err error) bool {
	e, ok := err.(*Error)
	return ok && e.Status == http.StatusNotFound
}
