package state

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/Disdemon/DokForge/internal/workload"
)

func TestPathsValidation(t *testing.T) {
	for name, paths := range map[string][]PathRoute{
		"the whole domain":     {{Path: "/", Service: "api"}},
		"every path":           {{Path: "/*", Service: "api"}},
		"no slash":             {{Path: "api", Service: "api"}},
		"nothing":              {{Service: "api"}},
		"a wildcard":           {{Path: "/a*b", Service: "api"}},
		"a query":              {{Path: "/a?b", Service: "api"}},
		"an escape":            {{Path: "/a%2fb", Service: "api"}},
		"a placeholder":        {{Path: "/{env.HOME}", Service: "api"}},
		"an empty part":        {{Path: "/a//b", Service: "api"}},
		"twice":                {{Path: "/api", Service: "api"}, {Path: "/API/", Service: "web"}},
		"a port out of range":  {{Path: "/api", Service: "api", Port: 70000}},
		"no name of a service": {{Path: "/api", Service: "api:80"}},
	} {
		if _, err := (&EdgeRules{Paths: paths}).Normalized("shop.example.com"); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	r, err := (&EdgeRules{Paths: []PathRoute{{Path: "/api/*", Service: "api"}, {Path: "/api/live/", Service: "live", Port: 9000, Strip: true}}}).Normalized("shop.example.com")
	if err != nil {
		t.Fatal(err)
	}
	// The longest first: it is the one that counts.
	want := []PathRoute{{Path: "/api/live", Service: "live", Port: 9000, Strip: true}, {Path: "/api", Service: "api", Port: 80}}
	if !reflect.DeepEqual(r.Paths, want) {
		t.Errorf("paths = %+v", r.Paths)
	}
}

func TestPathsOfADomain(t *testing.T) {
	s := openStore(t)
	enroll(t, s, "n1", t0)
	enroll(t, s, "n2", t0)
	if _, err := s.CreateProject(ctx, "shop", t0); err != nil {
		t.Fatal(err)
	}
	put := func(name, node string, opts ServiceOptions) error {
		opts.PinnedNode = node
		_, _, err := s.PutService(ctx, "shop", "", workload.Spec{Name: name, Image: "nginx"}, opts, t0)
		return err
	}
	const host = "shop.example.com"
	if err := errors.Join(put("web", "n1", ServiceOptions{Domains: []Domain{{Host: host}}}),
		put("api", "n2", ServiceOptions{Domains: []Domain{{Host: "api.example.com"}}}),
	); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.PutService(ctx, "shop", "", workload.Spec{Name: "db"}, ServiceOptions{Database: &Database{Engine: EnginePostgres}}, t0); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.PutService(ctx, "shop", "", workload.Spec{Name: "job", Image: "busybox", Once: &workload.Once{}}, ServiceOptions{}, t0); err != nil {
		t.Fatal(err)
	}
	set := func(paths ...PathRoute) (Change, error) {
		_, change, err := s.SetDomainRules(ctx, "shop", host, EdgeRules{Paths: paths}, t0)
		return change, err
	}
	for _, to := range []string{"nobody", "db", "job"} {
		if _, err := set(PathRoute{Path: "/api", Service: to}); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), to) {
			t.Errorf("a path to %s: %v", to, err)
		}
	}

	get := func(name string) Service {
		t.Helper()
		svc, err := s.GetService(ctx, "shop", "", name)
		if err != nil {
			t.Fatal(err)
		}
		return svc
	}
	if why := get("api").CannotSleep(); why != "" {
		t.Fatalf("before: cannot sleep: %s", why)
	}
	// Both servers hear of it: the one the domain is on, and the one that
	// answers.
	g1, g2 := generation(t, s, "n1"), generation(t, s, "n2")
	if _, err := set(PathRoute{Path: "/api", Service: "api", Port: 8080}); err != nil {
		t.Fatal(err)
	}
	if generation(t, s, "n1") <= g1 || generation(t, s, "n2") <= g2 {
		t.Error("a server was not told")
	}
	if peers, err := s.ReplicaPeers(ctx, []string{"n2"}); err != nil || !slices.Contains(peers, "n1") {
		t.Errorf("peers of n2: %v %v", peers, err)
	}
	api := get("api")
	if want := []PathOf{{Host: host, Path: "/api", Service: "web"}}; !reflect.DeepEqual(api.PathOf, want) {
		t.Errorf("path of: %+v", api.PathOf)
	}
	if why := api.CannotSleep(); !strings.Contains(why, host+"/api") {
		t.Errorf("may sleep behind a path: %q", why)
	}
	if web := get("web"); web.PathOf != nil || web.CannotSleep() != "" {
		t.Errorf("web: %+v, %q", web.PathOf, web.CannotSleep())
	}
	// It cannot become a service that stops.
	if _, _, err := s.PutService(ctx, "shop", "", workload.Spec{Name: "api", Image: "nginx", Once: &workload.Once{}}, ServiceOptions{}, t0); !errors.Is(err, ErrInvalid) {
		t.Errorf("run once behind a path: %v", err)
	}
	// Another port of the domain's own service needs no name, and keeps that
	// one awake.
	if _, err := set(PathRoute{Path: "/admin", Port: 9000}); err != nil {
		t.Fatal(err)
	}
	if web := get("web"); web.CannotSleep() == "" || get("api").PathOf != nil {
		t.Errorf("own port: %q, api %+v", web.CannotSleep(), get("api").PathOf)
	}
}

func TestDescribePaths(t *testing.T) {
	old := &EdgeRules{Paths: []PathRoute{{Path: "/api", Service: "api", Port: 80}, {Path: "/old", Service: "old", Port: 80}}}
	now := &EdgeRules{Paths: []PathRoute{{Path: "/api", Service: "api", Port: 8080, Strip: true}, {Path: "/admin", Port: 9000}}}
	want := []string{"a.example.com/api leads to api, port 8080, without /api", "a.example.com/admin leads to its own service, port 9000",
		"a.example.com/old is the domain's own again"}
	if got := describeRules("a.example.com", old, now); !slices.Equal(got, want) {
		t.Errorf("got %q", got)
	}
}
