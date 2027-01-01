package controlplane

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/workload"
)

func TestPathsLeadToOtherServices(t *testing.T) {
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	cp, _ := predeployCluster(t, &now, []string{"n1", "n2"})
	ctx := context.Background()
	const host = "shop.example.com"
	put := func(name, node string, domains ...state.Domain) {
		t.Helper()
		if _, err := cp.PutService(ctx, "shop", "", workload.Spec{Name: name, Image: "nginx"}, state.ServiceOptions{Domains: domains, PinnedNode: node}); err != nil {
			t.Fatal(err)
		}
	}
	put("web", "n1", state.Domain{Host: host, Port: 3000})
	put("api", "n1")
	put("live", "n2")
	if _, err := cp.SetDomainRules(ctx, "shop", host, state.EdgeRules{Paths: []state.PathRoute{
		{Path: "/api", Service: "api", Port: 8080, Strip: true}, {Path: "/api/live", Service: "live", Port: 9000}}}); err != nil {
		t.Fatal(err)
	}
	paths := func() []*agentv1.PathRoute {
		t.Helper()
		node, services, err := cp.store.NodeServices(ctx, "n1")
		if err != nil {
			t.Fatal(err)
		}
		doc, services := cp.placedState(ctx, node, services, nil, nil)
		if err := cp.pathState(ctx, doc, services, nil); err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(doc.Routes, func(r *agentv1.Route) bool { return r.GetDomain() == host })
		if i < 0 {
			t.Fatal("no route")
		}
		return doc.Routes[i].GetPaths()
	}
	// What runs elsewhere is reached once its server says where it is.
	got := paths()
	if len(got) != 2 || got[0].GetPath() != "/api/live" || len(got[0].GetRoute().GetRemoteUpstreams()) != 0 {
		t.Fatalf("paths = %v", got)
	}
	api, err := cp.store.GetService(ctx, "shop", "", "api")
	if err != nil {
		t.Fatal(err)
	}
	if r := got[1].GetRoute(); !got[1].GetStrip() || r.GetWorkload() != api.WorkloadName() || r.GetPort() != 8080 || len(r.GetRemoteUpstreams()) != 0 {
		t.Errorf("/api: %v", got[1])
	}
	live, err := cp.store.GetService(ctx, "shop", "", "live")
	if err != nil {
		t.Fatal(err)
	}
	before, err := cp.store.GetNode(ctx, "n1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := (&agentService{cp: cp}).ReportStatus(context.WithValue(ctx, nodeIDKey{}, "n2"), &agentv1.ReportStatusRequest{Workloads: []*agentv1.WorkloadStatus{
		{Name: live.WorkloadName(), State: agentv1.WorkloadState_WORKLOAD_STATE_RUNNING, SpecHash: live.Workload().Hash(), Address: "10.240.16.70"}}}); err != nil {
		t.Fatal(err)
	}
	if r := paths()[0].GetRoute(); !slices.Equal(r.GetRemoteUpstreams(), []string{"10.240.16.70:9000"}) {
		t.Errorf("/api/live: %v", r)
	}
	if after, err := cp.store.GetNode(ctx, "n1"); err != nil || after.Generation <= before.Generation {
		t.Errorf("n1 was not told where live is: %v", err)
	}

	// Its maintenance page is its path's, not the domain's.
	if _, err := cp.SetMaintenance(ctx, "shop", "", "live", state.MaintenanceChange{Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if got := paths(); got[0].GetRoute().GetMaintenance() == nil || got[1].GetRoute().GetMaintenance() != nil {
		t.Errorf("maintenance: %v", got)
	}
	// A service that is gone leaves a path that leads nowhere.
	if err := cp.DeleteService(ctx, "shop", "", "api"); err != nil {
		t.Fatal(err)
	}
	if r := paths()[1].GetRoute(); r.GetWorkload() != "" {
		t.Errorf("a path to a deleted service: %v", r)
	}

	// An agent that knows no paths would send them to the wrong service.
	cp.hub.servesPaths("n1", false)
	if _, err := cp.SetDomainRules(ctx, "shop", host, state.EdgeRules{Paths: []state.PathRoute{{Path: "/x", Service: "live"}}}); !errors.Is(err, ErrInvalidArgument) {
		t.Errorf("a path on an old server: %v", err)
	}
}

// A Compose file that is applied again changes where a domain's paths lead,
// and leaves the password its owner gave the domain.
func TestAComposeFilesPathsKeepThePassword(t *testing.T) {
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	cp, _ := predeployCluster(t, &now, []string{"n1"})
	ctx := context.Background()
	const host = "shop.example.com"
	apply := func(path string) *state.EdgeRules {
		t.Helper()
		if _, err := cp.PutStack(ctx, "shop", "", "app", StackRequest{Content: `
services:
  web:
    image: web:1
    labels: {dokforge.domains: ` + host + `, dokforge.port: "3000"}
  api:
    image: api:1
    labels:
      traefik.http.routers.api.rule: Host("` + host + `") && PathPrefix("` + path + `")
      traefik.http.services.api.loadbalancer.server.port: "8080"
`}); err != nil {
			t.Fatal(err)
		}
		web, err := cp.store.GetService(ctx, "shop", "", "web")
		if err != nil || len(web.Domains) != 1 || web.Domains[0].Rules == nil {
			t.Fatalf("web: %+v %v", web.Domains, err)
		}
		return web.Domains[0].Rules
	}
	first := apply("/api")
	if want := []state.PathRoute{{Path: "/api", Service: "api", Port: 8080}}; !slices.Equal(first.Paths, want) {
		t.Fatalf("paths = %+v", first.Paths)
	}
	first.BasicAuth = []state.BasicAuthUser{{Username: "ada", Password: "correct-horse"}}
	if _, err := cp.SetDomainRules(ctx, "shop", host, *first); err != nil {
		t.Fatal(err)
	}
	hash := routeOf(t, cp, "n1", host).GetBasicAuth()[0].GetPasswordHash()
	if next := apply("/v2"); len(next.Paths) != 1 || next.Paths[0].Path != "/v2" || len(next.BasicAuth) != 1 {
		t.Fatalf("after another push: %+v", next)
	}
	if r := routeOf(t, cp, "n1", host); !r.GetProtected() || len(r.GetBasicAuth()) != 1 || hash == "" || r.GetBasicAuth()[0].GetPasswordHash() != hash {
		t.Errorf("the password: %v", r)
	}
}
