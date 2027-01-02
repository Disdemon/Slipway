package controlplane

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Disdemon/DokForge/internal/ai"
	"github.com/Disdemon/DokForge/internal/state"
)

// AI actions: the AI proposes a plan after a diagnosis, policies decide
// which steps run without approval, people approve the rest, and DokForge
// checks the result and keeps an undo. See docs/adr/0039-ai-actions.md.

// EventPlan is published when a plan is made or changes.
const EventPlan = "plan"

const (
	// PlanExpiry is how long a plan waits for approval.
	PlanExpiry = 24 * time.Hour
	// PlanStale is how long a plan may run before dokd counts it lost.
	PlanStale = 30 * time.Minute
	// AutoPlansPerHour is how many plans policies may approve in one
	// environment in an hour; past it, plans wait for a person.
	AutoPlansPerHour = 6
	// InvestigationsPerHour is how many investigations alerts may start in
	// an hour, to bound what the model costs.
	InvestigationsPerHour = 10
	// PlanVerifyTimeout is how long DokForge waits for a plan's deploys.
	PlanVerifyTimeout = 10 * time.Minute
	// planPoll is how often verification looks at the deploys.
	planPoll = 2 * time.Second
)

// Decision is what the policies say about one tool call.
type Decision struct {
	Mode string `json:"mode"`
	// Policy is the policy that decided, or 0 for DokForge's default.
	Policy int64  `json:"policy,omitempty"`
	Reason string `json:"reason"`
}

// DecidePolicy applies the policies to a tool call in an environment at a
// time. The most specific policy in force wins (project and environment,
// then project, then environment, then any; naming the tool beats naming
// none), and of equally specific ones the strictest. With none, the AI
// acts on its own outside production and asks in production. Code it wrote
// waits for a person whatever they say.
func DecidePolicy(policies []state.AIPolicy, project, env, tool string, now time.Time) Decision {
	env = cmp.Or(env, state.DefaultEnvironment)
	best, bestScore := (*state.AIPolicy)(nil), -1
	strict := map[string]int{state.PolicyAuto: 0, state.PolicyApprove: 1, state.PolicyOff: 2}
	for i := range policies {
		p := &policies[i]
		if (p.Project != "" && p.Project != project) || (p.Environment != "" && cmp.Or(p.Environment, state.DefaultEnvironment) != env) ||
			(len(p.Tools) > 0 && !slices.Contains(p.Tools, tool)) || !inWindow(*p, now) {
			continue
		}
		score := 0
		if p.Project != "" {
			score += 4
		}
		if p.Environment != "" {
			score += 2
		}
		if len(p.Tools) > 0 {
			score++
		}
		if score > bestScore || (score == bestScore && strict[p.Mode] > strict[best.Mode]) {
			best, bestScore = p, score
		}
	}
	if tool == ai.ToolOpenPull && (best == nil || best.Mode != state.PolicyOff) {
		return Decision{Mode: state.PolicyApprove, Reason: "Code always waits for someone to read it."}
	}
	if best != nil {
		verb := map[string]string{state.PolicyAuto: "lets the AI do this without approval",
			state.PolicyApprove: "needs a person's approval", state.PolicyOff: "does not let the AI do this"}[best.Mode]
		return Decision{Mode: best.Mode, Policy: best.ID, Reason: fmt.Sprintf("Policy #%d %s.", best.ID, verb)}
	}
	if env == state.DefaultEnvironment {
		return Decision{Mode: state.PolicyApprove, Reason: "Production needs a person's approval unless a policy says otherwise."}
	}
	return Decision{Mode: state.PolicyAuto, Reason: "Outside production the AI acts without approval unless a policy says otherwise."}
}

// inWindow reports whether a policy is in force at now.
func inWindow(p state.AIPolicy, now time.Time) bool {
	loc, err := time.LoadLocation(cmp.Or(p.TimeZone, "UTC"))
	if err != nil {
		return false
	}
	t := now.In(loc)
	if len(p.Days) > 0 && !slices.Contains(p.Days, int(t.Weekday())) {
		return false
	}
	if p.Start == "" {
		return true
	}
	clock := t.Format("15:04")
	if p.Start < p.End {
		return clock >= p.Start && clock < p.End
	}
	return clock >= p.Start || clock < p.End // past midnight
}

func toolNames() []string {
	out := make([]string, len(ai.Tools))
	for i, t := range ai.Tools {
		out[i] = t.Name
	}
	return out
}

// AIPolicies lists the policies.
func (cp *ControlPlane) AIPolicies(ctx context.Context) ([]state.AIPolicy, error) {
	return cp.store.AIPolicies(ctx)
}

