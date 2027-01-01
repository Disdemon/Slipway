package state

import (
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Disdemon/DokForge/internal/workload"
)

func TestSecretStore(t *testing.T) {
	s := openStore(t)
	enroll(t, s, "n1", t0)
	if _, err := s.CreateProject(ctx, "shop", t0); err != nil {
		t.Fatal(err)
	}
	put := func(name string, env map[string]string) error {
		_, _, err := s.PutService(ctx, "shop", "", workload.Spec{Name: name, Image: "acme/" + name + ":1", Env: env}, ServiceOptions{}, t0)
		return err
	}
	set := func(ch EnvChange) (SharedVariables, error) {
		out, _, err := s.SetShared(ctx, "shop", "", ch, t0)
		return out, err
	}
	web := func() Service {
		t.Helper()
		svc, err := s.GetService(ctx, "shop", "", "web")
		if err != nil {
			t.Fatal(err)
		}
		return svc
	}
	left := func(v SharedVariables) map[string]string {
		out := map[string]string{}
		for _, l := range v.Store.LeftOut {
			out[l.Name] = l.Why
		}
		return out
	}
	if _, err := set(EnvChange{Env: map[string]string{"REGION": "eu"}, Secrets: map[string]*string{"OWN": strPtr("by hand")}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SecretStoreOf(ctx, "shop", ""); !errors.Is(err, ErrNotFound) {
		t.Errorf("no store yet: %v", err)
	}
	store := SecretStore{Kind: "infisical", Address: "https://app.infisical.com", ProjectID: "p", Environment: "prod", Path: "/", ClientID: "me"}
	found := map[string]string{"STRIPE": "first value", "SPARE": "x", "OWN": "theirs", "REGION": "us", "a-b": "x", "DOKFORGE_X": "x", "BIN": "a\x00b"}
	out, err := s.SetSecretStore(ctx, "shop", "", store, StoreCredentials{ClientSecret: "hush hush"}, found, t0)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(out.Shared.SecretKeys, []string{"OWN", "SPARE", "STRIPE"}) || !slices.Equal(out.Shared.Store.Names, []string{"SPARE", "STRIPE"}) {
		t.Errorf("after connecting: %+v %+v", out.Shared, out.Shared.Store)
	}
	if want := map[string]string{"OWN": LeftOutHere, "REGION": LeftOutHere, "a-b": LeftOutName, "DOKFORGE_X": LeftOutName, "BIN": LeftOutValue}; !maps.Equal(left(out.Shared), want) {
		t.Errorf("left out: %v", left(out.Shared))
	}
	var raw string
	if err := s.pool.QueryRow(ctx, "SELECT config::text || credentials::text || secrets::text || left_out::text FROM secret_stores").Scan(&raw); err != nil ||
		strings.Contains(raw, "hush") || strings.Contains(raw, "first value") {
		t.Errorf("stored as %s, %v", raw, err)
	}
	if err := put("web", map[string]string{"KEY": "${{shared.STRIPE}}", "O": "${{shared.OWN}}", "R": "${{shared.REGION}}"}); err != nil {
		t.Fatal(err)
	}
	if err := put("other", nil); err != nil {
		t.Fatal(err)
	}
	if env := web().Workload().Env; env["KEY"] != "first value" || env["O"] != "by hand" || env["R"] != "eu" {
		t.Fatalf("web gets %v", env)
	}
	// Changing something else by hand leaves the store's alone.
	if _, err := set(EnvChange{Secrets: map[string]*string{"MORE": strPtr("m")}}); err != nil {
		t.Fatal(err)
	}
	if err := s.pool.QueryRow(ctx, "SELECT shared_secrets::text FROM environments WHERE shared_secrets IS NOT NULL").Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if e, err := lookupEnvironment(ctx, s.pool, "shop", ""); err != nil {
		t.Fatal(err)
	} else if live, err := s.loadShared(ctx, s.pool, e.id); err != nil || !slices.Equal(sortedKeys(live.ownShared()), []string{"MORE", "OWN"}) {
		t.Errorf("set by hand: %v, %v", sortedKeys(live.ownShared()), err)
	}

	sync := func(found map[string]string, at time.Time) StoreSync {
		t.Helper()
		out, err := s.SyncSecretStore(ctx, "shop", "", store, found, at)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	// Nothing new deploys nothing.
	if out := sync(found, t0.Add(time.Minute)); len(out.Names) != 0 || web().Deploy.Number != 1 || !out.Shared.Store.SyncedAt.Equal(t0.Add(time.Minute)) || !out.Shared.Store.ChangedAt.Equal(t0) {
		t.Errorf("nothing new: %v %+v", out.Names, out.Shared.Store)
	}
	// A new value deploys what uses it, and only that.
	delete(found, "SPARE")
	found["STRIPE"], found["NEW"] = "second value", "n"
	if out := sync(found, t0); !slices.Equal(out.Names, []string{"NEW", "SPARE", "STRIPE"}) {
		t.Errorf("changed: %v", out.Names)
	}
	if w := web(); w.Workload().Env["KEY"] != "second value" || w.Deploy.Number != 2 || w.Deploy.Message != "secrets changed in Infisical" {
		t.Errorf("web after: %v %+v", w.Workload().Env, w.Deploy)
	}
	if o, err := s.GetService(ctx, "shop", "", "other"); err != nil || o.Deploy.Number != 1 {
		t.Errorf("other was deployed: %+v, %v", o.Deploy, err)
	}
	// One that is gone but in use stays, until nothing uses it.
	delete(found, "STRIPE")
	if out := sync(found, t0); len(out.Names) != 0 || left(out.Shared)["STRIPE"] != LeftOutGone || web().Deploy.Number != 2 {
		t.Errorf("gone but used: %v %v", out.Names, left(out.Shared))
	}
	if _, err := set(EnvChange{Secrets: map[string]*string{"STRIPE": nil}}); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "remove it there") {
		t.Errorf("removing the store's: %v", err)
	}
	// One's own value wins, and the store's is back without it.
	found["STRIPE"] = "third value"
	sync(found, t0)
	if v, err := set(EnvChange{Secrets: map[string]*string{"STRIPE": strPtr("mine")}}); err != nil || left(v)["STRIPE"] != LeftOutHere || web().Workload().Env["KEY"] != "mine" {
		t.Errorf("one's own: %v, %v", left(v), err)
	}
	if v, err := set(EnvChange{Env: map[string]string{}, Secrets: map[string]*string{"STRIPE": nil}}); err != nil || !slices.Contains(v.Store.Names, "STRIPE") || !slices.Contains(v.Store.Names, "REGION") {
		t.Errorf("back to the store's: %+v, %v", v.Store, err)
	}
	if env := web().Workload().Env; env["KEY"] != "third value" || env["R"] != "us" {
		t.Errorf("web gets %v", env)
	}

	// Failures are counted until it is read again, and it is only read as
	// what it is still connected to.
	if err := s.SecretStoreFailed(ctx, "shop", "", "too slow", t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	all, err := s.SecretStores(ctx)
	if err != nil || len(all) != 1 || all[0].Failures != 1 || all[0].Error != "too slow" || all[0].Credentials.ClientSecret != "hush hush" || !all[0].TriedAt.Equal(t0.Add(time.Hour)) {
		t.Errorf("stores: %+v, %v", all, err)
	}
	other := store
	other.Path = "/other"
	if _, err := s.SyncSecretStore(ctx, "shop", "", other, nil, t0); !errors.Is(err, ErrConflict) {
		t.Errorf("another store's secrets: %v", err)
	}
	if out := sync(found, t0); out.Shared.Store.Error != "" {
		t.Errorf("read again: %+v", out.Shared.Store)
	}

	// Copies do not get the store. Without it the secrets stay.
	if _, err := s.CreateEnvironment(ctx, "shop", "staging", DefaultEnvironment, t0); err != nil {
		t.Fatal(err)
	}
	if v, err := s.GetShared(ctx, "shop", "staging"); err != nil || v.Store != nil || len(v.SecretKeys) != 0 {
		t.Errorf("a copy: %+v, %v", v, err)
	}
	n := web().Deploy.Number
	if v, err := s.RemoveSecretStore(ctx, "shop", ""); err != nil || v.Store != nil || !slices.Contains(v.SecretKeys, "STRIPE") {
		t.Errorf("disconnected: %+v, %v", v, err)
	}
	if w := web(); w.Workload().Env["KEY"] != "third value" || w.Deploy.Number != n {
		t.Errorf("web without the store: %v #%d", w.Workload().Env, w.Deploy.Number)
	}
	if v, err := set(EnvChange{Secrets: map[string]*string{"NEW": nil}}); err != nil || slices.Contains(v.SecretKeys, "NEW") {
		t.Errorf("removing one after: %+v, %v", v, err)
	}
}
