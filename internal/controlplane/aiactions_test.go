package controlplane

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Disdemon/DokForge/internal/ai"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/workload"
)

func TestDecidePolicy(t *testing.T) {
	// A Wednesday, 10:30 in Berlin.
	now := time.Date(2026, 12, 9, 9, 30, 0, 0, time.UTC)
	cases := []struct {
		name     string
		policies []state.AIPolicy
		project  string
		env      string
		tool     string
		mode     string
		policy   int64
	}{
		{"production asks by default", nil, "shop", "", ai.ToolRestart, state.PolicyApprove, 0},
		{"staging acts by default", nil, "shop", "staging", ai.ToolRestart, state.PolicyAuto, 0},
		{"global off", []state.AIPolicy{{ID: 1, Mode: state.PolicyOff}}, "shop", "staging", ai.ToolRestart, state.PolicyOff, 1},
		{"project beats global", []state.AIPolicy{{ID: 1, Mode: state.PolicyOff}, {ID: 2, Project: "shop", Mode: state.PolicyAuto}},
			"shop", "", ai.ToolRestart, state.PolicyAuto, 2},
		{"other project", []state.AIPolicy{{ID: 2, Project: "blog", Mode: state.PolicyAuto}}, "shop", "", ai.ToolRestart, state.PolicyApprove, 0},
		{"environment in any project", []state.AIPolicy{{ID: 3, Environment: "production", Mode: state.PolicyAuto}},
			"shop", "", ai.ToolRestart, state.PolicyAuto, 3},
		{"tool beats all tools", []state.AIPolicy{{ID: 4, Project: "shop", Mode: state.PolicyAuto}, {ID: 5, Project: "shop", Tools: []string{ai.ToolSetEnv}, Mode: state.PolicyOff}},
			"shop", "", ai.ToolSetEnv, state.PolicyOff, 5},
		{"other tool", []state.AIPolicy{{ID: 5, Project: "shop", Tools: []string{ai.ToolSetEnv}, Mode: state.PolicyOff}},
			"shop", "staging", ai.ToolRestart, state.PolicyAuto, 0},
		{"stricter of equals", []state.AIPolicy{{ID: 6, Project: "shop", Mode: state.PolicyAuto}, {ID: 7, Project: "shop", Mode: state.PolicyApprove}},
			"shop", "", ai.ToolRestart, state.PolicyApprove, 7},
		{"inside working hours", []state.AIPolicy{{ID: 8, Mode: state.PolicyAuto, Days: []int{1, 2, 3, 4, 5}, Start: "09:00", End: "18:00", TimeZone: "Europe/Berlin"}},
			"shop", "", ai.ToolRestart, state.PolicyAuto, 8},
		{"outside working hours", []state.AIPolicy{{ID: 8, Mode: state.PolicyAuto, Start: "11:00", End: "18:00", TimeZone: "Europe/Berlin"}},
			"shop", "", ai.ToolRestart, state.PolicyApprove, 0},
		{"not today", []state.AIPolicy{{ID: 8, Mode: state.PolicyAuto, Days: []int{0, 6}}}, "shop", "", ai.ToolRestart, state.PolicyApprove, 0},
		{"overnight", []state.AIPolicy{{ID: 9, Mode: state.PolicyOff, Start: "22:00", End: "11:00", TimeZone: "Europe/Berlin"}},
			"shop", "staging", ai.ToolRestart, state.PolicyOff, 9},
		{"code always waits", []state.AIPolicy{{ID: 10, Mode: state.PolicyAuto}}, "shop", "staging", ai.ToolOpenPull, state.PolicyApprove, 0},
		{"code can be off", []state.AIPolicy{{ID: 11, Mode: state.PolicyOff}}, "shop", "staging", ai.ToolOpenPull, state.PolicyOff, 11},
	}
	for _, c := range cases {
		d := DecidePolicy(c.policies, c.project, c.env, c.tool, now)
		if d.Mode != c.mode || d.Policy != c.policy || d.Reason == "" {
			t.Errorf("%s: %+v", c.name, d)
		}
	}
}

func TestAIPolicyChecks(t *testing.T) {
	tools := toolNames()
	for _, bad := range []state.AIPolicy{
		{Mode: "sometimes"},
		{Mode: state.PolicyAuto, Tools: []string{"drop_database"}},
		{Mode: state.PolicyAuto, Days: []int{7}},
		{Mode: state.PolicyAuto, Start: "09:00"},
		{Mode: state.PolicyAuto, Start: "9am", End: "5pm"},
		{Mode: state.PolicyAuto, Start: "09:00", End: "09:00"},
		{Mode: state.PolicyAuto, TimeZone: "Mars/Olympus"},
	} {
		if _, err := bad.Normalized(tools); err == nil {
			t.Errorf("%+v passed", bad)
		}
	}
}

