package controlplane

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/Disdemon/DokForge/internal/ai"
	"github.com/Disdemon/DokForge/internal/gitsource"
	"github.com/Disdemon/DokForge/internal/state"
)

// Code fixes: when the cause of a failure is in the app's code, someone can
// have the AI write the fix. It reads the repository, changes a copy in
// memory, and the change waits as a plan like any other. Approving it opens
// a pull request; nothing is pushed before. See docs/adr/0118-code-fixes.md.

// WritingTimeout is how long the AI may take to write a fix. It is well
// under PlanStale, past which a plan counts as lost.
const WritingTimeout = 12 * time.Minute

// writers are the fixes being written, by plan.
type writers struct {
	mu sync.Mutex
	m  map[int64]*writer
}

type writer struct {
	cancel context.CancelFunc
	at     string
}

func (w *writers) start(id int64, cancel context.CancelFunc) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.m == nil {
		w.m = map[int64]*writer{}
	}
	w.m[id] = &writer{cancel: cancel, at: "Fetching the code"}
}

// now records what the AI is at, and reports whether that changed.
func (w *writers) now(id int64, at string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	x := w.m[id]
	if x == nil || x.at == at {
		return false
	}
	x.at = at
	return true
}

func (w *writers) doing(id int64) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	if x := w.m[id]; x != nil {
		return x.at
	}
	return ""
}

func (w *writers) stop(id int64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if x := w.m[id]; x != nil {
		x.cancel()
	}
}

func (w *writers) end(id int64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.m, id)
}

// CodeFixAccess says whether the AI can fix a service's code, and if not,
// what is missing.
type CodeFixAccess struct {
	Available bool `json:"available"`
	// Why says what is missing, and Link where it is put right: a path of
	// the dashboard or an address at the git host.
	Why      string `json:"why,omitempty"`
	Link     string `json:"link,omitempty"`
	LinkText string `json:"link_text,omitempty"`
}

// CodeFixAccess looks at whether the AI can fix a service's code.
func (cp *ControlPlane) CodeFixAccess(ctx context.Context, project, env, name string) (CodeFixAccess, error) {
	svc, err := cp.store.GetService(ctx, project, env, name)
	if err != nil {
		return CodeFixAccess{}, storeErr(err)
	}
	policies, err := cp.store.AIPolicies(ctx)
	if err != nil {
		return CodeFixAccess{}, err
	}
	return cp.codeFixAccess(ctx, svc, policies), nil
}

func (cp *ControlPlane) codeFixAccess(ctx context.Context, svc state.Service, policies []state.AIPolicy) CodeFixAccess {
	connect := CodeFixAccess{Why: "DokForge needs access to the repository to open a pull request there", Link: "/settings#git", LinkText: "Connect it"}
	switch {
	case svc.Git == nil:
		return CodeFixAccess{Why: svc.Name + " is not built from a repository, so DokForge does not have its code"}
	case svc.Preview:
		return CodeFixAccess{Why: "This is a preview: its code is in a pull request that is still open"}
	}
	if d := DecidePolicy(policies, svc.Project, svc.Environment, ai.ToolOpenPull, cp.now()); d.Mode == state.PolicyOff {
		return CodeFixAccess{Why: "An AI policy does not allow pull requests here"}
	}
	owner, _, ok := svc.Git.GitHubRepo()
	if !ok {
		if f, _ := cp.forge(ctx, svc.ID, *svc.Git); f == nil {
			return connect
		}
		return CodeFixAccess{Available: true}
	}
	if own, err := cp.store.GitToken(ctx, svc.ID, svc.Git.Repository); err == nil && own != "" {
		return CodeFixAccess{Available: true}
	}
	in, err := cp.store.InstallationFor(ctx, owner)
	if err != nil {
		return connect
	}
	if cp.appWrites(ctx, in.ID) {
		return CodeFixAccess{Available: true}
	}
	return CodeFixAccess{Why: "DokForge's GitHub App may only read your code. On GitHub, set its repository permission Contents to “Read and write”, then accept the change where the app is installed",
		Link: cp.appPermissionsURL(ctx), LinkText: "Open its permissions on GitHub"}
}

// appWrites reports whether the GitHub App may push where it is installed.
// An answer of no is asked again, as someone may just have allowed it.
func (cp *ControlPlane) appWrites(ctx context.Context, installation int64) bool {
	for range 2 {
		if _, err := cp.installationToken(ctx, installation); err != nil {
			cp.log.Warn("GitHub App token", "installation", installation, "err", err)
			return false
		}
		cp.gh.mu.Lock()
		writes := cp.gh.tokens[installation].writes
		cp.gh.mu.Unlock()
		if writes {
			return true
		}
		cp.forgetToken(installation)
	}
	return false
}

