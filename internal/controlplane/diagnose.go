package controlplane

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Disdemon/DokForge/internal/ai"
	"github.com/Disdemon/DokForge/internal/state"
)

// EventDiagnosis is published when a diagnosis starts or finishes.
const EventDiagnosis = "diagnosis"

// DiagnosisTimeout bounds one diagnosis, from gathering the evidence to the
// model's answer.
const DiagnosisTimeout = 5 * time.Minute

// diagnosisLogLines is how much of a service's output a diagnosis reads.
const diagnosisLogLines = 300

// AISettingsView is the AI provider as the API shows it: never its key.
type AISettingsView struct {
	Configured bool `json:"configured"`
	*state.AISettings
	APIKeySet bool `json:"api_key_set,omitempty"`
}

// AISettings returns the AI provider diagnosis uses.
func (cp *ControlPlane) AISettings(ctx context.Context) (AISettingsView, error) {
	a, err := cp.store.AISettings(ctx)
	if errors.Is(err, state.ErrNotFound) {
		return AISettingsView{}, nil
	}
	if err != nil {
		return AISettingsView{}, err
	}
	return AISettingsView{Configured: true, AISettings: &a, APIKeySet: a.APIKey != ""}, nil
}

// SetAISettings saves the AI provider after checking that its key works and
// its model exists. An empty key keeps the stored one.
func (cp *ControlPlane) SetAISettings(ctx context.Context, a state.AISettings) (AISettingsView, error) {
	if strings.TrimSpace(a.APIKey) == "" {
		if cur, err := cp.store.AISettings(ctx); err == nil {
			a.APIKey = cur.APIKey
		}
	}
	a, err := a.Normalized()
	if err != nil {
		return AISettingsView{}, &invalidArgError{err}
	}
	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if err := cp.provider(a).Check(cctx); err != nil {
		return AISettingsView{}, &invalidArgError{err}
	}
	saved, err := cp.store.SaveAISettings(ctx, a, cp.now())
	if err != nil {
		return AISettingsView{}, storeErr(err)
	}
	return AISettingsView{Configured: true, AISettings: &saved, APIKeySet: true}, nil
}

// DeleteAISettings forgets the AI provider and its key.
func (cp *ControlPlane) DeleteAISettings(ctx context.Context) error {
	return cp.store.DeleteAISettings(ctx)
}

// provider returns the model client for the settings.
func (cp *ControlPlane) provider(a state.AISettings) ai.Provider {
	if cp.newProvider != nil {
		return cp.newProvider(a)
	}
	return &ai.Anthropic{APIKey: a.APIKey, Model: a.Model, HTTP: cp.aiHTTP}
}

// DiagnoseRequest says what to diagnose. With no subject, the newest failed
// deploy or build, else the service as it is.
type DiagnoseRequest struct {
	Subject state.DiagnosisSubject `json:"subject,omitempty"`
	Number  int                    `json:"number,omitempty"`
	// By names who asked.
	By string `json:"-"`
	// AlertID is the alert that started it, if one did.
	AlertID int64 `json:"-"`
}

// Diagnose starts a diagnosis and returns it running. It finishes in the
// background; an EventDiagnosis says when.
func (cp *ControlPlane) Diagnose(ctx context.Context, project, env, name string, req DiagnoseRequest) (state.Diagnosis, error) {
	settings, err := cp.store.AISettings(ctx)
	if errors.Is(err, state.ErrNotFound) {
		return state.Diagnosis{}, &invalidArgError{errors.New("no AI provider is set: add an Anthropic API key in Settings first")}
	}
	if err != nil {
		return state.Diagnosis{}, err
	}
	svc, err := cp.store.GetService(ctx, project, env, name)
	if err != nil {
		return state.Diagnosis{}, err
	}
	if req.Subject == "" {
		if req.Subject, req.Number, err = cp.defaultSubject(ctx, svc); err != nil {
			return state.Diagnosis{}, err
		}
	}
	// The subject must exist.
	switch req.Subject {
	case state.SubjectDeploy:
		if _, err := cp.deploy(ctx, project, env, name, req.Number); err != nil {
			return state.Diagnosis{}, err
		}
	case state.SubjectBuild:
		if _, err := cp.store.GetBuild(ctx, project, env, name, req.Number); err != nil {
			return state.Diagnosis{}, storeErr(err)
		}
	}
	d, err := cp.store.CreateDiagnosis(ctx, project, env, name, req.Subject, req.Number, req.By, cp.now())
	if err != nil {
		return state.Diagnosis{}, storeErr(err)
	}
	if req.AlertID > 0 {
		if err := cp.store.LinkDiagnosisAlert(ctx, project, env, name, d.Number, req.AlertID); err != nil {
			return state.Diagnosis{}, err
		}
		d.AlertID = req.AlertID
	}
	cp.emit(EventDiagnosis, svc.Project, svc.Environment, svc.Name)

	cp.statusWG.Add(1)
	go cp.pass(func() {
		defer cp.statusWG.Done()
		rctx, cancel := context.WithTimeout(context.Background(), DiagnosisTimeout)
		defer cancel()
		out, redact := cp.runDiagnosis(rctx, settings, svc, d)
		if err := cp.store.FinishDiagnosis(context.Background(), project, env, name, d.Number, out, cp.now()); err != nil {
			cp.log.Warn("record diagnosis", "service", svc.Label(), "number", d.Number, "err", err)
		}
		cp.emit(EventDiagnosis, svc.Project, svc.Environment, svc.Name)
		// Then a plan to fix what it found, which policies or a person
		// approve.
		if out.Status == state.DiagnosisSucceeded {
			pctx, cancel := context.WithTimeout(context.Background(), DiagnosisTimeout)
			defer cancel()
			cp.proposePlan(pctx, settings, svc, d, out.Result, out.Prompt, redact)
		}
	})
	return d, nil
}

