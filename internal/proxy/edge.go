package proxy

import (
	"slices"
	"strings"
)

// Domain rules and maintenance mode: what a route does beyond sending
// requests to its upstreams. See docs/adr/0053-domain-rules-and-maintenance.md.

// Redirect sends requests for some paths elsewhere. From is an exact path,
// a prefix ending in /*, or /*; To is a path or a URL, and ending in /* it
// carries the rest of the path over.
type Redirect struct {
	From, To string
	Status   int
}

// User may sign in to a domain with the password Hash is the bcrypt hash of.
type User struct{ Name, Hash string }

// Header changes a header of the responses: Action is set, add or remove.
type Header struct{ Action, Name, Value string }

// Maintenance answers a domain with a page instead of its upstreams.
type Maintenance struct {
	Title, Message string
	// RetryAfter is in seconds.
	RetryAfter int
	// Allow are the addresses and ranges that still reach the upstreams.
	Allow []string
	// Gateways are the host's addresses on the proxy's networks. Docker's
	// port proxy connects from them for visitors whose address it hides, as
	// over IPv6, so they get the page whatever Allow holds.
	Gateways []string
}

// Path sends the requests under a path of a domain to upstreams of its own:
// those of To, whose Domain, rules and ACMEPeers do not count.
type Path struct {
	// Path is the start of the paths, such as /api: that one and everything
	// under it.
	Path string
	// Strip removes Path from what the upstreams are asked for.
	Strip bool
	To    Route
}

// Under reports whether path is prefix or under it, as the proxy matches
// them: without regard to case.
func Under(prefix, path string) bool {
	prefix, path = strings.ToLower(prefix), strings.ToLower(path)
	return path == prefix || strings.HasPrefix(path, prefix+"/")
}

// authRealm is what a browser says the password is for.
const authRealm = "restricted"

// literal escapes a string for a Caddy setting that expands placeholders,
// such as {env.HOME} or {file./path}, so it is taken as it is.
func literal(s string) string {
	return strings.NewReplacer("{", `\{`, "}", `\}`).Replace(s)
}

// handlers are what a route's requests go through, in order: who they are
// from, the maintenance page, the response headers, the redirects, the password and then the
// upstreams, a path's own or the domain's.
func handlers(r Route, resolver string) []any {
	var out []any
	switch {
	case len(r.tunnel) > 0 && !(r.beside && r.Proxied):
		r.visitor = "{http.vars.client_ip}"
	case r.Proxied:
		out = visitorOf(r.beside)
		r.visitor = "{http.vars." + visitorVar + "}"
	}
	if r.NoCache {
		out = append(out, noCache())
	}
	if m := r.Maintenance; m != nil {
		page := maintenancePage(m)
		if len(m.Allow) == 0 {
			return append(out, page)
		}
		// The connection's address, unless it came through the tunnel, where
		// the visitor's is known for certain.
		from := remoteIP
		gateways := m.Gateways
		if len(r.tunnel) > 0 {
			// One of the tunnel's own is a visitor it did not name.
			from, gateways = clientIP, append(slices.Clone(gateways), r.tunnel...)
		}
		// The sets of a match are alternatives: not allowed, or a gateway.
		match := []any{map[string]any{"not": []any{from(m.Allow)}}}
		if len(gateways) > 0 {
			match = append(match, from(gateways))
		}
		out = append(out, subroute(map[string]any{"match": match, "handle": []any{page}}))
	}
	if h := responseHeaders(r.Headers); h != nil {
		out = append(out, h)
	}
	if len(r.Redirects) > 0 {
		var routes []any
		for _, rd := range r.Redirects {
			routes = append(routes, redirectRoutes(rd)...)
		}
		out = append(out, subroute(routes...))
	}
	if r.Protected {
		out = append(out, basicAuth(r.Users))
	}
	for _, p := range r.Paths {
		to := p.To
		to.Redirects, to.Headers, to.Protected, to.Paths = nil, nil, false, nil
		to.Proxied, to.NoCache = false, false
		to.tunnel, to.beside, to.visitor = r.tunnel, r.beside, r.visitor
		to.dropPassword = r.Protected
		if p.Strip && to.Site != nil {
			// With a slash at its end, so that what the page names beside
			// itself is found.
			out = append(out, subroute(redirectRoute([]string{p.Path}, nil, literal(p.Path)+"/{http.request.uri.prefixed_query}", 308)))
		}
		handle := handlers(to, resolver)
		if p.Strip {
			handle = append([]any{map[string]any{"handler": "rewrite", "strip_path_prefix": p.Path}}, handle...)
		}
		// Nothing in handle passes a request on, so what follows only sees
		// those of other paths.
		out = append(out, subroute(map[string]any{
			"match":  []any{map[string]any{"path": []string{p.Path, p.Path + "/*"}}},
			"handle": handle,
		}))
	}
	if r.Site != nil {
		return append(out, siteHandlers(r.Site)...)
	}
	if r.Upstream == "" && len(r.More) == 0 && r.Lookup == "" {
		return append(out, textResponse(503, "Nothing is running here yet.\n"))
	}
	if r.TraceEvery > 0 {
		out = append(out, numbered(r.TraceEvery)...)
	}
	proxy := reverseProxy(r, resolver)
	request := map[string]any{}
	if r.Protected || r.dropPassword {
		// The password is for the proxy: the app and its logs need not see it.
		request["delete"] = []string{"Authorization"}
	}
	if r.visitor != "" {
		set := map[string]any{"X-Forwarded-For": []string{r.visitor}}
		if len(r.tunnel) > 0 {
			// The visitor's side of it is always encrypted.
			set["X-Forwarded-Proto"] = []string{"https"}
		}
		request["set"] = set
	}
	if len(request) > 0 {
		proxy["headers"] = map[string]any{"request": request}
	}
	return append(out, proxy)
}

