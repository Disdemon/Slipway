package state

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Disdemon/DokForge/internal/workload"
)

func changeIDs(h HeldChanges) []string {
	out := []string{}
	for _, svc := range h.Services {
		for _, c := range svc.Changes {
			out = append(out, svc.Name+" "+c.Action+" "+c.ID)
		}
	}
	return out
}

func TestHeldChanges(t *testing.T) {
	s := openStore(t)
	enroll(t, s, "n1", t0)
	hold := WithHold(WithActor(ctx, Actor{Name: "ann"}), HoldAuto)
	if _, err := s.CreateProject(ctx, "shop", t0); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"web", "api", "idle"} {
		if _, _, err := s.PutService(ctx, "shop", "", workload.Spec{Name: name, Image: "acme/" + name + ":1", Env: map[string]string{"A": "1", "B": "2"}}, ServiceOptions{}, t0); err != nil {
			t.Fatal(err)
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
	list := func(check bool) HeldChanges {
		t.Helper()
		h, err := s.HeldChanges(ctx, "shop", "", check, t0)
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	want := func(h HeldChanges, ids ...string) {
		t.Helper()
		if got := changeIDs(h); !slices.Equal(got, ids) {
			t.Fatalf("waiting: %q, want %q", got, ids)
		}
	}
	want(list(true))

	// Held changes add up, and nothing is deployed.
	svc, ch, err := s.SetEnv(hold, "shop", "", "web", EnvChange{Env: map[string]string{"A": "one", "C": "3"}, Secrets: map[string]*string{"KEY": strPtr("s3cret")}}, t0)
	if err != nil || len(ch.Nodes) != 0 || svc.Deploy.Number != 1 || svc.Spec.Env["A"] != "1" || svc.Held == nil {
		t.Fatalf("%+v, %+v, %v", svc, ch, err)
	}
	if svc.Held.Spec.Env["A"] != "one" || !slices.Equal(svc.Held.SecretKeys, []string{"KEY"}) {
		t.Errorf("as it will be: %+v", svc.Held)
	}
	if raw, _ := json.Marshal(svc); strings.Contains(string(raw), "s3cret") {
		t.Errorf("the secret is shown: %s", raw)
	}
	var stored string
	if err := s.pool.QueryRow(ctx, "SELECT held::text FROM services WHERE held IS NOT NULL").Scan(&stored); err != nil || strings.Contains(stored, "s3cret") || strings.Contains(stored, "one") {
		t.Errorf("stored as %s, %v", stored, err)
	}
	mem := int64(256 << 20)
	if _, _, err := s.ChangeSettings(hold, "shop", "", "web", SettingsChange{MemoryBytes: &mem}, t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.SetFile(hold, "shop", "", "web", FileChange{Path: "/etc/app.conf", Content: "x"}, t0); err != nil {
		t.Fatal(err)
	}
	want(list(false), "web add setting:memory_bytes", "web change variable:A", "web remove variable:B", "web add variable:C", "web add variable:KEY", "web add file:/etc/app.conf")
	h := list(true)
	if c := h.Services[0].Changes[1]; c.From != "1" || c.To != "one" || c.By != "ann" || !c.At.Equal(t0) {
		t.Errorf("A: %+v", c)
	}
	if c := h.Services[0].Changes[4]; !c.Secret || c.From != "" || c.To != "" {
		t.Errorf("KEY: %+v", c)
	}
	if len(h.Effects) != 1 || h.Effects[0] != (HeldEffect{Name: "web", Deploys: true}) {
		t.Errorf("effects %+v", h.Effects)
	}
	if web := get("web"); web.Deploy.Number != 1 || len(web.Secrets) != 0 {
		t.Errorf("looking at it deployed it: %+v", web)
	}

	// A change put back is no longer one, and one can be dropped.
	if _, _, err := s.SetEnv(hold, "shop", "", "web", EnvChange{Env: map[string]string{"A": "1", "C": "3", "FILE_ETC_APP_CONF": "x"}}, t0); err != nil {
		t.Fatal(err)
	}
	want(list(false), "web add setting:memory_bytes", "web remove variable:B", "web add variable:C", "web add variable:KEY", "web add file:/etc/app.conf")
	for _, id := range []string{"file:/etc/app.conf", "variable:KEY", "setting:memory_bytes"} {
		if h, err = s.DiscardHeld(ctx, "shop", "", Discard{Service: "web", Change: id}); err != nil {
			t.Fatal(err)
		}
	}
	want(h, "web remove variable:B", "web add variable:C")

	// A change made meanwhile stays, whatever waits.
	if _, _, err := s.SetEnv(ctx, "shop", "", "web", EnvChange{Env: map[string]string{"A": "1", "B": "2", "D": "4"}}, t0); err != nil {
		t.Fatal(err)
	}
	reviewed := h.Revision
	if _, _, err := s.DeployHeld(ctx, "shop", "", reviewed, "", t0); !errors.Is(err, ErrConflict) {
		t.Errorf("an old review: %v", err)
	}
	if _, _, err := s.SetImage(hold, "shop", "", "api", "acme/api:2", t0); err != nil {
		t.Fatal(err)
	}
	h, ch, err = s.DeployHeld(ctx, "shop", "", list(true).Revision, "new things", t0)
	if err != nil || h.Count != 3 || len(ch.Nodes) != 1 || len(h.Effects) != 2 {
		t.Fatalf("%+v, %+v, %v", h, ch, err)
	}
	web, api := get("web"), get("api")
	if env := web.Spec.Env; len(env) != 3 || env["A"] != "1" || env["C"] != "3" || env["D"] != "4" || web.Deploy.Number != 3 || web.Deploy.Message != "new things" || web.Held != nil {
		t.Errorf("web: %v %+v", env, web.Deploy)
	}
	if api.Spec.Image != "acme/api:2" || api.Deploy.Number != 2 || get("idle").Deploy.Number != 1 {
		t.Errorf("api: %+v", api)
	}
	want(list(true))
	if _, _, err := s.DeployHeld(ctx, "shop", "", "", "", t0); !errors.Is(err, ErrInvalid) {
		t.Errorf("nothing to deploy: %v", err)
	}

	// What is wrong is refused when it is made, and not kept.
	if _, _, err := s.SetEnv(hold, "shop", "", "web", EnvChange{Env: map[string]string{"X": "${{nope.A}}"}}, t0); !errors.Is(err, ErrInvalid) {
		t.Errorf("a reference to nothing: %v", err)
	}
	want(list(true))

	// An environment may deploy at once instead.
	if err := s.SetReviewChanges(ctx, "shop", "", false); err != nil {
		t.Fatal(err)
	}
	if svc, _, err := s.SetImage(hold, "shop", "", "api", "acme/api:3", t0); err != nil || svc.Deploy.Number != 3 || svc.Held != nil || svc.ReviewChanges {
		t.Errorf("%+v, %v", svc, err)
	}
}

func TestHeldReferences(t *testing.T) {
	s := openStore(t)
	enroll(t, s, "n1", t0)
	hold := WithHold(ctx, HoldAuto)
	if _, err := s.CreateProject(ctx, "shop", t0); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"api", "web"} {
		if _, _, err := s.PutService(ctx, "shop", "", workload.Spec{Name: name, Image: "acme/" + name + ":1"}, ServiceOptions{}, t0); err != nil {
			t.Fatal(err)
		}
	}
	set := func(name string, env map[string]string) {
		t.Helper()
		if _, _, err := s.SetEnv(hold, "shop", "", name, EnvChange{Env: env}, t0); err != nil {
			t.Fatal(err)
		}
	}
	// Each may refer to what only waits: a shared variable, another's.
	if v, _, err := s.SetShared(hold, "shop", "", EnvChange{Env: map[string]string{"REGION": "eu"}, Secrets: map[string]*string{"KEY": strPtr("k1")}}, t0); err != nil || len(v.Env) != 0 ||
		v.Held == nil || v.Held.Spec.Env["REGION"] != "eu" || !slices.Equal(v.Held.SecretKeys, []string{"KEY"}) {
		t.Fatalf("%+v, %v", v, err)
	}
	set("web", map[string]string{"TOKEN": "t"})
	set("api", map[string]string{"R": "${{shared.REGION}}", "K": "${{shared.KEY}}", "T": "${{web.TOKEN}}"})
	set("web", map[string]string{"TOKEN": "t2"})
	if v, err := s.GetShared(ctx, "shop", ""); err != nil || !slices.Equal(v.UsedBy["KEY"], []string{"api"}) {
		t.Errorf("used by: %+v, %v", v, err)
	}
	if _, _, err := s.SetShared(hold, "shop", "", EnvChange{Secrets: map[string]*string{"KEY": nil}}, t0); err == nil {
		h, err := s.HeldChanges(ctx, "shop", "", true, t0)
		if err != nil || h.Services[len(h.Services)-2].Problem == "" {
			t.Errorf("a shared variable taken from under another change: %+v, %v", h, err)
		}
		if _, _, err := s.DeployHeld(ctx, "shop", "", "", "", t0); err == nil || !strings.Contains(err.Error(), "nothing was deployed") {
			t.Errorf("deployed a part: %v", err)
		}
		if svc, _ := s.GetService(ctx, "shop", "", "web"); svc.Deploy.Number != 1 {
			t.Errorf("web was deployed: %+v", svc.Deploy)
		}
		if _, _, err := s.SetShared(hold, "shop", "", EnvChange{Secrets: map[string]*string{"KEY": strPtr("k1")}}, t0); err != nil {
			t.Fatal(err)
		}
	}
	h, _, err := s.DeployHeld(ctx, "shop", "", "", "", t0)
	if err != nil {
		t.Fatal(err)
	}
	api, err := s.GetService(ctx, "shop", "", "api")
	if err != nil {
		t.Fatal(err)
	}
	// However many changes reach it, it is deployed once.
	if env := api.Workload().Env; env["R"] != "eu" || env["K"] != "k1" || env["T"] != "t2" || api.Deploy.Number != 2 || api.Deploy.Status != DeployPending {
		t.Errorf("api gets %v as %+v; effects %+v", env, api.Deploy, h.Effects)
	}
	if ds, err := s.ListDeploys(ctx, "shop", "", "api", 10); err != nil || len(ds) != 2 || len(ds[0].Changes) == 0 {
		t.Errorf("deploys %+v, %v", ds, err)
	}

	// The shared variables' change deploys who uses them, once.
	set("api", map[string]string{"R": "${{shared.REGION}}", "NEW": "1"})
	if _, _, err := s.SetShared(hold, "shop", "", EnvChange{Env: map[string]string{"REGION": "us"}, Secrets: map[string]*string{"KEY": nil}}, t0); err != nil {
		t.Fatalf("removing what api no longer uses: %v", err)
	}
	if h, _, err = s.DeployHeld(ctx, "shop", "", "", "", t0); err != nil {
		t.Fatal(err)
	}
	if api, _ = s.GetService(ctx, "shop", "", "api"); api.Workload().Env["R"] != "us" || api.Deploy.Number != 3 || len(h.Effects) != 1 {
		t.Errorf("api %v %+v; %+v", api.Workload().Env, api.Deploy, h.Effects)
	}
	if _, _, err := s.SetImage(hold, "shop", "", "api", "acme/api:2", t0); err != nil {
		t.Fatal(err)
	}
	if h, err := s.DiscardHeld(ctx, "shop", "", Discard{}); err != nil || h.Count != 0 {
		t.Errorf("%+v, %v", h, err)
	}
}

func TestDescribeFiles(t *testing.T) {
	files := []workload.File{{Path: "/a.yml", Variable: "FILE_A"}, {Path: "/b.key", Variable: "FILE_B"}}
	was := Service{Spec: workload.Spec{Env: map[string]string{"X": "1", "FILE_A": "a"}, Files: files[:1]}}
	now := Service{Spec: workload.Spec{Env: map[string]string{"X": "2", "FILE_A": "aa"}, Files: files}, Secrets: map[string]string{"FILE_B": "k"}}
	if got, want := describeChange(was, true, now), []string{"set variable X", "added file /b.key", "changed file /a.yml"}; !slices.Equal(got, want) {
		t.Errorf("got %q", got)
	}
}

// A change can be made to wait where the environment has none reviewed.
func TestHoldAlways(t *testing.T) {
	s := openStore(t)
	enroll(t, s, "n1", t0)
	if _, err := s.CreateProject(ctx, "shop", t0); err != nil {
		t.Fatal(err)
	}
	if err := s.SetReviewChanges(ctx, "shop", "", false); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.PutService(ctx, "shop", "", workload.Spec{Name: "web", Image: "web:1", Env: map[string]string{"A": "1"}}, ServiceOptions{}, t0); err != nil {
		t.Fatal(err)
	}
	always := WithHold(ctx, HoldAlways)
	svc, ch, err := s.SetEnv(always, "shop", "", "web", EnvChange{Env: map[string]string{"A": "2"}}, t0)
	if err != nil || len(ch.Nodes) != 0 || svc.Spec.Env["A"] != "1" || svc.Held == nil {
		t.Fatalf("%+v, %+v, %v", svc, ch, err)
	}
	// One saved in the dashboard is deployed at once, and the other waits on.
	svc, _, err = s.SetImage(WithHold(ctx, HoldAuto), "shop", "", "web", "web:2", t0)
	if err != nil || svc.Spec.Image != "web:2" || svc.Spec.Env["A"] != "1" || svc.Held == nil {
		t.Fatalf("%+v, %v", svc, err)
	}
	h, err := s.HeldChanges(ctx, "shop", "", false, t0)
	if err != nil || !slices.Equal(changeIDs(h), []string{"web change variable:A"}) {
		t.Fatalf("waiting: %q, %v", changeIDs(h), err)
	}
}
