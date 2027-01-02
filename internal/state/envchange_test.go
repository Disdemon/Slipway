package state

import (
	"errors"
	"maps"
	"strings"
	"testing"

	"github.com/Disdemon/DokForge/internal/workload"
)

// Two people who change different variables both keep what they typed.
func TestChangeEnvKeepsTheRest(t *testing.T) {
	s := openStore(t)
	enroll(t, s, "n1", t0)
	if _, err := s.CreateProject(ctx, "shop", t0); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.PutService(ctx, "shop", "", workload.Spec{Name: "web", Image: "nginx", Env: map[string]string{"A": "1", "OLD": "x"}}, ServiceOptions{}, t0); err != nil {
		t.Fatal(err)
	}
	set := func(ch EnvChange) Service {
		t.Helper()
		svc, _, err := s.SetEnv(ctx, "shop", "", "web", ch, t0)
		if err != nil {
			t.Fatal(err)
		}
		return svc
	}
	set(EnvChange{ChangeEnv: map[string]*string{"THEIRS": strPtr("2")}})
	svc := set(EnvChange{ChangeEnv: map[string]*string{"MINE": strPtr("3"), "OLD": nil, "NEVER": nil}})
	if want := map[string]string{"A": "1", "THEIRS": "2", "MINE": "3"}; !maps.Equal(svc.Spec.Env, want) {
		t.Fatalf("env %v, want %v", svc.Spec.Env, want)
	}
	// A variable becomes a secret, and back, in one change.
	svc = set(EnvChange{ChangeEnv: map[string]*string{"A": nil}, Secrets: map[string]*string{"A": strPtr("s")}})
	if _, plain := svc.Spec.Env["A"]; plain || svc.Secrets["A"] != "s" {
		t.Fatalf("to a secret: %v %v", svc.Spec.Env, svc.SecretKeys)
	}
	svc = set(EnvChange{ChangeEnv: map[string]*string{"A": strPtr("1")}, Secrets: map[string]*string{"A": nil}})
	if svc.Spec.Env["A"] != "1" || len(svc.SecretKeys) != 0 {
		t.Fatalf("and back: %v %v", svc.Spec.Env, svc.SecretKeys)
	}

	for _, ch := range []EnvChange{{Env: map[string]string{"REGION": "eu"}}, {ChangeEnv: map[string]*string{"ZONE": strPtr("b")}}} {
		if _, _, err := s.SetShared(ctx, "shop", "", ch, t0); err != nil {
			t.Fatal(err)
		}
	}
	if v, err := s.GetShared(ctx, "shop", ""); err != nil || !maps.Equal(v.Env, map[string]string{"REGION": "eu", "ZONE": "b"}) {
		t.Fatalf("shared %v %v", v.Env, err)
	}
}

func TestPutServiceNew(t *testing.T) {
	s := openStore(t)
	enroll(t, s, "n1", t0)
	if _, err := s.CreateProject(ctx, "shop", t0); err != nil {
		t.Fatal(err)
	}
	create := func(image string) error {
		_, _, err := s.PutService(ctx, "shop", "", workload.Spec{Name: "api", Image: image}, ServiceOptions{New: true}, t0)
		return err
	}
	if err := create("theirs:1"); err != nil {
		t.Fatal(err)
	}
	if err := create("mine:1"); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "already") {
		t.Fatalf("a taken name: %v", err)
	}
	if svc, err := s.GetService(ctx, "shop", "", "api"); err != nil || svc.Spec.Image != "theirs:1" {
		t.Fatalf("the first one: %s %v", svc.Spec.Image, err)
	}
}
