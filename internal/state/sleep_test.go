package state

import (
	"errors"
	"strings"
	"testing"

	"github.com/Disdemon/DokForge/internal/workload"
)

func TestSleep(t *testing.T) {
	s := openStore(t)
	enroll(t, s, "n1", t0)
	if _, err := s.CreateProject(ctx, "shop", t0); err != nil {
		t.Fatal(err)
	}
	domain := func(host string) ServiceOptions { return ServiceOptions{Domains: []Domain{{Host: host}}} }
	web, _, err := s.PutService(ctx, "shop", "", workload.Spec{Name: "web", Image: "nginx"}, domain("shop.example.com"), t0)
	if err != nil {
		t.Fatal(err)
	}
	put(t, s, "shop", workload.Spec{Name: "worker", Image: "busybox"}, "")
	if _, _, err := s.PutService(ctx, "shop", "", workload.Spec{Name: "game", Image: "nginx",
		Ports: []workload.Port{{HostPort: 25565, ContainerPort: 25565}}}, domain("game.example.com"), t0); err != nil {
		t.Fatal(err)
	}

	for name, want := range map[string]string{"worker": "no domain", "game": "publishes a port"} {
		if _, _, err := s.SetSleep(ctx, "shop", "", name, 15, t0); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	for _, minutes := range []int{-1, 4, MaxSleepAfter + 1} {
		if _, _, err := s.SetSleep(ctx, "shop", "", "web", minutes, t0); !errors.Is(err, ErrInvalid) {
			t.Errorf("%d minutes: %v", minutes, err)
		}
	}
	gen := generation(t, s, "n1")
	svc, change, err := s.SetSleep(ctx, "shop", "", "web", 15, t0)
	if err != nil || svc.SleepAfter != 15 || len(change.Nodes) != 1 || generation(t, s, "n1") == gen {
		t.Fatalf("on: %+v %+v %v", svc.SleepAfter, change, err)
	}
	if svc.Deploy.Number != web.Deploy.Number {
		t.Error("it deployed")
	}
	if _, change, err := s.SetSleep(ctx, "shop", "", "web", 15, t0); err != nil || len(change.Nodes) != 0 {
		t.Errorf("the same again: %+v %v", change, err)
	}
	// A deploy keeps it, and copies have it.
	if svc, _, err = s.PutService(ctx, "shop", "", workload.Spec{Name: "web", Image: "nginx:2"}, domain("shop.example.com"), t0); err != nil || svc.SleepAfter != 15 {
		t.Fatalf("after a deploy: %d %v", svc.SleepAfter, err)
	}
	dup, err := s.DuplicateService(ctx, "shop", "", "web", "web2", t0)
	if err != nil || dup.Service.SleepAfter != 15 || dup.Service.CannotSleep() == "" {
		t.Fatalf("duplicate: %+v %v", dup.Service, err)
	}
	if _, err := s.CreateEnvironment(ctx, "shop", "staging", "production", t0); err != nil {
		t.Fatal(err)
	}
	if svc, err = s.GetService(ctx, "shop", "staging", "web"); err != nil || svc.SleepAfter != 15 {
		t.Fatalf("staging: %d %v", svc.SleepAfter, err)
	}
	// With several replicas it stays awake, and the setting waits.
	if svc, _, err = s.ScaleService(ctx, "shop", "", "web", 2, t0); err != nil || svc.SleepAfter != 15 || svc.CannotSleep() == "" {
		t.Fatalf("scaled: %+v %v", svc.SleepAfter, err)
	}
	if svc, _, err = s.SetSleep(ctx, "shop", "", "web", 0, t0); err != nil || svc.SleepAfter != 0 {
		t.Fatalf("off: %d %v", svc.SleepAfter, err)
	}
}
