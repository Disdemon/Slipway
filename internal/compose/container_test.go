package compose

import (
	"reflect"
	"strings"
	"testing"

	"github.com/Disdemon/DokForge/internal/workload"
)

func TestContainerSettings(t *testing.T) {
	f, err := Load([]byte(`
services:
  app:
    image: example/app:1
    working_dir: /srv/app
    hostname: app-1
    extra_hosts: ["host.docker.internal:host-gateway", "ldap=10.0.0.5"]
    ulimits: {nofile: {soft: 1024, hard: 65536}, nproc: 4096}
    security_opt: ["no-new-privileges:true"]
    cap_add: [SETUID]
    cap_drop: [ALL]
  plain:
    image: example/app:1
    cap_add: [CHOWN]
    cap_drop: [SYS_ADMIN]
    security_opt: ["no-new-privileges=false"]
    links: [app, "app:app"]
  power:
    image: example/app:1
    cap_add: [NET_ADMIN]
    security_opt: ["seccomp:unconfined"]
    dns: 192.168.1.1
    links: ["app:other"]
    ulimits: {rtprio: 99}
    extra_hosts: {db: not-an-address}
    working_dir: srv
`), nil)
	if err != nil {
		t.Fatal(err)
	}
	plans, warnings := Translate(f, Source{})
	by := map[string]*workload.Container{}
	for _, p := range plans {
		by[p.Name] = p.Spec.Container
	}
	want := &workload.Container{WorkDir: "/srv/app", Hostname: "app-1", Hosts: map[string]string{"host.docker.internal": "host-gateway", "ldap": "10.0.0.5"},
		Limits: map[string]workload.Limit{"nofile": {Soft: 1024, Hard: 65536}, "nproc": {Soft: 4096, Hard: 4096}}, NoNewPrivileges: true,
		DropCapabilities: []string{"ALL"}, KeepCapabilities: []string{"SETUID"}}
	if !reflect.DeepEqual(by["app"].Clone(), want) {
		t.Errorf("app: %+v", by["app"])
	}
	// What every container has or lacks changes nothing.
	if c := by["plain"].Clone(); c != nil {
		t.Errorf("plain: %+v", c)
	}
	if c := by["power"].Clone(); c != nil {
		t.Errorf("power: %+v", c)
	}
	var said []string
	for _, w := range warnings {
		said = append(said, w)
	}
	all := strings.Join(said, "\n")
	for _, w := range []string{"cap_add", "seccomp:unconfined", "192.168.1.1", "app:other", "rtprio", "not-an-address", "must start with /"} {
		if !strings.Contains(all, w) {
			t.Errorf("nothing said of %s in\n%s", w, all)
		}
	}
	if strings.Contains(all, "plain") {
		t.Errorf("said of plain:\n%s", all)
	}
}
