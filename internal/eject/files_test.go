package eject

import (
	"fmt"
	"maps"
	"reflect"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"

	"github.com/Disdemon/DokForge/internal/compose"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/workload"
)

func TestEjectFiles(t *testing.T) {
	out, err := Eject(Input{Project: "shop", Services: []state.Service{{Project: "shop", Name: "web",
		Spec: workload.Spec{Name: "web", Image: "app:1", Env: map[string]string{"A": "1", "CONF": "price $5\n"},
			Files: []workload.File{{Path: "/etc/app.conf", Variable: "CONF"}, {Path: "/run/key", Variable: "KEY"}}},
		SecretKeys: []string{"KEY"}, Secrets: map[string]string{"KEY": "hunter2"}}}})
	if err != nil {
		t.Fatal(err)
	}
	var cf composeFile
	if err := yaml.Unmarshal([]byte(out.Files["docker-compose.yml"]), &cf); err != nil {
		t.Fatal(err)
	}
	web := cf.Services["web"]
	if len(web.Configs) != 2 || web.Configs[0] != (composeSecretRef{Source: "web-file-1", Target: "/etc/app.conf"}) ||
		cf.Configs["web-file-1"].Content != "price $$5\n" || cf.Configs["web-file-2"].Content != "${WEB_KEY}" {
		t.Errorf("configs:\n%s", out.Files["docker-compose.yml"])
	}
	if web.Environment["A"] != "1" || web.Environment["CONF"] != "" || web.Environment["KEY"] != "" {
		t.Errorf("environment: %v", web.Environment)
	}
}

// Services that share a volume still do.
func TestEjectSharedVolume(t *testing.T) {
	spec := func(name string) state.Service {
		return state.Service{Project: "shop", Name: name, Spec: workload.Spec{Name: name, Image: "app:1", Entrypoint: []string{"/run"}, User: "1000",
			Volumes: []workload.Volume{{Name: "uploads", Path: "/" + name}}}}
	}
	out, err := Eject(Input{Project: "shop", Services: []state.Service{spec("web"), spec("worker")}})
	if err != nil {
		t.Fatal(err)
	}
	cf := string(out.Files["docker-compose.yml"])
	for _, want := range []string{"web-uploads:/web", "web-uploads:/worker", "- /run", `user: "1000"`} {
		if !strings.Contains(cf, want) {
			t.Errorf("no %s in\n%s", want, cf)
		}
	}
	if strings.Contains(cf, "worker-uploads") {
		t.Errorf("two volumes in\n%s", cf)
	}
}

func TestEjectRunOnce(t *testing.T) {
	svc := func(name string, once *workload.Once, waitFor ...string) state.Service {
		return state.Service{Project: "shop", Name: name, Spec: workload.Spec{Name: name, Image: "app:1", Once: once, WaitFor: waitFor}}
	}
	out, err := Eject(Input{Project: "shop", Services: []state.Service{svc("web", nil, "setup", "cache", "gone"), svc("setup", &workload.Once{Retries: 2}, "cache"),
		svc("fill", &workload.Once{}), svc("cache", nil)}})
	if err != nil {
		t.Fatal(err)
	}
	// Read back, it is what it was.
	f, err := compose.Load([]byte(out.Files["docker-compose.yml"]), nil)
	if err != nil {
		t.Fatal(err)
	}
	plans, _ := compose.Translate(f, compose.Source{})
	got := map[string]string{}
	for _, p := range plans {
		got[p.Name] = fmt.Sprintf("%v %v", p.Spec.Once, p.Spec.WaitFor)
	}
	want := map[string]string{"web": "<nil> [setup]", "setup": "&{2 0} [cache]", "fill": "&{0 0} []", "cache": "<nil> []"}
	if !maps.Equal(got, want) {
		t.Errorf("got %v from\n%s", got, out.Files["docker-compose.yml"])
	}
}

func TestEjectContainerSettings(t *testing.T) {
	want := &workload.Container{WorkDir: "/app", Hostname: "mail", Hosts: map[string]string{"h": workload.HostGateway}, Limits: map[string]workload.Limit{"nofile": {Soft: 1024, Hard: 65536}},
		NoNewPrivileges: true, DropCapabilities: []string{"ALL"}, KeepCapabilities: []string{"CHOWN"}}
	out, err := Eject(Input{Project: "shop", Services: []state.Service{{Project: "shop", Name: "web", Spec: workload.Spec{Name: "web", Image: "app:1", Container: want}}}})
	if err != nil {
		t.Fatal(err)
	}
	f, err := compose.Load([]byte(out.Files["docker-compose.yml"]), nil)
	if err != nil {
		t.Fatal(err)
	}
	plans, _ := compose.Translate(f, compose.Source{})
	if got := plans[0].Spec.Container.Clone(); !reflect.DeepEqual(got, want) {
		t.Errorf("read back as %+v from\n%s", got, out.Files["docker-compose.yml"])
	}
}
