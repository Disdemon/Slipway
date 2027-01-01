package workload

import (
	"slices"
	"strings"
	"testing"
)

func valid() Spec {
	return Spec{
		Name:    "web",
		Image:   "nginx:1.27",
		Env:     map[string]string{"A": "1", "B": "2"},
		Ports:   []Port{{HostPort: 8080, ContainerPort: 80}},
		Volumes: []Volume{{Name: "web-data", Path: "/data"}},
	}
}

func TestValidateAcceptsGoodSpec(t *testing.T) {
	if err := valid().Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestValidateRejects(t *testing.T) {
	cases := map[string]func(*Spec){
		"uppercase name":   func(s *Spec) { s.Name = "Web" },
		"empty image":      func(s *Spec) { s.Image = "" },
		"image with space": func(s *Spec) { s.Image = "nginx latest" },
		"env with =":       func(s *Spec) { s.Env = map[string]string{"A=B": "x"} },
		"port 0":           func(s *Spec) { s.Ports = []Port{{HostPort: 0, ContainerPort: 80}} },
		"bad protocol":     func(s *Spec) { s.Ports = []Port{{HostPort: 1, ContainerPort: 1, Protocol: "sctp"}} },
		"bad host ip":      func(s *Spec) { s.Ports = []Port{{HostPort: 1, ContainerPort: 1, HostIP: "nope"}} },
		"relative path":    func(s *Spec) { s.Volumes = []Volume{{Name: "v", Path: "data"}} },
		"root path":        func(s *Spec) { s.Volumes = []Volume{{Name: "v", Path: "/"}} },
		"unclean path":     func(s *Spec) { s.Volumes = []Volume{{Name: "v", Path: "/a/../etc"}} },
		"bad volume name":  func(s *Spec) { s.Volumes = []Volume{{Name: "../x", Path: "/x"}} },
		"tiny memory":      func(s *Spec) { s.MemoryBytes = 1024 },
		"negative cpu":     func(s *Spec) { s.CPUMillis = -1 },
	}
	for name, mutate := range cases {
		s := valid()
		mutate(&s)
		if err := s.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestValidateSetPortClash(t *testing.T) {
	a := valid()
	b := valid()
	b.Name = "api"
	if err := ValidateSet([]Spec{a, b}); err == nil || !strings.Contains(err.Error(), "8080/tcp") {
		t.Fatalf("err = %v, want a port clash", err)
	}
	b.Ports = []Port{{HostPort: 8080, ContainerPort: 80, Protocol: "udp"}}
	if err := ValidateSet([]Spec{a, b}); err != nil {
		t.Fatalf("tcp and udp on one port: %v", err)
	}
	b.Name = "web"
	b.Ports = nil
	if err := ValidateSet([]Spec{a, b}); err == nil {
		t.Fatal("duplicate names accepted")
	}
}

func TestHashIgnoresDefaultsAndOrderOfMaps(t *testing.T) {
	a := valid()
	b := valid()
	b.Image = "nginx:1.27"
	b.Ports[0].Protocol = "tcp"
	b.Env = map[string]string{"B": "2", "A": "1"}
	if a.Hash() != b.Hash() {
		t.Fatal("equivalent specs hash differently")
	}

	c := valid()
	c.Env["A"] = "changed"
	if a.Hash() == c.Hash() {
		t.Fatal("changed env did not change the hash")
	}

	d := valid()
	d.Image = "nginx"
	e := valid()
	e.Image = "nginx:latest"
	if d.Hash() != e.Hash() {
		t.Fatal("nginx and nginx:latest hash differently")
	}
}

func TestNormalizeImage(t *testing.T) {
	for in, want := range map[string]string{
		"nginx":                          "nginx:latest",
		"nginx:1.27":                     "nginx:1.27",
		"localhost:5000/app":             "localhost:5000/app:latest",
		"localhost:5000/app:v2":          "localhost:5000/app:v2",
		"ghcr.io/org/app@sha256:abcdef0": "ghcr.io/org/app@sha256:abcdef0",
	} {
		if got := NormalizeImage(in); got != want {
			t.Errorf("NormalizeImage(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestProtoRoundTrip(t *testing.T) {
	s := valid()
	s.Command = []string{"nginx", "-g", "daemon off;"}
	s.Ports = append(s.Ports, Port{HostPort: 53, ContainerPort: 53, Protocol: "udp", HostIP: "127.0.0.1"})
	s.MemoryBytes = 64 << 20
	s.CPUMillis = 500
	s.Restarted = 7
	if s.Hash() == valid().Hash() {
		t.Fatal("a restart does not change the hash")
	}
	if got := FromProto(s.Proto()); got.Hash() != s.Hash() || got.Restarted != 7 {
		t.Fatalf("round trip changed the spec:\n got %+v\nwant %+v", got, s)
	}
}

func TestHealthCheck(t *testing.T) {
	s := valid()
	s.Health = &HealthCheck{Path: "/healthz", Port: 8080, TimeoutSeconds: 30}
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
	if s.HealthTimeout() != 30 || valid().HealthTimeout() != DefaultHealthTimeout {
		t.Fatalf("timeouts %d, %d", s.HealthTimeout(), valid().HealthTimeout())
	}
	if got := FromProto(s.Proto()); got.Hash() != s.Hash() || *got.Health != *s.Health {
		t.Fatalf("round trip lost the health check: %+v", got.Health)
	}
	// A health check changes the spec; an empty one does not.
	if s.Hash() == valid().Hash() {
		t.Fatal("health check does not change the hash")
	}
	empty := valid()
	empty.Health = &HealthCheck{}
	if empty.Hash() != valid().Hash() {
		t.Fatal("an empty health check changes the hash")
	}
	for _, h := range []HealthCheck{
		{Path: "healthz"}, {Path: "/a b"}, {Port: 70000}, {TimeoutSeconds: -1}, {TimeoutSeconds: 601},
	} {
		s.Health = &h
		if err := s.Validate(); err == nil || !strings.Contains(err.Error(), "health check") {
			t.Errorf("%+v: err = %v", h, err)
		}
	}
}

func TestPreDeploy(t *testing.T) {
	s := valid()
	s.PreDeploy = &PreDeploy{Command: "npm run migrate", TimeoutSeconds: 120}
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
	if s.PreDeployTimeout() != 120 || valid().PreDeployTimeout() != DefaultPreDeployTimeout {
		t.Fatalf("timeouts %d, %d", s.PreDeployTimeout(), valid().PreDeployTimeout())
	}
	if got := FromProto(s.Proto()); got.Hash() != s.Hash() || *got.PreDeploy != *s.PreDeploy {
		t.Fatalf("round trip lost the command: %+v", got.PreDeploy)
	}
	// The command changes nothing about the containers that serve, so it is
	// not part of the hash: changing it replaces none, and an agent that does
	// not know it computes the same one.
	if s.Hash() != valid().Hash() || s.Normalized().PreDeploy == nil {
		t.Fatal("the command changes the hash, or hashing dropped it")
	}
	empty := valid()
	empty.PreDeploy = &PreDeploy{}
	if empty.Normalized().PreDeploy != nil {
		t.Fatal("an empty command stayed")
	}
	for _, p := range []PreDeploy{
		{Command: "  "}, {TimeoutSeconds: 30}, {Command: "a\x00b"}, {Command: strings.Repeat("a", 5000)},
		{Command: "x", TimeoutSeconds: -1}, {Command: "x", TimeoutSeconds: MaxPreDeployTimeout + 1},
	} {
		s.PreDeploy = &p
		if err := s.Validate(); err == nil || !strings.Contains(err.Error(), "pre-deploy") {
			t.Errorf("%.30q %d: err = %v", p.Command, p.TimeoutSeconds, err)
		}
	}
}

func TestEntrypointAndUser(t *testing.T) {
	s := Spec{Name: "web", Image: "app:1"}
	plain := s.Hash()
	s.Entrypoint = []string{}
	if s.Hash() != plain {
		t.Error("an empty entrypoint changes the hash")
	}
	s.Entrypoint, s.User = []string{"/run"}, "app:app"
	if s.Hash() == plain || s.Validate() != nil {
		t.Errorf("hash unchanged, or %v", s.Validate())
	}
	if got := FromProto(s.Proto()); got.User != s.User || !slices.Equal(got.Entrypoint, s.Entrypoint) {
		t.Errorf("round trip %+v", got)
	}
	for _, user := range []string{"a b", ":1", "a:", "-u", "a:b:c", "$X"} {
		if (Spec{Name: "web", Image: "app:1", User: user}).Validate() == nil {
			t.Errorf("user %q is accepted", user)
		}
	}
	// A job runs through a wrapper, and not in place of a script.
	for _, c := range []struct {
		entrypoint []string
		kept       bool
	}{
		{[]string{"docker/entrypoints/rails.sh"}, true},
		{[]string{"/bin/bash", "-c"}, true},
		{[]string{"tini", "--"}, true},
		{[]string{"sh", "-c", "sleep 5; serve"}, false},
		{[]string{"/bin/sh", "-ec", "serve"}, false},
	} {
		if got := (Spec{Entrypoint: c.entrypoint}).JobEntrypoint(); (len(got) > 0) != c.kept {
			t.Errorf("%q gives %q", c.entrypoint, got)
		}
	}
}

// Whether the old container stops first travels to the agent, and changing it
// replaces no container.
func TestStopFirst(t *testing.T) {
	s := Spec{Name: "bot", Image: "bot:1"}
	if s.StopsFirst() {
		t.Error("nothing asks for it")
	}
	hash := s.Hash()
	s.StopFirst = true
	if !s.StopsFirst() || !FromProto(s.Proto()).StopFirst {
		t.Error("it got lost")
	}
	if s.Hash() != hash {
		t.Error("the setting alone replaces the container")
	}
	for _, s := range []Spec{{Ports: []Port{{HostPort: 80, ContainerPort: 80}}}, {Volumes: []Volume{{Name: "data", Path: "/data"}}}} {
		if !s.StopsFirst() {
			t.Errorf("two would share %+v", s)
		}
	}
}

func TestNobodyGetsTheProxysVolume(t *testing.T) {
	if got := DockerVolumeName("proxy-data"); got == ProxyVolume || got != "dokforge-app.proxy-data" {
		t.Errorf("a service gets %s", got)
	}
	if got := DockerVolumeName("shop-data"); got != "dokforge-shop-data" {
		t.Errorf("got %s", got)
	}
}
