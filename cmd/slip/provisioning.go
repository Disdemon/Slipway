package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"text/tabwriter"
	"time"
)

// Cloud servers, DNS records and wildcard certificates. See
// docs/adr/0044-cloud-servers-dns-and-wildcards.md.

const cloudUsage = `Usage:
  slip cloud                                    Providers and the servers Slipway made
  slip cloud token set <hetzner|digitalocean>   Save a provider's API token, read from standard input
  slip cloud token rm <provider>                Forget it
  slip cloud options [--region R] <provider>    Regions and sizes, with monthly prices
  slip cloud create --provider P --region R --size S [--image I] <name>
                                                Make a server; it installs the agent and joins
  slip cloud rm <name>                          Destroy a server that has not joined

A server that joined is removed with slip nodes remove, which destroys it at
the provider once its services run elsewhere (--keep leaves it running). It is
refused while services have files there, unless you add --delete-data.`

func cloudCommand(c *client, args []string, stdout, stderr io.Writer) error {
	switch {
	case len(args) == 0 || args[0] == "ls":
		return cloudList(c, stdout)
	case args[0] == "token" && len(args) == 3 && args[1] == "set":
		tok, err := readAPIToken("slip cloud token set " + args[2])
		if err != nil {
			return err
		}
		fmt.Fprintf(stderr, "Checking the token with %s...\n", args[2])
		if err := c.do(http.MethodPut, "/api/v1/cloud/providers/"+url.PathEscape(args[2])+"/token", map[string]string{"token": tok}, nil); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "Token saved. See what you can make with: slip cloud options %s\n", args[2])
		return nil
	case args[0] == "token" && len(args) == 3 && args[1] == "rm":
		if err := c.do(http.MethodDelete, "/api/v1/cloud/providers/"+url.PathEscape(args[2])+"/token", nil, nil); err != nil {
			return err
		}
		fmt.Fprintln(stdout, "Token forgotten. Servers made with it keep running; Slipway can no longer destroy them.")
		return nil
	case args[0] == "options":
		return cloudOptions(c, args[1:], stdout, stderr)
	case args[0] == "create":
		return cloudCreate(c, args[1:], stdout, stderr)
	case args[0] == "rm" && len(args) == 2:
		if err := c.do(http.MethodDelete, "/api/v1/cloud/servers/"+url.PathEscape(args[1]), nil, nil); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "Destroyed %s at its provider.\n", args[1])
		return nil
	}
	return errors.New(cloudUsage)
}

// readAPIToken reads an API token from standard input.
func readAPIToken(command string) (string, error) {
	raw, err := io.ReadAll(io.LimitReader(stdin, 8<<10))
	if err != nil {
		return "", err
	}
	tok := strings.TrimSpace(string(raw))
	if tok == "" {
		return "", fmt.Errorf("give the token on standard input, such as: echo $TOKEN | %s", command)
	}
	return tok, nil
}

type cloudServerView struct {
	ID       string  `json:"id"`
	Provider string  `json:"provider"`
	Name     string  `json:"name"`
	Region   string  `json:"region"`
	Size     string  `json:"size"`
	Monthly  float64 `json:"monthly"`
	Currency string  `json:"currency"`
	IPv4     string  `json:"ipv4"`
	Status   string  `json:"status"`
	Message  string  `json:"message"`
	NodeID   string  `json:"node_id"`
}

