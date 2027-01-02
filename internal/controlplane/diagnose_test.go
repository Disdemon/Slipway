package controlplane

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/ai"
	"github.com/Disdemon/DokForge/internal/jointoken"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/workload"
)

// fakeModel answers diagnoses and remembers what it was sent.
type fakeModel struct {
	mu       sync.Mutex
	checkErr error
	err      error
	prompts  []string
	keys     []string
}

func (m *fakeModel) provider(a state.AISettings) ai.Provider {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.keys = append(m.keys, a.APIKey)
	return m
}

func (m *fakeModel) Check(context.Context) error { return m.checkErr }

// Converse uses each tool once, and answers with what they said.
func (m *fakeModel) Converse(ctx context.Context, c ai.Conversation) (ai.Reply, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.prompts = append(m.prompts, c.Question)
	for _, t := range c.Earlier {
		m.prompts = append(m.prompts, t.Question, t.Answer)
	}
	var said []string
	for _, t := range c.Tools {
		text, err := t.Call(ctx, []byte(`{}`))
		if err != nil {
			text = err.Error()
		}
		said = append(said, text)
	}
	return ai.Reply{Text: strings.Join(said, "\n")}, m.err
}

func (m *fakeModel) Complete(_ context.Context, req ai.Request) (ai.Reply, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(req.Schema) > 0 { // the plan after a diagnosis: TestAIPlans covers it
		return ai.Reply{Text: `{"summary": "Nothing to do.", "steps": []}`}, nil
	}
	m.prompts = append(m.prompts, req.Prompt)
	if m.err != nil {
		return ai.Reply{Model: "claude-opus-5-5", InputTokens: 10}, m.err
	}
	return ai.Reply{Text: "**Summary**: the database URL is wrong.", Model: "claude-opus-5-5", InputTokens: 900, OutputTokens: 120}, nil
}

