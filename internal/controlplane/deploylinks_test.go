package controlplane

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Disdemon/DokForge/internal/jointoken"
	"github.com/Disdemon/DokForge/internal/registry"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/state/statetest"
	"github.com/Disdemon/DokForge/internal/workload"
)

func TestDeployLinks(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	v1, v2 := "sha256:"+strings.Repeat("1", 64), "sha256:"+strings.Repeat("2", 64)
	newest := map[string]string{"acme/web:latest": v1, "acme/web:7": v2}
	down := false
	commit := "1111111111111111111111111111111111111111"
	store := statetest.Open(t)
	cp, err := New(Config{
		DataDir: t.TempDir(), Hosts: []string{"127.0.0.1"}, AgentEndpoint: "panel.example.com:7443", PublicURL: "https://panel.example.com",
		ResolveBranch: func(context.Context, string, string, string) (string, error) { return commit, nil },
		ImageDigest: func(_ context.Context, image string) (string, error) {
			if down {
				return "", errors.New("connection refused")
			}
			if d := newest[image]; d != "" {
				return d, nil
			}
			return "", fmt.Errorf("%w: %s", registry.ErrNoImage, image)
		},
		Logger: slog.New(slog.DiscardHandler), Now: func() time.Time { return now },
	}, store)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.AddJoinToken(ctx, state.JoinToken{ID: "tok", SecretHash: jointoken.HashSecret("s"), CreatedAt: now, ExpiresAt: now.Add(time.Hour), UsesLeft: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.EnrollNode(ctx, "tok", "s", now, state.Node{ID: "n1", EnrolledAt: now}); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.SetBuilder(ctx, "n1", &state.BuilderSettings{}); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.CreateProject(ctx, "shop"); err != nil {
		t.Fatal(err)
	}
	put := func(spec workload.Spec, opts state.ServiceOptions) {
		t.Helper()
		if _, err := cp.PutService(ctx, "shop", "", spec, opts); err != nil {
			t.Fatal(err)
		}
	}
	put(workload.Spec{Name: "web", Image: "acme/web:latest"}, state.ServiceOptions{})
	put(workload.Spec{Name: "api"}, state.ServiceOptions{Git: &state.GitSource{Repository: "https://github.com/acme/api"}})
	put(workload.Spec{Name: "db"}, state.ServiceOptions{Database: &state.Database{Engine: "postgres"}})
	get := func(name string) state.Service {
		t.Helper()
		svc, err := store.GetService(ctx, "shop", "", name)
		if err != nil {
			t.Fatal(err)
		}
		return svc
	}
	use := func(l DeployLinkInfo, tag string) DeployLinkResult {
		now = now.Add(time.Minute)
		id, secret, _ := strings.Cut(strings.TrimPrefix(l.Path, DeployLinksPath), "/")
		return cp.UseDeployLink(ctx, id, secret, tag, "203.0.113.9")
	}

	// None until someone asks for one, and never one for a database.
	if l, err := cp.DeployLink(ctx, "shop", "", "web"); err != nil || l.Path != "" {
		t.Fatalf("%+v, %v", l, err)
	}
	if _, err := cp.NewDeployLink(ctx, "shop", "", "db"); !errors.Is(err, ErrInvalidArgument) {
		t.Errorf("a link for a database: %v", err)
	}
	old, err := cp.NewDeployLink(ctx, "shop", "", "web")
	if err != nil {
		t.Fatal(err)
	}
	link, err := cp.NewDeployLink(ctx, "shop", "", "web")
	if err != nil || link.URL != "https://panel.example.com"+link.Path || link.Path == old.Path {
		t.Fatalf("%+v, %v", link, err)
	}
	if again, err := cp.DeployLink(ctx, "shop", "", "web"); err != nil || again.URL != link.URL || again.UsedAt != nil {
		t.Errorf("shown again: %+v, %v", again, err)
	}
	if r := use(old, ""); r.Status != http.StatusNotFound {
		t.Errorf("the replaced link: %+v", r)
	}
	if r := use(DeployLinkInfo{Path: link.Path[:len(link.Path)-1] + "x"}, ""); r.Status != http.StatusNotFound || r.Service != "" {
		t.Errorf("a wrong secret: %+v", r)
	}

	// The same tag, by the version it names now.
	if r := use(link, ""); r.Status != http.StatusAccepted || r.Deploy != 2 {
		t.Fatalf("%+v", r)
	}
	web := get("web")
	if web.Spec.Image != "acme/web:latest" || web.Spec.PinnedImage() != "acme/web:latest@"+v1 || web.Spec.Proto().GetImage() != web.Spec.PinnedImage() {
		t.Errorf("runs %+v", web.Spec)
	}
	if _, err := store.FinishDeploy(ctx, web.ID, 2, state.DeploySucceeded, "", now); err != nil {
		t.Fatal(err)
	}
	use(link, "")
	if ds, err := cp.ListDeploys(ctx, "shop", "", "web"); err != nil || !slices.Equal(ds[0].Changes, []string{"no newer acme/web:latest, so the same version again"}) {
		t.Errorf("nothing newer: %+v, %v", ds[0], err)
	}
	newest["acme/web:latest"] = v2
	use(link, "")
	if web = get("web"); web.Spec.Digest != v2 || web.Deploy.Number != 4 {
		t.Errorf("the next version: %+v", web.Spec)
	}
	// Other changes keep the version, and a rollback brings the old one back.
	if _, err := cp.SetEnv(ctx, "shop", "", "web", state.EnvChange{Env: map[string]string{"A": "1"}}); err != nil {
		t.Fatal(err)
	}
	put(workload.Spec{Name: "web", Image: "acme/web:latest", Env: map[string]string{"A": "2"}}, state.ServiceOptions{})
	if web = get("web"); web.Spec.Digest != v2 {
		t.Errorf("lost its version: %+v", web.Spec)
	}
	if _, err := cp.Rollback(ctx, "shop", "", "web", 2); err != nil {
		t.Fatal(err)
	}
	if web = get("web"); web.Spec.Digest != v1 {
		t.Errorf("rolled back to %+v", web.Spec)
	}
	images, err := store.DeployedImages(ctx)
	if err != nil || !slices.Contains(images, "acme/web:latest@"+v1) || !slices.Contains(images, "acme/web:latest@"+v2) {
		t.Errorf("remembers %q, %v", images, err)
	}
	if _, _, err := store.SetImage(ctx, "shop", "", "web", "acme/web:6", now); err != nil {
		t.Fatal(err)
	}
	if web = get("web"); web.Spec.Digest != "" {
		t.Errorf("another image kept the version: %+v", web.Spec)
	}

	// Another tag of the same image, and only of that.
	before := get("web").Deploy.Number
	for _, tag := range []string{"nope", "../../evil", "x@sha256:1", "evil.com/web:1", strings.Repeat("a", 200)} {
		if r := use(link, tag); r.Status != http.StatusBadRequest || r.Error == "" {
			t.Errorf("tag %q: %+v", tag, r)
		}
	}
	if n := get("web").Deploy.Number; n != before {
		t.Errorf("a refused tag deployed #%d", n)
	}
	if r := use(link, "7"); r.Status != http.StatusAccepted || get("web").Spec.PinnedImage() != "acme/web:7@"+v2 {
		t.Errorf("tag 7: %+v, %+v", r, get("web").Spec)
	}
	// A registry that does not answer: nothing says the same tag is newer,
	// but a new tag is pulled whatever it is.
	down = true
	if r := use(link, ""); r.Status != http.StatusServiceUnavailable || !strings.Contains(r.Error, "connection refused") {
		t.Errorf("the registry is down: %+v", r)
	}
	if r := use(link, "8"); r.Status != http.StatusAccepted || get("web").Spec.PinnedImage() != "acme/web:8" {
		t.Errorf("tag 8: %+v, %+v", r, get("web").Spec)
	}
	down = false

	// Built from git: the newest commit of its branch.
	api, err := cp.NewDeployLink(ctx, "shop", "", "api")
	if err != nil {
		t.Fatal(err)
	}
	commit = "2222222222222222222222222222222222222222"
	if r := use(api, "7"); r.Status != http.StatusBadRequest {
		t.Errorf("a tag for code: %+v", r)
	}
	r := use(api, "")
	if b, err := cp.GetBuild(ctx, "shop", "", "api", r.Build); r.Status != http.StatusAccepted || err != nil || b.Commit != commit || b.Trigger != state.TriggerLink {
		t.Errorf("%+v, %+v, %v", r, b, err)
	}

	// A few times in a row, then not until some time has passed.
	now = now.Add(time.Hour)
	id, secret, _ := strings.Cut(strings.TrimPrefix(api.Path, DeployLinksPath), "/")
	codes := map[int]int{}
	for range linkBurst + 3 {
		codes[cp.UseDeployLink(ctx, id, secret, "", "").Status]++
	}
	if codes[http.StatusAccepted] != linkBurst || codes[http.StatusTooManyRequests] != 3 {
		t.Errorf("used too often: %v", codes)
	}
	if r := cp.UseDeployLink(ctx, id, secret, "", ""); r.RetryAfter != linkEvery {
		t.Errorf("retry after %s", r.RetryAfter)
	}

	// It says who deployed, is not copied, and can be taken away.
	events, err := store.Timeline(ctx, state.TimelineFilter{Project: "shop", Service: "web", Before: now.Add(time.Hour)})
	if err != nil || !slices.ContainsFunc(events, func(e state.TimelineEvent) bool { return e.Actor == "deploy link" && e.Address == "203.0.113.9" }) {
		t.Errorf("activity %+v, %v", events, err)
	}
	if _, err := cp.CreateEnvironment(ctx, "shop", "staging", "production"); err != nil {
		t.Fatal(err)
	}
	if l, err := cp.DeployLink(ctx, "shop", "staging", "web"); err != nil || l.Path != "" {
		t.Errorf("a copy has the link %+v, %v", l, err)
	}
	if l, _ := cp.DeployLink(ctx, "shop", "", "web"); l.UsedAt == nil {
		t.Error("does not say when it was used")
	}
	if err := cp.DeleteDeployLink(ctx, "shop", "", "web"); err != nil {
		t.Fatal(err)
	}
	if r := use(link, ""); r.Status != http.StatusNotFound {
		t.Errorf("a deleted link: %+v", r)
	}
}