func cloudList(c *client, stdout io.Writer) error {
	var v struct {
		Providers []struct {
			ID         string `json:"id"`
			Title      string `json:"title"`
			Configured bool   `json:"configured"`
		} `json:"providers"`
		Servers []cloudServerView `json:"servers"`
	}
	if err := c.do(http.MethodGet, "/api/v1/cloud", nil, &v); err != nil {
		return err
	}
	for _, p := range v.Providers {
		state := "no token (slip cloud token set " + p.ID + ")"
		if p.Configured {
			state = "token set"
		}
		fmt.Fprintf(stdout, "%-14s %s\n", p.Title, state)
	}
	if len(v.Servers) == 0 {
		fmt.Fprintln(stdout, "\nNo servers made by Slipway. Make one with: slip cloud create --provider hetzner --region fsn1 --size cx22 web-1")
		return nil
	}
	fmt.Fprintln(stdout)
	tw := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tPROVIDER\tREGION\tSIZE\tMONTHLY\tADDRESS\tSTATUS")
	for _, s := range v.Servers {
		status := s.Status
		if s.NodeID != "" && s.Status == "ready" {
			status = "joined as " + s.NodeID
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", s.Name, s.Provider, s.Region, s.Size, price(s.Monthly, s.Currency), dash(s.IPv4), status)
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	for _, s := range v.Servers {
		if s.Message != "" && s.Status != "ready" {
			fmt.Fprintf(stdout, "%s: %s\n", s.Name, s.Message)
		}
	}
	return nil
}

func price(amount float64, currency string) string {
	if amount == 0 {
		return "-"
	}
	return fmt.Sprintf("%.2f %s", amount, currency)
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func cloudOptions(c *client, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("cloud options", flag.ContinueOnError)
	fs.SetOutput(stderr)
	region := fs.String("region", "", "show only the sizes available in this region")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New(cloudUsage)
	}
	var o struct {
		Regions []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"regions"`
		Sizes []struct {
			ID       string             `json:"id"`
			CPUs     int                `json:"cpus"`
			MemoryMB int                `json:"memory_mb"`
			DiskGB   int                `json:"disk_gb"`
			Arch     string             `json:"arch"`
			Monthly  float64            `json:"monthly"`
			Currency string             `json:"currency"`
			Regions  []string           `json:"regions"`
			Prices   map[string]float64 `json:"prices"`
		} `json:"sizes"`
		Images []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"images"`
	}
	if err := c.do(http.MethodGet, "/api/v1/cloud/providers/"+url.PathEscape(fs.Arg(0))+"/options", nil, &o); err != nil {
		return err
	}
	var regions []string
	for _, r := range o.Regions {
		regions = append(regions, r.ID+" ("+r.Name+")")
	}
	fmt.Fprintf(stdout, "Regions: %s\n", strings.Join(regions, ", "))
	var images []string
	for _, im := range o.Images {
		images = append(images, im.ID)
	}
	fmt.Fprintf(stdout, "Images:  %s (the first is the default)\n\n", strings.Join(images, ", "))
	tw := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "SIZE\tCPUS\tMEMORY\tDISK\tARCH\tMONTHLY")
	for _, s := range o.Sizes {
		amount := s.Monthly
		if *region != "" {
			if !contains(s.Regions, *region) {
				continue
			}
			if p, ok := s.Prices[*region]; ok {
				amount = p
			}
		}
		fmt.Fprintf(tw, "%s\t%d\t%.0f GB\t%d GB\t%s\t%s\n", s.ID, s.CPUs, float64(s.MemoryMB)/1024, s.DiskGB, s.Arch, price(amount, s.Currency))
	}
	return tw.Flush()
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func cloudCreate(c *client, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("cloud create", flag.ContinueOnError)
	fs.SetOutput(stderr)
	provider := fs.String("provider", "", "hetzner or digitalocean")
	region := fs.String("region", "", "where, from slip cloud options")
	size := fs.String("size", "", "how big, from slip cloud options")
	image := fs.String("image", "", "the operating system; the provider's first Slipway image when empty")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 || *provider == "" || *region == "" || *size == "" {
		return errors.New(cloudUsage)
	}
	var s cloudServerView
	err := c.do(http.MethodPost, "/api/v1/cloud/servers", map[string]string{"provider": *provider, "name": fs.Arg(0),
		"region": *region, "size": *size, "image": *image}, &s)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "Created %s at %s (%s, %s, %s a month). It installs slip-agent and joins in a few minutes: watch with slip nodes.\n",
		s.Name, s.Provider, s.Region, s.Size, price(s.Monthly, s.Currency))
	return nil
}

const dnsUsage = `Usage:
  slip dns                  What Slipway did about each domain's DNS records
  slip dns check            Look at Cloudflare again now, after you changed something there
  slip dns clear <project> <domain>
                            Clear Cloudflare's cache of a domain; each deploy does so by itself
  slip dns token set        Save a Cloudflare API token, read from standard input
  slip dns token rm         Forget it; the records stay at Cloudflare

With a token, every domain in a zone the token can edit gets A and AAAA
records to the servers that serve it. Slipway never changes a record it did
not create. The token needs Zone:Read and DNS:Edit, and Cache Purge:Purge to
clear the cache and Cloudflare Tunnel:Edit for slip nodes tunnel.`

func dnsCommand(c *client, args []string, stdout, stderr io.Writer) error {
	switch {
	case len(args) == 0 || args[0] == "status":
		return dnsStatus(c, http.MethodGet, "/api/v1/dns", stdout)
	case len(args) == 1 && args[0] == "check":
		return dnsStatus(c, http.MethodPost, "/api/v1/dns/check", stdout)
	case len(args) == 3 && args[0] == "clear":
		if err := c.do(http.MethodPost, "/api/v1/projects/"+url.PathEscape(args[1])+"/domains/"+url.PathEscape(args[2])+"/clear-cache", nil, nil); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "Cloudflare gets %s from the server again.\n", args[2])
		return nil
	case len(args) == 3 && args[0] == "token" && args[1] == "set" || len(args) == 2 && args[0] == "token" && args[1] == "set":
		tok, err := readAPIToken("slip dns token set")
		if err != nil {
			return err
		}
		fmt.Fprintln(stderr, "Checking the token with Cloudflare...")
		if err := c.do(http.MethodPut, "/api/v1/dns", map[string]string{"token": tok}, nil); err != nil {
			return err
		}
		fmt.Fprintln(stdout, "Token saved; Slipway is setting the records. See them with: slip dns")
		return nil
	case len(args) == 2 && args[0] == "token" && args[1] == "rm":
		if err := c.do(http.MethodDelete, "/api/v1/dns", nil, nil); err != nil {
			return err
		}
		fmt.Fprintln(stdout, "Token forgotten. The records Slipway made stay at Cloudflare; it no longer changes them.")
		return nil
	}
	return errors.New(dnsUsage)
}

