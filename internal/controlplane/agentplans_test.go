package controlplane

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Disdemon/DokForge/internal/ai"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/workload"
)

// Agents (over MCP) propose plans directly; the policies decide as for the
// AI's own plans, and the token that proposed a plan cannot approve it.
func TestAgentPlans(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	cp := newControlPlane(t, func() time.Time { return now })
	cp.planPollEvery = 10 * time.Millisecond
	ctx := context.Background()
	if _, err := cp.CreateProject(ctx, "shop"); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.CreateEnvironment(ctx, "shop", "staging", ""); err != nil {
		t.Fatal(err)
	}
	for _, env := range []string{"", "staging"} {
		if _, err := cp.PutService(ctx, "shop", env, workload.Spec{Name: "web", Image: "web:1"}, state.ServiceOptions{}); err != nil {
			t.Fatal(err)
		}
		if _, err := cp.PutService(ctx, "shop", env, workload.Spec{Name: "pg"}, state.ServiceOptions{Database: &state.Database{Engine: "postgres"}}); err != nil {
			t.Fatal(err)
		}
	}
	fctx, stop := context.WithCancel(ctx)
	defer stop()
	go finishDeploys(fctx, cp, "shop", "staging", state.DeploySucceeded)
	go finishDeploys(fctx, cp, "shop", "", state.DeploySucceeded)
	// Undo goes back to this one, which works only once it has succeeded.
	waitFor(t, func() bool {
		web, err := cp.store.GetService(ctx, "shop", "staging", "web")
		return err == nil && web.Deploy.Status == state.DeploySucceeded
	})

	// Bad steps are refused whole, with the step that failed.
	for _, bad := range []ProposeRequest{
		{},
		{Steps: []ai.Step{{Tool: "drop_database", Service: "pg"}}},
		{Steps: []ai.Step{{Tool: ai.ToolDeployImage, Service: "pg", Value: "postgres:18"}}},
		{Steps: []ai.Step{{Tool: ai.ToolDeployImage, Service: "web", Value: "web:1"}}},
		{Steps: []ai.Step{{Tool: ai.ToolRestart, Service: "nope"}}},
		{Environment: "nope", Steps: []ai.Step{{Tool: ai.ToolRestart, Service: "web"}}},
	} {
		if _, err := cp.ProposePlan(ctx, "shop", bad); err == nil {
			t.Errorf("%+v passed", bad)
		}
	}

	// Staging: deploy_image runs on its own, as the person the agent acts for.
	p, err := cp.ProposePlan(ctx, "shop", ProposeRequest{Environment: "staging", By: "dev@example.test", Token: "tok_a",
		Steps: []ai.Step{{Tool: ai.ToolDeployImage, Service: " web ", Value: "web:2", Key: "ignored", Why: "Ship 2."}}})
	if err != nil {
		t.Fatal(err)
	}
	staging := state.PlanFilter{Project: "shop", Environment: "staging"}
	p = waitPlan(t, cp, staging, ran)
	if p.Status != state.PlanSucceeded || !p.Auto || p.Summary != "Deploy web:2 to web." || p.Steps[0].Undo == nil || p.Steps[0].Undo.Tool != ai.ToolRollback {
		t.Fatalf("staging %+v", p)
	}
	web, _ := cp.store.GetService(ctx, "shop", "staging", "web")
	if web.Spec.Image != "web:2" {
		t.Fatalf("image %s", web.Spec.Image)
	}
	entries, _ := cp.store.ListAudit(ctx, state.AuditFilter{Limit: 10})
	if len(entries) == 0 || entries[0].Action != "ai.deploy_image" || entries[0].Actor != "ai:dev@example.test" {
		t.Fatalf("audit %+v", entries)
	}
	// Undo rolls the image back.
	if _, err := cp.UndoPlan(ctx, "shop", p.ID, "dev@example.test"); err != nil {
		t.Fatal(err)
	}
	waitPlan(t, cp, staging, settled)
	if web, _ = cp.store.GetService(ctx, "shop", "staging", "web"); web.Spec.Image != "web:1" {
		t.Fatalf("after undo: %s", web.Spec.Image)
	}

	// Production waits for a person; agents' plans do not replace each other.
	p1, err := cp.ProposePlan(ctx, "shop", ProposeRequest{By: "dev@example.test", Token: "tok_a",
		Steps: []ai.Step{{Tool: ai.ToolScale, Service: "web", Replicas: 2}}})
	if err != nil || p1.Status != state.PlanProposed || p1.Environment != state.DefaultEnvironment {
		t.Fatalf("production %+v %v", p1, err)
	}
	p2, err := cp.ProposePlan(ctx, "shop", ProposeRequest{By: "dev@example.test", Token: "tok_a", Summary: "Restart it.",
		Steps: []ai.Step{{Tool: ai.ToolRestart, Service: "web"}}})
	if err != nil || p2.Status != state.PlanProposed || p2.Summary != "Restart it." {
		t.Fatalf("second %+v %v", p2, err)
	}
	if p1, _ = cp.GetPlan(ctx, "shop", p1.ID); p1.Status != state.PlanProposed {
		t.Fatalf("first was replaced: %s", p1.Status)
	}
	// The agent's own token cannot approve; the person can.
	if _, err := cp.ApprovePlan(ctx, "shop", p1.ID, "dev@example.test", "tok_a"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("self-approval: %v", err)
	}
	if _, err := cp.ApprovePlan(ctx, "shop", p1.ID, "lead@example.test", ""); err != nil {
		t.Fatal(err)
	}
	prod := state.PlanFilter{Project: "shop", Environment: state.DefaultEnvironment, Statuses: []state.PlanStatus{state.PlanSucceeded, state.PlanFailed}}
	if p1 = waitPlan(t, cp, prod, settled); p1.Status != state.PlanSucceeded || p1.DecidedBy != "lead@example.test" {
		t.Fatalf("approved %+v", p1)
	}

	// A policy that turns a tool off blocks the plan.
	if _, err := cp.AddAIPolicy(ctx, state.AIPolicy{Project: "shop", Tools: []string{ai.ToolDeployImage}, Mode: state.PolicyOff}); err != nil {
		t.Fatal(err)
	}
	p3, err := cp.ProposePlan(ctx, "shop", ProposeRequest{Environment: "staging", By: "dev@example.test",
		Steps: []ai.Step{{Tool: ai.ToolDeployImage, Service: "web", Value: "web:3"}}})
	if err != nil || p3.Status != state.PlanBlocked || !strings.Contains(p3.Steps[0].Reason, "Policy #1") {
		t.Fatalf("blocked %+v %v", p3, err)
	}

	// What is asked for in the search box waits, also where policies let the
	// AI act on its own.
	p4, err := cp.ProposePlan(ctx, "shop", ProposeRequest{Environment: "staging", By: "dev@example.test", Wait: true,
		Steps: []ai.Step{{Tool: ai.ToolRestart, Service: "web"}}})
	if err != nil || p4.Status != state.PlanProposed || p4.Steps[0].Decision != state.PolicyApprove {
		t.Fatalf("asked for %+v %v", p4, err)
	}
	if _, err := cp.ProposePlan(ctx, "shop", ProposeRequest{Steps: []ai.Step{{Tool: ai.ToolSettings, Service: "web"}}}); err == nil {
		t.Fatal("a plan changed settings")
	}
}

