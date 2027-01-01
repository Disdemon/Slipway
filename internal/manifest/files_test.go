package manifest

import (
	"reflect"
	"strings"
	"testing"

	"github.com/Disdemon/DokForge/internal/compose"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/workload"
)

func plansOf(t *testing.T, file string) []compose.Plan {
	t.Helper()
	m, err := Load([]byte(file))
	if err != nil {
		t.Fatalf("%v\n%s", err, file)
	}
	plans, _ := Translate(m, compose.Source{}, nil)
	if len(plans) != 1 {
		t.Fatalf("%d plans from\n%s", len(plans), file)
	}
	return plans
}

func TestFilesRoundTrip(t *testing.T) {
	spec := workload.Spec{Name: "web", Image: "nginx:1.27", Env: map[string]string{"NGINX_CONF": "server {\n\tlisten \"80\";\n}\n"},
		Files: []workload.File{{Path: "/etc/nginx/nginx.conf", Variable: "NGINX_CONF"}, {Path: "/run/key.pem", Variable: "KEY"}}}
	out := string(Export("shop", "", []state.Service{{Name: "web", Spec: spec, SecretKeys: []string{"KEY"}, Replicas: 1}}))
	plans := plansOf(t, out)
	if !reflect.DeepEqual(plans[0].Spec.Files, spec.Files) || plans[0].Spec.Env["NGINX_CONF"] != spec.Env["NGINX_CONF"] {
		t.Errorf("got %+v from\n%s", plans[0].Spec, out)
	}
	// Without the key the service keeps its files; an empty table removes them.
	if p := plansOf(t, "[services.web]\nimage = \"nginx\"\n"); p[0].Spec.Files != nil {
		t.Errorf("not named: %#v", p[0].Spec.Files)
	}
	if p := plansOf(t, "[services.web]\nimage = \"nginx\"\nfiles = {}\n"); p[0].Spec.Files == nil || len(p[0].Spec.Files) != 0 {
		t.Errorf("an empty table: %#v", p[0].Spec.Files)
	}
}

func TestEntrypointAndUserRoundTrip(t *testing.T) {
	spec := workload.Spec{Name: "web", Image: "app:1", Command: []string{"serve"}, Entrypoint: []string{"/bin/sh", "-c", "exec \"$@\""}, User: "app:1000"}
	out := string(Export("shop", "", []state.Service{{Name: "web", Spec: spec, Replicas: 1}}))
	if got := plansOf(t, out)[0].Spec; !reflect.DeepEqual(got.Entrypoint, spec.Entrypoint) || got.User != spec.User {
		t.Errorf("got %+v from\n%s", got, out)
	}
}

func TestRunOnceAndWaitForRoundTrip(t *testing.T) {
	spec := workload.Spec{Name: "web", Image: "app:1", Once: &workload.Once{Retries: 3, TimeoutSeconds: 1800}, WaitFor: []string{"db", "cache"}}
	out := string(Export("shop", "", []state.Service{{Name: "web", Spec: spec, Replicas: 1}}))
	if got := plansOf(t, out)[0].Spec; !reflect.DeepEqual(got.Normalized().WaitFor, spec.Normalized().WaitFor) || !reflect.DeepEqual(got.Once, spec.Once) {
		t.Errorf("got %+v %+v from\n%s", got.Once, got.WaitFor, out)
	}
	// Not named, both stay as they are; false and an empty list undo them.
	if p := plansOf(t, "[services.web]\nimage = \"nginx\"\n")[0]; p.KeepRunning || p.Spec.Once != nil || p.Spec.WaitFor != nil {
		t.Errorf("not named: %+v", p)
	}
	if p := plansOf(t, "[services.web]\nimage = \"nginx\"\nrun_once = false\nwait_for = []\n")[0]; !p.KeepRunning || p.Spec.WaitFor == nil {
		t.Errorf("undone: %+v", p)
	}
}

func TestContainerSettingsRoundTrip(t *testing.T) {
	spec := workload.Spec{Name: "web", Image: "app:1", Container: &workload.Container{WorkDir: "/app", Hostname: "mail", Hosts: map[string]string{"h": workload.HostGateway},
		Limits: map[string]workload.Limit{"nofile": {Soft: 1024, Hard: 65536}}, NoNewPrivileges: true, DropCapabilities: []string{"ALL"}, KeepCapabilities: []string{"CHOWN"}}}
	out := string(Export("shop", "", []state.Service{{Name: "web", Spec: spec, Replicas: 1}}))
	if got := plansOf(t, out)[0].Spec; !reflect.DeepEqual(got.Container.Clone(), spec.Container) {
		t.Errorf("got %+v from\n%s", got.Container, out)
	}
	for _, bad := range []string{"work_dir = \"app\"", "limits = { nofile = \"many\" }", "keep_capabilities = [\"NET_ADMIN\"]\ndrop_capabilities = [\"ALL\"]", "hosts = { a = \"b\" }"} {
		m, err := Load([]byte("[services.web]\nimage = \"nginx\"\n" + bad + "\n"))
		if err != nil {
			continue
		}
		plans, _ := Translate(m, compose.Source{}, nil)
		if plans[0].Spec.Validate() == nil {
			t.Errorf("took %s", bad)
		}
	}
}

func TestStopFirstRoundTrip(t *testing.T) {
	out := string(Export("shop", "", []state.Service{{Name: "bot", Spec: workload.Spec{Name: "bot", Image: "app:1", StopFirst: true}, Replicas: 1}}))
	if p := plansOf(t, out)[0]; !p.Spec.StopFirst || p.StartFirst {
		t.Errorf("got %+v from\n%s", p, out)
	}
	// Not named, it stays as it is; false turns it off.
	if p := plansOf(t, "[services.bot]\nimage = \"app:1\"\n")[0]; p.Spec.StopFirst || p.StartFirst {
		t.Errorf("not named: %+v", p)
	}
	if p := plansOf(t, "[services.bot]\nimage = \"app:1\"\nstop_first = false\n")[0]; p.Spec.StopFirst || !p.StartFirst {
		t.Errorf("turned off: %+v", p)
	}
}

func TestSiteRoundTrip(t *testing.T) {
	out := string(Export("shop", "", []state.Service{{Name: "web", Spec: workload.Spec{Name: "web", Image: "app:1",
		Site: &workload.Site{Folder: "dist", Fallback: "index", Found: &workload.FoundSite{Folder: "/x"}}}, Replicas: 1}}))
	if p := plansOf(t, out)[0]; p.Spec.Site == nil || *p.Spec.Site != (workload.Site{Folder: "dist", Fallback: "index"}) || p.RunContainer {
		t.Errorf("got %+v from\n%s", p.Spec.Site, out)
	}
	// Not named, it stays as it is; false turns it off.
	if p := plansOf(t, "[services.web]\nimage = \"app:1\"\n")[0]; p.Spec.Site != nil || p.RunContainer {
		t.Errorf("not named: %+v", p)
	}
	if p := plansOf(t, "[services.web]\nimage = \"app:1\"\nsite = false\n")[0]; p.Spec.Site != nil || !p.RunContainer {
		t.Errorf("turned off: %+v", p)
	}
	for text, want := range map[string]string{"site_folder = \"dist\"": "go with site = true", "site = true\nsite_fallback = \"home\"": "must be index or not_found"} {
		if _, err := Load([]byte("[services.web]\nimage = \"app:1\"\n" + text + "\n")); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", text, err)
		}
	}
}
