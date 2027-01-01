package controlplane

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Disdemon/DokForge/internal/gitsource"
	"github.com/Disdemon/DokForge/internal/jointoken"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/state/statetest"
)

func sourceArchive(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, name := range slices.Sorted(func(yield func(string) bool) {
		for k := range files {
			if !yield(k) {
				return
			}
		}
	}) {
		if err := tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(files[name]))}); err != nil {
			t.Fatal(err)
		}
		tw.Write([]byte(files[name]))
	}
	tw.Close()
	gz.Close()
	return buf.Bytes()
}

const dokforgeFile = `
project = "shop"

[services.web]
build = "."
domains = ["shop.example.com"]
secrets = ["STRIPE_KEY"]

[services.web.env]
DATABASE_URL = "${{db.DATABASE_URL}}"

[services.adminer]
image = "adminer:4"
ports = ["8081:8080"]

[databases.db]
engine = "postgres"
backup = "daily"
`

func TestDokForgeStacks(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	head := "1111111111111111111111111111111111111111"
	files := map[string]string{"dokforge.toml": strings.Replace(dokforgeFile, `build = "."`, `build = "web"`, 1)}
	store := statetest.Open(t)
	dataDir := t.TempDir()
	cp, err := New(Config{
		DataDir:       dataDir,
		Hosts:         []string{"127.0.0.1"},
		AgentEndpoint: "panel.example.com:7443",
		ResolveBranch: func(context.Context, string, string, string) (string, error) {
			mu.Lock()
			defer mu.Unlock()
			return head, nil
		},
		ReadRepoFile: func(_ context.Context, repo, _, name, _ string) ([]byte, error) {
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
	for _, p := range []string{"shop", "other"} {
		if _, err := cp.CreateProject(ctx, p); err != nil {
			t.Fatal(err)
		}
	}

	// Uploads must be archives that stay inside themselves.
	for name, body := range map[string][]byte{
		"empty":     nil,
		"not gzip":  []byte("hello"),
		"traversal": sourceArchive(t, map[string]string{"../evil": "x"}),
	} {
		if _, err := cp.UploadSource(ctx, bytes.NewReader(body)); !errors.Is(err, ErrInvalidArgument) {
			t.Errorf("upload %s: %v", name, err)
		}
	}
	src1, err := cp.UploadSource(ctx, bytes.NewReader(sourceArchive(t, map[string]string{"Dockerfile": "FROM nginx\n"})))
	if err != nil || !state.ValidDigest(src1.Digest) || !cp.sources.Has(src1.Digest) {
		t.Fatalf("upload %+v %v", src1, err)
	}

	// dok up: the file, pasted, with the source of web uploaded.
	up := func(content string, uploads map[string]string) (StackView, error) {
		return cp.PutStack(ctx, "shop", "", "dokforge", StackRequest{Kind: state.StackDokForge, Content: content, Uploads: uploads})
	}
	if _, err := up(dokforgeFile, map[string]string{"web": strings.Repeat("0", 64)}); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("an upload that is not there: %v", err)
	}
	if _, err := cp.PutStack(ctx, "other", "", "dokforge", StackRequest{Kind: state.StackDokForge, Content: dokforgeFile}); err == nil ||
		!strings.Contains(err.Error(), "is for project shop") {
		t.Fatalf("another project's file: %v", err)
	}
	st, err := up(dokforgeFile, map[string]string{"web": src1.Digest})
	if err != nil {
		t.Fatal(err)
	}
	if st.Kind != state.StackDokForge || !slices.Equal(st.Services, []string{"adminer", "db", "web"}) ||
		!slices.Contains(st.Warnings, "web: secret STRIPE_KEY is not set: dok env set --secret web STRIPE_KEY=...") {
		t.Fatalf("stack %+v", st)
	}
	web, err := store.GetService(ctx, "shop", "", "web")
	if err != nil || web.Git == nil || !web.Git.Uploaded() || web.Build.Commit != src1.Digest || web.Build.Number != 1 || web.Stack != "dokforge" {
		t.Fatalf("web %+v %v", web, err)
	}
	if db, _ := store.GetService(ctx, "shop", "", "db"); db.Database == nil || db.Database.Backup != "daily" {
		t.Fatalf("db %+v", db.Database)
	}

	// The same source again builds nothing; new source builds it; a manual
	// build builds what was uploaded last.
	if _, err := cp.SetEnv(ctx, "shop", "", "web", state.EnvChange{Secrets: map[string]*string{"STRIPE_KEY": new("sk")}}); err != nil {
		t.Fatal(err)
	}
	if st, err = up(dokforgeFile, map[string]string{"web": src1.Digest}); err != nil || len(st.Warnings) != 0 {
		t.Fatalf("again: %+v %v", st, err)
	}
	if web, _ = store.GetService(ctx, "shop", "", "web"); web.Build.Number != 1 {
		t.Fatalf("the same source built again: %+v", web.Build)
	}
	src2, err := cp.UploadSource(ctx, bytes.NewReader(sourceArchive(t, map[string]string{"Dockerfile": "FROM caddy\n"})))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := up(dokforgeFile, map[string]string{"web": src2.Digest}); err != nil {
		t.Fatal(err)
	}
	if web, _ = store.GetService(ctx, "shop", "", "web"); web.Build.Number != 2 || web.Build.Commit != src2.Digest {
		t.Fatalf("new source not built: %+v", web.Build)
	}
	if b, err := cp.Build(ctx, "shop", "", "web", ""); err != nil || b.Commit != src2.Digest {
		t.Fatalf("manual build %+v %v", b, err)
	}
	// Applying the stack again uses the uploads it was given.
	if _, err := cp.ApplyStack(ctx, "shop", "", "dokforge"); err != nil {
		t.Fatal(err)
	}

	// Without the upload, a service built from a folder is left out.
	if st, err = cp.PutStack(ctx, "shop", "staging", "dokforge", StackRequest{Kind: state.StackDokForge, Content: dokforgeFile}); err == nil {
		t.Fatalf("no staging environment, yet: %+v", st)
	}

	// Uploads nothing needs go, once they are an hour old; ones in use stay.
	old := now.Add(-2 * time.Hour)
	if err := os.Chtimes(cp.sources.path(src1.Digest), old, old); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(cp.sources.path(src2.Digest), old, old); err != nil {
		t.Fatal(err)
	}
	// An upload dokd stopped in goes too; one that is on its way stays.
	dead, live := filepath.Join(dataDir, "sources", "upload-1"), filepath.Join(dataDir, "sources", "upload-2")
	for path, at := range map[string]time.Time{dead: old, live: now} {
		if err := os.WriteFile(path, []byte("half"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
	}
	if err := cp.pruneSources(ctx); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(live); err != nil {
		t.Fatalf("an upload on its way: %v", err)
	}
	if cp.sources.Has(src1.Digest) || !cp.sources.Has(src2.Digest) {
		t.Fatalf("after pruning: src1 %v, src2 %v", cp.sources.Has(src1.Digest), cp.sources.Has(src2.Digest))
	}
	if entries, _ := os.ReadDir(filepath.Join(dataDir, "sources")); len(entries) != 1 {
		t.Fatalf("sources left: %v", entries)
	}

	// In a repository, the file is found by its name, and folders are built
	// from there; a push applies it again.
	git := &state.StackGit{Repository: "https://github.com/acme/shop"}
	if _, err := cp.PutStack(ctx, "shop", "", "app", StackRequest{Kind: state.StackDokForge, Git: git,
		Uploads: map[string]string{"web": src2.Digest}}); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("uploads with a repository: %v", err)
	}
	if _, err := cp.PutStack(ctx, "shop", "", "app", StackRequest{Git: &state.StackGit{Repository: git.Repository, Path: "dokforge.toml"},
		Kind: state.StackCompose}); err == nil {
		t.Fatal("a .toml file as Compose")
	}
	if err := cp.DeleteStack(ctx, "shop", "", "dokforge"); err != nil {
		t.Fatal(err)
	}
	if err := cp.DeleteService(ctx, "shop", "", "web"); err != nil {
		t.Fatal(err)
	}
	st, err = cp.PutStack(ctx, "shop", "", "app", StackRequest{Git: &state.StackGit{Repository: git.Repository, Path: "dokforge.toml"}})
	if err != nil {
		t.Fatal(err)
	}
	if st.Kind != state.StackDokForge || st.Git.Path != "dokforge.toml" || !slices.Contains(st.Services, "web") {
		t.Fatalf("stack in a repository %+v", st)
	}
	if web, _ = store.GetService(ctx, "shop", "", "web"); web.Git == nil || web.Git.Repository != "https://github.com/acme/shop.git" ||
		web.Git.Context != "web" || web.Build.Commit != head {
		t.Fatalf("web from the repository %+v", web.Git)
	}
	mu.Lock()
	head = "2222222222222222222222222222222222222222"
	mu.Unlock()
	if done := cp.pushStacks(ctx, "", "https://github.com/acme/shop.git", "main", head, func(string) string { return "" }); !slices.Equal(done, []string{"applied stack shop/app"}) {
		t.Fatalf("push %v", done)
	}
	if got, _ := cp.GetStack(ctx, "shop", "", "app"); got.Commit != head {
		t.Fatalf("after the push %+v", got)
	}
}
