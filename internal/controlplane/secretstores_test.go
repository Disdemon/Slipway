package controlplane

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/workload"
)

func TestSecretStoreSync(t *testing.T) {
	now := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	value, reads, down := "one", 0, false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if down {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		if r.Method == http.MethodPost {
			var in map[string]string
			_ = json.NewDecoder(r.Body).Decode(&in)
			if in["clientSecret"] != "hush" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = io.WriteString(w, `{"accessToken":"t","expiresIn":2592000}`)
			return
		}
		reads++
		_, _ = io.WriteString(w, `{"secrets":[{"secretKey":"KEY","secretValue":"`+value+`"}]}`)
	}))
	defer srv.Close()
	cp := newControlPlane(t, func() time.Time { return now })
	ctx := context.Background()
	if _, err := cp.CreateProject(ctx, "shop"); err != nil {
		t.Fatal(err)
	}
	req := SetSecretStore{Address: srv.URL, ProjectID: "p", Environment: "prod", ClientID: "me", ClientSecret: "wrong"}
	if _, err := cp.SetSecretStore(ctx, "shop", "", req); !errors.Is(err, ErrInvalidArgument) || !strings.Contains(err.Error(), "refused") {
		t.Fatalf("a wrong secret: %v", err)
	}
	if v, err := cp.Shared(ctx, "shop", ""); err != nil || v.Store != nil {
		t.Fatalf("it was connected all the same: %+v, %v", v.Store, err)
	}
	req.ClientSecret = "hush"
	v, err := cp.SetSecretStore(ctx, "shop", "", req)
	if err != nil || v.Store == nil || len(v.Store.Names) != 1 || v.Store.Path != "/" {
		t.Fatalf("connected: %+v, %v", v.Store, err)
	}
	if _, err := cp.PutService(ctx, "shop", "", workload.Spec{Name: "web", Image: "web:1", Env: map[string]string{"KEY": "${{shared.KEY}}"}}, state.ServiceOptions{}); err != nil {
		t.Fatal(err)
	}
	// The saved secret serves the same address and identity, and no other.
	req.ClientSecret, req.Path = "", "/"
	if _, err := cp.SetSecretStore(ctx, "shop", "", req); err != nil {
		t.Errorf("with the saved secret: %v", err)
	}
	elsewhere := req
	elsewhere.Address = "http://127.0.0.1:1"
	if _, err := cp.SetSecretStore(ctx, "shop", "", elsewhere); err == nil || !strings.Contains(err.Error(), "client secret") {
		t.Errorf("the saved secret for another address: %v", err)
	}

	sweep := func() string {
		t.Helper()
		if err := cp.sweepSecretStores(ctx); err != nil {
			t.Fatal(err)
		}
		svc, err := cp.store.GetService(ctx, "shop", "", "web")
		if err != nil {
			t.Fatal(err)
		}
		return svc.Workload().Env["KEY"]
	}
	value, reads = "two", 0
	if got := sweep(); got != "one" || reads != 0 {
		t.Errorf("read before it was due: %s, %d", got, reads)
	}
	now = now.Add(StoreEvery)
	if got := sweep(); got != "two" || reads != 1 {
		t.Errorf("after five minutes: %s, %d", got, reads)
	}

	alerts := func() (out []state.Alert) {
		t.Helper()
		book, err := cp.ruleBook(ctx, "")
		if err != nil {
			t.Fatal(err)
		}
		if err := cp.secretStoreConditions(ctx, now, book, func(a state.Alert) { out = append(out, a) }); err != nil {
			t.Fatal(err)
		}
		return out
	}
	// While it does not answer the last values stay, it is asked less and
	// less often, and after half an hour somebody hears of it.
	down, value = true, "three"
	tries := []time.Duration{StoreEvery, 2 * StoreEvery, 4 * StoreEvery}
	for i, wait := range tries {
		now = now.Add(wait)
		if got := sweep(); got != "two" {
			t.Errorf("try %d: %s", i, got)
		}
		all, err := cp.store.SecretStores(ctx)
		if err != nil || all[0].Failures != i+1 || !strings.Contains(all[0].Error, "answered 502") {
			t.Errorf("try %d: %+v, %v", i, all, err)
		}
		if got := len(alerts()); got != 0 && i < 2 || got != 1 && i == 2 {
			t.Errorf("try %d: %d alerts", i, got)
		}
	}
	if _, err := cp.SyncSecretStore(ctx, "shop", ""); !errors.Is(err, ErrInvalidArgument) || !strings.Contains(err.Error(), "502") {
		t.Errorf("now, while it is down: %v", err)
	}
	down = false
	if v, err := cp.SyncSecretStore(ctx, "shop", ""); err != nil || v.Store.Error != "" || len(alerts()) != 0 {
		t.Errorf("now, once it is back: %+v, %v", v.Store, err)
	}
	if got := sweep(); got != "three" {
		t.Errorf("web gets %s", got)
	}
	log, err := cp.store.ListAudit(ctx, state.AuditFilter{Limit: 20})
	if err != nil || len(log) == 0 || log[0].Action != "secret_store.changed" || strings.Contains(string(log[0].Details), "three") || !strings.Contains(string(log[0].Details), "KEY") {
		t.Errorf("audit log: %+v, %v", log, err)
	}
}
