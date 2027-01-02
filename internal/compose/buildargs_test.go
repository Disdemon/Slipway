package compose

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/Disdemon/DokForge/internal/state"
)

const buildsFile = `
services:
  web:
    build:
      context: .
      args:
        - PUBLIC_URL=https://example.com
        - SAME
        - LATER
        - LOG=debug
      secrets:
        - npm_token
        - source: sentry
          target: SENTRY_AUTH
        - cert
    environment:
      SAME: "1"
      LOG: info
secrets:
  npm_token:
    environment: NPM_TOKEN
  sentry:
    environment: SENTRY
  cert:
    file: ./cert.pem
`

func TestBuildArgsAndSecrets(t *testing.T) {
	f, err := Load([]byte(buildsFile), map[string]string{})
	if err != nil {
		t.Fatal(err)
	}
	plans, warnings := Translate(f, Source{Repository: "https://github.com/acme/web.git", Branch: "main"})
	if len(plans) != 1 {
		t.Fatalf("plans %+v", plans)
	}
	p := plans[0]
	wantEnv := map[string]string{"PUBLIC_URL": "https://example.com", "SAME": "1", "LOG": "info"}
	if !maps.Equal(p.Spec.Env, wantEnv) {
		t.Errorf("env %v", p.Spec.Env)
	}
	wantVars := map[string]state.BuildScope{
		"PUBLIC_URL": state.ScopeBuildOnly, "SAME": state.ScopeBuild, "LATER": state.ScopeBuildOnly, "LOG": state.ScopeBuild,
		"npm_token": state.ScopeBuildOnly, "SENTRY_AUTH": state.ScopeBuildOnly,
	}
	if !maps.Equal(p.BuildVars, wantVars) {
		t.Errorf("build vars %v", p.BuildVars)
	}
	if !slices.Equal(p.NeedsSecrets, []string{"npm_token", "SENTRY_AUTH"}) {
		t.Errorf("needs %v", p.NeedsSecrets)
	}
	for _, want := range []string{"LATER has no value", "LOG differs", "build.secrets cert is left out"} {
		if !slices.ContainsFunc(warnings, func(w string) bool { return strings.Contains(w, want) }) {
			t.Errorf("no warning %q in %q", want, warnings)
		}
	}
}
