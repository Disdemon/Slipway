package controlplane

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/jointoken"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/state/statetest"
	"github.com/Disdemon/DokForge/internal/workload"
)

func TestRegistryLogins(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	digest := "sha256:" + strings.Repeat("3c", 32)
	password := "right"
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if user, got, _ := r.BasicAuth(); !strings.HasPrefix(r.URL.Path, "/v2/open/") && (user != "bot" || got != password) {
			w.Header().Set("Www-Authenticate", `Basic realm="Registry"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Docker-Content-Digest", digest)
	}))
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "https://")
	store := statetest.Open(t)
	cp, err := New(Config{
		DataDir: t.TempDir(), Hosts: []string{"127.0.0.1"}, AgentEndpoint: "panel.example.com:7443", RegistryHTTP: srv.Client(),
		ResolveBranch: func(context.Context, string, string, string) (string, error) { return strings.Repeat("1", 40), nil },
		Logger:        slog.New(slog.DiscardHandler), Now: func() time.Time { return now },
	}, store)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.AddJoinToken(ctx, state.JoinToken{ID: "tok", SecretHash: jointoken.HashSecret("s"), CreatedAt: now, ExpiresAt: now.Add(time.Hour), UsesLeft: 2}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"n1", "n2"} {
		if _, err := store.EnrollNode(ctx, "tok", "s", now, state.Node{ID: id, EnrolledAt: now, Hostname: "host-" + id}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := cp.SetBuilder(ctx, "n1", &state.BuilderSettings{}); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.CreateProject(ctx, "shop"); err != nil {
		t.Fatal(err)
	}
	put := func(node, name, image string) {
		t.Helper()
		if _, err := cp.PutService(ctx, "shop", "", workload.Spec{Name: name, Image: image}, state.ServiceOptions{PinnedNode: node}); err != nil {
			t.Fatal(err)
		}
	}
	put("n1", "web", host+"/acme/web:1")
	put("n1", "api", host+"/acme/api:1")
	put("n2", "proxy", "nginx:1")
	generation := func(id string) uint64 {
		n, _, err := store.NodeServices(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return n.Generation
	}

	// Nothing is saved that the registry does not accept, or that DokForge
	// could not check, unless told to.
	if _, err := cp.SaveRegistryLogin(ctx, RegistryLoginRequest{Address: host, Username: "bot", Password: "wr0ng"}); !errors.Is(err, ErrInvalidArgument) ||
		!strings.Contains(err.Error(), "does not accept") || strings.Contains(err.Error(), "wr0ng") {
		t.Fatalf("wrong password: %v", err)
	}
	away := RegistryLoginRequest{Address: "127.0.0.1:1/away", Username: "a", Password: "b"}
	if _, err := cp.SaveRegistryLogin(ctx, away); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("out of reach: %v", err)
	}
	if v, err := cp.RegistryLogins(ctx); err != nil || len(v.Logins) != 0 {
		t.Fatalf("saved %+v, %v", v, err)
	}
	away.Unchecked = true
	if _, err := cp.SaveRegistryLogin(ctx, away); err != nil {
		t.Fatalf("unchecked: %v", err)
	}
	before := generation("n1")
	l, err := cp.SaveRegistryLogin(ctx, RegistryLoginRequest{Address: "https://" + host + "/", Username: "bot", Password: "right"})
	if err != nil || l.Address != host || l.Services != 2 {
		t.Fatalf("save: %+v, %v", l, err)
	}
	if generation("n1") <= before {
		t.Fatal("the server is not told")
	}

	// A server gets only what its images need; its builds know there is more
	// to ask for.
	sent := func(id string) (string, *agentv1.DesiredState) {
		t.Helper()
		node, services, err := store.NodeServices(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		builds, err := store.ActiveBuilds(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		doc := desiredState(node, services, builds, nil, "")
		if err := cp.loginState(ctx, doc); err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, l := range doc.RegistryLogins {
			out = append(out, l.GetAddress()+" "+l.GetUsername()+" "+l.GetPassword())
		}
		return strings.Join(out, ", "), doc
	}
	if got, _ := sent("n1"); got != host+" bot right" {
		t.Fatalf("n1 got %q", got)
	}
	if got, _ := sent("n2"); got != "" {
		t.Fatalf("n2 got %q", got)
	}
	if _, err := cp.PutService(ctx, "shop", "", workload.Spec{Name: "site"}, state.ServiceOptions{PinnedNode: "n1", Git: &state.GitSource{Repository: "https://github.com/acme/site.git", Branch: "main"}}); err != nil {
		t.Fatal(err)
	}
	_, doc := sent("n1")
	if len(doc.Builds) != 1 || !doc.Builds[0].GetRegistryLogins() {
		t.Fatalf("builds %v", doc.Builds)
	}
	agents := &agentService{cp: cp}
	ask := func(node string) (*agentv1.GetBuildSecretsResponse, error) {
		return agents.GetBuildSecrets(context.WithValue(ctx, nodeIDKey{}, node), &agentv1.GetBuildSecretsRequest{Workload: doc.Builds[0].GetWorkload(), Number: doc.Builds[0].GetNumber()})
	}
	// Both are on 127.0.0.1, but on different ports: two registries.
	if s, err := ask("n1"); err != nil || len(s.GetRegistryLogins()) != 2 {
		t.Fatalf("build secrets %v, %v", s.GetRegistryLogins(), err)
	}
	if _, err := ask("n2"); err == nil {
		t.Fatal("a server gets the sign-ins of another's build")
	}

	// A new password replaces the old one and deploys nothing.
	deploy := func() int {
		svc, err := store.GetService(ctx, "shop", "", "web")
		if err != nil {
			t.Fatal(err)
		}
		return svc.Deploy.Number
	}
	number := deploy()
	password = "newer"
	if _, err := cp.imageDigest(ctx, host+"/acme/web:1"); err == nil || strings.Contains(err.Error(), "right") {
		t.Fatalf("an old password: %v", err)
	}
	if got, err := cp.imageDigest(ctx, host+"/open/web:1"); err != nil || got != digest {
		t.Fatalf("a public image: %s, %v", got, err)
	}
	again, err := cp.SaveRegistryLogin(ctx, RegistryLoginRequest{Address: host, Username: "bot", Password: "newer"})
	if err != nil || again.ID != l.ID {
		t.Fatalf("replace: %+v, %v", again, err)
	}
	if got, _ := sent("n1"); got != host+" bot newer" || deploy() != number {
		t.Fatalf("n1 got %q, deploy %d", got, deploy())
	}
	if got, err := cp.imageDigest(ctx, host+"/acme/web:1"); err != nil || got != digest {
		t.Fatalf("digest %s, %v", got, err)
	}

	// Servers whose agent cannot use them are named.
	cp.hub.subscribe("n2", now, true, true, true, true, true, true, true, false, true, true)
	v, err := cp.RegistryLogins(ctx)
	if err != nil || len(v.Logins) != 2 || fmt.Sprint(v.OldServers) != "[host-n2]" {
		t.Fatalf("list %+v, %v", v, err)
	}

	if address, err := cp.DeleteRegistryLogin(ctx, l.ID); err != nil || address != host {
		t.Fatalf("delete: %s, %v", address, err)
	}
	if got, _ := sent("n1"); got != "" {
		t.Fatalf("n1 still gets %q", got)
	}
	if _, err := cp.DeleteRegistryLogin(ctx, l.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("delete again: %v", err)
	}
}

// A saved git token goes to the repository it was given for, and to no other,
// not even to look whether that one is there.
func TestGitTokenGoesNowhereElse(t *testing.T) {
	ctx := t.Context()
	now := time.Now()
	store := statetest.Open(t)
	asked := map[string]string{}
	cp, err := New(Config{
		DataDir: t.TempDir(), Hosts: []string{"127.0.0.1"}, AgentEndpoint: "panel.example.com:7443",
		ResolveBranch: func(_ context.Context, repo, _, token string) (string, error) {
			asked[repo] = token
			return strings.Repeat("1", 40), nil
		},
		Logger: slog.New(slog.DiscardHandler), Now: func() time.Time { return now },
	}, store)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.AddJoinToken(ctx, state.JoinToken{ID: "tok", SecretHash: jointoken.HashSecret("s"), CreatedAt: now, ExpiresAt: now.Add(time.Hour), UsesLeft: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.EnrollNode(ctx, "tok", "s", now, state.Node{ID: "n1", EnrolledAt: now, Hostname: "host-n1"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.SetBuilder(ctx, "n1", &state.BuilderSettings{}); err != nil {
		t.Fatal(err)
	}
	token := "ghp_x"
	put := func(repo, branch string, token *string) {
		t.Helper()
		if _, err := cp.PutService(ctx, "default", "", workload.Spec{Name: "web"},
			state.ServiceOptions{Git: &state.GitSource{Repository: repo, Branch: branch}, GitToken: token}); err != nil {
			t.Fatal(err)
		}
	}
	const mine, theirs = "https://git.example.com/acme/web.git", "https://evil.example/acme/web.git"
	put(mine, "main", &token)
	put(mine, "dev", nil)
	if asked[mine] != token {
		t.Errorf("another branch was asked for with %q", asked[mine])
	}
	put(theirs, "main", nil)
	if got, ok := asked[theirs]; !ok || got != "" {
		t.Errorf("another server got %q", got)
	}
}