// AddAIPolicy checks and adds a policy.
func (cp *ControlPlane) AddAIPolicy(ctx context.Context, p state.AIPolicy) (state.AIPolicy, error) {
	p, err := p.Normalized(toolNames())
	if err != nil {
		return p, &invalidArgError{err}
	}
	p, err = cp.store.AddAIPolicy(ctx, p, cp.now())
	if err != nil {
		return p, storeErr(err)
	}
	cp.events.Publish(Event{Kind: EventPlan})
	return p, nil
}

// DeleteAIPolicy removes a policy.
func (cp *ControlPlane) DeleteAIPolicy(ctx context.Context, id int64) error {
	if err := cp.store.DeleteAIPolicy(ctx, id); err != nil {
		return storeErr(err)
	}
	cp.events.Publish(Event{Kind: EventPlan})
	return nil
}

// actionsOff reports whether every tool is off in an environment now, so a
// plan is not worth asking for.
func (cp *ControlPlane) actionsOff(ctx context.Context, project, env string) bool {
	policies, err := cp.store.AIPolicies(ctx)
	if err != nil {
		return false
	}
	for _, t := range ai.Tools {
		if DecidePolicy(policies, project, env, t.Name, cp.now()).Mode != state.PolicyOff {
			return false
		}
	}
	return true
}

// proposePlan asks the model for a plan after a diagnosis, checks it, and
// records it: running at once if every step is allowed without approval,
// else waiting. Errors are recorded on the plan, never returned: the
// diagnosis stands without it.
func (cp *ControlPlane) proposePlan(ctx context.Context, settings state.AISettings, svc state.Service, d state.Diagnosis, diagnosis, evidence string, redact func(string) string) {
	if cp.actionsOff(ctx, svc.Project, svc.Environment) {
		return
	}
	services, err := cp.store.ListServices(ctx, svc.Project, svc.Environment)
	if err != nil {
		cp.log.Warn("propose plan", "service", svc.Label(), "err", err)
		return
	}
	byName := map[string]state.Service{}
	var names []string
	for _, s := range services {
		byName[s.Name] = s
		names = append(names, s.Name)
	}
	plan := state.Plan{Project: svc.Project, Environment: svc.Environment, Service: svc.Name, DiagnosisNumber: d.Number,
		AlertID: d.AlertID, RequestedBy: d.RequestedBy, Status: state.PlanNoAction}

	prompt := redact(ai.PlanPrompt(diagnosis, names, evidence))
	rep, err := cp.provider(settings).Complete(ctx, ai.Request{System: ai.PlanSystemPrompt(), Prompt: prompt, Schema: ai.PlanSchema()})
	var proposed ai.Plan
	if err == nil {
		proposed, err = ai.ParsePlan(rep.Text)
	}
	if err != nil {
		plan.Summary = "The AI could not propose a plan: " + err.Error()
		if _, err := cp.store.CreatePlan(ctx, plan, cp.now()); err != nil {
			cp.log.Warn("record plan", "service", svc.Label(), "err", err)
		}
		cp.events.Publish(Event{Kind: EventPlan, Project: svc.Project, Environment: svc.Environment, Service: svc.Name})
		return
	}
	plan.Summary = proposed.Summary
	plan.CodeFix = proposed.CodeFix && svc.Git != nil && !svc.Preview
	policies, err := cp.store.AIPolicies(ctx)
	if err != nil {
		cp.log.Warn("propose plan", "service", svc.Label(), "err", err)
		return
	}
	var left []string
	for _, s := range proposed.Steps {
		if t, ok := ai.ToolByName(s.Tool); ok && t.AgentOnly {
			left = append(left, s.Describe()+": not a tool for plans after a diagnosis")
			continue
		}
		if err := cp.checkStep(ctx, s, byName); err != nil {
			left = append(left, s.Describe()+": "+err.Error())
			continue
		}
		dec := DecidePolicy(policies, svc.Project, svc.Environment, s.Tool, cp.now())
		plan.Steps = append(plan.Steps, state.PlanStep{
			PlanAction:  state.PlanAction{Tool: s.Tool, Service: s.Service, Deploy: s.Deploy, Replicas: s.Replicas, Key: s.Key, Value: s.Value},
			Why:         s.Why,
			Description: s.Describe(),
			Decision:    dec.Mode, Policy: dec.Policy, Reason: dec.Reason,
		})
	}
	if len(left) > 0 {
		plan.Message = "Left out, because DokForge could not check them: " + strings.Join(left, "; ") + "."
	}
	auto := false
	switch {
	case len(plan.Steps) == 0:
		plan.Status = state.PlanNoAction
	case slices.ContainsFunc(plan.Steps, func(s state.PlanStep) bool { return s.Decision == state.PolicyOff }):
		plan.Status = state.PlanBlocked
	default:
		plan.Status = state.PlanProposed
		auto = !slices.ContainsFunc(plan.Steps, func(s state.PlanStep) bool { return s.Decision != state.PolicyAuto })
	}
	saved, err := cp.store.CreatePlan(ctx, plan, cp.now())
	if err != nil {
		cp.log.Warn("record plan", "service", svc.Label(), "err", err)
		return
	}
	cp.log.Info("AI plan proposed", "service", svc.Label(), "plan", saved.ID, "steps", len(saved.Steps), "status", saved.Status)
	cp.events.Publish(Event{Kind: EventPlan, Project: svc.Project, Environment: svc.Environment, Service: svc.Name})
	if !auto && saved.Status == state.PlanProposed {
		cp.pushPlan(ctx, saved)
	}
	if auto {
		by := "DokForge's default policy"
		if pol := saved.Steps[0].Policy; pol > 0 && !slices.ContainsFunc(saved.Steps, func(s state.PlanStep) bool { return s.Policy != pol }) {
			by = "policy #" + strconv.FormatInt(pol, 10)
		} else if slices.ContainsFunc(saved.Steps, func(s state.PlanStep) bool { return s.Policy > 0 }) {
			by = "policies"
		}
		switch _, room, err := cp.startAutoPlan(ctx, saved, by, by); {
		case !room:
			cp.log.Warn("AI plan left for approval: too many ran on their own this hour", "plan", saved.ID, "env", svc.Environment)
			cp.pushPlan(ctx, saved)
		case err != nil:
			cp.log.Warn("start AI plan", "plan", saved.ID, "err", err)
		}
	}
}

