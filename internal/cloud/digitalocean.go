package cloud

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
)

// digitalOcean is the DigitalOcean API: https://docs.digitalocean.com/reference/api/.
type digitalOcean struct{ api }

// digitalOceanImages are the systems the installer supports.
var digitalOceanImages = []Image{
	{ID: "ubuntu-24-04-x64", Name: "Ubuntu 24.04"},
	{ID: "ubuntu-22-04-x64", Name: "Ubuntu 22.04"},
	{ID: "debian-12-x64", Name: "Debian 12"},
}

func (d *digitalOcean) Check(ctx context.Context) error {
	return d.do(ctx, http.MethodGet, "/account", nil, nil)
}

func (d *digitalOcean) Options(ctx context.Context) (Options, error) {
	var regions struct {
		Regions []struct {
			Slug      string `json:"slug"`
			Name      string `json:"name"`
			Available bool   `json:"available"`
		} `json:"regions"`
	}
	if err := d.do(ctx, http.MethodGet, "/regions?per_page=200", nil, &regions); err != nil {
		return Options{}, err
	}
	var sizes struct {
		Sizes []struct {
			Slug         string   `json:"slug"`
			Memory       int      `json:"memory"` // MB
			VCPUs        int      `json:"vcpus"`
			Disk         int      `json:"disk"`
			PriceMonthly float64  `json:"price_monthly"`
			Regions      []string `json:"regions"`
			Available    bool     `json:"available"`
		} `json:"sizes"`
	}
	if err := d.do(ctx, http.MethodGet, "/sizes?per_page=200", nil, &sizes); err != nil {
		return Options{}, err
	}
	var o Options
	for _, r := range regions.Regions {
		if r.Available {
			o.Regions = append(o.Regions, Region{ID: r.Slug, Name: r.Name})
		}
	}
	for _, s := range sizes.Sizes {
		// DokForge needs 1 GB to run the agent, Caddy and an app.
		if !s.Available || len(s.Regions) == 0 || s.Memory < 1024 {
			continue
		}
		o.Sizes = append(o.Sizes, Size{ID: s.Slug, CPUs: s.VCPUs, MemoryMB: s.Memory, DiskGB: s.Disk, Arch: "amd64",
			Monthly: s.PriceMonthly, Currency: "USD", Regions: s.Regions})
	}
	sortSizes(o.Sizes)
	o.Images = digitalOceanImages
	return o, nil
}

type droplet struct {
	ID       int64  `json:"id"`
	Name     string `json:"name"`
	Status   string `json:"status"`
	Networks struct {
		V4 []struct {
			IPAddress string `json:"ip_address"`
			Type      string `json:"type"`
		} `json:"v4"`
		V6 []struct {
			IPAddress string `json:"ip_address"`
			Type      string `json:"type"`
		} `json:"v6"`
	} `json:"networks"`
}

func (d droplet) server() Server {
	out := Server{ID: strconv.FormatInt(d.ID, 10), Name: d.Name, Status: d.Status}
	for _, n := range d.Networks.V4 {
		if n.Type == "public" {
			out.IPv4 = n.IPAddress
		}
	}
	for _, n := range d.Networks.V6 {
		if n.Type == "public" {
			out.IPv6 = n.IPAddress
		}
	}
	return out
}

func (d *digitalOcean) Create(ctx context.Context, req CreateRequest) (Server, error) {
	tags := []string{"dokforge"}
	if req.Marker != "" {
		tags = append(tags, "dokforge_"+req.Marker)
	}
	body := map[string]any{
		"name":      req.Name,
		"region":    req.Region,
		"size":      req.Size,
		"image":     req.Image,
		"user_data": req.UserData,
		"ipv6":      true,
		"tags":      tags,
	}
	var out struct {
		Droplet droplet `json:"droplet"`
	}
	if err := d.do(ctx, http.MethodPost, "/droplets", body, &out); err != nil {
		return Server{}, err
	}
	return out.Droplet.server(), nil
}

func (d *digitalOcean) Find(ctx context.Context, marker string) (Server, error) {
	var out struct {
		Droplets []droplet `json:"droplets"`
	}
	if err := d.do(ctx, http.MethodGet, "/droplets?tag_name="+url.QueryEscape("dokforge_"+marker), nil, &out); err != nil {
		if isNotFound(err) { // no such tag
			return Server{}, ErrGone
		}
		return Server{}, err
	}
	if len(out.Droplets) == 0 {
		return Server{}, ErrGone
	}
	return out.Droplets[0].server(), nil
}

func (d *digitalOcean) Get(ctx context.Context, id string) (Server, error) {
	var out struct {
		Droplet droplet `json:"droplet"`
	}
	if err := d.do(ctx, http.MethodGet, "/droplets/"+id, nil, &out); err != nil {
		if isNotFound(err) {
			return Server{}, ErrGone
		}
		return Server{}, err
	}
	return out.Droplet.server(), nil
}

func (d *digitalOcean) Delete(ctx context.Context, id string) error {
	err := d.do(ctx, http.MethodDelete, "/droplets/"+id, nil, nil)
	if isNotFound(err) {
		return nil
	}
	return err
}
