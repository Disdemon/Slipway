package workload

import (
	"reflect"
	"strings"
	"testing"
)

func fullContainer() *Container {
	return &Container{WorkDir: "/app/", Hostname: "mail.example.com",
		Hosts:  map[string]string{"Host.Docker.Internal": HostGateway, "ldap": "10.0.0.5"},
		Limits: map[string]Limit{"nofile": {Soft: 1024, Hard: 65536}, "memlock": {Soft: -1, Hard: -1}}, NoNewPrivileges: true,
		DropCapabilities: []string{"all", "CAP_CHOWN"}, KeepCapabilities: []string{"cap_setuid", "CHOWN", "SETUID"}}
}

func TestContainerSettings(t *testing.T) {
	plain, s := valid(), valid()
	s.Container = &Container{}
	if s.Hash() != plain.Hash() {
		t.Error("empty settings replace the container")
	}
	s.Container = fullContainer()
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
	if s.Hash() == plain.Hash() {
		t.Error("settings do not replace the container")
	}
	got := FromProto(s.Proto())
	if got.Hash() != s.Hash() || !reflect.DeepEqual(got.Container, s.Container.Clone()) {
		t.Errorf("round trip: %+v", got.Container)
	}
	want := &Container{WorkDir: "/app", Hostname: "mail.example.com", Hosts: map[string]string{"host.docker.internal": HostGateway, "ldap": "10.0.0.5"},
		Limits: s.Container.Limits, NoNewPrivileges: true, DropCapabilities: []string{"ALL"}, KeepCapabilities: []string{"CHOWN", "SETUID"}}
	if c := s.Container.Clone(); !reflect.DeepEqual(c, want) {
		t.Errorf("normalized: %+v", c)
	}
	if lines := strings.Join(s.Container.Lines(), "; "); lines != "starts in /app; calls itself mail.example.com; host.docker.internal is its server; ldap is 10.0.0.5; "+
		"memlock up to -1; nofile up to 1024:65536; no new privileges; without any special rights but CHOWN, SETUID" {
		t.Error(lines)
	}
}

func TestBadContainerSettings(t *testing.T) {
	for want, c := range map[string]Container{
		"must start with /":                {WorkDir: "app"},
		"must be letters":                  {Hostname: "a_b"},
		"is not a host name":               {Hosts: map[string]string{"a b": "10.0.0.1"}},
		"must be an IP address":            {Hosts: map[string]string{"db": "db.example.com"}},
		"must be one of core":              {Limits: map[string]Limit{"rtprio": {Soft: 1, Hard: 1}}},
		"the first number must be at most": {Limits: map[string]Limit{"nofile": {Soft: 5, Hard: 4}}},
		"-1 is no limit":                   {Limits: map[string]Limit{"nofile": {Soft: -1, Hard: 4}}},
		"more rights than other":           {DropCapabilities: []string{"ALL"}, KeepCapabilities: []string{"NET_ADMIN"}},
		"cannot be dropped":                {DropCapabilities: []string{"SYS_ADMIN"}},
		"drop ALL":                         {KeepCapabilities: []string{"CHOWN"}},
	} {
		s := valid()
		s.Container = &c
		if err := s.Validate(); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%+v: %v, want %q", c, err, want)
		}
	}
	for _, bad := range []string{"", "a", "1:", "1:2:3"} {
		if l, err := ParseLimit(bad); err == nil {
			t.Errorf("ParseLimit(%q) = %v", bad, l)
		}
	}
}