// checkStep checks a proposed step against the environment as it is.
func (cp *ControlPlane) checkStep(ctx context.Context, s ai.Step, services map[string]state.Service) error {
	if err := s.Check(); err != nil {
		return err
	}
	svc, ok := services[s.Service]
	if !ok {
		return fmt.Errorf("there is no service %s in this environment", s.Service)
	}
	switch s.Tool {
	case ai.ToolRollback:
		if s.Deploy > 0 {
			d, err := cp.store.GetDeploy(ctx, svc.Project, svc.Environment, svc.Name, s.Deploy)
			if err != nil {
				return fmt.Errorf("there is no deploy #%d", s.Deploy)
			}
			if d.Status != state.DeploySucceeded {
				return fmt.Errorf("deploy #%d did not succeed", s.Deploy)
			}
		} else if _, err := cp.store.LastGoodDeploy(ctx, svc.Project, svc.Environment, svc.Name, svc.Deploy.Number); err != nil {
			return errors.New("no earlier deploy succeeded")
		}
	case ai.ToolScale:
		if svc.Database != nil {
			return errors.New("databases run one replica")
		}
		if svc.Autoscale != nil {
			return errors.New("the service scales automatically")
		}
		if len(svc.Spec.Volumes) > 0 && s.Replicas > 1 {
			return errors.New("a service with volumes runs one replica")
		}
	case ai.ToolSetEnv, ai.ToolUnsetEnv:
		if slices.Contains(svc.SecretKeys, s.Key) {
			return fmt.Errorf("%s is a secret, which the AI may not change", s.Key)
		}
		if _, ok := svc.Spec.Env[s.Key]; !ok && s.Tool == ai.ToolUnsetEnv {
			return fmt.Errorf("%s has no variable %s", s.Service, s.Key)
		}
	case ai.ToolDeployImage:
		switch {
		case svc.Git != nil:
			return fmt.Errorf("%s is built from git: push to its branch to deploy a change", s.Service)
		case svc.Database != nil:
			return fmt.Errorf("%s is a database; DokForge picks its image", s.Service)
		case svc.Stack != "":
			return fmt.Errorf("%s belongs to the Compose stack %s: change the image in the stack", s.Service, svc.Stack)
		case svc.Spec.Image == s.Value:
			return fmt.Errorf("%s already runs %s", s.Service, s.Value)
		}
	}
	return nil
}

// ListPlans lists plans, newest first.
func (cp *ControlPlane) ListPlans(ctx context.Context, f state.PlanFilter) ([]state.Plan, error) {
	list, err := cp.store.ListPlans(ctx, f)
	for i := range list {
		list[i].Doing = cp.writers.doing(list[i].ID)
	}
	return list, err
}

// GetPlan returns a plan of a project.
func (cp *ControlPlane) GetPlan(ctx context.Context, project string, id int64) (state.Plan, error) {
	p, err := cp.store.GetPlan(ctx, id)
	if err != nil {
		return p, storeErr(err)
	}
	if p.Project != project {
		return state.Plan{}, fmt.Errorf("%w: no plan #%d in project %s", ErrNotFound, id, project)
	}
	p.Doing = cp.writers.doing(id)
	return p, nil
}