// defaultSubject picks what a diagnosis with no subject looks at: the
// newest failed deploy, unless a deploy after it succeeded (automatic
// rollbacks aside, since they follow a failure); else a failed latest
// build; else the service as it is.
func (cp *ControlPlane) defaultSubject(ctx context.Context, svc state.Service) (state.DiagnosisSubject, int, error) {
	deploys, err := cp.store.ListDeploys(ctx, svc.Project, svc.Environment, svc.Name, 10)
	if err != nil {
		return "", 0, err
	}
	for _, d := range deploys {
		if d.Automatic {
			continue
		}
		if d.Status == state.DeployFailed {
			return state.SubjectDeploy, d.Number, nil
		}
		if d.Status == state.DeploySucceeded {
			break
		}
	}
	if svc.Build.Status == state.BuildFailed {
		return state.SubjectBuild, svc.Build.Number, nil
	}
	return state.SubjectService, 0, nil
}

// ListDiagnoses returns a service's diagnoses, newest first.
func (cp *ControlPlane) ListDiagnoses(ctx context.Context, project, env, name string) ([]state.Diagnosis, error) {
	return cp.store.ListDiagnoses(ctx, project, env, name, 50)
}

// GetDiagnosis returns one diagnosis with the prompt that was sent.
func (cp *ControlPlane) GetDiagnosis(ctx context.Context, project, env, name string, number int) (state.Diagnosis, error) {
	return cp.store.GetDiagnosis(ctx, project, env, name, number)
}

func (cp *ControlPlane) deploy(ctx context.Context, project, env, name string, number int) (state.Deploy, error) {
	d, err := cp.store.GetDeploy(ctx, project, env, name, number)
	if errors.Is(err, state.ErrNotFound) {
		return d, fmt.Errorf("%w: no deploy #%d", ErrNotFound, number)
	}
	return d, err
}

