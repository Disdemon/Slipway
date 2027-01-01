package controlplane

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Disdemon/DokForge/internal/gitsource"
	"github.com/Disdemon/DokForge/internal/jointoken"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/state/statetest"
	"github.com/Disdemon/DokForge/internal/workload"
)

func TestStacks(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	head := "1111111111111111111111111111111111111111"
	files := map[string]string{
		"deploy/compose.yaml": `
services:
  web:
    build: ../web
    environment:
      DATABASE_URL: postgres://shop:${PG_PASSWORD}@db:5432/shop
    labels:
      dokforge.domains: shop.example.com
      dokforge.port: "3000"
  db:
    image: postgres:16
    environment:
      POSTGRES_USER: shop
      POSTGRES_PASSWORD: ${PG_PASSWORD}
  cache:
    image: redis:7
`,
		"deploy/.env": "PG_PASSWORD=hunter2\n",
	}
	store := statetest.Open(t)
	cp, err := New(Config{
		DataDir:       t.TempDir(),
		Hosts:         []string{"127.0.0.1"},
		AgentEndpoint: "panel.example.com:7443",
		ResolveBranch: func(context.Context, string, string, string) (string, error) {
			mu.Lock()
			defer mu.Unlock()
			return head, nil
		},
		ReadRepoFile: func(_ context.Context, repo, commit, name, _ string) ([]byte, error) {
			mu.Lock()
			defer mu.Unlock()
			if c, ok := files[name]; ok && repo == "https://github.com/acme/shop.git" {
				return []byte(c), nil
			}
			return nil, gitsource.ErrNoFile
		},
		Logger: slog.New(slog.DiscardHandler),
		Now:    func() time.Time { return now },
	}, store)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.AddJoinToken(ctx, state.JoinToken{ID: "tok", SecretHash: jointoken.HashSecret("s"), CreatedAt: now,
		ExpiresAt: now.Add(time.Hour), UsesLeft: 1}); err != nil {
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
	// A service of the same name the stack did not make is not taken over.
	if _, err := cp.PutService(ctx, "shop", "", workload.Spec{Name: "cache", Image: "memcached:1"}, state.ServiceOptions{}); err != nil {
		t.Fatal(err)
	}

	git := &state.StackGit{Repository: "https://github.com/acme/shop", Path: "deploy/compose.yaml"}
	st, err := cp.PutStack(ctx, "shop", "", "app", StackRequest{Git: git})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(st.Services, []string{"db", "web"}) || st.Commit != head || st.Git.Branch != "main" ||
		!slices.ContainsFunc(st.Warnings, func(w string) bool { return strings.Contains(w, "cache: left out: a service named cache exists") }) {
		t.Fatalf("stack %+v", st)
	}
	if len(st.Failed) != 1 || st.Failed[0].Service != "cache" {
		t.Fatalf("failed %+v", st.Failed)
	}
	db, err := store.GetService(ctx, "shop", "", "db")
	if err != nil || db.Database == nil || db.Database.Version != "16" || db.Secrets["POSTGRES_PASSWORD"] != "hunter2" || db.Stack != "app" {
		t.Fatalf("db %+v %v", db, err)
	}
	web, err := store.GetService(ctx, "shop", "", "web")
	if err != nil || web.Git == nil || web.Git.Context != "web" || web.Build.Commit != head || web.Stack != "app" ||
		len(web.Domains) != 1 || web.Domains[0] != (state.Domain{Host: "shop.example.com", Port: 3000}) ||
		web.Spec.Env["DATABASE_URL"] != "postgres://shop:hunter2@db:5432/shop" {
		t.Fatalf("web %+v %v", web, err)
	}
	if cache, _ := store.GetService(ctx, "shop", "", "cache"); cache.Spec.Image != "memcached:1" || cache.Stack != "" {
		t.Fatalf("cache taken over: %+v", cache)
	}

	// A push that drops db from the file applies it again: db stays, and
	// is shown as removed.
	mu.Lock()
	head = "2222222222222222222222222222222222222222"
	files["deploy/compose.yaml"] = strings.Replace(files["deploy/compose.yaml"], "  db:\n    image: postgres:16\n    environment:\n      POSTGRES_USER: shop\n      POSTGRES_PASSWORD: ${PG_PASSWORD}\n", "", 1)
	mu.Unlock()
	wh, err := cp.Webhook(ctx, "shop", "", "web")
	if err != nil {
		t.Fatal(err)
	}
	body := fmt.Sprintf(`{"ref":"refs/heads/main","after":%q,"head_commit":{"message":"Drop db"}}`, head)
	mac := hmac.New(sha256.New, []byte(wh.Secret))
	mac.Write([]byte(body))
	res := cp.GitHook(ctx, strings.TrimPrefix(wh.Path, GitHooksPath), githubDelivery("push", "sha256="+hex.EncodeToString(mac.Sum(nil))), []byte(body))
	if res.Status != http.StatusAccepted || !strings.Contains(res.Message, "applied stack shop/app") || !strings.Contains(res.Message, "queued") {
		t.Fatalf("push %+v", res)
	}
	got, err := cp.GetStack(ctx, "shop", "", "app")
	if err != nil || got.Commit != head || !slices.Equal(got.Services, []string{"web"}) || !slices.Equal(got.Removed, []string{"db"}) {
		t.Fatalf("after the push %+v %v", got, err)
	}
	if web, _ := store.GetService(ctx, "shop", "", "web"); web.Build.Commit != head || web.Build.Number != 2 {
		t.Fatalf("web built %+v", web.Build)
	}

	// A file that no longer parses changes nothing and is noted.
	mu.Lock()
	files["deploy/compose.yaml"] = "services: [oops"
	mu.Unlock()
	if _, err := cp.ApplyStack(ctx, "shop", "", "app"); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("bad file: %v", err)
	}
	if got, _ := cp.GetStack(ctx, "shop", "", "app"); got.Error == "" || got.Commit == "" || !slices.Equal(got.Services, []string{"web"}) {
		t.Fatalf("after a bad file %+v", got)
	}

	// A pasted file needs no repository; removing the stack keeps its
	// services.
	if _, err := cp.PutStack(ctx, "shop", "", "tools", StackRequest{Content: "services:\n  adminer:\n    image: adminer:4\n    ports: [\"8081:8080\"]\n"}); err != nil {
		t.Fatal(err)
	}
	// A service that cannot be made is named as failed; the rest goes on.
	half, err := cp.PutStack(ctx, "shop", "", "half", StackRequest{Kind: state.StackDokForge,
		Content: "[services.fine]\nimage = \"nginx\"\n\n[services.lost]\nimage = \"nginx\"\nnode = \"nowhere\"\n"})
	if err != nil || len(half.Failed) != 1 || half.Failed[0].Service != "lost" || !strings.Contains(half.Failed[0].Reason, "nowhere") {
		t.Fatalf("half a stack: %+v %v", half, err)
	}
	if got, err := cp.GetStack(ctx, "shop", "", "half"); err != nil || len(got.Failed) != 0 || len(got.Warnings) != 1 {
		t.Fatalf("half a stack, read: %+v %v", got, err)
	}
	if _, err := store.GetService(ctx, "shop", "", "fine"); err != nil {
		t.Fatal(err)
	}
	if err := cp.DeleteStack(ctx, "shop", "", "half"); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.PutStack(ctx, "shop", "", "both", StackRequest{Content: "x", Git: git}); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("both sources: %v", err)
	}
	if list, err := cp.ListStacks(ctx, "shop", ""); err != nil || len(list) != 2 {
		t.Fatalf("list %+v %v", list, err)
	}
	if err := cp.DeleteStack(ctx, "shop", "", "tools"); err != nil {
		t.Fatal(err)
	}
	if adminer, err := store.GetService(ctx, "shop", "", "adminer"); err != nil || adminer.Stack != "" {
		t.Fatalf("adminer %+v %v", adminer, err)
	}
}
