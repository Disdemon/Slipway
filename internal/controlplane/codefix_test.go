package controlplane

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Disdemon/DokForge/internal/ai"
	"github.com/Disdemon/DokForge/internal/jointoken"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/state/statetest"
	"github.com/Disdemon/DokForge/internal/workload"
)

// fixModel diagnoses, and fixes the code with the calls it is given.
type fixModel struct {
	planModel
	calls [][2]string // tool, input
	text  string
	asked ai.Conversation
	heard []string
	hold  chan struct{}
}

func (m *fixModel) provider(state.AISettings) ai.Provider { return m }
func (m *fixModel) Converse(ctx context.Context, c ai.Conversation) (ai.Reply, error) {
	m.asked, m.heard = c, nil
	for _, call := range m.calls {
		for _, t := range c.Tools {
			if t.Name == call[0] {
				out, err := t.Call(ctx, json.RawMessage(call[1]))
				if err != nil {
					out = "error: " + err.Error()
				}
				m.heard = append(m.heard, out)
			}
		}
	}
	if m.hold != nil {
		m.hold <- struct{}{}
		<-ctx.Done()
		return ai.Reply{}, ctx.Err()
	}
	return ai.Reply{Text: m.text}, nil
}

func TestCodeFix(t *testing.T) {
	ctx := context.Background()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	const repo = "/repos/acme/shop"
	sent := map[string]string{}
	down, merged := false, false
	gh := &fakeGitHub{t: t, key: key}
	gh.more = func(w http.ResponseWriter, r *http.Request) bool {
		at := r.Method + " " + r.URL.Path
		body, _ := io.ReadAll(r.Body)
		sent[at] = string(body)
		answer := map[string]string{
			"GET " + repo + "/git/commits/1111111111111111111111111111111111111111": `{"tree":{"sha":"t1"}}`,
			"POST " + repo + "/git/trees":                                           `{"sha":"t2"}`,
			"POST " + repo + "/git/commits":                                         `{"sha":"c2"}`,
			"POST " + repo + "/git/refs":                                            `{}`,
			"POST " + repo + "/pulls":                                               `{"number":12,"html_url":"https://github.com/acme/shop/pull/12"}`,
			"PATCH " + repo + "/pulls/12":                                           `{}`,
			"GET " + repo + "/pulls/12":                                             map[bool]string{false: `{}`, true: `{"merged":true}`}[merged],
		}
		switch {
		case at == "GET "+repo+"/tarball/1111111111111111111111111111111111111111":
			gz := gzip.NewWriter(w)
			tw := tar.NewWriter(gz)
			text := "const size = 5000\nconst key = 'k-9f8e7d6c5b4a'\n"
			_ = tw.WriteHeader(&tar.Header{Name: "x/worker.js", Typeflag: tar.TypeReg, Size: int64(len(text)), Mode: 0o644})
			_, _ = io.WriteString(tw, text)
			_ = tw.Close()
			_ = gz.Close()
		case down && at == "POST "+repo+"/git/trees":
			http.Error(w, `{"message":"Server Error"}`, http.StatusBadGateway)
		case answer[at] != "":
			_, _ = io.WriteString(w, answer[at])
		default:
			return false
		}
		return true
	}
	cp, err := New(Config{DataDir: t.TempDir(), Hosts: []string{"127.0.0.1"}, AgentEndpoint: "panel.example.com:7443",
		PublicURL: "https://dok.example.com", GitHubAPI: gh.serve().URL,
		ResolveBranch: func(context.Context, string, string, string) (string, error) {
			return "1111111111111111111111111111111111111111", nil
		},
		Logger: slog.New(slog.DiscardHandler)}, statetest.Open(t))
	if err != nil {
		t.Fatal(err)
	}
	model := &fixModel{}
	model.plan = `{"summary": "The code sends too many mails at once.", "code_fix": true, "steps": []}`
	cp.newProvider = model.provider
	if err := cp.store.AddJoinToken(ctx, state.JoinToken{ID: "tok", SecretHash: jointoken.HashSecret("s"), CreatedAt: time.Now(),
		ExpiresAt: time.Now().Add(time.Hour), UsesLeft: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.store.EnrollNode(ctx, "tok", "s", time.Now(), state.Node{ID: "n1", EnrolledAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.SetBuilder(ctx, "n1", &state.BuilderSettings{}); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.CreateProject(ctx, "shop"); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.SetAISettings(ctx, state.AISettings{APIKey: "sk-ant-key-123456"}); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.PutService(ctx, "shop", "", workload.Spec{Name: "cache", Image: "redis:8"}, state.ServiceOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.PutService(ctx, "shop", "", workload.Spec{Name: "worker"}, state.ServiceOptions{
		Git: &state.GitSource{Repository: "https://github.com/acme/shop.git", Branch: "main"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.SetEnv(ctx, "shop", "", "worker", state.EnvChange{Secrets: map[string]*string{"API_KEY": new("k-9f8e7d6c5b4a")}}); err != nil {
		t.Fatal(err)
	}

	// What is missing, one thing after the other.
	access := func(name string) CodeFixAccess {
		t.Helper()
		a, err := cp.CodeFixAccess(ctx, "shop", "", name)
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	if a := access("cache"); a.Available || !strings.Contains(a.Why, "not built from a repository") {
		t.Fatalf("an image: %+v", a)
	}
	if a := access("worker"); a.Available || a.Link != "/settings#git" {
		t.Fatalf("no app: %+v", a)
	}
	form, err := cp.GitHubManifest(ctx, "https://dash.example.com", "acme", true)
	if err != nil || !strings.Contains(form.Manifest, `"contents":"write"`) {
		t.Fatalf("manifest %s %v", form.Manifest, err)
	}
	u, _ := url.Parse(form.URL)
	if _, err := cp.GitHubConnect(ctx, "good", u.Query().Get("state")); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.GitHubInstalled(ctx, 5); err != nil {
		t.Fatal(err)
	}
	if a := access("worker"); a.Available || a.Link != "https://github.com/organizations/acme/settings/apps/dokforge-test/permissions" {
		t.Fatalf("read only: %+v", a)
	}
	gh.mu.Lock()
	gh.writes = true
	gh.mu.Unlock()
	if a := access("worker"); !a.Available {
		t.Fatalf("allowed: %+v", a)
	}

	// The diagnosis says that the code is to blame.
	d, err := cp.Diagnose(ctx, "shop", "", "worker", DiagnoseRequest{By: "dev@example.test"})
	if err != nil {
		t.Fatal(err)
	}
	cp.statusWG.Wait()
	filter := state.PlanFilter{Project: "shop", Service: "worker"}
	newest := func() state.Plan {
		t.Helper()
		plans, err := cp.ListPlans(ctx, filter)
		if err != nil || len(plans) == 0 {
			t.Fatalf("plans %v %v", plans, err)
		}
		return plans[0]
	}
	if p := newest(); p.Status != state.PlanNoAction || !p.CodeFix || p.Code {
		t.Fatalf("after the diagnosis: %+v", p)
	}
	write := func() (state.Plan, error) {
		return cp.WriteFix(ctx, "shop", "", "worker", d.Number, "dev@example.test", "tok1")
	}

	// Nothing to change is an answer.
	model.text = "The cause is not in this repository."
	if _, err := write(); err != nil {
		t.Fatal(err)
	}
	cp.statusWG.Wait()
	if p := newest(); p.Status != state.PlanNoAction || !p.Code || p.Summary != model.text || p.FinishedAt == nil {
		t.Fatalf("no change: %+v", p)
	}

	// Someone stops it.
	model.hold = make(chan struct{})
	p, err := write()
	if err != nil || p.Status != state.PlanWriting || p.Doing == "" {
		t.Fatalf("writing: %+v %v", p, err)
	}
	<-model.hold
	if _, err := write(); !errors.Is(err, ErrConflict) {
		t.Fatalf("two at once: %v", err)
	}
	if _, err := cp.ApprovePlan(ctx, "shop", p.ID, "dev@example.test", ""); !errors.Is(err, ErrConflict) {
		t.Fatalf("approve while it is written: %v", err)
	}
	if _, err := cp.DenyPlan(ctx, "shop", p.ID, "dev@example.test"); err != nil {
		t.Fatal(err)
	}
	cp.statusWG.Wait()
	if p := newest(); p.Status != state.PlanDenied || p.Doing != "" {
		t.Fatalf("stopped: %+v", p)
	}
	model.hold = nil

	// It writes the fix, which waits even when a policy lets the AI act.
	if _, err := cp.AddAIPolicy(ctx, state.AIPolicy{Mode: state.PolicyAuto}); err != nil {
		t.Fatal(err)
	}
	model.calls = [][2]string{
		{"read_file", `{"path":"worker.js","from_line":1,"lines":0}`},
		{"edit_file", `{"path":"worker.js","old":"size = 5000","new":"size = 50"}`},
		{"propose", `{"title":"Send mails in batches of 50","summary":"Smaller batches fit in memory.","description":"It ran out of memory."}`},
	}
	if _, err := write(); err != nil {
		t.Fatal(err)
	}
	cp.statusWG.Wait()
	p = newest()
	if p.Status != state.PlanProposed || p.Auto || len(p.Steps) != 1 || p.Steps[0].Decision != state.PolicyApprove || p.Summary != "Smaller batches fit in memory." {
		t.Fatalf("proposed: %+v, heard %q", p, model.heard)
	}
	c := p.Steps[0].Change
	if c == nil || c.Repository != "https://github.com/acme/shop" || c.Branch != "main" || len(c.Files) != 1 || c.Files[0].Added != 1 ||
		!strings.Contains(c.Files[0].Diff, "+const size = 50\n") {
		t.Fatalf("change %+v", c)
	}
	if strings.Contains(model.heard[0], "k-9f8e") || !strings.Contains(model.asked.Question, "deploy #2 set a wrong") || !model.asked.Hard {
		t.Fatalf("the model heard %q, was asked %q", model.heard, model.asked.Question)
	}
	if sent["POST "+repo+"/git/trees"] != "" {
		t.Fatal("something was pushed before anyone approved it")
	}
	if _, err := cp.ApprovePlan(ctx, "shop", p.ID, "dev@example.test", "tok1"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("the token that asked approved it: %v", err)
	}

	// GitHub is down: the fix waits on.
	down = true
	approve := func() state.Plan {
		t.Helper()
		if _, err := cp.ApprovePlan(ctx, "shop", p.ID, "lead@example.test", ""); err != nil {
			t.Fatal(err)
		}
		cp.statusWG.Wait()
		return newest()
	}
	if q := approve(); q.Status != state.PlanProposed || !strings.Contains(q.Message, "502") || q.Steps[0].Status != "" {
		t.Fatalf("GitHub down: %+v", q)
	}
	down = false
	q := approve()
	if q.Status != state.PlanSucceeded || q.Steps[0].URL != "https://github.com/acme/shop/pull/12" || q.Steps[0].Undo == nil || q.Steps[0].Undo.Pull != 12 ||
		!strings.Contains(q.Verification, "until you merge it") || q.Message != "" {
		t.Fatalf("opened: %+v", q)
	}
	if b := sent["POST "+repo+"/git/trees"]; !strings.Contains(b, "size = 50") || !strings.Contains(b, "k-9f8e7d6c5b4a") {
		t.Fatalf("tree %s", b)
	}
	if b := sent["POST "+repo+"/pulls"]; strings.Contains(b, "example.test") || !strings.Contains(b, "has not run this code") || !strings.Contains(b, `"base":"main"`) {
		t.Fatalf("pull request %s", b)
	}

	// Merged, it cannot be undone; open, it can.
	merged = true
	undo := func() state.Plan {
		t.Helper()
		if _, err := cp.UndoPlan(ctx, "shop", p.ID, "lead@example.test"); err != nil {
			t.Fatal(err)
		}
		cp.statusWG.Wait()
		return newest()
	}
	if q := undo(); q.Status != state.PlanFailed || !strings.Contains(q.Message, "merged already") {
		t.Fatalf("undo a merged one: %+v", q)
	}
	merged = false
	if q := undo(); q.Status != state.PlanUndone || !strings.Contains(q.Verification, "is closed") {
		t.Fatalf("undone: %+v", q)
	}

	// Files of settled plans go; a plan left half-written fails.
	if err := cp.store.ExpirePlans(ctx, time.Time{}, time.Time{}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if files, err := cp.store.PlanFiles(ctx, p.ID); err != nil || len(files) != 0 {
		t.Fatalf("files %v %v", files, err)
	}
	if _, err := cp.store.CreatePlan(ctx, state.Plan{Project: "shop", Service: "worker", DiagnosisNumber: 1, Status: state.PlanWriting, Code: true}, time.Now().Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := cp.store.ExpirePlans(ctx, time.Now().Add(-PlanExpiry), time.Now().Add(-PlanStale), time.Now()); err != nil {
		t.Fatal(err)
	}
	if p := newest(); p.Status != state.PlanFailed || !strings.Contains(p.Message, "restarted") {
		t.Fatalf("left behind: %+v", p)
	}

	// A policy can turn it off.
	if _, err := cp.AddAIPolicy(ctx, state.AIPolicy{Tools: []string{ai.ToolOpenPull}, Mode: state.PolicyOff}); err != nil {
		t.Fatal(err)
	}
	if _, err := write(); !errors.Is(err, ErrInvalidArgument) || !strings.Contains(err.Error(), "policy") {
		t.Fatalf("against a policy: %v", err)
	}
}