// appPermissionsURL is where the owner of the GitHub App changes what it may
// do.
func (cp *ControlPlane) appPermissionsURL(ctx context.Context) string {
	web := strings.TrimSuffix(cmp.Or(cp.githubWeb, "https://github.com"), "/")
	app, err := cp.store.GitHubApp(ctx)
	if err != nil {
		return web + "/settings/apps"
	}
	installations, _ := cp.store.ListInstallations(ctx)
	for _, in := range installations {
		if strings.EqualFold(in.Account, app.Owner) && in.AccountType == "Organization" {
			return web + "/organizations/" + url.PathEscape(app.Owner) + "/settings/apps/" + url.PathEscape(app.Slug) + "/permissions"
		}
	}
	return web + "/settings/apps/" + url.PathEscape(app.Slug) + "/permissions"
}

// WriteFix has the AI write a fix of the code for a diagnosis, as by, with
// the API token token if any. It returns the plan being written; the AI goes
// on in the background.
func (cp *ControlPlane) WriteFix(ctx context.Context, project, env, name string, number int, by, token string) (state.Plan, error) {
	settings, err := cp.store.AISettings(ctx)
	if errors.Is(err, state.ErrNotFound) {
		return state.Plan{}, invalidArg("no AI provider is set: add an Anthropic API key in Settings first")
	}
	if err != nil {
		return state.Plan{}, err
	}
	svc, err := cp.store.GetService(ctx, project, env, name)
	if err != nil {
		return state.Plan{}, storeErr(err)
	}
	d, err := cp.store.GetDiagnosis(ctx, project, env, name, number)
	if err != nil {
		return state.Plan{}, storeErr(err)
	}
	if d.Status != state.DiagnosisSucceeded {
		return state.Plan{}, invalidArg("diagnosis #%d has no answer to work from", number)
	}
	policies, err := cp.store.AIPolicies(ctx)
	if err != nil {
		return state.Plan{}, err
	}
	if a := cp.codeFixAccess(ctx, svc, policies); !a.Available {
		return state.Plan{}, invalidArg("%s", a.Why)
	}
	busy, err := cp.store.ListPlans(ctx, state.PlanFilter{Project: svc.Project, Environment: svc.Environment, Service: svc.Name,
		Statuses: []state.PlanStatus{state.PlanWriting}, Limit: 1})
	if err != nil {
		return state.Plan{}, err
	}
	if len(busy) > 0 {
		return state.Plan{}, fmt.Errorf("%w: the AI is already writing a fix for %s, plan #%d", ErrConflict, svc.Name, busy[0].ID)
	}
	plan, err := cp.store.CreatePlan(ctx, state.Plan{Project: svc.Project, Environment: svc.Environment, Service: svc.Name, DiagnosisNumber: d.Number,
		RequestedBy: by, RequestedToken: token, Status: state.PlanWriting, Code: true, Steps: []state.PlanStep{},
		Summary: "The AI is reading the code and writing a fix."}, cp.now())
	if err != nil {
		return plan, storeErr(err)
	}
	wctx, cancel := context.WithTimeout(context.Background(), WritingTimeout)
	cp.writers.start(plan.ID, cancel)
	cp.planChanged(plan)
	cp.statusWG.Add(1)
	go func(plan state.Plan) {
		defer cp.statusWG.Done()
		defer cancel()
		cp.pass(func() { cp.finishFix(wctx, settings, svc, d, plan) })
	}(plan)
	plan.Doing = cp.writers.doing(plan.ID)
	return plan, nil
}

func (cp *ControlPlane) planChanged(p state.Plan) {
	cp.events.Publish(Event{Kind: EventPlan, Project: p.Project, Environment: p.Environment, Service: p.Service})
}

