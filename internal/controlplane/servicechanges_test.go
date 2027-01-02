package controlplane

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Disdemon/DokForge/internal/jointoken"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/workload"
)

func enroll(t *testing.T, cp *ControlPlane, now time.Time, ids ...string) {
	t.Helper()
	ctx := context.Background()
	if err := cp.store.AddJoinToken(ctx, state.JoinToken{ID: "tok-" + ids[0], SecretHash: jointoken.HashSecret("s"), CreatedAt: now,
		ExpiresAt: now.Add(time.Hour), UsesLeft: len(ids)}); err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		if _, err := cp.store.EnrollNode(ctx, "tok-"+ids[0], "s", now, state.Node{ID: id, Hostname: id, EnrolledAt: now}); err != nil {
			t.Fatal(err)
		}
	}
}

// One change to a service at a time: each keeps everything else.
func TestChangeDomainsAndImage(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	cp := newControlPlane(t, func() time.Time { return now })
	ctx := context.Background()
	enroll(t, cp, now, "n1")
	if _, err := cp.PutService(ctx, "default", "", workload.Spec{Name: "web", Image: "app:1", Env: map[string]string{"A": "1"}},
		state.ServiceOptions{Domains: []state.Domain{{Host: "a.example.com", Port: 3000, Proxied: true}}}); err != nil {
		t.Fatal(err)
	}
	rules := state.EdgeRules{BasicAuth: []state.BasicAuthUser{{Username: "ada", Password: "correct horse battery"}}}
	if _, err := cp.SetDomainRules(ctx, "default", "a.example.com", rules); err != nil {
		t.Fatal(err)
	}
	v, err := cp.SetServiceDomain(ctx, "default", "", "web", state.Domain{Host: "B.example.com", Port: 8080})
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Domains) != 2 || v.Domains[1].Host != "b.example.com" || v.Domains[1].Port != 8080 {
		t.Fatalf("after adding: %+v", v.Domains)
	}
	if v, err = cp.SetServiceDomain(ctx, "default", "", "web", state.Domain{Host: "a.example.com", Port: 4000}); err != nil {
		t.Fatal(err)
	}
	if a := v.Domains[0]; a.Port != 4000 || !a.Proxied || a.Rules == nil || len(a.Rules.BasicAuth) != 1 {
		t.Fatalf("changing the port lost something: %+v", a)
	}
	if v, err = cp.SetImage(ctx, "default", "", "web", " app:2 "); err != nil {
		t.Fatal(err)
	}
	if v.Spec.Image != "app:2" || v.Spec.Env["A"] != "1" || len(v.Domains) != 2 || v.Deploy.Number < 2 {
		t.Fatalf("after changing the image: %+v deploy %d", v.Spec, v.Deploy.Number)
	}
	if v, err = cp.RemoveServiceDomain(ctx, "default", "", "web", "a.example.com"); err != nil || len(v.Domains) != 1 {
		t.Fatalf("after removing: %+v, %v", v.Domains, err)
	}
	if _, err := cp.RemoveServiceDomain(ctx, "default", "", "web", "a.example.com"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("removing it twice: %v", err)
	}
	for _, host := range []string{"", "nonsense", "https://a.example.com", "203.0.113.7"} {
		if _, err := cp.SetServiceDomain(ctx, "default", "", "web", state.Domain{Host: host}); !errors.Is(err, ErrInvalidArgument) {
			t.Errorf("domain %q: %v", host, err)
		}
	}
	if _, err := cp.SetImage(ctx, "default", "", "web", ""); !errors.Is(err, ErrInvalidArgument) {
		t.Errorf("no image: %v", err)
	}
}

