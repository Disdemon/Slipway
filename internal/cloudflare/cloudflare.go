// Package cloudflare manages DNS records through Cloudflare's API: the
// records of DokForge's domains, and the TXT records of ACME DNS challenges.
// See docs/adr/0044-cloud-servers-dns-and-wildcards.md.
package cloudflare

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Comment marks the records DokForge creates.
const Comment = "Managed by DokForge"

// Client is Cloudflare's API with an API token.
type Client struct {
	Token string
	// Base replaces the API's address, for tests.
	Base string
	HTTP *http.Client
}

// New returns a client for token.
func New(token string) *Client {
	return &Client{Token: strings.TrimSpace(token)}
}

// Zone is a DNS zone the token can edit.
type Zone struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Account is whose zone it is.
	Account Account `json:"account"`
}

// Account is a Cloudflare account.
type Account struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Record is a DNS record.
type Record struct {
	ID      string `json:"id,omitempty"`
	Type    string `json:"type"`
	Name    string `json:"name"`
	Content string `json:"content"`
	Proxied bool   `json:"proxied"`
	TTL     int    `json:"ttl"`
	Comment string `json:"comment,omitempty"`
}

// Error is an error Cloudflare answered with.
type Error struct {
	Status  int
	Message string
}

func (e *Error) Error() string { return "Cloudflare: " + e.Message }

func (c *Client) do(ctx context.Context, method, path string, body, out any) error {
	base := c.Base
	if base == "" {
		base = "https://api.cloudflare.com/client/v4"
	}
	client := c.HTTP
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	var r io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		r = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, base+path, r)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("reach Cloudflare: %w", err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 8<<20))
	if err != nil {
		return fmt.Errorf("read Cloudflare's answer: %w", err)
	}
	var env struct {
		Success bool `json:"success"`
		Errors  []struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"errors"`
		Result     json.RawMessage `json:"result"`
		ResultInfo struct {
			Page       int `json:"page"`
			TotalPages int `json:"total_pages"`
		} `json:"result_info"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return &Error{Status: res.StatusCode, Message: http.StatusText(res.StatusCode)}
	}
	if !env.Success || res.StatusCode >= 300 {
		msg := http.StatusText(res.StatusCode)
		if len(env.Errors) > 0 {
			msg = env.Errors[0].Message
		}
		if res.StatusCode == http.StatusUnauthorized || res.StatusCode == http.StatusForbidden {
			msg = "the API token was refused or may not do this; it needs " + needs(path) + " (" + msg + ")"
		}
		return &Error{Status: res.StatusCode, Message: msg}
	}
	if out != nil {
		return json.Unmarshal(env.Result, out)
	}
	return nil
}

// needs is the permission a token must have for a path of the API.
func needs(path string) string {
	switch {
	case strings.Contains(path, "/cfd_tunnel"):
		return "Cloudflare Tunnel:Edit on the account"
	case strings.HasSuffix(path, "/purge_cache"):
		return "Cache Purge:Purge on the zone"
	}
	return "Zone:Read and DNS:Edit"
}

// Verify checks the token is active.
func (c *Client) Verify(ctx context.Context) error {
	var out struct {
		Status string `json:"status"`
	}
	if err := c.do(ctx, http.MethodGet, "/user/tokens/verify", nil, &out); err != nil {
		return err
	}
	if out.Status != "active" {
		return &Error{Message: "the API token is " + out.Status + ", not active"}
	}
	return nil
}

// Zones lists the zones the token can see.
func (c *Client) Zones(ctx context.Context) ([]Zone, error) {
	var all []Zone
	for page := 1; page <= 20; page++ {
		var zones []Zone
		if err := c.do(ctx, http.MethodGet, fmt.Sprintf("/zones?per_page=50&page=%d", page), nil, &zones); err != nil {
			return nil, err
		}
		all = append(all, zones...)
		if len(zones) < 50 {
			break
		}
	}
	return all, nil
}

// Records lists the records named name in a zone, of every type.
func (c *Client) Records(ctx context.Context, zoneID, name string) ([]Record, error) {
	var out []Record
	err := c.do(ctx, http.MethodGet, "/zones/"+url.PathEscape(zoneID)+"/dns_records?per_page=100&name="+url.QueryEscape(name), nil, &out)
	return out, err
}

// ZoneRecords lists all records of a zone.
func (c *Client) ZoneRecords(ctx context.Context, zoneID string) ([]Record, error) {
	const size, pages = 100, 100
	all := []Record{}
	for page := 1; page <= pages; page++ {
		var records []Record
		if err := c.do(ctx, http.MethodGet, fmt.Sprintf("/zones/%s/dns_records?per_page=%d&page=%d", url.PathEscape(zoneID), size, page), nil, &records); err != nil {
			return nil, err
		}
		all = append(all, records...)
		if len(records) < size {
			return all, nil
		}
	}
	// Half a list would make the rest look deleted.
	return nil, fmt.Errorf("the zone has more than %d records", size*pages)
}

// Create adds a record and returns it with its ID.
func (c *Client) Create(ctx context.Context, zoneID string, r Record) (Record, error) {
	if r.TTL == 0 {
		r.TTL = 1 // automatic
	}
	var out Record
	err := c.do(ctx, http.MethodPost, "/zones/"+url.PathEscape(zoneID)+"/dns_records", r, &out)
	return out, err
}

// Update replaces a record.
func (c *Client) Update(ctx context.Context, zoneID string, r Record) error {
	if r.TTL == 0 {
		r.TTL = 1
	}
	return c.do(ctx, http.MethodPut, "/zones/"+url.PathEscape(zoneID)+"/dns_records/"+url.PathEscape(r.ID), r, nil)
}

// Delete removes a record. One that is already gone is not an error.
func (c *Client) Delete(ctx context.Context, zoneID, recordID string) error {
	err := c.do(ctx, http.MethodDelete, "/zones/"+url.PathEscape(zoneID)+"/dns_records/"+url.PathEscape(recordID), nil, nil)
	if e, ok := err.(*Error); ok && e.Status == http.StatusNotFound {
		return nil
	}
	return err
}

// ZoneFor finds the zone a name belongs to: the zone with the longest name
// that is the name or a parent of it.
func ZoneFor(zones []Zone, name string) (Zone, bool) {
	name = strings.TrimSuffix(strings.ToLower(name), ".")
	name = strings.TrimPrefix(name, "*.")
	var best Zone
	for _, z := range zones {
		zn := strings.ToLower(z.Name)
		if (name == zn || strings.HasSuffix(name, "."+zn)) && len(zn) > len(best.Name) {
			best = z
		}
	}
	return best, best.ID != ""
}
