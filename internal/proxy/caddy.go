package proxy

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"
)

// Route sends HTTPS traffic for Domain to Upstream, a host:port reachable
// from the proxy.
type Route struct {
	Domain   string
	Upstream string
	// More are further upstreams, for a service with replicas: requests are
	// balanced across all of them, and an upstream that cannot be reached
	// is skipped for a while. See docs/adr/0034-replicas.md.
	More []string
	// Lookup, if set, is the name the route's upstreams are looked up
	// under, through Options.Resolver, again every LookupRefresh; Port is
	// the port they listen on. The containers behind the domain can then
	// change without a reload. Upstream and More serve only when the
	// lookup fails, as while the agent restarts.
	Lookup string
	Port   uint32
	// Socket, if set, is a Unix socket, inside the proxy container, that
	// takes the requests instead: the agent's, for an app that may sleep.
	// Upstream serves only while nothing listens on it, as while the agent
	// restarts.
	Socket string
	// Balance balances a looked-up route across its upstreams, as for
	// several static ones: Caddy only learns how many there are when it
	// looks them up.
	Balance bool
	// Site, if set, is a website the proxy answers with itself, instead of
	// any upstream.
	Site *Site
	// ACMEPeers are the addresses of the other proxies serving Domain. DNS
	// may send the certificate authority to any of them, so an HTTP
	// challenge this proxy cannot answer is passed to each in turn, and
	// TLS-ALPN challenges, which cannot be passed on, are not used.
	ACMEPeers []string
	// NoAccessLog leaves the domain's requests out of the request log, as
	// for the dashboard's.
	NoAccessLog bool
	// Redirects apply in order; the first that matches wins.
	Redirects []Redirect
	// Protected asks for the password of one of Users.
	Protected bool
	Users     []User
	// Headers change the headers of the responses.
	Headers []Header
	// Maintenance, if set, answers with a page instead.
	Maintenance *Maintenance
	// Paths go elsewhere; the first that matches counts.
	Paths []Path
	// Proxied is a domain that goes through Cloudflare's proxy: the visitor's
	// address it names goes to the request log and the upstreams, and never
	// counts for Maintenance.Allow.
	Proxied bool
	// NoCache asks Cloudflare to store none of the answers.
	NoCache bool
	// TraceEvery gives one request in so many a number that the app records it
	// under; 0 is none. See docs/adr/0122-following-a-request.md.
	TraceEvery int
	// dropPassword keeps a password given to the proxy from the upstreams.
	dropPassword bool
	// tunnel, for the requests that come through a tunnel, is the network it
	// is on.
	tunnel []string
	// beside is that this network is another platform's, whose proxy names
	// who connected to it, and not Cloudflare's.
	beside bool
	// visitor, if set, is the placeholder with the address the upstreams are
	// told instead of the connection's.
	visitor string
}

// acmeRelayHeader marks an ACME challenge passed on from another proxy, so
// it is not passed on again.
const acmeRelayHeader = "X-Dokforge-Acme-Relay"

// Options are the parts of the Caddy configuration that are not routes.
type Options struct {
	// AdminSocket is the path, inside the proxy container, of the Unix
	// socket the admin API listens on.
	AdminSocket string
	// ACMEEmail is given to the certificate authorities. With it, ZeroSSL
	// is used when Let's Encrypt fails.
	ACMEEmail string
	// Certificates are wildcard certificates dokd issued. A route they
	// cover uses one instead of getting its own. See
	// docs/adr/0044-cloud-servers-dns-and-wildcards.md.
	Certificates []Certificate
	// Resolver is the network address of the DNS server that answers the
	// routes' lookups, such as unix//run/dokforge/dns.sock.
	Resolver string
	// AccessLog, if set, is the file, inside the proxy container, that
	// requests to the routes' domains are logged to, without their query
	// strings, headers or cookies. See docs/adr/0051-stored-logs.md.
	AccessLog string
	// NoCertificates are domains that no certificate is needed for: their
	// visitors only come through the tunnel.
	NoCertificates []string
	// Tunnel is the network, such as 172.19.0.0/16, that the server's tunnel
	// is on; empty without one.
	Tunnel []string
	// Traces, if set, is the network address of the socket that takes what
	// apps record, sent to TracePort of the proxy on their networks.
	Traces    string
	TracePort int
	// Beside is set while another platform's proxy has the server's ports and
	// hands requests on. No other visitor can reach this one then, so it asks
	// for no certificates.
	Beside *Beside
}