// ApprovePlan runs a plan waiting for approval, as the AI acting for by.
// The policies are checked again: one that now forbids a step stops it.
//
// token is the API token the approval came with, if any: an agent cannot
// approve a plan it proposed with the same token.
func (cp *ControlPlane) ApprovePlan(ctx context.Context, project string, id int64, by, token string) (state.Plan, error) {
	p, err := cp.GetPlan(ctx, project, id)
	if err != nil {
		return p, err
	}
	if token != "" && token == p.RequestedToken {
		return p, &forbiddenError{errors.New("this plan was proposed with the token you are using, so another sign-in must approve it: the dashboard, or dok with a different token")}
	}
	switch p.Status {
	case state.PlanProposed:
	case state.PlanWriting:
		return p, fmt.Errorf("%w: the AI is still writing plan #%d", ErrConflict, id)
	case state.PlanBlocked:
		return p, &invalidArgError{errors.New("a policy does not let the AI take a step of this plan, so it cannot be approved; do the steps by hand, or change the policy and diagnose again")}
	default:
		return p, fmt.Errorf("%w: plan #%d is %s", ErrConflict, id, strings.ReplaceAll(string(p.Status), "_", " "))
	}
	return cp.startPlan(ctx, p, by, by, false)
}

// DenyPlan turns a plan down, or stops the AI writing one.
func (cp *ControlPlane) DenyPlan(ctx context.Context, project string, id int64, by string) (state.Plan, error) {
	if _, err := cp.GetPlan(ctx, project, id); err != nil {
		return state.Plan{}, err
	}
	p, err := cp.store.MovePlan(ctx, id, []state.PlanStatus{state.PlanProposed, state.PlanBlocked, state.PlanWriting}, state.PlanDenied, by, false, cp.now())
	if err != nil {
		return p, storeErr(err)
	}
	cp.writers.stop(id)
	cp.events.Publish(Event{Kind: EventPlan, Project: p.Project, Environment: p.Environment, Service: p.Service})
	return p, nil
}

// startAutoPlan starts a plan that policies approved, unless as many as may run
// without a person ran in its environment in the last hour: then room is false,
// and the plan waits. One is counted and started at a time, as an agent may
// propose many at once.
func (cp *ControlPlane) startAutoPlan(ctx context.Context, p state.Plan, decidedBy, actor string) (started state.Plan, room bool, err error) {
	cp.autoPlans.Lock()
	defer cp.autoPlans.Unlock()
	n, err := cp.store.CountAutoPlans(ctx, p.Project, p.Environment, cp.now().Add(-time.Hour))
	if err != nil || n >= AutoPlansPerHour {
		return p, false, err
	}
	p, err = cp.startPlan(ctx, p, decidedBy, actor, true)
	return p, true, err
}

// startPlan checks the policies again, moves the plan to running and runs
// it in the background. decidedBy is who or what approved it; actor is who
// the AI acts for, as the audit log names it.
func (cp *ControlPlane) startPlan(ctx context.Context, p state.Plan, decidedBy, actor string, auto bool) (state.Plan, error) {
	policies, err := cp.store.AIPolicies(ctx)
	if err != nil {
		return p, err
	}
	for _, s := range p.Steps {
		dec := DecidePolicy(policies, p.Project, p.Environment, s.Tool, cp.now())
		if dec.Mode == state.PolicyOff || (auto && dec.Mode != state.PolicyAuto) {
			return p, &invalidArgError{fmt.Errorf("%s: %s", s.Description, dec.Reason)}
		}
	}
	p, err = cp.store.MovePlan(ctx, p.ID, []state.PlanStatus{state.PlanProposed}, state.PlanRunning, decidedBy, auto, cp.now())
	if err != nil {
		return p, storeErr(err)
	}
	cp.log.Info("AI plan approved", "plan", p.ID, "by", decidedBy, "auto", auto)
	cp.events.Publish(Event{Kind: EventPlan, Project: p.Project, Environment: p.Environment, Service: p.Service})
	cp.statusWG.Add(1)
	go cp.pass(func() {
		defer cp.statusWG.Done()
		rctx, cancel := context.WithTimeout(context.Background(), PlanVerifyTimeout+time.Minute)
		defer cancel()
		cp.runPlan(rctx, p, actor)
	})
	return p, nil
}