// runDiagnosis gathers the evidence, redacts it, and asks the model. It
// returns the redaction it used, for the plan that follows.
func (cp *ControlPlane) runDiagnosis(ctx context.Context, settings state.AISettings, svc state.Service, d state.Diagnosis) (state.DiagnosisOutcome, func(string) string) {
	none := func(s string) string { return s }
	fail := func(msg string) (state.DiagnosisOutcome, func(string) string) {
		return state.DiagnosisOutcome{Status: state.DiagnosisFailed, Message: msg, Model: settings.Model}, none
	}
	question, sections, err := cp.evidence(ctx, svc, d)
	if err != nil {
		return fail("could not gather the evidence: " + err.Error())
	}
	secrets, err := cp.environmentSecrets(ctx, svc)
	if err != nil {
		return fail("could not read the environment's secrets to redact them: " + err.Error())
	}
	secrets = append(secrets, settings.APIKey)
	redactor := ai.NewRedactor(secrets)
	prompt := redactor.Redact(ai.Prompt(question, sections))

	rep, err := cp.provider(settings).Complete(ctx, ai.Request{System: ai.SystemPrompt, Prompt: prompt})
	out := state.DiagnosisOutcome{
		Prompt: prompt, Model: cmpOr(rep.Model, settings.Model),
		InputTokens: rep.InputTokens, OutputTokens: rep.OutputTokens,
	}
	if err != nil {
		out.Status, out.Message = state.DiagnosisFailed, err.Error()
		return out, redactor.Redact
	}
	out.Status, out.Result = state.DiagnosisSucceeded, rep.Text
	return out, redactor.Redact
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// environmentSecrets returns every secret value of the service's
// environment: a reference can carry another service's secret into this
// one's variables.
func (cp *ControlPlane) environmentSecrets(ctx context.Context, svc state.Service) ([]string, error) {
	services, err := cp.store.ListServices(ctx, svc.Project, svc.Environment)
	if err != nil {
		return nil, err
	}
	shared, err := cp.store.SharedService(ctx, svc.Project, svc.Environment)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, s := range append(services, shared) {
		for _, v := range s.Secrets {
			out = append(out, v)
		}
	}
	return out, nil
}

// evidence collects what a diagnosis sends: the question, the service, its
// recent deploys, the subject's details and the service's recent output.
func (cp *ControlPlane) evidence(ctx context.Context, svc state.Service, d state.Diagnosis) (string, []ai.Section, error) {
	var sections []ai.Section
	sections = append(sections, ai.Section{Title: "Service", Body: cp.describeService(ctx, svc)})

	deploys, err := cp.store.ListDeploys(ctx, svc.Project, svc.Environment, svc.Name, 10)
	if err != nil {
		return "", nil, err
	}
	sections = append(sections, ai.Section{Title: "Recent deploys, newest first", Body: listDeploys(deploys)})

	var question string
	switch d.Subject {
	case state.SubjectDeploy:
		question = fmt.Sprintf("Why did deploy #%d of %s end as it did, and how is it fixed?", d.SubjectNumber, svc.Label())
		dep, err := cp.deploy(ctx, svc.Project, svc.Environment, svc.Name, d.SubjectNumber)
		if err != nil {
			return "", nil, err
		}
		prev, err := cp.store.LastGoodDeploy(ctx, svc.Project, svc.Environment, svc.Name, dep.Number)
		if err != nil && !errors.Is(err, state.ErrNotFound) {
			return "", nil, err
		}
		sections = append(sections, deployChanges(dep, prev)...)
		if dep.Spec.PreDeploy != nil {
			log, err := cp.store.GetPreDeployLog(ctx, svc.Project, svc.Environment, svc.Name, dep.Number)
			if err != nil {
				return "", nil, err
			}
			if log.Status != "" {
				sections = append(sections, ai.Section{
					Title: fmt.Sprintf("The pre-deploy command %q %s; the end of its output", log.Command, log.Status),
					Body:  log.Output,
				})
			}
		}
	case state.SubjectBuild:
		question = fmt.Sprintf("Why did build #%d of %s end as it did, and how is it fixed?", d.SubjectNumber, svc.Label())
		b, err := cp.store.GetBuild(ctx, svc.Project, svc.Environment, svc.Name, d.SubjectNumber)
		if err != nil {
			return "", nil, err
		}
		sections = append(sections,
			ai.Section{Title: fmt.Sprintf("Build #%d", b.Number), Body: describeBuild(b)},
			ai.Section{Title: fmt.Sprintf("Build #%d log (its end)", b.Number), Body: b.Log})
	default:
		question = fmt.Sprintf("Is anything wrong with %s right now? If so, why, and how is it fixed?", svc.Label())
	}

	logs, err := cp.ServiceLogs(ctx, svc.Project, svc.Environment, svc.Name, LogQuery{Lines: diagnosisLogLines})
	switch {
	case err != nil:
		sections = append(sections, ai.Section{Title: "Container output", Body: "Could not be read: " + err.Error()})
	default:
		state := logs.ContainerState
		if state == "" {
			state = "no container"
		}
		sections = append(sections, ai.Section{
			Title: fmt.Sprintf("Output of the service's current container (%s), its last %d lines", state, diagnosisLogLines),
			Body:  logs.Logs,
		})
		if logs.FailedDeploy > 0 {
			sections = append(sections, ai.Section{
				Title: fmt.Sprintf("Output of the container of failed deploy #%d, kept after it was removed", logs.FailedDeploy),
				Body:  logs.FailedLogs,
			})
		}
	}
	return question, sections, nil
}

func (cp *ControlPlane) describeService(ctx context.Context, svc state.Service) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Name: %s (runs as %s)\n", svc.Label(), svc.WorkloadName())
	fmt.Fprintf(&b, "Image: %s\n", svc.Spec.Image)
	if svc.Git != nil {
		fmt.Fprintf(&b, "Built from git: %s, branch %s", svc.Git.Repository, svc.Git.Branch)
		switch svc.Git.BuildWith() {
		case state.BuilderRailpack:
			b.WriteString(", built by Railpack (zero-config)")
		case state.BuilderDockerfile:
			fmt.Fprintf(&b, ", Dockerfile %s", svc.Git.Dockerfile)
		default:
			fmt.Fprintf(&b, ", Dockerfile %s if the repository has one, else built by Railpack (zero-config)", svc.Git.Dockerfile)
		}
		b.WriteString("\n")
	}
	if svc.Database != nil {
		fmt.Fprintf(&b, "A %s DokForge runs, %s\n", svc.Database.Noun(), svc.Database.Version)
	}
	if svc.Preview {
		b.WriteString("In a preview environment for a pull request\n")
	}
	for _, d := range svc.Domains {
		fmt.Fprintf(&b, "Domain: %s -> port %d\n", d.Host, d.Port)
	}
	if svc.NodeID == "" {
		b.WriteString("Node: not placed on a node yet\n")
	} else {
		connected, _ := cp.hub.status(svc.NodeID)
		fmt.Fprintf(&b, "Node: %s (connected: %v)\n", svc.NodeID, connected)
	}
	if st := cp.reports.workloads(svc.NodeID)[svc.WorkloadName()]; st != nil {
		fmt.Fprintf(&b, "Node reports the workload %s", strings.TrimPrefix(strings.ToLower(st.GetState().String()), "workload_state_"))
		if st.GetMessage() != "" {
			fmt.Fprintf(&b, ": %s", st.GetMessage())
		}
		b.WriteString("\n")
		if t := troubleOf(st.GetTrouble(), svc.Spec.MemoryBytes, "It", cp.now()); t != nil {
			fmt.Fprintf(&b, "Since %s: %s\n", t.At.UTC().Format(time.RFC3339), t.Text)
		}
	}
	if len(svc.SecretKeys) > 0 {
		fmt.Fprintf(&b, "Secret variables (values withheld): %s\n", strings.Join(svc.SecretKeys, ", "))
	}
	spec, _ := json.MarshalIndent(svc.Spec, "", "  ")
	fmt.Fprintf(&b, "Spec now:\n%s\n", spec)
	return b.String()
}

