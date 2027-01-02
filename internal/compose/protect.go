package compose

import (
	"regexp"
	"slices"
	"strings"
)

// What a Traefik router asks of visitors before it lets them in. DokForge reads
// none of it, so an address that has it is left out rather than opened.

// middlewares are what the labels of a file define, by name.
type middlewares map[string][]middleware

// middleware is one thing it does, such as basicauth, and with what.
type middleware struct{ kind, value string }

var middlewareRe = regexp.MustCompile(`^traefik\.http\.middlewares\.([^.]+)\.([^.]+)`)

func middlewaresOf(labels ...map[string]string) middlewares {
	out := middlewares{}
	for _, l := range labels {
		for k, v := range l {
			if m := middlewareRe.FindStringSubmatch(strings.ToLower(k)); m != nil {
				out[m[1]] = append(out[m[1]], middleware{m[2], v})
			}
		}
	}
	return out
}

var (
	// openKinds let everyone in, and lostKinds do too but are missed.
	openKinds = []string{"stripprefix", "redirectscheme", "compress", "contenttype", "retry", "circuitbreaker", "buffering"}
	lostKinds = map[string]string{"headers": "headers", "ratelimit": "a limit of requests", "inflightreq": "a limit of requests", "redirectregex": "redirects",
		"errors": "pages for errors", "addprefix": "another path", "replacepath": "another path", "replacepathregex": "another path", "stripprefixregex": "another path"}
	// openNames are what people call those, and the platforms their own, which
	// are defined outside the file.
	openNames = []string{"gzip", "compress", "redirect-to-https", "redirect-https", "https-redirect", "redirect-web-to-websecure"}
	// openDoors are the entry points anyone can come through.
	openDoors = []string{"", "web", "websecure", "http", "https"}
)

// guard is what a middleware, as a router names it, keeps visitors out with;
// empty if it does not. Lost is told what else it does that will be missed.
func (all middlewares) guard(name string, depth int, lost func(string)) string {
	name = strings.ToLower(strings.TrimSpace(name))
	short, from, _ := strings.Cut(name, "@")
	kinds := all[short]
	if name == "" || (len(kinds) == 0 || from != "" && from != "docker") && slices.Contains(openNames, short) {
		return ""
	}
	if len(kinds) == 0 || from != "" && from != "docker" || depth > 8 {
		return "the middleware " + name + ", which may keep visitors out"
	}
	for _, m := range kinds {
		switch {
		case m.kind == "chain":
			for _, n := range strings.Split(m.value, ",") {
				if why := all.guard(n, depth+1, lost); why != "" {
					return why
				}
			}
		case slices.Contains(openKinds, m.kind):
		case lostKinds[m.kind] != "":
			lost(lostKinds[m.kind])
		case m.kind == "basicauth" || m.kind == "digestauth":
			return "a password"
		case m.kind == "forwardauth":
			return "a sign-in"
		case m.kind == "ipallowlist" || m.kind == "ipwhitelist":
			return "a list of allowed addresses"
		default:
			return "the middleware " + name + " (" + m.kind + ")"
		}
	}
	return ""
}

var conditionRe = regexp.MustCompile(`\b(ClientIP|Headers?|HeaderRegexp|HeadersRegexp|Query|QueryRegexp|Method)\(`)

// guarded is what keeps visitors out at a router, by its labels. Its name is in
// lower case, as are the labels' names.
func (all middlewares) guarded(router string, labels map[string]string, lost func(string)) string {
	label := func(name string) string { return labels["traefik.http.routers."+router+"."+name] }
	if m := conditionRe.FindStringSubmatch(label("rule")); m != nil {
		return "the condition " + m[1] + " in its rule"
	}
	for _, e := range strings.Split(label("entrypoints"), ",") {
		if e = strings.ToLower(strings.TrimSpace(e)); !slices.Contains(openDoors, e) {
			return "an entry point of its own, " + e
		}
	}
	if o := label("tls.options"); o != "" && !strings.HasPrefix(o, "default") {
		return "the TLS options " + o + ", which may ask for a certificate"
	}
	for _, name := range strings.Split(label("middlewares"), ",") {
		if why := all.guard(name, 0, lost); why != "" {
			return why
		}
	}
	return ""
}

// lowerLabels has Traefik's label names in lower case, as it reads them.
func lowerLabels(labels map[string]string) map[string]string {
	out := make(map[string]string, len(labels))
	for k, v := range labels {
		if l := strings.ToLower(k); strings.HasPrefix(l, "traefik.") {
			k = l
		}
		out[k] = v
	}
	return out
}

// Guarded are the hosts in Traefik labels that not everyone may open, and what
// keeps them out.
func Guarded(labels map[string]string) map[string]string {
	_, guarded := addressesOf(Service{Labels: labels}, middlewaresOf(labels), func(string, ...any) {})
	return guarded
}