// runPlan runs a plan's steps in order, stopping at the first that fails,
// then waits for the deploys they made and records how they ended.
func (cp *ControlPlane) runPlan(ctx context.Context, p state.Plan, by string) {
	// What the steps change is the plan's, on the timeline.
	ctx = state.WithActor(ctx, state.Actor{Name: fmt.Sprintf("AI plan #%d, approved by %s", p.ID, by)})
	steps := slices.Clone(p.Steps)
	failed := ""
	for i := range steps {
		s := &steps[i]
		if failed != "" {
			s.Status = state.StepSkipped
			continue
		}
		var undo *state.PlanAction
		var deploy int
		var err error
		if s.Tool == ai.ToolOpenPull {
			undo, s.URL, err = cp.openPull(ctx, p, s)
		} else {
			undo, deploy, err = cp.runAction(ctx, p.Project, p.Environment, s.PlanAction)
		}
		cp.RecordAudit(ctx, state.AuditEntry{ActorKind: state.ActorAI, Actor: "ai:" + by, Action: "ai." + s.Tool,
			Project: p.Project, Environment: p.Environment, Target: s.Service,
			Details: auditDetails(map[string]any{"plan": p.ID, "step": i + 1, "action": s.Description, "error": errText(err)})})
		if err != nil {
			s.Status, s.Message = state.StepFailed, err.Error()
			failed = s.Description
			continue
		}
		s.Status, s.Undo, s.DeployNumber = state.StepDone, undo, deploy
	}
	status, verification := cp.verifyPlan(ctx, p, steps)
	msg := ""
	switch {
	case failed != "":
		status, msg = state.PlanFailed, "Step “"+failed+"” failed; the steps after it did not run."
	case status == state.PlanFailed:
		msg = "A deploy the plan made failed. Undo puts back what the plan changed."
	}
	if p.Code && failed != "" {
		// The fix is still good: a host that was down is asked again.
		status, msg, verification = state.PlanProposed, "The pull request could not be opened. "+sentence(errors.New(steps[0].Message))+" You can approve it again.", ""
		steps[0].Status, steps[0].Message = "", ""
	}
	if p.Code {
		p.Message = "" // of an earlier try
	}
	msg = strings.TrimSpace(p.Message + " " + msg)
	if err := cp.store.FinishPlan(context.Background(), p.ID, status, steps, verification, msg, cp.now()); err != nil {
		cp.log.Warn("record AI plan", "plan", p.ID, "err", err)
	}
	cp.log.Info("AI plan finished", "plan", p.ID, "status", status)
	cp.events.Publish(Event{Kind: EventPlan, Project: p.Project, Environment: p.Environment, Service: p.Service})
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// runAction makes one tool call, returning the call that undoes it and the
// deploy it made.
func (cp *ControlPlane) runAction(ctx context.Context, project, env string, a state.PlanAction) (*state.PlanAction, int, error) {
	svc, err := cp.store.GetService(ctx, project, env, a.Service)
	if err != nil {
		return nil, 0, err
	}
	var view ServiceView
	var undo *state.PlanAction
	switch a.Tool {
	case ai.ToolRestart:
		view, err = cp.Redeploy(ctx, project, env, a.Service)
	case ai.ToolRollback:
		undo = &state.PlanAction{Tool: ai.ToolRollback, Service: a.Service, Deploy: svc.Deploy.Number}
		view, err = cp.Rollback(ctx, project, env, a.Service, a.Deploy)
	case ai.ToolScale:
		undo = &state.PlanAction{Tool: ai.ToolScale, Service: a.Service, Replicas: max(1, svc.Replicas)}
		view, err = cp.ScaleService(ctx, project, env, a.Service, a.Replicas)
	case ai.ToolSetEnv, ai.ToolUnsetEnv:
		if slices.Contains(svc.SecretKeys, a.Key) {
			return nil, 0, fmt.Errorf("%s is a secret, which the AI may not change", a.Key)
		}
		if old, ok := svc.Spec.Env[a.Key]; ok {
			undo = &state.PlanAction{Tool: ai.ToolSetEnv, Service: a.Service, Key: a.Key, Value: old}
		} else {
			undo = &state.PlanAction{Tool: ai.ToolUnsetEnv, Service: a.Service, Key: a.Key}
		}
		next := map[string]*string{a.Key: nil}
		if a.Tool == ai.ToolSetEnv {
			next[a.Key] = &a.Value
		}
		view, err = cp.SetEnv(ctx, project, env, a.Service, state.EnvChange{ChangeEnv: next})
	case ai.ToolDeployImage:
		if svc.Git != nil || svc.Database != nil || svc.Stack != "" {
			return nil, 0, fmt.Errorf("%s does not run an image DokForge can swap", a.Service)
		}
		undo = &state.PlanAction{Tool: ai.ToolRollback, Service: a.Service, Deploy: svc.Deploy.Number}
		spec := svc.Spec
		spec.Image = a.Value
		view, err = cp.PutService(ctx, project, env, spec, state.ServiceOptions{PinnedNode: svc.PinnedNode, Domains: svc.Domains})
	default:
		return nil, 0, fmt.Errorf("there is no tool %q", a.Tool)
	}
	if err != nil {
		return nil, 0, err
	}
	deploy := 0
	if view.Deploy.Number > svc.Deploy.Number {
		deploy = view.Deploy.Number
	}
	return undo, deploy, nil
}

// verifyPlan waits for the deploys a plan's steps made and says how they
// ended. Any that failed fail the plan.
func (cp *ControlPlane) verifyPlan(ctx context.Context, p state.Plan, steps []state.PlanStep) (state.PlanStatus, string) {
	type pending struct {
		service string
		deploy  int
	}
	// A service's later step supersedes its earlier deploy: check the last.
	var waits []pending
	for _, s := range steps {
		if s.Status != state.StepDone || s.DeployNumber == 0 {
			continue
		}
		if i := slices.IndexFunc(waits, func(w pending) bool { return w.service == s.Service }); i >= 0 {
			waits[i].deploy = max(waits[i].deploy, s.DeployNumber)
			continue
		}
		waits = append(waits, pending{s.Service, s.DeployNumber})
	}
	status := state.PlanSucceeded
	var lines []string
	for _, w := range waits {
		d, err := cp.waitDeploy(ctx, p.Project, p.Environment, w.service, w.deploy)
		switch {
		case err != nil:
			status = state.PlanFailed
			lines = append(lines, fmt.Sprintf("%s deploy #%d: could not tell how it ended (%v).", w.service, w.deploy, err))
		case d.Status == state.DeploySucceeded:
			lines = append(lines, fmt.Sprintf("%s deploy #%d succeeded: its health check passed.", w.service, w.deploy))
		case d.Status == state.DeploySuperseded:
			lines = append(lines, fmt.Sprintf("%s deploy #%d was replaced by a later deploy before it finished.", w.service, w.deploy))
		default:
			status = state.PlanFailed
			line := fmt.Sprintf("%s deploy #%d %s", w.service, w.deploy, d.Status)
			if d.Message != "" {
				line += ": " + d.Message
			}
			lines = append(lines, line+".")
		}
	}
	if len(waits) == 0 {
		switch {
		case !p.Code:
			lines = append(lines, "No deploy to check.")
		case p.Status == state.PlanUndoing:
			lines = append(lines, "The pull request is closed and its branch deleted.")
		case slices.ContainsFunc(steps, func(s state.PlanStep) bool { return s.Status == state.StepDone }):
			lines = append(lines, "The pull request is open. Nothing is deployed until you merge it.")
		}
	}
	return status, strings.Join(lines, "\n")
}

// waitDeploy waits until a deploy has finished.
func (cp *ControlPlane) waitDeploy(ctx context.Context, project, env, name string, number int) (state.Deploy, error) {
	ctx, cancel := context.WithTimeout(ctx, PlanVerifyTimeout)
	defer cancel()
	for {
		d, err := cp.store.GetDeploy(ctx, project, env, name, number)
		if err != nil {
			return d, err
		}
		if d.Status != state.DeployPending {
			return d, nil
		}
		select {
		case <-ctx.Done():
			return d, errors.New("it had not finished in " + PlanVerifyTimeout.String())
		case <-time.After(cp.planPoll()):
		}
	}
}

func (cp *ControlPlane) planPoll() time.Duration {
	if cp.planPollEvery > 0 {
		return cp.planPollEvery
	}
	return planPoll
}

// UndoPlan undoes the steps of a plan that ran, newest first, as by.
func (cp *ControlPlane) UndoPlan(ctx context.Context, project string, id int64, by string) (state.Plan, error) {
	p, err := cp.GetPlan(ctx, project, id)
	if err != nil {
		return p, err
	}
	if !slices.ContainsFunc(p.Steps, func(s state.PlanStep) bool { return s.Status == state.StepDone && s.Undo != nil }) {
		return p, &invalidArgError{errors.New("nothing this plan did can be undone")}
	}
	p, err = cp.store.MovePlan(ctx, id, []state.PlanStatus{state.PlanSucceeded, state.PlanFailed}, state.PlanUndoing, by, false, cp.now())
	if err != nil {
		return p, storeErr(err)
	}
	cp.events.Publish(Event{Kind: EventPlan, Project: p.Project, Environment: p.Environment, Service: p.Service})
	cp.statusWG.Add(1)
	go cp.pass(func() {
		defer cp.statusWG.Done()
		rctx, cancel := context.WithTimeout(context.Background(), PlanVerifyTimeout+time.Minute)
		defer cancel()
		cp.runUndo(rctx, p, by)
	})
	return p, nil
}

func (cp *ControlPlane) runUndo(ctx context.Context, p state.Plan, by string) {
	steps := slices.Clone(p.Steps)
	var errs []string
	var made []state.PlanStep
	for i := len(steps) - 1; i >= 0; i-- {
		s := &steps[i]
		if s.Status != state.StepDone || s.Undo == nil {
			continue
		}
		var deploy int
		var err error
		if s.Undo.Tool == ai.ToolClosePull {
			err = cp.closePull(ctx, p, *s.Undo)
		} else {
			_, deploy, err = cp.runAction(ctx, p.Project, p.Environment, *s.Undo)
		}
		cp.RecordAudit(ctx, state.AuditEntry{ActorKind: state.ActorUser, Actor: by, Action: "ai.undo." + s.Undo.Tool,
			Project: p.Project, Environment: p.Environment, Target: s.Service,
			Details: auditDetails(map[string]any{"plan": p.ID, "step": i + 1, "undoes": s.Description, "error": errText(err)})})
		if err != nil {
			errs = append(errs, s.Description+": "+err.Error())
			continue
		}
		s.Status = state.StepUndone
		made = append(made, state.PlanStep{PlanAction: *s.Undo, Status: state.StepDone, DeployNumber: deploy})
	}
	status, verification := cp.verifyPlan(ctx, p, made)
	msg := ""
	if len(errs) > 0 || status == state.PlanFailed {
		status, msg = state.PlanFailed, "Undo did not finish cleanly: "+cmp.Or(strings.Join(errs, "; "), "a deploy it made failed")+"."
	} else {
		status = state.PlanUndone
	}
	verification = strings.TrimSpace(p.Verification + "\n\nUndo:\n" + verification)
	msg = strings.TrimSpace(p.Message + " " + msg)
	if err := cp.store.FinishPlan(context.Background(), p.ID, status, steps, verification, msg, cp.now()); err != nil {
		cp.log.Warn("record AI plan undo", "plan", p.ID, "err", err)
	}
	cp.events.Publish(Event{Kind: EventPlan, Project: p.Project, Environment: p.Environment, Service: p.Service})
}

// investigations counts the investigations alerts started in the last
// hour.
type investigations struct {
	mu    sync.Mutex
	times []time.Time
}

func (iv *investigations) take(now time.Time) bool {
	iv.mu.Lock()
	defer iv.mu.Unlock()
	iv.times = slices.DeleteFunc(iv.times, func(t time.Time) bool { return now.Sub(t) >= time.Hour })
	if len(iv.times) >= InvestigationsPerHour {
		return false
	}
	iv.times = append(iv.times, now)
	return true
}

// investigate starts a diagnosis of the service an alert that just fired
// is about, and reports whether it did. Its plan, if any, waits on the
// alert like any other.
func (cp *ControlPlane) investigate(ctx context.Context, a state.Alert) bool {
	if a.Service == "" || a.Rule == "test" {
		return false
	}
	if _, err := cp.store.AISettings(ctx); err != nil {
		return false
	}
	if !cp.investigated.take(cp.now()) {
		cp.log.Warn("alert not investigated: too many investigations this hour", "alert", a.ID)
		return false
	}
	_, err := cp.Diagnose(ctx, a.Project, a.Environment, a.Service, DiagnoseRequest{By: "alert #" + strconv.FormatInt(a.ID, 10), AlertID: a.ID})
	if err != nil {
		cp.log.Warn("investigate alert", "alert", a.ID, "err", err)
		return false
	}
	return true
}

// auditDetails encodes an audit entry's details, leaving out empty ones.
func auditDetails(m map[string]any) json.RawMessage {
	for k, v := range m {
		if v == "" {
			delete(m, k)
		}
	}
	raw, _ := json.Marshal(m)
	return raw
}

// ToolView is a tool a plan may take, with what the policies decide for it
// in an environment now, when one was named.
type ToolView struct {
	ai.Tool
	Decision *Decision `json:"decision,omitempty"`
}

// AITools lists the tools, with the policies' decisions in project and env
// if project is set.
func (cp *ControlPlane) AITools(ctx context.Context, project, env string) ([]ToolView, error) {
	var policies []state.AIPolicy
	if project != "" {
		var err error
		if policies, err = cp.store.AIPolicies(ctx); err != nil {
			return nil, err
		}
	}
	out := make([]ToolView, len(ai.Tools))
	for i, t := range ai.Tools {
		out[i].Tool = t
		if project != "" {
			d := DecidePolicy(policies, project, env, t.Name, cp.now())
			out[i].Decision = &d
		}
	}
	return out, nil
}

// ProposeRequest is a change an agent asks for, over MCP or the API: one or
// more tool calls on services of one environment.
type ProposeRequest struct {
	Environment string    `json:"environment,omitempty"`
	Summary     string    `json:"summary,omitempty"`
	Steps       []ai.Step `json:"steps"`
	// Wait has the plan wait for a person whatever the policies allow.
	Wait bool `json:"wait,omitempty"`
	// By names who the agent acts for; Token is the API token it used.
	By    string `json:"-"`
	Token string `json:"-"`
}

// ProposePlan records an agent's change as a plan, after checking every
// step. The policies decide as for any plan: when all its steps may run
// without approval it starts at once; otherwise it waits for a person, and
// a step a policy turns off blocks it. See docs/adr/0040-mcp-server.md.
func (cp *ControlPlane) ProposePlan(ctx context.Context, project string, req ProposeRequest) (state.Plan, error) {
	env := cmp.Or(req.Environment, state.DefaultEnvironment)
	if len(req.Steps) == 0 || len(req.Steps) > ai.MaxPlanSteps {
		return state.Plan{}, &invalidArgError{fmt.Errorf("a plan has 1 to %d steps", ai.MaxPlanSteps)}
	}
	services, err := cp.store.ListServices(ctx, project, env)
	if err != nil {
		return state.Plan{}, storeErr(err)
	}
	byName := map[string]state.Service{}
	for _, s := range services {
		byName[s.Name] = s
	}
	policies, err := cp.store.AIPolicies(ctx)
	if err != nil {
		return state.Plan{}, err
	}
	plan := state.Plan{Project: project, Environment: env, RequestedBy: req.By, RequestedToken: req.Token, Status: state.PlanProposed}
	var described []string
	for i, s := range req.Steps {
		s = s.Clean()
		if err := cp.checkStep(ctx, s, byName); err != nil {
			return state.Plan{}, &invalidArgError{fmt.Errorf("step %d (%s): %w", i+1, s.Describe(), err)}
		}
		dec := DecidePolicy(policies, project, env, s.Tool, cp.now())
		if req.Wait && dec.Mode == state.PolicyAuto {
			dec = Decision{Mode: state.PolicyApprove, Reason: "It was asked for in the search box, so it waits for a yes."}
		}
		plan.Steps = append(plan.Steps, state.PlanStep{
			PlanAction:  state.PlanAction{Tool: s.Tool, Service: s.Service, Deploy: s.Deploy, Replicas: s.Replicas, Key: s.Key, Value: s.Value},
			Why:         s.Why,
			Description: s.Describe(),
			Decision:    dec.Mode, Policy: dec.Policy, Reason: dec.Reason,
		})
		described = append(described, s.Describe())
		if plan.Service == "" {
			plan.Service = s.Service
		}
	}
	plan.Summary = cmp.Or(clipSummary(req.Summary), strings.Join(described, "; ")+".")
	if slices.ContainsFunc(plan.Steps, func(s state.PlanStep) bool { return s.Decision == state.PolicyOff }) {
		plan.Status = state.PlanBlocked
	}
	auto := plan.Status == state.PlanProposed && !slices.ContainsFunc(plan.Steps, func(s state.PlanStep) bool { return s.Decision != state.PolicyAuto })
	saved, err := cp.store.CreatePlan(ctx, plan, cp.now())
	if err != nil {
		return saved, storeErr(err)
	}
	cp.log.Info("agent plan proposed", "plan", saved.ID, "project", project, "env", env, "by", req.By, "status", saved.Status)
	cp.events.Publish(Event{Kind: EventPlan, Project: project, Environment: env, Service: saved.Service})
	if !auto {
		if saved.Status == state.PlanProposed {
			cp.pushPlan(ctx, saved)
		}
		return saved, nil
	}
	decided := "DokForge's default policy"
	if pol := saved.Steps[0].Policy; pol > 0 && !slices.ContainsFunc(saved.Steps, func(s state.PlanStep) bool { return s.Policy != pol }) {
		decided = "policy #" + strconv.FormatInt(pol, 10)
	} else if slices.ContainsFunc(saved.Steps, func(s state.PlanStep) bool { return s.Policy > 0 }) {
		decided = "policies"
	}
	started, room, err := cp.startAutoPlan(ctx, saved, decided, req.By)
	if !room {
		saved.Message = fmt.Sprintf("More than %d plans ran without approval in this environment in the last hour, so this one waits for a person.", AutoPlansPerHour)
		cp.pushPlan(ctx, saved)
		return saved, nil
	}
	return started, err
}

func clipSummary(s string) string {
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > 500 {
		s = string(r[:500])
	}
	return s
}
