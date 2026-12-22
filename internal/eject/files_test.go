package eject

import (
	"testing"

	"go.yaml.in/yaml/v3"

	"github.com/Disdemon/Slipway/internal/state"
	"github.com/Disdemon/Slipway/internal/workload"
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