func dnsStatus(c *client, method, path string, stdout io.Writer) error {
	var st struct {
		Configured bool `json:"configured"`
		Zones      []struct {
			Name string `json:"name"`
		} `json:"zones"`
		Hosts []struct {
			Host    string   `json:"host"`
			Project string   `json:"project"`
			Service string   `json:"service"`
			Proxied bool     `json:"proxied"`
			State   string   `json:"state"`
			Message string   `json:"message"`
			Records []string `json:"records"`
			Kind    string   `json:"kind"`
			Tunnel  bool     `json:"tunnel"`
			Note    string   `json:"note"`
			Cache   string   `json:"cache_error"`
		} `json:"hosts"`
		CheckedAt *time.Time `json:"checked_at"`
		Error     string     `json:"error"`
		Tunnels   *bool      `json:"tunnels"`
	}
	if err := c.do(method, path, nil, &st); err != nil {
		return err
	}
	if !st.Configured {
		fmt.Fprintln(stdout, "Slipway does not manage DNS. Give it a Cloudflare token with: echo $CF_TOKEN | slip dns token set")
		return nil
	}
	var zones []string
	for _, z := range st.Zones {
		zones = append(zones, z.Name)
	}
	fmt.Fprintf(stdout, "Cloudflare zones: %s\n", strings.Join(zones, ", "))
	if st.Error != "" {
		fmt.Fprintf(stdout, "Last check failed: %s\n", st.Error)
	}
	if st.Tunnels != nil && !*st.Tunnels {
		fmt.Fprintln(stdout, "The token may not make tunnels. That takes the permission Account, Cloudflare Tunnel: Edit.")
	}
	if len(st.Hosts) == 0 {
		fmt.Fprintln(stdout, "No domains yet.")
		return nil
	}
	fmt.Fprintln(stdout)
	tw := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "DOMAIN\tSERVICE\tSTATE\tRECORDS")
	for _, h := range st.Hosts {
		state := h.State
		switch {
		case h.Tunnel:
			state += " (tunnel)"
		case h.Proxied:
			state += " (proxied)"
		}
		whose := h.Project + "/" + h.Service
		switch h.Kind {
		case "dashboard":
			whose = "the dashboard"
		case "status_page":
			whose = "a status page"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", h.Host, whose, state, dash(strings.Join(h.Records, ", ")))
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	for _, h := range st.Hosts {
		if h.State != "managed" && h.Message != "" {
			fmt.Fprintf(stdout, "%s: %s\n", h.Host, h.Message)
		}
		if h.Note != "" {
			fmt.Fprintf(stdout, "%s: %s\n", h.Host, h.Note)
		}
		if h.Cache != "" {
			fmt.Fprintf(stdout, "%s: its cache was not cleared: %s\n", h.Host, h.Cache)
		}
	}
	return nil
}

const certsUsage = `Usage:
  slip certs                    Wildcard certificates slipd issues, and when they expire
  slip certs add <*.domain>     Issue one, such as *.apps.example.com (needs slip dns token set)
  slip certs renew <*.domain>   Issue it again now
  slip certs rm <*.domain>      Stop using it; names under it get their own certificates

A preview domain in a Cloudflare zone gets its wildcard on its own.`

func certsCommand(c *client, args []string, stdout io.Writer) error {
	switch {
	case len(args) == 0 || args[0] == "ls":
		var v struct {
			Certificates []struct {
				Name     string     `json:"name"`
				Auto     bool       `json:"auto"`
				Status   string     `json:"status"`
				Message  string     `json:"message"`
				NotAfter *time.Time `json:"not_after"`
			} `json:"certificates"`
		}
		if err := c.do(http.MethodGet, "/api/v1/certificates", nil, &v); err != nil {
			return err
		}
		if len(v.Certificates) == 0 {
			fmt.Fprintln(stdout, "No wildcard certificates. Add one with: slip certs add '*.apps.example.com'")
			return nil
		}
		tw := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "NAME\tSTATUS\tEXPIRES\tNOTE")
		for _, w := range v.Certificates {
			exp := "-"
			if w.NotAfter != nil {
				exp = w.NotAfter.Local().Format("2006-01-02")
			}
			note := w.Message
			if w.Auto && note == "" {
				note = "for previews"
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", w.Name, w.Status, exp, note)
		}
		return tw.Flush()
	case args[0] == "add" && len(args) == 2:
		if err := c.do(http.MethodPost, "/api/v1/certificates", map[string]string{"name": args[1]}, nil); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "Issuing %s through Let's Encrypt; it takes a minute or two. Check with: slip certs\n", args[1])
		return nil
	case args[0] == "renew" && len(args) == 2:
		if err := c.do(http.MethodPost, "/api/v1/certificates/"+url.PathEscape(args[1])+"/renew", nil, nil); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "Issuing %s again.\n", args[1])
		return nil
	case args[0] == "rm" && len(args) == 2:
		if err := c.do(http.MethodDelete, "/api/v1/certificates/"+url.PathEscape(args[1]), nil, nil); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "Removed %s.\n", args[1])
		return nil
	}
	return errors.New(certsUsage)
}