func TestDiagnose(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	cp := newControlPlane(t, func() time.Time { return now })
	model := &fakeModel{}
	cp.newProvider = model.provider
	ctx := context.Background()
	store := cp.store
	if err := store.AddJoinToken(ctx, state.JoinToken{ID: "tok", SecretHash: jointoken.HashSecret("s"), CreatedAt: now,
		ExpiresAt: now.Add(time.Hour), UsesLeft: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.EnrollNode(ctx, "tok", "s", now, state.Node{ID: "n1", EnrolledAt: now}); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.CreateProject(ctx, "shop"); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.PutService(ctx, "shop", "", workload.Spec{Name: "db"}, state.ServiceOptions{Database: &state.Database{Engine: "postgres"}}); err != nil {
		t.Fatal(err)
	}
	db, _ := store.GetService(ctx, "shop", "", "db")
	password := db.Secrets["POSTGRES_PASSWORD"]
	if len(password) < 20 {
		t.Fatalf("db password %q", password)
	}

	spec := workload.Spec{Name: "web", Image: "web:1", Env: map[string]string{"DATABASE_URL": "${{db.DATABASE_URL}}"}}
	if _, err := cp.PutService(ctx, "shop", "", spec, state.ServiceOptions{}); err != nil {
		t.Fatal(err)
	}
	web, _ := store.GetService(ctx, "shop", "", "web")
	if _, err := store.FinishDeploy(ctx, web.ID, 1, state.DeploySucceeded, "", now); err != nil {
		t.Fatal(err)
	}
	spec.Image = "web:2"
	spec.Env["LEGACY_URL"] = "postgres://app:plainpw99@old-db/app"
	if _, err := cp.PutService(ctx, "shop", "", spec, state.ServiceOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.FinishDeploy(ctx, web.ID, 2, state.DeployFailed, "health check did not pass within 60s", now); err != nil {
		t.Fatal(err)
	}

	// No provider yet.
	if _, err := cp.Diagnose(ctx, "shop", "", "web", DiagnoseRequest{}); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("without a provider: %v", err)
	}
	// The key is checked before it is saved.
	model.checkErr = errors.New("Anthropic refused the API key")
	if _, err := cp.SetAISettings(ctx, state.AISettings{APIKey: "sk-ant-bad"}); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("bad key: %v", err)
	}
	model.checkErr = nil
	view, err := cp.SetAISettings(ctx, state.AISettings{APIKey: "sk-ant-good-key-1234"})
	if err != nil || !view.Configured || !view.APIKeySet || view.Model != state.DefaultAIModel || view.Provider != "anthropic" {
		t.Fatalf("settings %+v %v", view, err)
	}
	// An empty key keeps the stored one.
	if _, err := cp.SetAISettings(ctx, state.AISettings{Model: "claude-sonnet-5-5"}); err != nil {
		t.Fatal(err)
	}
	if got := model.keys[len(model.keys)-1]; got != "sk-ant-good-key-1234" {
		t.Fatalf("checked with %q", got)
	}
	if _, err := cp.SetAISettings(ctx, state.AISettings{Model: state.DefaultAIModel}); err != nil {
		t.Fatal(err)
	}

	// The node answers with the service's output, which happens to print
	// the database password.
	svc := &agentService{cp: cp}
	nodeCtx, disconnect := context.WithCancel(context.WithValue(ctx, nodeIDKey{}, "n1"))
	defer disconnect()
	stream := &fakeRequestStream{ctx: nodeCtx, sent: make(chan *agentv1.WatchRequestsResponse, 1)}
	go func() { _ = svc.WatchRequests(&agentv1.WatchRequestsRequest{}, stream) }()
	go func() {
		for req := range stream.sent {
			_, _ = svc.Reply(nodeCtx, &agentv1.ReplyRequest{Id: req.GetId(), Reply: &agentv1.ReplyRequest_Logs{Logs: &agentv1.LogsReply{
				Logs: "serving on :8080\n", ContainerState: "running",
				FailedDeploy: 2, FailedLogs: "connecting with password " + password + "\npanic: dial tcp old-db:5432: connection refused\n",
			}}})
		}
	}()
	for i := 0; ; i++ {
		cp.requests.mu.Lock()
		attached := cp.requests.nodes["n1"] != nil
		cp.requests.mu.Unlock()
		if attached {
			break
		}
		if i > 1000 {
			t.Fatal("stream never attached")
		}
		time.Sleep(time.Millisecond)
	}

	// With no subject, the failed deploy is diagnosed.
	d, err := cp.Diagnose(ctx, "shop", "", "web", DiagnoseRequest{By: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	if d.Number != 1 || d.Subject != state.SubjectDeploy || d.SubjectNumber != 2 || d.Status != state.DiagnosisRunning {
		t.Fatalf("diagnosis %+v", d)
	}
	cp.statusWG.Wait()
	got, err := cp.GetDiagnosis(ctx, "shop", "", "web", 1)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != state.DiagnosisSucceeded || got.Result != "**Summary**: the database URL is wrong." ||
		got.Model != "claude-opus-5-5" || got.InputTokens != 900 || got.OutputTokens != 120 || got.RequestedBy != "owner" {
		t.Fatalf("diagnosis %+v", got)
	}
	prompt := model.prompts[0]
	if got.Prompt != prompt {
		t.Fatal("the stored prompt is not what was sent")
	}
	for _, want := range []string{
		"Why did deploy #2 of shop/web",
		`~ image: "web:1" -> "web:2"`,
		"+ env.LEGACY_URL added",
		"#2 failed",
		"health check did not pass within 60s",
		"panic: dial tcp old-db:5432: connection refused",
		"failed deploy #2, kept after it was removed",
		"serving on :8080",
		"connecting with password [secret]",
		"postgres://app:[redacted]@old-db/app",
	} {
		if !strings.Contains(prompt, want) {
			t.Errorf("prompt lacks %q", want)
		}
	}
	for _, leak := range []string{password, "plainpw99", "sk-ant-good-key-1234"} {
		if strings.Contains(prompt, leak) {
			t.Errorf("prompt leaks %q", leak)
		}
	}
	if list, _ := cp.ListDiagnoses(ctx, "shop", "", "web"); len(list) != 1 || list[0].Prompt != "" {
		t.Fatalf("list %+v", list)
	}

	// A build or deploy that does not exist.
	if _, err := cp.Diagnose(ctx, "shop", "", "web", DiagnoseRequest{Subject: state.SubjectDeploy, Number: 9}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deploy 9: %v", err)
	}

	// The model failing fails the diagnosis, with its reason.
	model.err = errors.New("Anthropic's rate limit was reached; try again shortly")
	d, err = cp.Diagnose(ctx, "shop", "", "web", DiagnoseRequest{Subject: state.SubjectService})
	if err != nil {
		t.Fatal(err)
	}
	cp.statusWG.Wait()
	got, _ = cp.GetDiagnosis(ctx, "shop", "", "web", d.Number)
	if got.Status != state.DiagnosisFailed || !strings.Contains(got.Message, "rate limit") || got.Subject != state.SubjectService {
		t.Fatalf("failed diagnosis %+v", got)
	}
	if !strings.Contains(model.prompts[1], "Is anything wrong with shop/web right now?") {
		t.Fatalf("service question: %s", model.prompts[1][:200])
	}
}

func TestDiagnoseLimitsRunning(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	cp := newControlPlane(t, func() time.Time { return now })
	ctx := context.Background()
	if _, err := cp.CreateProject(ctx, "shop"); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.PutService(ctx, "shop", "", workload.Spec{Name: "web", Image: "nginx"}, state.ServiceOptions{}); err != nil {
		t.Fatal(err)
	}
	for i := range state.MaxRunningDiagnoses {
		if _, err := cp.store.CreateDiagnosis(ctx, "shop", "", "web", state.SubjectService, 0, "", now); err != nil {
			t.Fatal(i, err)
		}
	}
	if _, err := cp.store.CreateDiagnosis(ctx, "shop", "", "web", state.SubjectService, 0, "", now); !errors.Is(err, state.ErrConflict) {
		t.Fatalf("over the limit: %v", err)
	}
	// dokd restarted: the sweep fails them once they are past the timeout.
	now = now.Add(DiagnosisTimeout + 2*time.Minute)
	if err := cp.SweepBackups(ctx); err != nil {
		t.Fatal(err)
	}
	list, _ := cp.ListDiagnoses(ctx, "shop", "", "web")
	for _, d := range list {
		if d.Status != state.DiagnosisFailed || !strings.Contains(d.Message, "stopped") {
			t.Fatalf("after the sweep: %+v", d)
		}
	}
	if _, err := cp.store.CreateDiagnosis(ctx, "shop", "", "web", state.SubjectService, 0, "", now); err != nil {
		t.Fatal(err)
	}
}
