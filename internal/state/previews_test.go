package state

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/Disdemon/Slipway/internal/workload"
)

func TestRewriteNames(t *testing.T) {
	names := map[string]string{
		"shop-api":     "shop-pr12-api",
		"api.shop.com": "api-shop-pr12.preview.example.com",
		"shop.com":     "web-shop-pr12.preview.example.com",
	}
	for in, want := range map[string]string{
		"http://shop-api:3000":                  "http://shop-pr12-api:3000",
		"https://api.shop.com/v1":               "https://api-shop-pr12.preview.example.com/v1",
		"https://shop.com,https://www.shop.com": "https://web-shop-pr12.preview.example.com,https://www.shop.com",
		"shop-api2 xshop-api shop-api.local":    "shop-api2 xshop-api shop-api.local",
		"api.shop.com.au":                       "api.shop.com.au",
		"":                                      "",
		"shop-api":                              "shop-pr12-api",
	} {
		if got := rewriteNames(in, names); got != want {
			t.Errorf("rewriteNames(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestPreviewProjectNames(t *testing.T) {
	names := previewProjectNames("shop", 12)
	if names[0] != "shop-pr12" || names[1] != "shop-pr12-2" {
		t.Fatalf("names = %q", names[:2])
	}
	long := previewProjectNames("a-very-long-project-name-abcde", 12345)
	for _, n := range long {
		if !ValidProjectName(n) || !ReservedProjectName(n) {
			t.Errorf("%q is not a valid, reserved project name", n)
		}
	}
	if long[0] != "a-very-long-project-na-pr12345" {
		t.Errorf("long[0] = %q", long[0])
	}
	if ReservedProjectName("pricing") || ReservedProjectName("shop-prod") || !ReservedProjectName("shop-pr7") {
		t.Error("ReservedProjectName is wrong")
	}
}

func TestPreviews(t *testing.T) {
	s := openStore(t)
	enroll(t, s, "n1", t0)
	if _, _, err := s.SetBuilder(ctx, "n1", &BuilderSettings{}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateProject(ctx, "shop", t0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateProject(ctx, "legacy-pr3", t0); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a reserved name: %v", err)
	}

	// web is built from the pull request's repository, api runs an image,
	// db keeps data, worker is built from another repository with no image.
	repo := "https://github.com/acme/shop.git"
	_, _, err := s.PutService(ctx, "shop", workload.Spec{
		Name:  "web",
		Env:   map[string]string{"API_URL": "https://api.shop.com", "DATABASE_URL": "postgres://shop-db:5432/shop", "STRIPE_KEY": "live"},
		Ports: []workload.Port{{HostPort: 8080, ContainerPort: 3000}},
	}, ServiceOptions{Git: &GitSource{Repository: repo}, GitToken: strPtr("ghp_x"), Domains: []Domain{{Host: "shop.com", Port: 3000}}}, t0)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.PutService(ctx, "shop", workload.Spec{Name: "api", Image: "acme/api:7"},
		ServiceOptions{Domains: []Domain{{Host: "api.shop.com"}}}, t0); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.PutService(ctx, "shop", workload.Spec{Name: "db", Image: "postgres:17",
		Volumes: []workload.Volume{{Name: "pg", Path: "/var/lib/postgresql/data"}}, Ports: []workload.Port{{HostPort: 5432, ContainerPort: 5432}}},
		ServiceOptions{}, t0); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.PutService(ctx, "shop", workload.Spec{Name: "worker"},
		ServiceOptions{Git: &GitSource{Repository: "https://github.com/acme/worker"}}, t0); err != nil {
		t.Fatal(err)
	}

	commit := "1111111111111111111111111111111111111111"
	req := PreviewRequest{Parent: "shop", RepoURL: repo, Repository: "acme/shop", PR: 12, Branch: "feature/cart",
		Commit: commit, Title: "Add a cart", URL: "https://github.com/acme/shop/pull/12", Author: "ada"}
	if _, err := s.SyncPreview(ctx, req, t0); !errors.Is(err, ErrInvalid) {
		t.Fatalf("with previews off: %v", err)
	}
	if _, err := s.SetPreviewSettings(ctx, "shop", &PreviewSettings{Domain: "*.preview.example.com"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a wildcard domain: %v", err)
	}
	if _, err := s.SetPreviewSettings(ctx, "shop", &PreviewSettings{Domain: "preview.example.com", TTLSeconds: 60}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a TTL of a minute: %v", err)
	}
	p, err := s.SetPreviewSettings(ctx, "shop", &PreviewSettings{Domain: "Preview.Example.com.", Env: map[string]string{"STRIPE_KEY": "test"}})
	if err != nil {
		t.Fatal(err)
	}
	if p.Previews == nil || p.Previews.Domain != "preview.example.com" || p.Previews.TTL() != DefaultPreviewTTL || p.Previews.Max != DefaultPreviewMax {
		t.Fatalf("settings = %+v", p.Previews)
	}

	sync, err := s.SyncPreview(ctx, req, t0)
	if err != nil {
		t.Fatal(err)
	}
	if !sync.Created || sync.Preview.Project != "shop-pr12" || sync.Preview.Parent != "shop" || !sync.Preview.ExpiresAt.Equal(t0.Add(DefaultPreviewTTL)) {
		t.Fatalf("preview = %+v", sync)
	}
	if len(sync.Skipped) != 1 || len(sync.Services) != 3 || len(sync.Build) != 1 || sync.Build[0].Name != "web" {
		t.Fatalf("services = %d, build = %d, skipped = %q", len(sync.Services), len(sync.Build), sync.Skipped)
	}
	if !slices.Equal(sync.Change.Nodes, []string{"n1"}) {
		t.Fatalf("change = %+v", sync.Change)
	}
	byName := map[string]Service{}
	for _, svc := range sync.Services {
		byName[svc.Name] = svc
	}
	web, api, db := byName["web"], byName["api"], byName["db"]
	if !web.Preview || web.Git == nil || web.Git.Branch != "feature/cart" || web.Git.Repository != repo || !web.GitTokenSet || web.Spec.Image != "" {
		t.Fatalf("web = %+v", web)
	}
	wantEnv := map[string]string{
		"API_URL":             "https://api-shop-pr12.preview.example.com",
		"DATABASE_URL":        "postgres://shop-pr12-db:5432/shop",
		"STRIPE_KEY":          "test",
		"SLIPWAY_PREVIEW":     "true",
		"SLIPWAY_PREVIEW_PR":  "12",
		"SLIPWAY_PREVIEW_URL": "https://web-shop-pr12.preview.example.com",
	}
	for k, v := range wantEnv {
		if web.Spec.Env[k] != v {
			t.Errorf("web env %s = %q, want %q", k, web.Spec.Env[k], v)
		}
	}
	if len(web.Spec.Ports) != 0 || len(db.Spec.Ports) != 0 {
		t.Error("host ports were copied")
	}
	if len(web.Domains) != 1 || web.Domains[0] != (Domain{Host: "web-shop-pr12.preview.example.com", Port: 3000}) {
		t.Errorf("web domains = %+v", web.Domains)
	}
	if api.Spec.Image != "acme/api:7" || api.Deploy.Status != DeployPending || api.Deploy.Message != "preview of pull request #12" {
		t.Errorf("api = %+v", api)
	}
	if w := db.Workload(); len(w.Volumes) != 1 || w.Volumes[0].Name != "shop-pr12-pg" {
		t.Errorf("db volumes = %+v", w.Volumes)
	}
	if _, ok := db.Spec.Env["SLIPWAY_PREVIEW_URL"]; ok {
		t.Error("db has a preview URL without a domain")
	}
	listed, err := s.ListServices(ctx, "shop-pr12")
	if err != nil || len(listed) != 3 || !listed[0].Preview {
		t.Fatalf("ListServices = %+v, %v", listed, err)
	}
	if parent, _ := s.GetService(ctx, "shop", "web"); parent.Preview {
		t.Error("the parent's service is marked as a preview")
	}

	// The same delivery again changes nothing; a new commit builds again.
	again, err := s.SyncPreview(ctx, req, t0.Add(time.Minute))
	if err != nil || again.Created || len(again.Build) != 1 {
		t.Fatalf("again = %+v, %v", again, err)
	}
	if _, _, err := s.QueueBuild(ctx, web.ID, BuildRequest{Commit: commit, Trigger: TriggerPreview}, t0); err != nil {
		t.Fatal(err)
	}
	if again, err = s.SyncPreview(ctx, req, t0.Add(time.Minute)); err != nil || len(again.Build) != 0 {
		t.Fatalf("after the build was queued = %+v, %v", again.Build, err)
	}
	req.Commit = "2222222222222222222222222222222222222222"
	if again, err = s.SyncPreview(ctx, req, t0.Add(time.Hour)); err != nil || len(again.Build) != 1 || again.Preview.Commit != req.Commit {
		t.Fatalf("a new commit = %+v, %v", again, err)
	}

	projects, err := s.ListProjects(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range projects {
		switch p.Name {
		case "shop":
			if p.Previews == nil || p.Preview != nil {
				t.Errorf("shop = %+v", p)
			}
		case "shop-pr12":
			if p.Preview == nil || p.Preview.PR != 12 || p.Preview.Author != "ada" || p.Previews != nil {
				t.Errorf("shop-pr12 = %+v", p)
			}
		}
	}

	// A parent with previews stays; a preview cannot have its own.
	if err := s.DeleteProject(ctx, "shop"); !errors.Is(err, ErrConflict) {
		t.Fatalf("delete the parent: %v", err)
	}
	if _, err := s.SetPreviewSettings(ctx, "shop", nil); !errors.Is(err, ErrConflict) {
		t.Fatalf("turn previews off with one left: %v", err)
	}
	if _, err := s.SetPreviewSettings(ctx, "shop-pr12", &PreviewSettings{Domain: "x.example.com"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("previews of a preview: %v", err)
	}

	// The limit.
	if _, err := s.SetPreviewSettings(ctx, "shop", &PreviewSettings{Domain: "preview.example.com", Max: 1}); err != nil {
		t.Fatal(err)
	}
	other := req
	other.PR = 13
	if _, err := s.SyncPreview(ctx, other, t0); !errors.Is(err, ErrPreviewLimit) || !errors.Is(err, ErrConflict) {
		t.Fatalf("over the limit: %v", err)
	}

	// Expiry, the comment, and removal.
	if expired, err := s.ExpiredPreviews(ctx, t0.Add(DefaultPreviewTTL)); err != nil || len(expired) != 0 {
		t.Fatalf("expired too soon: %+v, %v", expired, err)
	}
	expired, err := s.ExpiredPreviews(ctx, t0.Add(time.Hour+DefaultPreviewTTL))
	if err != nil || len(expired) != 1 || expired[0].Project != "shop-pr12" {
		t.Fatalf("expired = %+v, %v", expired, err)
	}
	if err := s.SetPreviewComment(ctx, "shop-pr12", 987); err != nil {
		t.Fatal(err)
	}
	if got, err := s.PreviewByPR(ctx, "shop", "acme/shop", 12); err != nil || got.CommentID != 987 {
		t.Fatalf("PreviewByPR = %+v, %v", got, err)
	}
	gone, change, err := s.DeletePreview(ctx, "shop-pr12")
	if err != nil || gone.PR != 12 || !slices.Equal(change.Nodes, []string{"n1"}) {
		t.Fatalf("DeletePreview = %+v, %+v, %v", gone, change, err)
	}
	if _, err := s.ListServices(ctx, "shop-pr12"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("the preview's project is still there: %v", err)
	}
	if _, _, err := s.DeletePreview(ctx, "shop"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleting a project that is not a preview: %v", err)
	}
	if _, err := s.SetPreviewSettings(ctx, "shop", nil); err != nil {
		t.Fatal(err)
	}
}
