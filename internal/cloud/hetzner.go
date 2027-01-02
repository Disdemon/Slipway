package cloud

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// hetzner is the Hetzner Cloud API: https://docs.hetzner.cloud.
type hetzner struct{ api }

// hetznerImages are the systems the installer supports.
var hetznerImages = []Image{
	{ID: "ubuntu-24.04", Name: "Ubuntu 24.04"},
	{ID: "ubuntu-22.04", Name: "Ubuntu 22.04"},
	{ID: "debian-12", Name: "Debian 12"},
}

func (h *hetzner) Check(ctx context.Context) error {
	// Listing SSH keys needs the token; creating servers needs it to write,
	// which only a create can show, so the error then says so.
	return h.do(ctx, http.MethodGet, "/ssh_keys?per_page=1", nil, nil)
}

func (h *hetzner) Options(ctx context.Context) (Options, error) {
	var locs struct {
		Locations []struct {
			Name        string `json:"name"`
			City        string `json:"city"`
			Country     string `json:"country"`
			Description string `json:"description"`
		} `json:"locations"`
	}
	if err := h.do(ctx, http.MethodGet, "/locations", nil, &locs); err != nil {
		return Options{}, err
	}
	var types struct {
		ServerTypes []struct {
			Name         string  `json:"name"`
			Cores        int     `json:"cores"`
			Memory       float64 `json:"memory"` // GB
			Disk         int     `json:"disk"`
			Architecture string  `json:"architecture"` // x86 or arm
			Deprecated   bool    `json:"deprecated"`
			Prices       []struct {
				Location     string `json:"location"`
				PriceMonthly struct {
					Gross string `json:"gross"`
				} `json:"price_monthly"`
			} `json:"prices"`
		} `json:"server_types"`
	}
	if err := h.do(ctx, http.MethodGet, "/server_types?per_page=50", nil, &types); err != nil {
		return Options{}, err
	}
	var o Options
	for _, l := range locs.Locations {
		o.Regions = append(o.Regions, Region{ID: l.Name, Name: l.City + ", " + l.Country})
	}
	for _, t := range types.ServerTypes {
		if t.Deprecated {
			continue
		}
		s := Size{ID: t.Name, CPUs: t.Cores, MemoryMB: int(t.Memory * 1024), DiskGB: t.Disk, Arch: "amd64", Currency: "EUR", Prices: map[string]float64{}}
		if t.Architecture == "arm" {
			s.Arch = "arm64"
		}
		for _, p := range t.Prices {
			price, err := strconv.ParseFloat(strings.TrimSpace(p.PriceMonthly.Gross), 64)
			if err != nil {
				continue
			}
			s.Regions = append(s.Regions, p.Location)
			s.Prices[p.Location] = price
			if s.Monthly == 0 || price < s.Monthly {
				s.Monthly = price
			}
		}
		if len(s.Regions) > 0 {
			o.Sizes = append(o.Sizes, s)
		}
	}
	sortSizes(o.Sizes)
	o.Images = hetznerImages
	return o, nil
}

type hetznerServer struct {
	ID        int64  `json:"id"`
	Name      string `json:"name"`
	Status    string `json:"status"`
	PublicNet struct {
		IPv4 *struct {
			IP string `json:"ip"`
		} `json:"ipv4"`
		IPv6 *struct {
			IP string `json:"ip"` // a /64, such as 2001:db8::/64
		} `json:"ipv6"`
	} `json:"public_net"`
}

func (s hetznerServer) server() Server {
	out := Server{ID: strconv.FormatInt(s.ID, 10), Name: s.Name, Status: s.Status}
	if s.PublicNet.IPv4 != nil {
		out.IPv4 = s.PublicNet.IPv4.IP
	}
	if s.PublicNet.IPv6 != nil && s.PublicNet.IPv6.IP != "" {
		// The server answers on the network's first address.
		out.IPv6 = strings.TrimSuffix(s.PublicNet.IPv6.IP, "/64") + "1"
	}
	return out
}

func (h *hetzner) Create(ctx context.Context, req CreateRequest) (Server, error) {
	labels := map[string]string{"dokforge": "true"}
	if req.Marker != "" {
		labels["dokforge-id"] = req.Marker
	}
	body := map[string]any{
		"name":        req.Name,
		"server_type": req.Size,
		"location":    req.Region,
		"image":       req.Image,
		"user_data":   req.UserData,
		"labels":      labels,
		"public_net":  map[string]bool{"enable_ipv4": true, "enable_ipv6": true},
	}
	var out struct {
		Server hetznerServer `json:"server"`
	}
	if err := h.do(ctx, http.MethodPost, "/servers", body, &out); err != nil {
		return Server{}, err
	}
	return out.Server.server(), nil
}

func (h *hetzner) Find(ctx context.Context, marker string) (Server, error) {
	var out struct {
		Servers []hetznerServer `json:"servers"`
	}
	if err := h.do(ctx, http.MethodGet, "/servers?label_selector="+url.QueryEscape("dokforge-id=="+marker), nil, &out); err != nil {
		return Server{}, err
	}
	if len(out.Servers) == 0 {
		return Server{}, ErrGone
	}
	return out.Servers[0].server(), nil
}

func (h *hetzner) Get(ctx context.Context, id string) (Server, error) {
	var out struct {
		Server hetznerServer `json:"server"`
	}
	if err := h.do(ctx, http.MethodGet, "/servers/"+id, nil, &out); err != nil {
		if isNotFound(err) {
			return Server{}, ErrGone
		}
		return Server{}, err
	}
	return out.Server.server(), nil
}

func (h *hetzner) Delete(ctx context.Context, id string) error {
	err := h.do(ctx, http.MethodDelete, "/servers/"+id, nil, nil)
	if isNotFound(err) {
		return nil
	}
	return err
}