func TestFreeDomain(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	cp := newControlPlane(t, func() time.Time { return now })
	ctx := context.Background()
	free := func(name, env string) FreeDomain {
		t.Helper()
		d, err := cp.FreeDomain(ctx, "default", env, name)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	if d := free("web", ""); d.Host != "" || d.Message == "" {
		t.Fatalf("with no servers: %+v", d)
	}
	enroll(t, cp, now, "n1")
	if d := free("web", ""); d.Host != "" || d.Message == "" || d.Server != "n1" {
		t.Fatalf("with no known address: %+v", d)
	}
	// dokd's own server is known by the name dokd advertises.
	key := "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAE="
	if _, err := cp.store.SetNodeMesh(ctx, "n1", key, "panel.example.com:51820", cp.mesh.MaxNodes()); err != nil {
		t.Fatal(err)
	}
	cp.outboundIP = func() string { return "203.0.113.7" }
	if d := free("web", ""); d.Host != "web-default.203-0-113-7.sslip.io" || d.Address != "203.0.113.7" {
		t.Fatalf("got %+v", d)
	}
	if d := free("web", "staging"); d.Host != "web-staging-default.203-0-113-7.sslip.io" {
		t.Fatalf("got %+v", d)
	}
	for _, private := range []string{"10.0.0.4", "100.70.1.2", ""} {
		cp.outboundIP = func() string { return private }
		if d := free("web", ""); d.Host != "" || d.Message == "" {
			t.Fatalf("behind %q: %+v", private, d)
		}
	}
	// With several servers, only a service that has one gets an address.
	enroll(t, cp, now, "n2")
	if _, err := cp.store.SetNodeMesh(ctx, "n2", "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAI=", "198.51.100.9:51820", cp.mesh.MaxNodes()); err != nil {
		t.Fatal(err)
	}
	if d := free("web", ""); d.Host != "" || d.Message == "" {
		t.Fatalf("which server? %+v", d)
	}
	if _, err := cp.PutService(ctx, "default", "", workload.Spec{Name: "web", Image: "app:1"}, state.ServiceOptions{PinnedNode: "n2"}); err != nil {
		t.Fatal(err)
	}
	if d := free("web", ""); d.Host != "web-default.198-51-100-9.sslip.io" || d.Server != "n2" {
		t.Fatalf("got %+v", d)
	}
}

func TestFreeHost(t *testing.T) {
	long := freeHost("a-project-with-quite-a-long-name-x", "staging", "a-service-with-a-very-long-name-", "203.0.113.7")
	if err := state.ValidateDomain(long); err != nil {
		t.Error(err)
	}
	if m := sslipRe.FindStringSubmatch("203-0-113-7.sslip.io"); m == nil || publicIPv4("203.0.113.7") == "" {
		t.Errorf("the address of an install without a domain: %v", m)
	}
}

// A change to how a service runs keeps what it leaves out, a zero value
// takes a setting away, and the data volumes of databases are off limits.
func TestChangeSettings(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	cp := newControlPlane(t, func() time.Time { return now })
	ctx := context.Background()
	enroll(t, cp, now, "n1", "n2")
	if _, err := cp.PutService(ctx, "default", "", workload.Spec{Name: "web", Image: "app:1", Env: map[string]string{"A": "1"}},
		state.ServiceOptions{Domains: []state.Domain{{Host: "a.example.com"}}}); err != nil {
		t.Fatal(err)
	}
	change := func(name string, ch state.SettingsChange) (ServiceView, error) {
		return cp.ChangeSettings(ctx, "default", "", name, ch)
	}
	must := func(ch state.SettingsChange) ServiceView {
		t.Helper()
		v, err := change("web", ch)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	data := []workload.Volume{{Name: "web-data", Path: "/data"}}
	memory, none := int64(512<<20), int64(0)
	must(state.SettingsChange{Volumes: &data})
	must(state.SettingsChange{MemoryBytes: &memory, Health: &workload.HealthCheck{Path: "/up"}})
	v := must(state.SettingsChange{Command: &[]string{"npm", "start"}, Ports: &[]workload.Port{{HostPort: 2222, ContainerPort: 22}}})
	if s := v.Spec; len(s.Volumes) != 1 || s.MemoryBytes != memory || s.Health.Path != "/up" || len(s.Command) != 2 || len(s.Ports) != 1 ||
		s.Env["A"] != "1" || s.Image != "app:1" || len(v.Domains) != 1 || v.Deploy.Number != 4 {
		t.Fatalf("got %+v, deploy %d", s, v.Deploy.Number)
	}
	v = must(state.SettingsChange{MemoryBytes: &none, Health: &workload.HealthCheck{}, Volumes: &[]workload.Volume{}, Command: &[]string{}})
	if s := v.Spec; len(s.Volumes) != 0 || s.MemoryBytes != 0 || s.Health != nil || len(s.Command) != 0 || len(s.Ports) != 1 {
		t.Fatalf("after clearing: %+v", s)
	}
	for _, bad := range []state.SettingsChange{
		{Volumes: &[]workload.Volume{{Name: "x", Path: "data"}}},
		{Volumes: &[]workload.Volume{{Name: "x", Path: "/"}}},
		{Ports: &[]workload.Port{{HostPort: 0, ContainerPort: 80}}},
		{Ports: &[]workload.Port{{HostPort: 443, ContainerPort: 80}}},
		{Health: &workload.HealthCheck{Path: "up"}},
	} {
		if _, err := change("web", bad); !errors.Is(err, ErrInvalidArgument) {
			t.Errorf("%+v: %v", bad, err)
		}
	}
	// Several copies cannot share a folder.
	if _, err := cp.ScaleService(ctx, "default", "", "web", 2); err != nil {
		t.Fatal(err)
	}
	if _, err := change("web", state.SettingsChange{Volumes: &data}); !errors.Is(err, ErrInvalidArgument) {
		t.Errorf("a volume with 2 replicas: %v", err)
	}
	if _, err := cp.PutService(ctx, "default", "", workload.Spec{Name: "db"},
		state.ServiceOptions{Database: &state.Database{Engine: "postgres"}}); err != nil {
		t.Fatal(err)
	}
	if v, err := change("db", state.SettingsChange{MemoryBytes: &memory}); err != nil || v.Spec.MemoryBytes != memory || len(v.Spec.Volumes) != 1 {
		t.Errorf("a database's memory: %+v, %v", v.Spec, err)
	}
	if _, err := change("db", state.SettingsChange{Volumes: &[]workload.Volume{}}); !errors.Is(err, ErrInvalidArgument) {
		t.Errorf("a database's volume: %v", err)
	}
}