// accessLogger is the name of the request log's logger.
const accessLogger = "dokforge"

// The request log is rotated at this size, keeping one old file: the agent
// reads it within seconds.
const accessLogMB = 10

// Certificate is a certificate the proxy is given rather than gets itself.
type Certificate struct {
	// Names are what it covers, such as *.apps.example.com.
	Names   []string
	CertPEM string
	KeyPEM  string
}

// covered reports whether one of the certificates covers host: a name
// equal to it, or a wildcard one label above it.
func covered(certs []Certificate, host string) bool {
	host = strings.ToLower(host)
	for _, c := range certs {
		for _, n := range c.Names {
			n = strings.ToLower(n)
			if n == host {
				return true
			}
			if parent, ok := strings.CutPrefix(n, "*."); ok {
				if label, rest, ok := strings.Cut(host, "."); ok && label != "" && rest == parent {
					return true
				}
			}
		}
	}
	return false
}

// zeroSSLCA is ZeroSSL's ACME directory, the fallback Caddy itself uses.
const zeroSSLCA = "https://acme.zerossl.com/v2/DV90"

// Config renders the complete Caddy JSON configuration for the routes. The
// output depends only on its input, so it can be compared to decide whether
// to reload.
func Config(routes []Route, opts Options) ([]byte, error) {
	routes = slices.Clone(routes)
	slices.SortFunc(routes, func(a, b Route) int { return strings.Compare(a.Domain, b.Domain) })

	httpRoutes := make([]any, 0, len(routes)+1)
	var public, relayed, given, without []string
	var relayRoutes []any
	for _, r := range routes {
		httpRoutes = append(httpRoutes, map[string]any{
			"match":    []any{map[string]any{"host": []string{r.Domain}}},
			"handle":   handlers(r, opts.Resolver),
			"terminal": true,
		})
		if Internal(r.Domain) {
			continue
		}
		if covered(opts.Certificates, r.Domain) {
			given = append(given, r.Domain)
			continue
		}
		if slices.ContainsFunc(opts.NoCertificates, func(d string) bool { return strings.EqualFold(d, r.Domain) }) {
			without = append(without, r.Domain)
			continue
		}
		if len(r.ACMEPeers) == 0 {
			public = append(public, r.Domain)
			continue
		}
		relayed = append(relayed, r.Domain)
		relayRoutes = append(relayRoutes, map[string]any{
			"match": []any{map[string]any{
				"host":   []string{r.Domain},
				"path":   []string{"/.well-known/acme-challenge/*"},
				"header": map[string]any{acmeRelayHeader: nil},
			}},
			"handle":   []any{acmeRelay(r.ACMEPeers)},
			"terminal": true,
		})
	}
	// Requests for any other host get a plain 404 rather than Caddy's
	// empty 200.
	httpRoutes = append(httpRoutes, noSuchDomain())

	main := map[string]any{
		// Automatic HTTPS adds the HTTP-to-HTTPS redirect on :80.
		"listen": []string{":443"},
		"routes": httpRoutes,
	}
	if skip := append(slices.Clone(given), without...); len(skip) > 0 {
		// These use the certificates loaded below, or need none; they still
		// get the redirect.
		main["automatic_https"] = map[string]any{"skip_certificates": skip}
	}
	// Only services' domains are logged: not a scanner asking for a host
	// no service has.
	logged := map[string]any{}
	if opts.AccessLog != "" {
		for _, r := range routes {
			if !r.NoAccessLog {
				logged[r.Domain] = []string{accessLogger}
			}
		}
	}
	if len(logged) > 0 {
		main["logs"] = map[string]any{"logger_names": logged, "skip_unmapped_hosts": true}
	}
	servers := map[string]any{"dokforge": main}
	if b := opts.Beside; b != nil {
		servers, relayRoutes, public, relayed = map[string]any{}, nil, nil, nil
		// Until the other proxy's network is known, it believes nobody.
		if len(b.From) > 0 {
			s := besideServer(routes, *b, opts.Resolver)
			if logs, ok := main["logs"]; ok {
				s["logs"] = logs
			}
			servers[besideName] = s
		}
	}
	if len(opts.Tunnel) > 0 {
		t := tunnelled(routes, opts.Tunnel, opts.Resolver)
		if logs, ok := main["logs"]; ok {
			t["logs"] = logs
		}
		servers[tunnelServer] = t
	}
	if len(relayRoutes) > 0 {
		// Caddy answers the challenges it started itself before any route
		// runs; these pass on the rest. A challenge passed on to us that we
		// cannot answer stops here. Automatic HTTPS adds its redirects to
		// this server after these routes.
		servers["dokforge-http"] = map[string]any{
			"listen": []string{":80"},
			"routes": append([]any{map[string]any{
				"match": []any{map[string]any{
					"host":   relayed,
					"path":   []string{"/.well-known/acme-challenge/*"},
					"header": map[string]any{acmeRelayHeader: []string{}},
				}},
				"handle":   []any{notFound("No such challenge here.\n")},
				"terminal": true,
			}}, relayRoutes...),
		}
	}
	if opts.Traces != "" {
		servers[traceServer] = traceReceiver(opts.Traces, opts.TracePort)
	}
	apps := map[string]any{
		"http": map[string]any{"servers": servers},
		// Certificates for .localhost names come from Caddy's own CA. It
		// must not try to install its root into the container's trust store.
		"pki": map[string]any{
			"certificate_authorities": map[string]any{
				"local": map[string]any{"install_trust": false},
			},
		},
	}
	var policies []any
	if opts.ACMEEmail != "" && len(public) > 0 {
		policies = append(policies, map[string]any{"subjects": public, "issuers": issuers(opts.ACMEEmail, false)})
	}
	if len(relayed) > 0 {
		policies = append(policies, map[string]any{"subjects": relayed, "issuers": issuers(opts.ACMEEmail, true)})
	}
	tls := map[string]any{}
	if len(policies) > 0 {
		tls["automation"] = map[string]any{"policies": policies}
	}
	if len(given) > 0 {
		var pems []any
		for _, c := range opts.Certificates {
			pems = append(pems, map[string]any{"certificate": c.CertPEM, "key": c.KeyPEM, "tags": []string{"dokforge"}})
		}
		tls["certificates"] = map[string]any{"load_pem": pems}
	}
	if len(tls) > 0 {
		apps["tls"] = tls
	}

	cfg := map[string]any{
		"admin": map[string]any{
			// 0666, but the socket's directory is only open to the agent.
			"listen": "unix/" + opts.AdminSocket + "|0666",
			// The agent writes the configuration file itself.
			"config": map[string]any{"persist": false},
		},
		"apps": apps,
	}
	if len(logged) > 0 {
		cfg["logging"] = accessLogging(opts.AccessLog)
	}
	return json.MarshalIndent(cfg, "", "  ")
}

