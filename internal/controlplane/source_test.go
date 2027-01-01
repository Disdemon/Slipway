package controlplane

import (
	"context"
	"strings"
	"testing"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/workload"
)

// Another branch or folder is built, and everything else about the service
// stays as it is.
func TestSetSource(t *testing.T) {
	f := newWatchFixture(t)
	ctx := context.Background()
	if _, err := f.cp.CreateProject(ctx, "gh"); err != nil {
		t.Fatal(err)
	}
	token, on := "ghp_x", true
	if _, err := f.cp.PutService(ctx, "gh", "", workload.Spec{Name: "api", Env: map[string]string{"A": "1"}, Command: []string{"serve"}}, state.ServiceOptions{
		Git: &state.GitSource{Repository: "https://github.com/acme/shop", Watch: []string{"api/**"}, WaitForCI: &on, TimeoutSeconds: 1200}, GitToken: &token,
		Domains: []state.Domain{{Host: "api.example.com", Port: 8080}}}); err != nil {
		t.Fatal(err)
	}
	before := f.finish("gh", "", "api", state.BuildSucceeded)
	v, err := f.cp.SetSource(ctx, "gh", "", "api", state.GitSource{Repository: "https://github.com/acme/shop", Branch: "next", Context: "api"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	g := v.Git
	if g.Branch != "next" || g.Context != "api" || len(g.Watch) != 1 || !g.Waits() || g.TimeoutSeconds != 1200 || !v.GitTokenSet {
		t.Errorf("the source is %+v, token %v", g, v.GitTokenSet)
	}
	if v.Build.Number != before.Build.Number+1 || v.Build.Status != state.BuildQueued {
		t.Errorf("the build is %+v", v.Build)
	}
	if v.Spec.Image != before.Spec.Image || v.Deploy.Number != before.Deploy.Number || v.Spec.Env["A"] != "1" || len(v.Domains) != 1 {
		t.Errorf("it changed more: %+v", v.Service)
	}
	// Saying the same again builds nothing.
	if v, err = f.cp.SetSource(ctx, "gh", "", "api", state.GitSource{Repository: "https://github.com/acme/shop", Branch: "next", Context: "api"}, nil); err != nil || v.Build.Number != before.Build.Number+1 {
		t.Errorf("the same again: build #%d, %v", v.Build.Number, err)
	}
	// The token goes to no other repository.
	if v, err = f.cp.SetSource(ctx, "gh", "", "api", state.GitSource{Repository: "https://github.com/acme/other"}, nil); err != nil || v.GitTokenSet || v.Git.Branch != "main" {
		t.Errorf("another repository: %+v, token %v, %v", v.Git, v.GitTokenSet, err)
	}
	if _, err := f.cp.SetSource(ctx, "gh", "", "api", state.GitSource{Repository: "git@github.com:acme/shop"}, nil); err == nil {
		t.Error("took what is no https URL")
	}

	// A service that runs an image can be built from git from now on.
	if _, err := f.cp.PutService(ctx, "gh", "", workload.Spec{Name: "web", Image: "nginx:1.27"}, state.ServiceOptions{}); err != nil {
		t.Fatal(err)
	}
	v, err = f.cp.SetSource(ctx, "gh", "", "web", state.GitSource{Repository: "https://github.com/acme/shop"}, nil)
	if err != nil || v.Spec.Image != "nginx:1.27" || v.Build.Status != state.BuildQueued {
		t.Errorf("from an image: %+v %v", v.Service, err)
	}
	if _, err := f.cp.PutService(ctx, "gh", "", workload.Spec{Name: "db"}, state.ServiceOptions{Database: &state.Database{Engine: "postgres"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.cp.SetSource(ctx, "gh", "", "db", state.GitSource{Repository: "https://github.com/acme/shop"}, nil); err == nil || !strings.Contains(err.Error(), "database") {
		t.Errorf("a database: %v", err)
	}
}

// What the container of a failed deploy wrote outlives the container and the
// rollback, which has the agent forget it.
func TestFailedDeployKeepsItsOutput(t *testing.T) {
	f := newWatchFixture(t)
	ctx := context.Background()
	if _, err := f.cp.CreateProject(ctx, "shop"); err != nil {
		t.Fatal(err)
	}
	put := func(image string) state.Service {
		t.Helper()
		if _, err := f.cp.PutService(ctx, "shop", "", workload.Spec{Name: "web", Image: image}, state.ServiceOptions{}); err != nil {
			t.Fatal(err)
		}
		return f.service("shop", "web")
	}
	agent := &agentService{cp: f.cp}
	report := func(st *agentv1.WorkloadStatus) {
		t.Helper()
		if _, err := agent.ReportStatus(context.WithValue(ctx, nodeIDKey{}, "n1"), &agentv1.ReportStatusRequest{Workloads: []*agentv1.WorkloadStatus{st}}); err != nil {
			t.Fatal(err)
		}
	}
	first := put("app:1")
	w := first.Workload()
	report(&agentv1.WorkloadStatus{Name: w.Name, State: agentv1.WorkloadState_WORKLOAD_STATE_RUNNING, SpecHash: w.Hash(), ContainerId: "c1"})
	second := put("app:2")
	next := second.Workload()
	report(&agentv1.WorkloadStatus{Name: w.Name, State: agentv1.WorkloadState_WORKLOAD_STATE_RUNNING, SpecHash: w.Hash(), ContainerId: "c1",
		FailedSpecHash: next.Hash(), FailedDeploy: uint64(second.Deploy.Number), FailedMessage: "exited with code 1",
		FailedOutput: "starting\n\x1b[31mError: no DATABASE_URL\x1b[0m\n"})
	if svc := f.service("shop", "web"); svc.Deploy.RollbackOf != first.Deploy.Number {
		t.Fatalf("the deploy is %+v", svc.Deploy)
	}
	out, err := f.cp.GetDeployOutput(ctx, "shop", "", "web", second.Deploy.Number)
	if err != nil || out.Output != "starting\nError: no DATABASE_URL\n" || out.Message != "exited with code 1" {
		t.Errorf("%+v %v", out, err)
	}
	deploys, err := f.cp.ListDeploys(ctx, "shop", "", "web")
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range deploys {
		if d.HasOutput != (d.Number == second.Deploy.Number) {
			t.Errorf("deploy #%d says it has output: %v", d.Number, d.HasOutput)
		}
	}
	if _, err := f.cp.GetDeployOutput(ctx, "shop", "", "web", 99); err == nil {
		t.Error("deploy #99 has output")
	}
}
