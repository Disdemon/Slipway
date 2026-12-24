package state

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
)

// Paths of a domain that lead to other services: see
// docs/adr/0079-domains-with-paths.md.

// PathRoute sends the requests under a path of a domain to another service of
// the same environment, or to another port of the domain's own.
type PathRoute struct {
	// Path is the start of the paths it takes, such as /api: that one and
	// everything under it. Of several that match, the longest counts.
	Path string `json:"path"`
	// Service is who answers; empty means the domain's own service.
	Service string `json:"service,omitempty"`
	// Port is the container port; 0 means DefaultDomainPort.
	Port int `json:"port,omitempty"`
	// Strip removes Path from what the service is asked for.
	Strip bool `json:"strip,omitempty"`
}

// PathOf is a path of another service's domain that leads to a service.
type PathOf struct {
	Host string `json:"host"`
	Path string `json:"path"`
	// Service is the one the domain belongs to.
	Service string `json:"service"`
}

// pathOfColumn lists the paths of other services' domains that lead to a
// service.
const pathOfColumn = `(SELECT jsonb_agg(jsonb_build_object('host', pd.host, 'path', pr->>'path', 'service', po.name) ORDER BY pd.host, pr->>'path')
	 FROM services po JOIN service_domains pd ON pd.service_id = po.id, jsonb_array_elements(pd.rules->'paths') pr
	 WHERE po.environment_id = s.environment_id AND po.id <> s.id AND pr->>'service' = s.name)`

// normalizePaths checks a domain's paths, brings them to one form and puts
// the ones that count first in front.
func normalizePaths(paths []PathRoute) error {
	seen := map[string]bool{}
	for i := range paths {
		p := &paths[i]
		given := p.Path
		bad := func(why string) error { return fmt.Errorf("path %q: %s", given, why) }
		p.Path = strings.TrimSuffix(strings.TrimSuffix(strings.TrimSpace(p.Path), "*"), "/")
		switch {
		case p.Path == "" && (given == "/" || given == "/*"):
			return bad("the domain's own service has everything that no path takes")
		case !strings.HasPrefix(p.Path, "/") || !plainURLText(p.Path) || strings.ContainsAny(p.Path, "*?#%[") || strings.Contains(p.Path, "//"):
			return bad("give a path such as /api, without a query, escapes or wildcards")
		}
		if low := strings.ToLower(p.Path); seen[low] {
			return bad("is listed twice")
		} else {
			seen[low] = true
		}
		if p.Service != "" && !hostLabelRe.MatchString(p.Service) {
			return bad(fmt.Sprintf("%q is not the name of a service", p.Service))
		}
		if p.Port == 0 {
			p.Port = DefaultDomainPort
		}
		if p.Port < 1 || p.Port > 65535 {
			return bad(fmt.Sprintf("port %d is out of range", p.Port))
		}
	}
	slices.SortStableFunc(paths, func(a, b PathRoute) int {
		if len(a.Path) != len(b.Path) {
			return len(b.Path) - len(a.Path)
		}
		return strings.Compare(a.Path, b.Path)
	})
	return nil
}

// To is the service a path of one of svc's domains leads to.
func (p PathRoute) To(svc Service) string {
	if p.Service == "" {
		return svc.Name
	}
	return p.Service
}

func describePaths(host string, old, now []PathRoute) (out []string) {
	at := func(in []PathRoute, path string) (PathRoute, bool) {
		i := slices.IndexFunc(in, func(p PathRoute) bool { return p.Path == path })
		if i < 0 {
			return PathRoute{}, false
		}
		return in[i], true
	}
	for _, p := range now {
		if had, ok := at(old, p.Path); ok && had == p {
			continue
		}
		to := p.Service
		if to == "" {
			to = "its own service"
		}
		line := host + p.Path + " leads to " + to + ", port " + strconv.Itoa(p.Port)
		if p.Strip {
			line += ", without " + p.Path
		}
		out = append(out, line)
	}
	for _, p := range old {
		if _, ok := at(now, p.Path); !ok {
			out = append(out, host+p.Path+" is the domain's own again")
		}
	}
	return out
}

// checkPaths refuses paths that lead to a service nobody can visit, or to
// none.
func (s *PostgresStore) checkPaths(ctx context.Context, tx pgx.Tx, project string, svc Service, paths []PathRoute) error {
	for _, p := range paths {
		if p.To(svc) == svc.Name {
			continue
		}
		to, err := s.getService(ctx, tx, project, svc.Environment, p.Service, false)
		if errors.Is(err, ErrNotFound) {
			return kindError(ErrInvalid, fmt.Errorf("path %s: there is no service %s in %s/%s", p.Path, p.Service, project, svc.Environment))
		} else if err != nil {
			return err
		}
		switch {
		case to.Database.KeepsFiles():
			return kindError(ErrInvalid, fmt.Errorf("path %s: %s is file storage, whose links need a domain of its own", p.Path, p.Service))
		case to.Database != nil:
			return kindError(ErrInvalid, fmt.Errorf("path %s: %s is a database, which speaks no HTTP", p.Path, p.Service))
		case to.Spec.Once != nil:
			return kindError(ErrInvalid, fmt.Errorf("path %s: %s runs once and stops, so nobody could visit it", p.Path, p.Service))
		}
	}
	return nil
}
