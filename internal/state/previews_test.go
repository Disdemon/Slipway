package state

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Disdemon/DokForge/internal/workload"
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

func TestPreviewNames(t *testing.T) {
	names := previewEnvironmentNames(PreviewRequest{PR: 12})
	if names[0] != "pr-12" || names[1] != "pr-12-2" {
		t.Fatalf("names = %q", names[:2])
	}
	for _, n := range names {
		if !ValidEnvironmentName(n) || !reservedEnvironmentRe.MatchString(n) {
			t.Errorf("%q is not a valid, reserved environment name", n)
		}
	}
	if got := previewHost("web", "shop", "pr-12", "preview.example.com"); got != "web-shop-pr-12.preview.example.com" {
		t.Errorf("previewHost = %q", got)
	}
	for text, want := range map[string]string{"feature/Gift_Cards": "gift-cards", "main": "main", "pr-12": "branch", "fix/": "branch",
		"production": "branch", "a-very-long-branch-name-indeed": "a-very-long-branch-n", "ünïcode": "n-code"} {
		names := previewEnvironmentNames(PreviewRequest{Kind: PreviewBranch, Branch: text})
		if names[0] != want {
			t.Errorf("%s: %q, want %q", text, names[0], want)
		}
		for _, n := range names {
			if !ValidEnvironmentName(n) || reservedEnvironmentRe.MatchString(n) {
				t.Errorf("%s: %q cannot name an environment", text, n)
			}
		}
	}
	for image, want := range map[string]string{"acme/web:2.0": "2.0", "localhost:5000/web": "latest", "web@sha256:0123456789ab": "01234567"} {
		if got := imageVersion(image); got != want {
			t.Errorf("%s: %q, want %q", image, got, want)
		}
	}
	long := previewHost("a-service-name-of-thirty-two-cha", "a-very-long-project-name-abcde", "pr-123456", "x.com")
	if label := strings.TrimSuffix(long, ".x.com"); len(label) > 63 || !strings.HasSuffix(label, "-pr-123456") {
		t.Errorf("long host = %q", long)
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

	// web is built from the pull request's repository, api runs an image,
	// db keeps data, worker is built from another repository with no image.
	repo := "https://github.com/acme/shop.git"
	if _, _, err := s.PutService(ctx, "shop", "", workload.Spec{Name: "api", Image: "acme/api:7"},
		ServiceOptions{Domains: []Domain{{Host: "api.shop.com"}}}, t0); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.PutService(ctx, "shop", "", workload.Spec{Name: "db", Image: "postgres:17",
		Volumes: []workload.Volume{{Name: "pg", Path: "/var/lib/postgresql/data"}}, Ports: []workload.Port{{HostPort: 5432, ContainerPort: 5432}}},
		ServiceOptions{}, t0); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.SetEnv(ctx, "shop", "", "db", EnvChange{Secrets: map[string]*string{"POSTGRES_PASSWORD": strPtr("s3cret")}}, t0); err != nil {
		t.Fatal(err)
	}
	_, _, err := s.PutService(ctx, "shop", "", workload.Spec{
		Name: "web",
		Env: map[string]string{"API_URL": "https://api.shop.com", "DATABASE_URL": "postgres://shop-db:5432/shop", "STRIPE_KEY": "live",
			"DB_PASSWORD": "${{db.POSTGRES_PASSWORD}}", "DB_HOST": "${{db.DOKFORGE_PRIVATE_HOST}}"},
		Ports: []workload.Port{{HostPort: 8080, ContainerPort: 3000}},
	}, ServiceOptions{Git: &GitSource{Repository: repo}, GitToken: strPtr("ghp_x"), Domains: []Domain{{Host: "shop.com", Port: 3000}}}, t0)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = s.PutService(ctx, "shop", "", workload.Spec{Name: "worker"},
		ServiceOptions{Git: &GitSource{Repository: "https://github.com/acme/worker"}}, t0); err != nil {
		t.Fatal(err)
	}

	if _, _, err := s.SetShared(ctx, "shop", "", EnvChange{Env: map[string]string{"HOST": "shop-db", "STRIPE_KEY": "live"},
		Secrets: map[string]*string{"TOKEN": strPtr("s")}}, t0); err != nil {
		t.Fatal(err)
	}

	commit := "1111111111111111111111111111111111111111"
	req := PreviewRequest{Project: "shop", RepoURL: repo, Repository: "acme/shop", PR: 12, Branch: "feature/cart",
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
	if !sync.Created || sync.Preview.Project != "shop" || sync.Preview.Environment != "pr-12" || !sync.Preview.ExpiresAt.Equal(t0.Add(DefaultPreviewTTL)) {
		t.Fatalf("preview = %+v", sync)
	}
	if v, err := s.GetShared(ctx, "shop", "pr-12"); err != nil || v.Env["HOST"] != "shop-pr-12-db" || v.Env["STRIPE_KEY"] != "test" || len(v.SecretKeys) != 0 {
		t.Fatalf("the preview's shared variables: %+v, %v", v, err)
	}
	// Skipped: worker, db's secret, web's reference to it, and the shared secret.
	if len(sync.Skipped) != 4 || len(sync.Services) != 3 || len(sync.Build) != 1 || sync.Build[0].Name != "web" {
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
		"API_URL":              "https://api-shop-pr-12.preview.example.com",
		"DATABASE_URL":         "postgres://shop-pr-12-db:5432/shop",
		"STRIPE_KEY":           "test",
		"DB_PASSWORD":          "",
		"DB_HOST":              "db.pr-12.shop.internal",
		"DOKFORGE_PREVIEW":     "true",
		"DOKFORGE_PREVIEW_PR":  "12",
		"DOKFORGE_ENVIRONMENT": "pr-12",
		"DOKFORGE_PUBLIC_URL":  "https://web-shop-pr-12.preview.example.com",
	}
	env := web.Workload().Env
	for k, v := range wantEnv {
		if got, ok := env[k]; !ok || got != v {
			t.Errorf("web env %s = %q, want %q", k, got, v)
		}
	}
	if web.WorkloadName() != "shop-pr-12-web" || web.Environment != "pr-12" {
		t.Errorf("web runs as %s in %s", web.WorkloadName(), web.Environment)
	}
	if len(db.Secrets) != 0 {
		t.Errorf("db's secrets were copied: %v", db.SecretKeys)
	}
	if len(web.Spec.Ports) != 0 || len(db.Spec.Ports) != 0 {
		t.Error("host ports were copied")
	}
	if len(web.Domains) != 1 || web.Domains[0] != (Domain{Host: "web-shop-pr-12.preview.example.com", Port: 3000}) {
		t.Errorf("web domains = %+v", web.Domains)
	}
	if api.Spec.Image != "acme/api:7" || api.Deploy.Status != DeployPending || api.Deploy.Message != "preview of pull request #12" {
		t.Errorf("api = %+v", api)
	}
	if w := db.Workload(); len(w.Volumes) != 1 || w.Volumes[0].Name != "shop-pr-12-pg" {
		t.Errorf("db volumes = %+v", w.Volumes)
	}
	if _, ok := db.Workload().Env[VarPublicURL]; ok {
		t.Error("db has a public URL without a domain")
	}
	listed, err := s.ListServices(ctx, "shop", "pr-12")
	if err != nil || len(listed) != 3 || !listed[0].Preview {
		t.Fatalf("ListServices = %+v, %v", listed, err)
	}
	parent, _ := s.GetService(ctx, "shop", "", "web")
	if parent.Preview || parent.Workload().Env["DB_PASSWORD"] != "s3cret" || parent.Workload().Env["DB_HOST"] != "db.shop.internal" {
		t.Errorf("production's web = %+v", parent.Workload().Env)
	}
	if push, err := s.ServicesForPush(ctx, "shop", repo, "feature/cart"); err != nil || len(push) != 0 {
		t.Errorf("a push to the pull request's branch builds %+v, %v", push, err)
	}
	if push, err := s.ServicesForPush(ctx, "shop", repo, "main"); err != nil || len(push) != 1 || push[0].ID != parent.ID {
		t.Errorf("a push to main builds %+v, %v", push, err)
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

	shop, err := getProject(ctx, s.pool, "shop")
	if err != nil {
		t.Fatal(err)
	}
	if shop.Previews == nil || len(shop.Environments) != 2 {
		t.Fatalf("shop = %+v", shop)
	}
	if e := shop.Environments; e[0].Name != "production" || e[0].Preview != nil || e[1].Name != "pr-12" ||
		e[1].Preview == nil || e[1].Preview.PR != 12 || e[1].Preview.Author != "ada" {
		t.Errorf("environments = %+v", e)
	}

	// A project with previews stays; previews copy lasting environments.
	if err := deleteProject(s, "shop", 0); !errors.Is(err, ErrConflict) {
		t.Fatalf("delete the project: %v", err)
	}
	if _, err := s.SetPreviewSettings(ctx, "shop", nil); !errors.Is(err, ErrConflict) {
		t.Fatalf("turn previews off with one left: %v", err)
	}
	if _, err := s.SetPreviewSettings(ctx, "shop", &PreviewSettings{Domain: "x.example.com", Base: "pr-12"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("previews of a preview: %v", err)
	}
	if _, err := s.SetPreviewSettings(ctx, "shop", &PreviewSettings{Domain: "x.example.com", Base: "staging"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("previews of a missing environment: %v", err)
	}
	if _, err := s.CreateEnvironment(ctx, "shop", "copy", "pr-12", t0); !errors.Is(err, ErrInvalid) {
		t.Fatalf("copying a preview: %v", err)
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
	if err != nil || len(expired) != 1 || expired[0].Label() != "shop/pr-12" {
		t.Fatalf("expired = %+v, %v", expired, err)
	}
	if err := s.SetPreviewComment(ctx, "shop", "pr-12", 987); err != nil {
		t.Fatal(err)
	}
	if got, err := s.PreviewByPR(ctx, "shop", "acme/shop", 12); err != nil || got.CommentID != 987 {
		t.Fatalf("PreviewByPR = %+v, %v", got, err)
	}
	gone, change, err := s.DeleteEnvironment(ctx, "shop", "pr-12")
	if err != nil || gone.Preview == nil || gone.Preview.PR != 12 || !slices.Equal(change.Nodes, []string{"n1"}) {
		t.Fatalf("DeleteEnvironment = %+v, %+v, %v", gone, change, err)
	}
	if _, err := s.ListServices(ctx, "shop", "pr-12"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("the preview is still there: %v", err)
	}
	if _, err := s.PreviewByPR(ctx, "shop", "acme/shop", 12); !errors.Is(err, ErrNotFound) {
		t.Fatalf("the preview's record is still there: %v", err)
	}
	if _, err := s.SetPreviewSettings(ctx, "shop", nil); err != nil {
		t.Fatal(err)
	}
}
