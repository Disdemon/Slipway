package state

import (
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/Disdemon/DokForge/internal/workload"
)

func TestCopyChanges(t *testing.T) {
	s := openStore(t)
	enroll(t, s, "n1", t0)
	hold := WithHold(WithActor(ctx, Actor{Name: "ann"}), HoldAuto)
	if _, err := s.CreateProject(ctx, "shop", t0); err != nil {
		t.Fatal(err)
	}
	put := func(env string, spec workload.Spec, opts ServiceOptions) {
		t.Helper()
		if _, _, err := s.PutService(ctx, "shop", env, spec, opts, t0); err != nil {
			t.Fatal(err)
		}
	}
	put("", workload.Spec{Name: "web", Image: "acme/web:1", Env: map[string]string{"LEVEL": "info", "OLD": "1", "KEPT": "x"}, Ports: []workload.Port{{HostPort: 8080, ContainerPort: 80}}}, ServiceOptions{})
	put("", workload.Spec{Name: "db"}, ServiceOptions{Database: &Database{Engine: "postgres", Version: "16"}})
	put("", workload.Spec{Name: "legacy", Image: "acme/legacy:1"}, ServiceOptions{})
	if _, err := s.CreateEnvironment(ctx, "shop", "staging", "", t0); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.SetShared(ctx, "shop", "staging", EnvChange{Env: map[string]string{"REGION": "eu"}}, t0); err != nil {
		t.Fatal(err)
	}
	put("staging", workload.Spec{Name: "web", Image: "acme/web:2", MemoryBytes: 256 << 20, Env: map[string]string{"LEVEL": "debug", "KEPT": "x", "NEW": "http://db.staging.shop.internal"}}, ServiceOptions{})
	put("staging", workload.Spec{Name: "db"}, ServiceOptions{Database: &Database{Engine: "postgres", Version: "17"}})
	put("staging", workload.Spec{Name: "worker", Image: "acme/worker:1", Env: map[string]string{"DB": "${{db.DATABASE_URL}}", "R": "${{shared.REGION}}"}}, ServiceOptions{InitialSecrets: map[string]string{"TOKEN": "staging-token", "OTHER": "o"}})
	if _, _, err := s.SetFile(ctx, "shop", "staging", "web", FileChange{Path: "/etc/app.conf", Content: "debug"}, t0); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.SetEnv(ctx, "shop", "staging", "web", EnvChange{Secrets: map[string]*string{"KEY": strPtr("staging-key")}}, t0); err != nil {
		t.Fatal(err)
	}
	compare := func() Comparison {
		t.Helper()
		c, err := s.CompareEnvironments(ctx, "shop", "staging", "")
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	ids := func(c Comparison) []string {
		out := []string{}
		for _, d := range c.Services {
			out = append(out, d.Status+" "+d.Name)
			for _, ch := range d.Changes {
				out = append(out, d.Name+" "+ch.Action+" "+ch.ID)
			}
			for _, k := range d.Secrets {
				out = append(out, d.Name+" misses "+k)
			}
		}
		return out
	}
	c := compare()
	want := []string{
		"changed shared", "shared add variable:REGION",
		"changed db",
		"changed web", "web change setting:image", "web add setting:memory_bytes", "web change variable:LEVEL", "web add variable:NEW", "web remove variable:OLD", "web add file:/etc/app.conf", "web misses KEY",
		"new worker", "worker misses OTHER", "worker misses TOKEN",
		"extra legacy",
	}
	if got := ids(c); !slices.Equal(got, want) {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
	web := c.Services[2]
	if ch := web.Changes[3]; ch.To != "http://db.shop.internal" {
		t.Errorf("a name of staging is copied: %+v", ch)
	}
	if ch := web.Changes[2]; ch.From != "info" || ch.To != "debug" {
		t.Errorf("LEVEL: %+v", ch)
	}
	if n := c.Services[1].Notes; len(n) != 1 || !strings.Contains(n[0], "postgres:17") {
		t.Errorf("db: %q", n)
	}
	if d := c.Services[3]; !slices.Equal(d.Along, []string{"REGION"}) || d.Needs != nil {
		t.Errorf("worker takes along %q, needs %q", d.Along, d.Needs)
	}
	if raw, _ := json.Marshal(c); strings.Contains(string(raw), "staging-") {
		t.Errorf("a secret is shown: %s", raw)
	}

	// Copied for review: only what was picked waits, and the rest still differs.
	req := CopyRequest{From: "staging", Revision: c.Revision, New: []string{"worker"},
		Changes: []CopyPick{{Service: "web", Change: "setting:image"}, {Service: "web", Change: "variable:NEW"}, {Service: "web", Change: "file:/etc/app.conf"}, {Shared: true, Change: "variable:REGION"}},
		Secrets: []CopySecret{{Service: "web", Name: "KEY", Value: "live-key"}, {Service: "worker", Name: "TOKEN", Value: "live-token"}}}
	res, err := s.CopyChanges(hold, "shop", "", req, t0)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Waiting || res.Count != 4 || len(res.New) != 1 {
		t.Errorf("%+v", res)
	}
	if !slices.Contains(res.Notes, "worker still needs a value for OTHER") {
		t.Errorf("notes: %q", res.Notes)
	}
	get := func(name string) Service {
		t.Helper()
		svc, err := s.GetService(ctx, "shop", "", name)
		if err != nil {
			t.Fatal(err)
		}
		return svc
	}
	if w := get("worker"); w.Secrets["TOKEN"] != "live-token" || w.Secrets["OTHER"] != "" || !strings.HasPrefix(w.Resolved["DB"], "postgresql://") || !strings.Contains(w.Resolved["DB"], "db.shop.internal") {
		t.Errorf("worker: %v, %v", w.Secrets, w.Resolved)
	}
	if w := get("worker"); w.Resolved["R"] != "eu" || w.Deploy.Number != 1 {
		t.Errorf("worker started without its region: %v", w.Resolved)
	}
	w := get("web")
	if w.Deploy.Number != 1 || w.Spec.Image != "acme/web:1" || w.Held == nil || w.Held.Spec.Image != "acme/web:2" || w.Held.Spec.MemoryBytes != 0 || w.Held.Spec.Env["LEVEL"] != "info" ||
		w.Held.Spec.Env["OLD"] != "1" || len(w.Held.Spec.Ports) != 1 || !slices.Equal(w.Held.SecretKeys, []string{"KEY"}) {
		t.Errorf("web: %+v, waiting %+v", w, w.Held)
	}
	if got, want := ids(compare()), []string{"changed db", "changed web", "web add setting:memory_bytes", "web change variable:LEVEL", "web remove variable:OLD", "changed worker", "worker misses OTHER", "extra legacy"}; !slices.Equal(got, want) {
		t.Errorf("after: %q", got)
	}
	if _, err := s.CopyChanges(hold, "shop", "", req, t0); !errors.Is(err, ErrConflict) {
		t.Errorf("a stale comparison: %v", err)
	}
	if _, _, err := s.DeployHeld(ctx, "shop", "", "", "", t0); err != nil {
		t.Fatal(err)
	}
	if w = get("web"); w.Secrets["KEY"] != "live-key" || w.Spec.Env["NEW"] != "http://db.shop.internal" || w.Deploy.Number != 2 {
		t.Errorf("deployed: %+v", w)
	}

	// At once: what waited already goes on waiting.
	env := maps.Clone(w.Spec.Env)
	env["KEPT"] = "y"
	if _, _, err := s.SetEnv(hold, "shop", "", "web", EnvChange{Env: env}, t0); err != nil {
		t.Fatal(err)
	}
	res, err = s.CopyChanges(ctx, "shop", "", CopyRequest{From: "staging", Changes: []CopyPick{{Service: "web", Change: "variable:LEVEL"}, {Service: "web", Change: "variable:OLD"}}}, t0)
	if err != nil || res.Waiting || len(res.Effects) != 1 {
		t.Fatalf("%+v, %v", res, err)
	}
	w = get("web")
	if w.Deploy.Number != 3 || w.Deploy.Message != "copied from staging" || w.Spec.Env["LEVEL"] != "debug" || w.Spec.Env["KEPT"] != "x" || w.Held == nil || len(w.Held.Changes) != 1 {
		t.Errorf("at once: %+v, waiting %+v", w, w.Held)
	}
	if _, ok := w.Spec.Env["OLD"]; ok {
		t.Error("OLD is still there")
	}

	for name, req := range map[string]CopyRequest{
		"nothing":            {From: "staging"},
		"the same":           {From: "production", New: []string{"web"}},
		"no such difference": {From: "staging", Changes: []CopyPick{{Service: "web", Change: "variable:KEPT2"}}},
		"no such secret":     {From: "staging", Secrets: []CopySecret{{Service: "web", Name: "NOPE", Value: "x"}}},
		"no such service":    {From: "staging", New: []string{"nope"}},
	} {
		if _, err := s.CopyChanges(ctx, "shop", "", req, t0); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// What is needed by a change can be copied with it, at once.
func TestCopyChangesTogether(t *testing.T) {
	s := openStore(t)
	enroll(t, s, "n1", t0)
	if _, err := s.CreateProject(ctx, "shop", t0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateEnvironment(ctx, "shop", "staging", "", t0); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.SetShared(ctx, "shop", "staging", EnvChange{Env: map[string]string{"REGION": "eu"}}, t0); err != nil {
		t.Fatal(err)
	}
	for _, x := range []struct {
		env  string
		spec workload.Spec
	}{
		{"", workload.Spec{Name: "web", Image: "acme/web:1"}},
		{"staging", workload.Spec{Name: "cache", Image: "acme/cache:1", Env: map[string]string{"SIZE": "2", "R": "${{shared.REGION}}"}}},
		{"staging", workload.Spec{Name: "web", Image: "acme/web:1", Env: map[string]string{"CACHE": "${{cache.SIZE}}"}}},
		{"staging", workload.Spec{Name: "job", Image: "acme/job:1", Env: map[string]string{"CACHE": "${{cache.SIZE}}"}}},
	} {
		if _, _, err := s.PutService(ctx, "shop", x.env, x.spec, ServiceOptions{}, t0); err != nil {
			t.Fatal(err)
		}
	}
	c, err := s.CompareEnvironments(ctx, "shop", "staging", "")
	if err != nil || !slices.ContainsFunc(c.Services, func(d Difference) bool { return d.Name == "job" && slices.Equal(d.Needs, []string{"cache"}) }) {
		t.Errorf("%+v, %v", c, err)
	}
	web := CopyPick{Service: "web", Change: "variable:CACHE"}
	if _, err := s.CopyChanges(ctx, "shop", "", CopyRequest{From: "staging", Changes: []CopyPick{web}}, t0); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "nothing was copied") {
		t.Errorf("a reference to nothing: %v", err)
	}
	if _, err := s.CopyChanges(ctx, "shop", "", CopyRequest{From: "staging", New: []string{"cache"}, Changes: []CopyPick{web, {Shared: true, Change: "variable:REGION"}}}, t0); err != nil {
		t.Fatal(err)
	}
	svc, err := s.GetService(ctx, "shop", "", "web")
	if err != nil || svc.Resolved["CACHE"] != "2" || svc.Deploy.Number != 2 {
		t.Errorf("web: %+v, %v", svc.Resolved, err)
	}
	if svc, err = s.GetService(ctx, "shop", "", "cache"); err != nil || svc.Resolved["R"] != "eu" || svc.Deploy.Number != 1 {
		t.Errorf("cache: %+v, deploy %d, %v", svc.Resolved, svc.Deploy.Number, err)
	}
}

// The exact version of an image goes along when it is copied, also when both
// name it the same.
func TestCopyImageVersion(t *testing.T) {
	s := openStore(t)
	enroll(t, s, "n1", t0)
	if _, err := s.CreateProject(ctx, "shop", t0); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"web", "api"} {
		if _, _, err := s.PutService(ctx, "shop", "", workload.Spec{Name: name, Image: "acme/web:latest"}, ServiceOptions{}, t0); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.CreateEnvironment(ctx, "shop", "staging", "production", t0); err != nil {
		t.Fatal(err)
	}
	digest := "sha256:" + strings.Repeat("ab", 32)
	if _, _, err := s.DeployImage(ctx, "shop", "staging", "web", ImageVersion{From: "acme/web:latest", Image: "acme/web:latest", Digest: digest}, t0); err != nil {
		t.Fatal(err)
	}
	c, err := s.CompareEnvironments(ctx, "shop", "staging", "")
	if err != nil || len(c.Services) != 1 || len(c.Services[0].Changes) != 1 || c.Services[0].Changes[0].To != "acme/web:latest (abababababab)" {
		t.Fatalf("%+v, %v", c, err)
	}
	if _, err := s.CopyChanges(WithHold(ctx, HoldAuto), "shop", "", CopyRequest{From: "staging", Changes: []CopyPick{{Service: "web", Change: "setting:image"}}}, t0); err != nil {
		t.Fatal(err)
	}
	get := func() Service {
		t.Helper()
		svc, err := s.GetService(ctx, "shop", "", "web")
		if err != nil {
			t.Fatal(err)
		}
		return svc
	}
	if web := get(); web.Spec.Digest != "" || web.Held == nil || web.Held.Spec.Digest != digest || len(web.Held.Changes) != 1 {
		t.Fatalf("%+v, held %+v", web.Spec, web.Held)
	}
	// Another image picked while that waits has no version yet.
	if _, _, err := s.SetImage(WithHold(ctx, HoldAuto), "shop", "", "web", "acme/web:2", t0); err != nil {
		t.Fatal(err)
	}
	if web := get(); web.Held.Spec.Digest != "" || web.Held.Spec.Image != "acme/web:2" {
		t.Fatalf("held %+v", web.Held.Spec)
	}
	if _, err := s.CopyChanges(ctx, "shop", "", CopyRequest{From: "staging", Changes: []CopyPick{{Service: "web", Change: "setting:image"}}}, t0); err != nil {
		t.Fatal(err)
	}
	if web := get(); web.Spec.PinnedImage() != "acme/web:latest@"+digest {
		t.Fatalf("copied %s", web.Spec.PinnedImage())
	}
}
