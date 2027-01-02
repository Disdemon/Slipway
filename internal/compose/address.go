package compose

import (
	"cmp"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/Disdemon/DokForge/internal/state"
)

var (
	traefikRuleRe  = regexp.MustCompile(`^traefik\.http\.routers\.([^.]+)\.rule$`)
	traefikPortRe  = regexp.MustCompile(`^traefik\.http\.services\.([^.]+)\.loadbalancer\.server\.port$`)
	traefikStripRe = regexp.MustCompile(`^traefik\.http\.middlewares\.([^.]+)\.stripprefix\.prefixes$`)
	hostRe         = regexp.MustCompile("Host\\(([^)]*)\\)")
	pathRe         = regexp.MustCompile("(!?)\\s*Path(Prefix)?\\(([^)]*)\\)")
	ruleArgRe      = regexp.MustCompile("[`\"']([^`\"']+)[`\"']")
)

// address is one a service's labels say it answers at: a whole host, or a
// path of one.
type address struct {
	host, path string
	strip      bool
	port       int
}

// addressesOf reads where a service is served from its labels:
// dokforge.domains (comma-separated, with dokforge.port), or Traefik's
// Host(...) and PathPrefix(...) rules and load balancer port, as Dokploy and
// Coolify files have them. Guarded are the hosts that not everyone may open
// there, and what keeps them out, which all of the file's middlewares say: they
// are left out with every path of them, as whoever has the host gets the paths.
func addressesOf(s Service, all middlewares, warn func(format string, args ...any)) (out []address, guarded map[string]string) {
	s.Labels = lowerLabels(s.Labels)
	lost := map[string]bool{}
	ports, strips, port := map[string]int{}, map[string][]string{}, 0
	keys := slices.Sorted(maps.Keys(s.Labels))
	for _, k := range keys {
		if m := traefikPortRe.FindStringSubmatch(k); m != nil {
			port, _ = strconv.Atoi(s.Labels[k])
			ports[m[1]] = port
		}
		if m := traefikStripRe.FindStringSubmatch(k); m != nil {
			strips[m[1]] = strings.Split(s.Labels[k], ",")
		}
	}
	asked := map[string]bool{} // somebody wrote these for DokForge
	for _, h := range strings.Split(s.Labels["dokforge.domains"], ",") {
		if h = strings.ToLower(strings.TrimSpace(h)); h != "" {
			out = append(out, address{host: h})
			asked[h] = true
		}
	}
	for _, k := range keys {
		m := traefikRuleRe.FindStringSubmatch(k)
		if m == nil {
			continue
		}
		label := func(name string) string { return s.Labels["traefik.http.routers."+m[1]+"."+name] }
		stripped := func(path string) bool {
			for _, name := range strings.Split(label("middlewares"), ",") {
				name, _, _ = strings.Cut(strings.TrimSpace(name), "@")
				for _, p := range strips[name] {
					if strings.TrimSuffix(strings.TrimSpace(p), "/") == path {
						return true
					}
				}
			}
			return false
		}
		why := all.guarded(m[1], s.Labels, func(what string) { lost[what] = true })
		if why == "" && strings.Contains(strings.ReplaceAll(s.Labels[k], " ", ""), "!Path") {
			warn("the rule %s leaves paths out, which are open here", s.Labels[k])
		}
		if strings.Contains(s.Labels[k], "PathRegexp(") {
			warn("the rule %s has a pattern of paths, which was left out: DokForge routes a path such as /api and everything under it", s.Labels[k])
		}
		// Each alternative has its own host and paths, unless they are
		// grouped: then every host has every path.
		parts := strings.Split(s.Labels[k], "||")
		if slices.ContainsFunc(parts, func(p string) bool { return !hostRe.MatchString(p) }) {
			parts = []string{s.Labels[k]}
		}
		for _, h := range hostRe.FindAllStringSubmatch(s.Labels[k], -1) {
			for _, a := range ruleArgRe.FindAllStringSubmatch(h[1], -1) {
				if host := strings.ToLower(a[1]); why != "" && !asked[host] {
					if guarded == nil {
						guarded = map[string]string{}
					}
					guarded[host] = why
				}
			}
		}
		for _, part := range parts {
			paths := []string{}
			for _, p := range pathRe.FindAllStringSubmatch(part, -1) {
				for _, a := range ruleArgRe.FindAllStringSubmatch(p[3], -1) {
					if p[1] == "" {
						paths = append(paths, strings.TrimSuffix(a[1], "/"))
					}
				}
			}
			if len(paths) == 0 {
				if strings.Contains(part, "PathRegexp(") {
					continue
				}
				paths = []string{""}
			}
			for _, h := range hostRe.FindAllStringSubmatch(part, -1) {
				for _, a := range ruleArgRe.FindAllStringSubmatch(h[1], -1) {
					for _, p := range paths {
						out = append(out, address{host: strings.ToLower(a[1]), path: p, strip: p != "" && stripped(p), port: cmp.Or(ports[label("service")], ports[m[1]])})
					}
				}
			}
		}
	}
	if v := s.Labels["dokforge.port"]; v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			port = n
		} else {
			warn("label dokforge.port %q is not a port", v)
		}
	}
	if port == 0 && len(s.Ports) == 1 {
		port = s.Ports[0].Container
	}
	for i := range out {
		if out[i].port == 0 {
			out[i].port = port
		}
	}
	slices.SortStableFunc(out, func(a, b address) int {
		if c := strings.Compare(a.host, b.host); c != 0 {
			return c
		}
		return strings.Compare(a.path, b.path)
	})
	out = slices.DeleteFunc(out, func(a address) bool { return guarded[a.host] != "" })
	for _, h := range slices.Sorted(maps.Keys(guarded)) {
		warn("%s was left out, as anyone could open it here: it is behind %s there, which does not come along. Once the app is protected another way, add the domain, or name it in the label dokforge.domains", h, guarded[h])
	}
	if len(lost) > 0 && len(out) > 0 {
		warn("what Traefik does for its domains besides leading there does not come along: %s", strings.Join(slices.Sorted(maps.Keys(lost)), ", "))
	}
	return slices.CompactFunc(out, func(a, b address) bool { return a.host == b.host && a.path == b.path }), guarded
}