const tunnelUsage = `Usage:
  slip nodes tunnel [--account ID] <node-id>   Let visitors in through Cloudflare
  slip nodes tunnel --off <node-id>            Move its domains off the tunnel and delete it

The server connects to Cloudflare, and visitors come in through that: it needs
no open ports. Its domains must be in a Cloudflare account that the token of
slip dns token set can edit. --account says which, if there are several.`

func nodesTunnel(c *client, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("nodes tunnel", flag.ContinueOnError)
	fs.SetOutput(stderr)
	account := fs.String("account", "", "the Cloudflare account to make it in, by ID")
	off := fs.Bool("off", false, "turn it off")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New(tunnelUsage)
	}
	path := "/api/v1/nodes/" + url.PathEscape(fs.Arg(0)) + "/tunnel"
	if *off {
		if err := c.do(http.MethodDelete, path, nil, nil); err != nil {
			return err
		}
		fmt.Fprintln(stdout, "Its domains move off the tunnel, which is deleted then. They need ports 80 and 443 open again. See slip dns.")
		return nil
	}
	if err := c.do(http.MethodPut, path, map[string]string{"account_id": *account}, nil); err != nil {
		return err
	}
	fmt.Fprintln(stdout, "The tunnel is starting. Its domains move to it once Cloudflare says it is connected; watch with slip dns.")
	return nil
}