// noSuchDomain answers the requests for a host that no route has.
func noSuchDomain() map[string]any {
	return map[string]any{"handle": []any{notFound("No DokForge service has this domain.\n")}}
}

// accessLogging writes the request log to file and keeps it out of Caddy's
// own output. What it must not record is removed here, so it never reaches
// the disk.
func accessLogging(file string) map[string]any {
	name := "http.log.access." + accessLogger
	remove := map[string]any{"filter": "delete"}
	return map[string]any{"logs": map[string]any{
		"default": map[string]any{"exclude": []string{name}},
		accessLogger: map[string]any{
			"include": []string{name},
			"writer": map[string]any{
				"output": "file", "filename": file,
				// The file is in a directory only the agent can open.
				"mode":         "0644",
				"roll_size_mb": accessLogMB, "roll_keep": 1, "roll_gzip": false,
			},
			"encoder": map[string]any{
				"format": "filter",
				"wrap":   map[string]any{"format": "json", "time_format": "rfc3339_nano"},
				"fields": map[string]any{
					"request>headers": remove,
					"request>tls":     remove,
					"resp_headers":    remove,
					"user_id":         remove,
					// The query string may hold tokens.
					"request>uri": map[string]any{"filter": "regexp", "regexp": `\?.*`, "value": ""},
				},
			},
		},
	}}
}