// remoteIP matches the address a request's connection comes from.
func remoteIP(ranges []string) map[string]any {
	return map[string]any{"remote_ip": map[string]any{"ranges": ranges}}
}

// clientIP matches the address of who a request is from, where the server
// believes what the connection says about it.
func clientIP(ranges []string) map[string]any {
	return map[string]any{"client_ip": map[string]any{"ranges": ranges}}
}

func subroute(routes ...any) map[string]any {
	return map[string]any{"handler": "subroute", "routes": routes}
}

func textResponse(status int, body string) map[string]any {
	return map[string]any{"handler": "static_response", "status_code": status, "body": body}
}

// redirectRoutes are the routes of one redirect.
func redirectRoutes(r Redirect) []any {
	to, carry := strings.CutSuffix(r.To, "/*")
	prefix, wild := strings.CutSuffix(r.From, "/*")
	if !carry {
		var match []string
		switch {
		case r.From == "/*": // every path: no matcher
		case wild:
			match = []string{prefix, prefix + "/*"}
		default:
			match = []string{r.From}
		}
		return []any{redirectRoute(match, nil, withQuery(r.To), r.Status)}
	}
	base := literal(to)
	if to == "" {
		// A path that starts // would otherwise name another host.
		base = "https://{http.request.hostport}"
	}
	if prefix == "" {
		return []any{redirectRoute(nil, nil, base+"{http.request.uri}", r.Status)}
	}
	alone := base
	if to == "" {
		alone += "/"
	}
	return []any{
		redirectRoute([]string{prefix}, nil, alone+"{http.request.uri.prefixed_query}", r.Status),
		redirectRoute([]string{prefix + "/*"}, map[string]any{"handler": "rewrite", "strip_path_prefix": prefix},
			base+"{http.request.uri}", r.Status),
	}
}

// withQuery is the Location of a redirect to one place: the request's query
// goes along unless the place has its own.
func withQuery(to string) string {
	if strings.Contains(to, "?") {
		return literal(to)
	}
	to, fragment, found := strings.Cut(to, "#")
	out := literal(to) + "{http.request.uri.prefixed_query}"
	if found {
		out += "#" + literal(fragment)
	}
	return out
}

func redirectRoute(paths []string, rewrite map[string]any, location string, status int) map[string]any {
	handle := []any{map[string]any{
		"handler":     "static_response",
		"status_code": status,
		"headers":     map[string]any{"Location": []string{location}},
	}}
	if rewrite != nil {
		handle = append([]any{rewrite}, handle...)
	}
	route := map[string]any{"handle": handle}
	if len(paths) > 0 {
		route["match"] = []any{map[string]any{"path": paths}}
	}
	return route
}

// basicAuth asks for one of the users' passwords. With none set, nobody gets
// in.
func basicAuth(users []User) map[string]any {
	if len(users) == 0 {
		h := textResponse(401, "No password has been set for this site yet.\n")
		h["headers"] = map[string]any{"Www-Authenticate": []string{`Basic realm="` + authRealm + `"`}}
		return h
	}
	accounts := make([]any, len(users))
	for i, u := range users {
		accounts[i] = map[string]any{"username": u.Name, "password": u.Hash}
	}
	return map[string]any{
		"handler": "authentication",
		"providers": map[string]any{"http_basic": map[string]any{
			"accounts": accounts,
			"hash":     map[string]any{"algorithm": "bcrypt"},
			// Checking bcrypt on every request of a page would be slow.
			"hash_cache": map[string]any{},
			"realm":      authRealm,
		}},
	}
}

// responseHeaders changes headers as the response is written, so it also
// changes the ones the app sent. It returns nil without rules.
func responseHeaders(rules []Header) map[string]any {
	set, add := map[string][]string{}, map[string][]string{}
	var remove []string
	for _, h := range rules {
		switch h.Action {
		case "set":
			set[h.Name] = []string{literal(h.Value)}
		case "add":
			add[h.Name] = append(add[h.Name], literal(h.Value))
		case "remove":
			remove = append(remove, h.Name)
		}
	}
	response := map[string]any{"deferred": true}
	if len(set) > 0 {
		response["set"] = set
	}
	if len(add) > 0 {
		response["add"] = add
	}
	if len(remove) > 0 {
		response["delete"] = remove
	}
	if len(response) == 1 {
		return nil
	}
	return map[string]any{"handler": "headers", "response": response}
}