// addressPlans gives the plans their domains, and each domain's paths to the
// service that has the rest of it.
func addressPlans(plans []Plan, at map[string][]address, warn func(service, format string, args ...any)) {
	// owner is who has each host: the one that wants all of it, or the one
	// with the shortest path of it.
	type claim struct {
		plan int
		address
	}
	owner := map[string]claim{}
	for i, p := range plans {
		for _, a := range at[p.From] {
			if had, ok := owner[a.host]; !ok || len(a.path) < len(had.path) {
				owner[a.host] = claim{i, a}
			}
		}
	}
	for i, p := range plans {
		for _, a := range at[p.From] {
			own := owner[a.host]
			switch {
			case a.path == "" || own.plan == i && own.address == a:
				if a.path != "" {
					warn(p.From, "has all of %s, not only %s: no other service has the rest of it", a.host, a.path)
				}
				plans[i].Domains = append(plans[i].Domains, state.Domain{Host: a.host, Port: a.port})
				continue
			case own.plan == i && a.port == own.port && !a.strip:
				continue // its own already
			}
			route := state.PathRoute{Path: a.path, Service: p.Name, Port: a.port, Strip: a.strip}
			if own.plan == i {
				route.Service = ""
			}
			to := &plans[own.plan]
			with := &state.EdgeRules{Paths: append(slices.Clone(to.Paths[a.host]), route)}
			if _, err := with.Normalized(a.host); err != nil {
				warn(p.From, "its address %s%s was left out: %v", a.host, a.path, err)
				continue
			}
			if to.Paths == nil {
				to.Paths = map[string][]state.PathRoute{}
			}
			to.Paths[a.host] = with.Paths
		}
	}
}