// An agent that proposes many changes at once gets no more of them past a
// person than one that takes its time.
func TestAgentPlansAtOnce(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	cp := newControlPlane(t, func() time.Time { return now })
	cp.planPollEvery = 10 * time.Millisecond
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	if _, err := cp.CreateProject(ctx, "shop"); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.CreateEnvironment(ctx, "shop", "staging", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.PutService(ctx, "shop", "staging", workload.Spec{Name: "web", Image: "web:1"}, state.ServiceOptions{}); err != nil {
		t.Fatal(err)
	}
	go finishDeploys(ctx, cp, "shop", "staging", state.DeploySucceeded)
	var wg sync.WaitGroup
	var waiting atomic.Int32
	begin := make(chan struct{})
	for range 3 * AutoPlansPerHour {
		wg.Go(func() {
			<-begin
			p, err := cp.ProposePlan(ctx, "shop", ProposeRequest{Environment: "staging", By: "dev@example.test",
				Steps: []ai.Step{{Tool: ai.ToolRestart, Service: "web"}}})
			if err != nil {
				t.Error(err)
			}
			if p.Status == state.PlanProposed && strings.Contains(p.Message, "waits for a person") {
				waiting.Add(1)
			}
		})
	}
	close(begin)
	wg.Wait()
	cp.statusWG.Wait()
	n, err := cp.store.CountAutoPlans(ctx, "shop", "staging", now.Add(-time.Hour))
	if err != nil || n != AutoPlansPerHour || waiting.Load() != 2*AutoPlansPerHour {
		t.Errorf("%d ran on their own and %d wait, %v; want %d and %d", n, waiting.Load(), err, AutoPlansPerHour, 2*AutoPlansPerHour)
	}
}