func (cp *ControlPlane) finishFix(ctx context.Context, settings state.AISettings, svc state.Service, d state.Diagnosis, plan state.Plan) {
	step, summary, files, err := cp.writeFix(ctx, settings, svc, d, plan)
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		plan.Status, plan.Summary = state.PlanFailed, fmt.Sprintf("The AI did not finish a fix in %d minutes.", int(WritingTimeout.Minutes()))
	case err != nil:
		plan.Status, plan.Summary, plan.Message = state.PlanFailed, "The AI could not write a fix.", sentence(err)
	case step == nil:
		plan.Status, plan.Summary = state.PlanNoAction, cmp.Or(summary, "The AI found nothing to change in the code.")
	default:
		plan.Status, plan.Summary, plan.Steps = state.PlanProposed, summary, []state.PlanStep{*step}
	}
	saved, err := cp.store.FinishWriting(context.Background(), plan, files, cp.now())
	cp.writers.end(plan.ID)
	cp.planChanged(plan)
	if errors.Is(err, state.ErrConflict) {
		return // someone stopped it
	}
	if err != nil {
		cp.log.Warn("record code fix", "service", svc.Label(), "plan", plan.ID, "err", err)
		return
	}
	cp.log.Info("AI code fix written", "service", svc.Label(), "plan", saved.ID, "status", saved.Status)
	if saved.Status == state.PlanProposed {
		cp.pushPlan(context.Background(), saved)
	}
}

// sentence is an error as one, for people.
func sentence(err error) string {
	s := strings.TrimSuffix(err.Error(), ".")
	return strings.ToUpper(s[:1]) + s[1:] + "."
}

// writeFix has the model change a copy of the code. A nil step means it
// found nothing to change, for the reason in the summary.
func (cp *ControlPlane) writeFix(ctx context.Context, settings state.AISettings, svc state.Service, d state.Diagnosis, plan state.Plan) (*state.PlanStep, string, []state.PlanFile, error) {
	secrets, err := cp.environmentSecrets(ctx, svc)
	if err != nil {
		return nil, "", nil, fmt.Errorf("read the environment's secrets to keep them from the AI: %w", err)
	}
	token, err := cp.gitToken(ctx, svc.ID, *svc.Git)
	if err != nil {
		return nil, "", nil, err
	}
	commit, err := cp.resolve(ctx, *svc.Git, token)
	if err != nil {
		return nil, "", nil, err
	}
	snap, err := cp.snapshot(ctx, svc, token, commit)
	if err != nil {
		return nil, "", nil, err
	}
	files := make(map[string]ai.CodeFile, len(snap))
	for name, f := range snap {
		files[name] = ai.CodeFile(f)
	}
	redactor := ai.NewRedactor(append(secrets, settings.APIKey, token))
	work := ai.NewWorkspace(files, redactor.RedactCode, func(at string) {
		if cp.writers.now(plan.ID, at) {
			cp.planChanged(plan)
		}
	})
	moved := ""
	if ran := svc.Build.Commit; ran != "" && ran != commit {
		moved = fmt.Sprintf("The branch is at commit %.10s; the newest build was of %.10s, so the cause may be fixed there already.", commit, ran)
	}
	cp.writers.now(plan.ID, "Reading the diagnosis")
	cp.planChanged(plan)
	rep, err := cp.provider(settings).Converse(ctx, ai.Conversation{
		System:   ai.FixSystemPrompt,
		Question: redactor.Redact(ai.FixPrompt(d.Result, d.Prompt, svc.Git.Branch, svc.Git.Context, moved)),
		Tools:    work.Tools(), Rounds: ai.FixRounds, Hard: true,
	})
	proposal := work.Proposal()
	if err != nil && proposal == nil {
		if errors.Is(err, ai.ErrTooLong) {
			err = errors.New("it looked at the code for as long as it may without finding a fix")
		}
		return nil, "", nil, err
	}
	if proposal == nil {
		return nil, redactor.Redact(rep.Text), nil, nil
	}
	change := &state.CodeChange{Repository: strings.TrimSuffix(svc.Git.Repository, ".git"), Branch: svc.Git.Branch, Commit: commit,
		Title: redactor.Redact(proposal.Title), Body: redactor.Redact(proposal.Description), Read: work.Seen()}
	var out []state.PlanFile
	for _, e := range work.Edits() {
		change.Files = append(change.Files, state.ChangedFile{Path: e.Path, Created: e.Created, Added: e.Added, Removed: e.Removed, Diff: e.Diff})
		out = append(out, state.PlanFile{Path: e.Path, Content: e.Text, Created: e.Created, Executable: e.Executable})
	}
	if len(out) == 0 {
		return nil, "The AI took its changes back, so there is nothing to propose.", nil, nil
	}
	return &state.PlanStep{
		PlanAction:  state.PlanAction{Tool: ai.ToolOpenPull, Service: svc.Name},
		Description: "Open a pull request: " + change.Title,
		Decision:    state.PolicyApprove, Reason: "Code always waits for someone to read it.",
		Change: change,
	}, redactor.Redact(proposal.Summary), out, nil
}