// planModel diagnoses, and proposes the plan it is given.
type planModel struct {
	mu      sync.Mutex
	plan    string
	planErr error
	plans   []ai.Request
}

func (m *planModel) provider(state.AISettings) ai.Provider { return m }
func (m *planModel) Check(context.Context) error           { return nil }
func (m *planModel) Converse(context.Context, ai.Conversation) (ai.Reply, error) {
	return ai.Reply{}, errors.New("not asked")
}
func (m *planModel) Complete(_ context.Context, req ai.Request) (ai.Reply, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(req.Schema) > 0 {
		m.plans = append(m.plans, req)
		return ai.Reply{Text: m.plan}, m.planErr
	}
	return ai.Reply{Text: "**Summary**: deploy #2 set a wrong FEATURE flag.", Model: "claude-opus-5-5"}, nil
}

// finishDeploys settles every pending deploy of the project, as nodes
// would, until ctx ends.
func finishDeploys(ctx context.Context, cp *ControlPlane, project, env string, status state.DeployStatus) {
	for ctx.Err() == nil {
		services, _ := cp.store.ListServices(ctx, project, env)
		for _, s := range services {
			if s.Deploy.Status == state.DeployPending {
				_, _ = cp.store.FinishDeploy(ctx, s.ID, s.Deploy.Number, status, "", cp.now())
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func waitPlan(t *testing.T, cp *ControlPlane, f state.PlanFilter, done func(state.Plan) bool) state.Plan {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		plans, err := cp.store.ListPlans(context.Background(), f)
		if err != nil {
			t.Fatal(err)
		}
		if len(plans) > 0 && done(plans[0]) {
			return plans[0]
		}
		time.Sleep(20 * time.Millisecond)
	}
	plans, _ := cp.store.ListPlans(context.Background(), f)
	t.Fatalf("plan not ready: %+v", plans)
	return state.Plan{}
}

func settled(p state.Plan) bool {
	switch p.Status {
	case state.PlanRunning, state.PlanUndoing:
		return false
	}
	return true
}

// ran is settled for a plan expected to start on its own: it is saved as
// proposed a moment before it starts.
func ran(p state.Plan) bool { return p.Status != state.PlanProposed && settled(p) }

func TestAIPlans(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	cp := newControlPlane(t, func() time.Time { return now })
	cp.planPollEvery = 10 * time.Millisecond
	model := &planModel{}
	cp.newProvider = model.provider
	ctx := context.Background()
	if _, err := cp.CreateProject(ctx, "shop"); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.CreateEnvironment(ctx, "shop", "staging", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.SetAISettings(ctx, state.AISettings{APIKey: "sk-ant-key-123456"}); err != nil {
		t.Fatal(err)
	}
	// web in both environments: deploy #1 worked, #2 broke it.
	for _, env := range []string{"", "staging"} {
		spec := workload.Spec{Name: "web", Image: "web:1", Env: map[string]string{"FEATURE": "on"}}
		if _, err := cp.PutService(ctx, "shop", env, spec, state.ServiceOptions{}); err != nil {
			t.Fatal(err)
		}
		web, _ := cp.store.GetService(ctx, "shop", env, "web")
		if _, err := cp.store.FinishDeploy(ctx, web.ID, 1, state.DeploySucceeded, "", now); err != nil {
			t.Fatal(err)
		}
		spec.Image = "web:2"
		if _, err := cp.PutService(ctx, "shop", env, spec, state.ServiceOptions{}); err != nil {
			t.Fatal(err)
		}
		if _, err := cp.SetEnv(ctx, "shop", env, "web", state.EnvChange{Secrets: map[string]*string{"API_KEY": new("k-9f8e7d6c5b4a")}}); err != nil {
			t.Fatal(err)
		}
		web, _ = cp.store.GetService(ctx, "shop", env, "web")
		for n := 2; n <= web.Deploy.Number; n++ {
			if _, err := cp.store.FinishDeploy(ctx, web.ID, n, state.DeployFailed, "health check failed", now); err != nil {
				t.Fatal(err)
			}
		}
	}
	model.plan = `{"summary": "Roll back and turn the flag off.", "steps": [
		{"tool": "rollback_service", "service": "web", "deploy": 0, "replicas": 0, "key": "", "value": "", "why": "Deploy #1 worked."},
		{"tool": "set_env_var", "service": "web", "deploy": 0, "replicas": 0, "key": "FEATURE", "value": "off", "why": "The flag breaks it."},
		{"tool": "set_env_var", "service": "web", "deploy": 0, "replicas": 0, "key": "API_KEY", "value": "x", "why": "Secret."},
		{"tool": "restart_service", "service": "nope", "deploy": 0, "replicas": 0, "key": "", "value": "", "why": "No such service."}
	]}`
	fctx, stop := context.WithCancel(ctx)
	defer stop()
	go finishDeploys(fctx, cp, "shop", "staging", state.DeploySucceeded)
	go finishDeploys(fctx, cp, "shop", "", state.DeploySucceeded)
	// Undo goes back to this one, which works only once it has succeeded.
	waitFor(t, func() bool {
		web, err := cp.store.GetService(ctx, "shop", "staging", "web")
		return err == nil && web.Deploy.Status == state.DeploySucceeded
	})

	// Staging: the plan runs on its own, and its deploys are checked.
	before, _ := cp.store.GetService(ctx, "shop", "staging", "web")
	if _, err := cp.Diagnose(ctx, "shop", "staging", "web", DiagnoseRequest{By: "dev@example.test"}); err != nil {
		t.Fatal(err)
	}
	staging := state.PlanFilter{Project: "shop", Environment: "staging"}
	p := waitPlan(t, cp, staging, ran)
	if p.Status != state.PlanSucceeded || !p.Auto || p.DecidedBy != "DokForge's default policy" || len(p.Steps) != 2 ||
		!strings.Contains(p.Message, "API_KEY is a secret") || !strings.Contains(p.Message, "no service nope") {
		t.Fatalf("staging plan %+v", p)
	}
	for _, s := range p.Steps {
		if s.Status != state.StepDone || s.Undo == nil || s.DeployNumber == 0 || s.Decision != state.PolicyAuto {
			t.Fatalf("step %+v", s)
		}
	}
	if !strings.Contains(p.Verification, "succeeded") {
		t.Fatalf("verification %q", p.Verification)
	}
	web, _ := cp.store.GetService(ctx, "shop", "staging", "web")
	if web.Spec.Image != "web:1" || web.Spec.Env["FEATURE"] != "off" || web.Secrets["API_KEY"] != "k-9f8e7d6c5b4a" {
		t.Fatalf("after the plan: %s %v", web.Spec.Image, web.Spec.Env)
	}
	// The model saw no secret, and its actions are in the audit log as the
	// AI's.
	if req := model.plans[0]; strings.Contains(req.Prompt, "k-9f8e7d6c5b4a") || !strings.Contains(req.Prompt, "deploy #2 set a wrong") {
		t.Fatalf("plan prompt %q", req.Prompt)
	}
	entries, err := cp.store.ListAudit(ctx, state.AuditFilter{Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	var aiActions []string
	for _, e := range entries {
		if e.ActorKind == state.ActorAI {
			aiActions = append(aiActions, e.Action+" by "+e.Actor)
		}
	}
	if strings.Join(aiActions, ",") != "ai.set_env_var by ai:DokForge's default policy,ai.rollback_service by ai:DokForge's default policy" {
		t.Fatalf("audit %v", aiActions)
	}

	// Undo puts it back.
	if _, err := cp.UndoPlan(ctx, "blog", p.ID, "dev@example.test"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("undo in another project: %v", err)
	}
	if _, err := cp.UndoPlan(ctx, "shop", p.ID, "dev@example.test"); err != nil {
		t.Fatal(err)
	}
	p = waitPlan(t, cp, staging, settled)
	web, _ = cp.store.GetService(ctx, "shop", "staging", "web")
	if p.Status != state.PlanUndone || p.UndoneBy != "dev@example.test" || web.Spec.Image != before.Spec.Image || web.Spec.Env["FEATURE"] != "on" {
		t.Fatalf("undone %+v, %s %v", p, web.Spec.Image, web.Spec.Env)
	}
	if _, err := cp.UndoPlan(ctx, "shop", p.ID, "dev@example.test"); err == nil {
		t.Fatal("undo twice")
	}

	// Production: the plan waits for a person.
	model.plan = `{"summary": "Roll back.", "steps": [{"tool": "rollback_service", "service": "web", "deploy": 1, "replicas": 0, "key": "", "value": "", "why": "Deploy #1 worked."}]}`
	if _, err := cp.Diagnose(ctx, "shop", "", "web", DiagnoseRequest{By: "dev@example.test"}); err != nil {
		t.Fatal(err)
	}
	production := state.PlanFilter{Project: "shop", Environment: ""}
	p = waitPlan(t, cp, production, func(p state.Plan) bool { return p.Status == state.PlanProposed })
	if p.Auto || p.Steps[0].Decision != state.PolicyApprove {
		t.Fatalf("production plan %+v", p)
	}
	// A policy that turns rollbacks off blocks approving it.
	pol, err := cp.AddAIPolicy(ctx, state.AIPolicy{Project: "shop", Tools: []string{ai.ToolRollback}, Mode: state.PolicyOff, CreatedBy: "admin@example.test"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cp.ApprovePlan(ctx, "shop", p.ID, "dev@example.test", ""); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("approve against a policy: %v", err)
	}
	if err := cp.DeleteAIPolicy(ctx, pol.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.ApprovePlan(ctx, "shop", p.ID, "dev@example.test", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.ApprovePlan(ctx, "shop", p.ID, "dev@example.test", ""); !errors.Is(err, ErrConflict) {
		t.Fatalf("approve twice: %v", err)
	}
	p = waitPlan(t, cp, production, settled)
	if p.Status != state.PlanSucceeded || p.Auto || p.DecidedBy != "dev@example.test" || p.DecidedAt == nil {
		t.Fatalf("approved %+v", p)
	}

	// An alert's investigation: the plan carries the alert, and a policy
	// for production restarts lets it run; another plan replaces a waiting
	// one, and a denied one stays denied.
	model.plan = `{"summary": "Restart it.", "steps": [{"tool": "restart_service", "service": "web", "deploy": 0, "replicas": 0, "key": "", "value": "", "why": "It is stuck."}]}`
	if !cp.investigate(ctx, state.Alert{ID: 41, Rule: RuleServiceDown, Project: "shop", Service: "web"}) {
		t.Fatal("not investigated")
	}
	p = waitPlan(t, cp, production, func(p state.Plan) bool { return p.Status == state.PlanProposed })
	if p.AlertID != 41 || p.RequestedBy != "alert #41" {
		t.Fatalf("alert plan %+v", p)
	}
	diags, _ := cp.ListDiagnoses(ctx, "shop", "", "web")
	if diags[0].AlertID != 41 {
		t.Fatalf("diagnosis %+v", diags[0])
	}
	if _, err := cp.DenyPlan(ctx, "shop", p.ID, "dev@example.test"); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.ApprovePlan(ctx, "shop", p.ID, "dev@example.test", ""); !errors.Is(err, ErrConflict) {
		t.Fatalf("approve a denied plan: %v", err)
	}
	if _, err := cp.AddAIPolicy(ctx, state.AIPolicy{Environment: "production", Tools: []string{ai.ToolRestart}, Mode: state.PolicyAuto}); err != nil {
		t.Fatal(err)
	}
	if !cp.investigate(ctx, state.Alert{ID: 42, Rule: RuleServiceDown, Project: "shop", Service: "web"}) {
		t.Fatal("not investigated")
	}
	p = waitPlan(t, cp, state.PlanFilter{Project: "shop", AlertID: 42}, func(p state.Plan) bool { return p.Status == state.PlanSucceeded })
	if !p.Auto || !strings.HasPrefix(p.DecidedBy, "policy #") || p.Steps[0].Undo != nil {
		t.Fatalf("policy-approved plan %+v", p)
	}

	// No action: nothing to approve. A model error is kept on the plan.
	model.plan = `{"summary": "The code must change.", "steps": []}`
	if _, err := cp.Diagnose(ctx, "shop", "staging", "web", DiagnoseRequest{}); err != nil {
		t.Fatal(err)
	}
	p = waitPlan(t, cp, staging, func(p state.Plan) bool { return p.Status == state.PlanNoAction })
	if _, err := cp.ApprovePlan(ctx, "shop", p.ID, "dev@example.test", ""); !errors.Is(err, ErrConflict) {
		t.Fatalf("approve no action: %v", err)
	}
	model.planErr = errors.New("Anthropic's rate limit was reached")
	if _, err := cp.Diagnose(ctx, "shop", "staging", "web", DiagnoseRequest{}); err != nil {
		t.Fatal(err)
	}
	p = waitPlan(t, cp, staging, func(p state.Plan) bool { return strings.Contains(p.Summary, "rate limit") })

	// Everything off: no plan is asked for.
	model.planErr = nil
	if _, err := cp.AddAIPolicy(ctx, state.AIPolicy{Mode: state.PolicyOff}); err != nil {
		t.Fatal(err)
	}
	asked := len(model.plans)
	if _, err := cp.Diagnose(ctx, "shop", "staging", "web", DiagnoseRequest{}); err != nil {
		t.Fatal(err)
	}
	cp.statusWG.Wait()
	if len(model.plans) != asked {
		t.Fatal("asked for a plan with every tool off")
	}
}

func TestInvestigationBudget(t *testing.T) {
	var iv investigations
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	for range InvestigationsPerHour {
		if !iv.take(now) {
			t.Fatal("refused under the budget")
		}
	}
	if iv.take(now.Add(30 * time.Minute)) {
		t.Fatal("over the budget")
	}
	if !iv.take(now.Add(time.Hour)) {
		t.Fatal("refused an hour later")
	}
}
