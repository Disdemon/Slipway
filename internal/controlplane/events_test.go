package controlplane

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/workload"
)

func next(t *testing.T, sub *Subscription) Event {
	t.Helper()
	select {
	case e := <-sub.C:
		return e
	case <-time.After(5 * time.Second):
		t.Fatal("no event")
		return Event{}
	}
}

func TestEnvRedeployAndEvents(t *testing.T) {
	cp := newControlPlane(t, nil)
	ctx := context.Background()
	sub := cp.Subscribe()
	defer sub.Close()

	if _, err := cp.PutService(ctx, "default", "", workload.Spec{Name: "web", Image: "nginx:1.27", Env: map[string]string{"A": "1"}},
		state.ServiceOptions{Domains: []state.Domain{{Host: "web.example.com", Port: 80}}}); err != nil {
		t.Fatal(err)
	}
	if e := next(t, sub); e != (Event{Kind: EventService, Project: "default", Environment: "production", Service: "web"}) {
		t.Fatalf("put: %+v", e)
	}

	v, err := cp.SetEnv(ctx, "default", "", "web", state.EnvChange{Env: map[string]string{"A": "2", "B": "x"}})
	if err != nil || v.Deploy.Number != 2 || v.Spec.Env["A"] != "2" || len(v.Domains) != 1 || v.Spec.Image != "nginx:1.27" {
		t.Fatalf("set env: %+v %v", v, err)
	}
	next(t, sub)
	// The same variables again change nothing.
	if v, _ := cp.SetEnv(ctx, "default", "", "web", state.EnvChange{Env: map[string]string{"B": "x", "A": "2"}}); v.Deploy.Number != 2 {
		t.Fatalf("unchanged env made deploy #%d", v.Deploy.Number)
	}
	next(t, sub)
	if _, err := cp.SetEnv(ctx, "default", "", "web", state.EnvChange{Env: map[string]string{"BAD=KEY": "1"}}); err == nil {
		t.Fatal("bad variable name accepted")
	}

	v, err = cp.Redeploy(ctx, "default", "", "web")
	if err != nil || v.Deploy.Number != 3 || v.Deploy.Message != "redeploy" || v.Spec.Env["B"] != "x" {
		t.Fatalf("redeploy: %+v %v", v.Deploy, err)
	}
	if e := next(t, sub); e.Service != "web" {
		t.Fatalf("redeploy event: %+v", e)
	}
	if _, err := cp.Redeploy(ctx, "default", "", "nope"); err == nil {
		t.Fatal("redeploy of a missing service")
	}
	got, err := cp.GetService(ctx, "default", "", "web")
	if err != nil || got.Deploy.Number != 3 {
		t.Fatalf("get: %+v %v", got, err)
	}
}

func TestBrokerDropsForSlowSubscribers(t *testing.T) {
	b := NewBroker()
	sub := b.Subscribe()
	for i := 0; i < 300; i++ {
		b.Publish(Event{Kind: EventNode})
	}
	if !sub.Dropped() || sub.Dropped() {
		t.Fatal("Dropped should report once")
	}
	sub.Close()
	b.Publish(Event{Kind: EventNode}) // no subscriber, no block
}

func TestSharedAndDuplicate(t *testing.T) {
	cp := newControlPlane(t, nil)
	ctx := context.Background()
	key := "k1"
	if _, err := cp.SetShared(ctx, "default", "", state.EnvChange{Secrets: map[string]*string{"KEY": &key}}); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.PutService(ctx, "default", "", workload.Spec{Name: "web", Image: "nginx", Env: map[string]string{"K": "${{shared.KEY}}"}}, state.ServiceOptions{}); err != nil {
		t.Fatal(err)
	}
	sub := cp.Subscribe()
	defer sub.Close()
	v, err := cp.DuplicateService(ctx, "default", "", "web", "web2")
	if err != nil || v.Name != "web2" || v.Deploy.Number != 1 || v.Workload().Env["K"] != "k1" {
		t.Fatalf("%+v %v", v, err)
	}
	if e := next(t, sub); e.Service != "web2" {
		t.Errorf("%+v", e)
	}
	// What an AI is sent must not have it.
	if got, err := cp.environmentSecrets(ctx, v.Service); err != nil || !slices.Contains(got, "k1") {
		t.Errorf("secrets to hide: %q %v", got, err)
	}
	if out, err := cp.Eject(ctx, "default", "", true); err != nil || !strings.Contains(out.Files[".env"], "SHARED_KEY='k1'") {
		t.Errorf("exported %q %v", out.Files[".env"], err)
	}
	if v, err := cp.Shared(ctx, "default", ""); err != nil || len(v.UsedBy["KEY"]) != 2 {
		t.Errorf("%+v %v", v, err)
	}
	if _, err := cp.DuplicateService(ctx, "default", "", "web", "web2"); !errors.Is(err, ErrConflict) {
		t.Errorf("twice: %v", err)
	}
	if _, err := cp.SetShared(ctx, "default", "", state.EnvChange{Secrets: map[string]*string{"KEY": nil}}); !errors.Is(err, ErrInvalidArgument) {
		t.Errorf("removing one that is used: %v", err)
	}
}
