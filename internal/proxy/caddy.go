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
}

// Options are the parts of the Caddy configuration that are not routes.
type Options struct {
	// AdminSocket is the path, inside the proxy container, of the Unix
	// socket the admin API listens on.
	AdminSocket string
	// ACMEEmail is given to the certificate authorities. With it, ZeroSSL
	// is used when Let's Encrypt fails.
	ACMEEmail string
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
	var public []string
	for _, r := range routes {
		httpRoutes = append(httpRoutes, map[string]any{
			"match": []any{map[string]any{"host": []string{r.Domain}}},
			"handle": []any{map[string]any{
				"handler":   "reverse_proxy",
				"upstreams": []any{map[string]any{"dial": r.Upstream}},
			}},
			"terminal": true,
		})
		if !isInternalName(r.Domain) {
			public = append(public, r.Domain)
		}
	}
	// Requests for any other host get a plain 404 rather than Caddy's
	// empty 200.
	httpRoutes = append(httpRoutes, map[string]any{
		"handle": []any{map[string]any{
			"handler":     "static_response",
			"status_code": 404,
			"body":        "No Slipway service has this domain.\n",
		}},
	})

	apps := map[string]any{
		"http": map[string]any{
			"servers": map[string]any{
				"slipway": map[string]any{
					// Automatic HTTPS adds the HTTP-to-HTTPS redirect on :80.
					"listen": []string{":443"},
					"routes": httpRoutes,
				},
			},
		},
		// Certificates for .localhost names come from Caddy's own CA. It
		// must not try to install its root into the container's trust store.
		"pki": map[string]any{
			"certificate_authorities": map[string]any{
				"local": map[string]any{"install_trust": false},
			},
		},
	}
	if opts.ACMEEmail != "" && len(public) > 0 {
		apps["tls"] = map[string]any{
			"automation": map[string]any{
				"policies": []any{map[string]any{
					"subjects": public,
					"issuers": []any{
						map[string]any{"module": "acme", "email": opts.ACMEEmail},
						map[string]any{"module": "acme", "ca": zeroSSLCA, "email": opts.ACMEEmail},
					},
				}},
			},
		}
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
	return json.MarshalIndent(cfg, "", "  ")
}

// isInternalName reports whether a public CA cannot issue a certificate for
// the name, so Caddy uses its own CA.
func isInternalName(domain string) bool {
	return domain == "localhost" || strings.HasSuffix(domain, ".localhost") ||
		strings.HasSuffix(domain, ".local") || strings.HasSuffix(domain, ".internal")
}

// Upstream joins a workload name and a container port into a dial address.
func Upstream(workload string, port uint32) string {
	return workload + ":" + strconv.FormatUint(uint64(port), 10)
}