func (cp *ControlPlane) snapshot(ctx context.Context, svc state.Service, token, commit string) (map[string]gitsource.SnapshotFile, error) {
	if owner, repo, ok := svc.Git.GitHubRepo(); ok {
		return cp.github.Snapshot(ctx, token, owner, repo, commit)
	}
	f, path := cp.forge(ctx, svc.ID, *svc.Git)
	if f == nil {
		return nil, errors.New("DokForge has no access to the repository any more")
	}
	return f.Snapshot(ctx, path, commit)
}

// pullNote ends every pull request the AI's fixes come in. It names nobody:
// the repository may be public.
const pullNote = "\n\n---\nWritten by the AI in [DokForge](https://github.com/Disdemon/DokForge) after a diagnosis, and approved by a person. DokForge has not run this code."

// openPull opens the pull request of a plan's step, and returns how it is
// undone and where it is.
func (cp *ControlPlane) openPull(ctx context.Context, p state.Plan, s *state.PlanStep) (*state.PlanAction, string, error) {
	svc, err := cp.store.GetService(ctx, p.Project, p.Environment, s.Service)
	if err != nil {
		return nil, "", err
	}
	c := s.Change
	if c == nil || svc.Git == nil || strings.TrimSuffix(svc.Git.Repository, ".git") != c.Repository {
		return nil, "", errors.New("the service is not built from this repository any more")
	}
	files, err := cp.store.PlanFiles(ctx, p.ID)
	if err != nil {
		return nil, "", err
	}
	if len(files) == 0 {
		return nil, "", errors.New("the changed files are gone; ask for the fix again")
	}
	random := make([]byte, 3)
	if _, err := rand.Read(random); err != nil {
		return nil, "", err
	}
	pull := gitsource.NewPull{Base: c.Branch, Commit: c.Commit, Head: fmt.Sprintf("dokforge/fix-%d-%s", p.ID, hex.EncodeToString(random)),
		Title: c.Title, Body: c.Body + pullNote}
	for _, f := range files {
		pull.Files = append(pull.Files, gitsource.PullFile(f))
	}
	var made gitsource.Pull
	if owner, repo, ok := svc.Git.GitHubRepo(); ok {
		token, terr := cp.gitToken(ctx, svc.ID, *svc.Git)
		if terr != nil {
			return nil, "", terr
		}
		made, err = cp.github.OpenPull(ctx, token, owner, repo, pull)
	} else {
		f, path := cp.forge(ctx, svc.ID, *svc.Git)
		if f == nil {
			return nil, "", errors.New("DokForge has no access to the repository any more")
		}
		made, err = f.OpenPull(ctx, path, pull)
	}
	if err != nil {
		// Without the host's own answer, which is JSON.
		said, _, _ := strings.Cut(err.Error(), ": {")
		return nil, "", errors.New(said)
	}
	// It becomes a link in the dashboard.
	if u, err := url.Parse(made.URL); err != nil || (u.Scheme != "https" && u.Scheme != "http") {
		made.URL = ""
	}
	return &state.PlanAction{Tool: ai.ToolClosePull, Service: s.Service, Pull: made.Number, Head: pull.Head}, made.URL, nil
}

// closePull closes a pull request a plan opened.
func (cp *ControlPlane) closePull(ctx context.Context, p state.Plan, a state.PlanAction) error {
	svc, err := cp.store.GetService(ctx, p.Project, p.Environment, a.Service)
	if err != nil {
		return err
	}
	if svc.Git == nil {
		return errors.New("the service is not built from this repository any more")
	}
	if owner, repo, ok := svc.Git.GitHubRepo(); ok {
		token, terr := cp.gitToken(ctx, svc.ID, *svc.Git)
		if terr != nil {
			return terr
		}
		err = cp.github.ClosePull(ctx, token, owner, repo, a.Pull, a.Head)
	} else {
		f, path := cp.forge(ctx, svc.ID, *svc.Git)
		if f == nil {
			return errors.New("DokForge has no access to the repository any more")
		}
		err = f.ClosePull(ctx, path, a.Pull, a.Head)
	}
	if errors.Is(err, gitsource.ErrMerged) {
		return errors.New("it is merged already; revert it at your git host")
	}
	return err
}
