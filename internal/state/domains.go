package state

import (
	"context"
	"errors"
	"fmt"
	"net"
	"regexp"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/Disdemon/Slipway/internal/workload"
)

// Domain routes HTTPS traffic for a host name to one of a service's container
// ports. See docs/adr/0005-edge-proxy-and-tls.md.
type Domain struct {
	Host string `json:"host"`
	// Port is the container port; 0 means DefaultDomainPort.
	Port int `json:"port,omitempty"`
	// Proxied sends the domain's DNS records through Cloudflare's proxy,
	// when Slipway manages them. See
	// docs/adr/0044-cloud-servers-dns-and-wildcards.md.
	Proxied bool `json:"proxied,omitempty"`
	// NoCache asks Cloudflare to store none of the domain's answers. See
	// docs/adr/0087-cloudflare.md.
	NoCache bool `json:"no_cache,omitempty"`
	// Rules are its redirects, basic auth and response headers. In a change
	// to a service, leaving them out keeps the domain's. See
	// docs/adr/0053-domain-rules-and-maintenance.md.
	Rules *EdgeRules `json:"rules,omitempty"`
}

// DefaultDomainPort is the container port a domain routes to when none is
// given.
const DefaultDomainPort = 80

// ServiceOptions are the settings of a service beyond its workload spec.
type ServiceOptions struct {
	// New refuses the name of a service that exists, instead of changing it.
	New bool
	// PinnedNode, if not empty, pins the service to that node.
	PinnedNode string
	Domains    []Domain
	// Git, if set, builds the service from a repository; its spec then has
	// no image. See docs/adr/0007-builds-from-git.md.
	Git *GitSource
	// BuildVars, if not nil, replaces which variables the builds get; nil
	// keeps what the service has.
	BuildVars map[string]BuildScope
	// BuildFollows says the caller queues a build after this change, which
	// takes the variables with it: the change queues none of its own.
	BuildFollows bool
	// GitToken, if not nil, replaces the service's git token; "" removes it.
	// Nil keeps it.
	GitToken *string
	// Database, if set, makes the service a database: Slipway picks its
	// image, volume and health check, and generates its passwords when it
	// is made. A database stays one when changed without it. See
	// docs/adr/0012-databases.md.
	Database *Database
	// Upload, for a service built from uploaded source, is the digest of
	// the source to build; empty keeps building the last one.
	Upload string
	// InitialSecrets are a new service's secrets: for a database, its
	// passwords instead of generated ones (as a Compose file gives them),
	// and for another service, a template's generated ones. Later they are
	// kept as they are.
	InitialSecrets map[string]string
	// StackID, if set, marks the service as made by that stack. See
	// docs/adr/0019-compose.md.
	StackID string
}

var hostLabelRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// ValidateDomain checks that host is a plain lowercase host name with at
// least two labels: no wildcard, port, IP address or trailing dot.
func ValidateDomain(host string) error { return validateDomain(host) }

func validateDomain(host string) error {
	bad := func(why string) error { return fmt.Errorf("domain %q %s", host, why) }
	switch {
	case host == "":
		return bad("is empty")
	case len(host) > 253:
		return bad("is longer than 253 characters")
	case strings.HasPrefix(host, "*."):
		return bad("is a wildcard; wildcard domains are not supported yet")
	case net.ParseIP(host) != nil:
		return bad("is an IP address; give a host name")
	case strings.ContainsAny(host, ":/"):
		return bad("must be a host name only, without a scheme, port or path")
	case host != strings.ToLower(host):
		return bad("must be lowercase")
	}
	labels := strings.Split(host, ".")
	if len(labels) < 2 {
		return bad("needs at least two labels, such as app.example.com")
	}
	for _, l := range labels {
		if !hostLabelRe.MatchString(l) {
			return bad("is not a valid host name")
		}
	}
	return nil
}

// normalizeDomains validates domains, fills in default ports and sorts them.
func normalizeDomains(in []Domain) ([]Domain, error) {
	out := make([]Domain, 0, len(in))
	seen := map[string]bool{}
	for _, d := range in {
		if err := validateDomain(d.Host); err != nil {
			return nil, err
		}
		if seen[d.Host] {
			return nil, fmt.Errorf("domain %s is listed twice", d.Host)
		}
		seen[d.Host] = true
		if d.Port == 0 {
			d.Port = DefaultDomainPort
		}
		if d.Port < 1 || d.Port > 65535 {
			return nil, fmt.Errorf("domain %s: port %d is out of range", d.Host, d.Port)
		}
		if d.Rules != nil {
			rules, err := d.Rules.Normalized(d.Host)
			if err != nil {
				return nil, fmt.Errorf("domain %s: %w", d.Host, err)
			}
			if rules == nil {
				rules = &EdgeRules{} // given, and empty: remove them
			}
			d.Rules = rules
		}
		out = append(out, d)
	}
	slices.SortFunc(out, func(a, b Domain) int { return strings.Compare(a.Host, b.Host) })
	return out, nil
}

// reservedHostPorts are taken by the edge proxy on every node.
var reservedHostPorts = []workload.Port{
	{HostPort: 80, Protocol: "tcp"},
	{HostPort: 443, Protocol: "tcp"},
	{HostPort: 443, Protocol: "udp"},
}

// checkReservedPorts refuses a spec that publishes a host port the edge
// proxy needs.
func checkReservedPorts(spec workload.Spec) error {
	for _, p := range spec.Normalized().Ports {
		for _, r := range reservedHostPorts {
			if p.HostPort == r.HostPort && p.Protocol == r.Protocol {
				return fmt.Errorf("port %d on the server is reserved for Slipway, which serves websites on it; to put this service online, give it a domain", p.HostPort)
			}
		}
	}
	return nil
}

// setDomains replaces a service's domains. It refuses a domain another
// service already has. The caller holds the placement lock, so no other
// service can claim one in between.
func setDomains(ctx context.Context, tx pgx.Tx, serviceID string, domains []Domain) error {
	hosts := make([]string, len(domains))
	for i, d := range domains {
		hosts[i] = d.Host
	}
	var host, project, service string
	err := tx.QueryRow(ctx,
		`SELECT d.host, p.name, s.name FROM service_domains d
		 JOIN services s ON s.id = d.service_id JOIN projects p ON p.id = s.project_id
		 WHERE d.host = ANY($1) AND d.service_id <> $2 ORDER BY d.host LIMIT 1`,
		hosts, serviceID).Scan(&host, &project, &service)
	if err == nil {
		return kindError(ErrConflict, fmt.Errorf("domain %s is already used by %s/%s", host, project, service))
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	err = tx.QueryRow(ctx, "SELECT domain FROM panel_addresses WHERE domain = ANY($1) LIMIT 1", hosts).Scan(&host)
	if err == nil {
		return kindError(ErrConflict, fmt.Errorf("domain %s is the dashboard's own", host))
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if _, err := tx.Exec(ctx, "DELETE FROM service_domains WHERE service_id = $1", serviceID); err != nil {
		return err
	}
	for _, d := range domains {
		rules, auth, err := storedRules(d.Rules)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "INSERT INTO service_domains (host, service_id, port, proxied, rules, auth, no_cache) VALUES ($1, $2, $3, $4, $5, $6, $7)",
			d.Host, serviceID, d.Port, d.Proxied, rules, auth, d.NoCache); err != nil {
			return err
		}
	}
	return nil
}