// issuers are the certificate authorities for public names: Let's Encrypt,
// and ZeroSSL when there is a contact address. noALPN leaves out the
// TLS-ALPN challenge, for names several proxies serve.
func issuers(email string, noALPN bool) []any {
	issuer := func(ca string) map[string]any {
		m := map[string]any{"module": "acme"}
		if ca != "" {
			m["ca"] = ca
		}
		if email != "" {
			m["email"] = email
		}
		if noALPN {
			m["challenges"] = map[string]any{"tls-alpn": map[string]any{"disabled": true}}
		}
		return m
	}
	if email == "" {
		return []any{issuer("")}
	}
	return []any{issuer(""), issuer(zeroSSLCA)}
}

// reverseProxy sends a route's requests to its upstreams. With several, it
// takes them in turn, retries another when one cannot be reached, and
// leaves that one out for a while.
func reverseProxy(r Route, resolver string) map[string]any {
	var ups []any
	if r.Upstream != "" {
		ups = append(ups, map[string]any{"dial": r.Upstream})
	}
	for _, u := range r.More {
		ups = append(ups, map[string]any{"dial": u})
	}
	h := map[string]any{"handler": "reverse_proxy"}
	if r.Socket != "" {
		h["upstreams"] = append([]any{map[string]any{"dial": "unix/" + r.Socket}}, ups...)
		h["load_balancing"] = map[string]any{
			"selection_policy": map[string]any{"policy": "first"},
			"try_duration":     "5s",
		}
		h["health_checks"] = map[string]any{
			"passive": map[string]any{"fail_duration": "3s", "max_fails": 1},
		}
		return h
	}
	if len(ups) > 0 {
		h["upstreams"] = ups
	}
	balance := len(ups) > 1
	if r.Lookup != "" {
		a := map[string]any{
			"source":   "a",
			"name":     r.Lookup,
			"port":     strconv.FormatUint(uint64(r.Port), 10),
			"refresh":  LookupRefresh.String(),
			"versions": map[string]any{"ipv4": true, "ipv6": false},
		}
		if resolver != "" {
			a["resolver"] = map[string]any{"addresses": []string{resolver}}
		}
		h["dynamic_upstreams"] = a
		balance = r.Balance
	}
	if balance {
		h["load_balancing"] = map[string]any{
			"selection_policy": map[string]any{"policy": "round_robin"},
			"try_duration":     "5s",
		}
		h["health_checks"] = map[string]any{
			"passive": map[string]any{"fail_duration": "30s", "max_fails": 1},
		}
	}
	return h
}

// acmeRelay passes an ACME HTTP challenge to each peer proxy in turn until
// one answers it.
func acmeRelay(peers []string) map[string]any {
	next := notFound("No proxy has this challenge.\n")
	for i := len(peers) - 1; i >= 0; i-- {
		next = map[string]any{
			"handler":   "reverse_proxy",
			"upstreams": []any{map[string]any{"dial": peers[i] + ":80"}},
			"headers":   map[string]any{"request": map[string]any{"set": map[string]any{acmeRelayHeader: []string{"1"}}}},
			"handle_response": []any{map[string]any{
				"match":  map[string]any{"status_code": []int{3, 4, 5}},
				"routes": []any{map[string]any{"handle": []any{next}}},
			}},
		}
	}
	return next
}

func notFound(body string) map[string]any {
	return map[string]any{"handler": "static_response", "status_code": 404, "body": body}
}

// Internal reports whether a public CA cannot issue a certificate for
// the name, so Caddy uses its own CA.
func Internal(domain string) bool {
	return domain == "localhost" || strings.HasSuffix(domain, ".localhost") ||
		strings.HasSuffix(domain, ".local") || strings.HasSuffix(domain, ".internal")
}

// Upstream joins a workload name and a container port into a dial address.
func Upstream(workload string, port uint32) string {
	return workload + ":" + portString(port)
}

func portString(port uint32) string { return strconv.FormatUint(uint64(port), 10) }