func listDeploys(deploys []state.Deploy) string {
	if len(deploys) == 0 {
		return "No deploys yet."
	}
	var b strings.Builder
	for _, d := range deploys {
		fmt.Fprintf(&b, "#%d %s, %s", d.Number, d.Status, d.CreatedAt.UTC().Format(time.RFC3339))
		if d.FinishedAt != nil {
			fmt.Fprintf(&b, " to %s", d.FinishedAt.UTC().Format(time.RFC3339))
		}
		if d.RollbackOf > 0 {
			fmt.Fprintf(&b, ", rolls back to the spec of #%d", d.RollbackOf)
			if d.Automatic {
				b.WriteString(" (automatic, after a failure)")
			}
		}
		if d.Message != "" {
			fmt.Fprintf(&b, ": %s", d.Message)
		}
		b.WriteString("\n")
	}
	return b.String()
}

// deployChanges shows a deploy's spec and what changed since prev, the
// last deploy that succeeded before it (zero if none did).
func deployChanges(dep, prev state.Deploy) []ai.Section {
	spec, _ := json.MarshalIndent(dep.Spec, "", "  ")
	out := []ai.Section{{Title: fmt.Sprintf("Spec of deploy #%d", dep.Number), Body: string(spec)}}
	if prev.Number == 0 {
		out = append(out, ai.Section{Title: "Changes", Body: "No earlier deploy succeeded, so there is nothing to compare with."})
		return out
	}
	changes := ai.Diff(prev.Spec, dep.Spec)
	body := "No change to the spec: the same spec was deployed again."
	if len(changes) > 0 {
		body = strings.Join(changes, "\n")
	}
	out = append(out, ai.Section{Title: fmt.Sprintf("Changes from #%d, the last deploy that succeeded before it", prev.Number), Body: body})
	return out
}

func describeBuild(b state.Build) string {
	var s strings.Builder
	fmt.Fprintf(&s, "Status: %s\n", b.Status)
	if b.Message != "" {
		fmt.Fprintf(&s, "Message: %s\n", b.Message)
	}
	fmt.Fprintf(&s, "Commit: %s", b.Commit)
	if b.Title != "" {
		fmt.Fprintf(&s, " (%s)", b.Title)
	}
	fmt.Fprintf(&s, "\nTrigger: %s\nCreated: %s\n", b.Trigger, b.CreatedAt.UTC().Format(time.RFC3339))
	if b.Deploy > 0 {
		fmt.Fprintf(&s, "Made deploy #%d\n", b.Deploy)
	}
	return s.String()
}
