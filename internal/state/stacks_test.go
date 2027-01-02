package state

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/Disdemon/DokForge/internal/workload"
)

func TestStacks(t *testing.T) {
	s := openStore(t)
	enroll(t, s, "n1", t0)
	if _, err := s.CreateProject(ctx, "shop", t0); err != nil {
		t.Fatal(err)
	}
	git := &StackGit{Repository: "https://github.com/acme/shop.git", Branch: "main", Path: "deploy/compose.yaml"}
	st, err := s.PutStack(ctx, Stack{Project: "shop", Name: "app", Git: git, Content: "services: {}",
		Commit: "0123456789abcdef0123456789abcdef01234567", Services: []string{"db", "web"}, Warnings: []string{"w"}}, t0)
	if err != nil || st.ID == "" || st.Environment != DefaultEnvironment {
		t.Fatalf("stack %+v %v", st, err)
	}

	// A database it makes gets the file's password, and both are marked
	// as the stack's.
	db, _, err := s.PutService(ctx, "shop", "", workload.Spec{Name: "db", Env: map[string]string{"POSTGRES_USER": "shop"}},
		ServiceOptions{Database: &Database{Engine: "postgres"}, InitialSecrets: map[string]string{"POSTGRES_PASSWORD": "from-the-file"}, StackID: st.ID}, t0)
	if err != nil || db.Stack != "app" || db.Secrets["POSTGRES_PASSWORD"] != "from-the-file" {
		t.Fatalf("db %+v %v", db, err)
	}
	// Changed again, it keeps its password and its stack.
	db, _, err = s.PutService(ctx, "shop", "", db.Spec, ServiceOptions{InitialSecrets: map[string]string{"POSTGRES_PASSWORD": "other"}}, t0)
	if err != nil || db.Stack != "app" || db.Secrets["POSTGRES_PASSWORD"] != "from-the-file" {
		t.Fatalf("db changed %+v %v", db, err)
	}

	// Applied again: the same stack, updated.
	st2, err := s.PutStack(ctx, Stack{Project: "shop", Name: "app", Git: git, Content: "services: {a: {}}", Services: []string{"web"}}, t0.Add(time.Minute))
	if err != nil || st2.ID != st.ID || !st2.CreatedAt.Equal(t0) || !st2.AppliedAt.Equal(t0.Add(time.Minute)) {
		t.Fatalf("again %+v %v", st2, err)
	}
	got, err := s.GetStack(ctx, "shop", "", "app")
	if err != nil || got.Content != "services: {a: {}}" || !slices.Equal(got.Services, []string{"web"}) || len(got.Warnings) != 0 ||
		got.Git == nil || got.Git.Path != "deploy/compose.yaml" {
		t.Fatalf("get %+v %v", got, err)
	}

	// Found by a push to its branch, in any case of the repository.
	for _, c := range []struct {
		project, repo, branch string
		want                  int
	}{
		{"", "https://github.com/ACME/shop.git", "main", 1},
		{"shop", "https://github.com/acme/shop.git", "main", 1},
		{"other", "https://github.com/acme/shop.git", "main", 0},
		{"", "https://github.com/acme/shop.git", "dev", 0},
	} {
		if got, err := s.StacksForPush(ctx, c.project, c.repo, c.branch); err != nil || len(got) != c.want {
			t.Errorf("%+v: %d stacks, %v", c, len(got), err)
		}
	}
	if list, err := s.ListStacks(ctx, "shop", ""); err != nil || len(list) != 1 {
		t.Fatalf("list %v %v", list, err)
	}

	// Removing the stack keeps its services.
	if err := s.DeleteStack(ctx, "shop", "", "app"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetStack(ctx, "shop", "", "app"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted stack: %v", err)
	}
	db, err = s.GetService(ctx, "shop", "", "db")
	if err != nil || db.Stack != "" || db.Database == nil {
		t.Fatalf("db after the stack %+v %v", db, err)
	}

	if _, err := s.PutStack(ctx, Stack{Project: "shop", Name: "Bad_Name"}, t0); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad name: %v", err)
	}
}

func TestStackGitNormalized(t *testing.T) {
	g, err := StackGit{Repository: "https://github.com/a/b", Path: "./deploy/compose.yaml"}.Normalized()
	if err != nil || g.Branch != "main" || g.Path != "deploy/compose.yaml" || g.Dir() != "deploy" || g.Repository != "https://github.com/a/b.git" {
		t.Fatalf("%+v %v", g, err)
	}
	if g, _ := (StackGit{Repository: "https://github.com/a/b"}).Normalized(); g.Dir() != "" {
		t.Fatalf("root dir %q", g.Dir())
	}
	for _, bad := range []StackGit{{Repository: "http://x/y"}, {Repository: "https://github.com/a/b", Path: "../x.yaml"}, {Repository: "https://github.com/a/b", Path: "deploy/"}} {
		if _, err := bad.Normalized(); err == nil {
			t.Errorf("%+v accepted", bad)
		}
	}
}
