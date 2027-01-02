package reconcile

import (
	"context"
	"slices"
	"testing"

	"github.com/Disdemon/DokForge/internal/cron"
	"github.com/Disdemon/DokForge/internal/docker"
	"github.com/Disdemon/DokForge/internal/workload"
)

const (
	railpackImage = "web:railpack"
	shellImage    = "web:bash" // ENTRYPOINT ["/bin/bash", "-c"] in a Dockerfile
	plainImage    = "web:plain"
)

func (h *harness) images() {
	rt := h.preDeploy()
	bash := []string{"/bin/bash", "-c"}
	rt.entrypoints = map[string][]string{railpackImage: bash, shellImage: bash}
	rt.envs = map[string][]string{railpackImage: {"PATH=/bin", "RAILPACK_BUILT_AT=1767000000"}, shellImage: {"PATH=/bin"}}
}

func TestCommandFor(t *testing.T) {
	h := newHarness()
	h.images()
	for _, c := range []struct {
		name          string
		command, want []string
	}{
		{"none", nil, nil},
		{"words", cron.Argv("npm run worker"), []string{"npm run worker"}},
		{"shell syntax", cron.Argv("npm run build && npm start"), []string{"npm run build && npm start"}},
		{"variable", cron.Argv("serve -p $PORT"), []string{"serve -p $PORT"}},
		{"assignment", cron.Argv("NODE_ENV=test node x.js"), []string{"NODE_ENV=test node x.js"}},
		{"arguments that need quotes", []string{"echo", "it's $HOME", "", "a=b"}, []string{`echo 'it'\''s $HOME' '' 'a=b'`}},
		{"another shell", []string{"/bin/sh", "-ec", "a; b"}, []string{"/bin/sh -ec 'a; b'"}},
		// How people got around it before.
		{"one word", []string{"npm run worker"}, []string{"npm run worker"}},
		{"a script and its arguments", []string{`exec "$0" "$@"`, "npm", "run", "worker"}, []string{`exec "$0" "$@"`, "npm", "run", "worker"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := h.w.CommandFor(context.Background(), docker.ContainerConfig{Image: railpackImage}, c.command)
			if err != nil || !slices.Equal(got, c.want) {
				t.Errorf("on a Railpack image: %q %v, want %q", got, err, c.want)
			}
			for _, cfg := range []docker.ContainerConfig{{Image: shellImage}, {Image: plainImage}, {Image: railpackImage, Entrypoint: []string{"/bin/bash", "-c"}}} {
				if got, err := h.w.CommandFor(context.Background(), cfg, c.command); err != nil || !slices.Equal(got, c.command) {
					t.Errorf("%+v got %q %v, want it as it is", cfg, got, err)
				}
			}
		})
	}
}

// A start command runs whole on an image Railpack built. A container made
// before that was mended stays: nothing restarts when the agent is upgraded.
func TestStartCommandOnARailpackImage(t *testing.T) {
	h := newHarness()
	spec := workload.Spec{Name: "web", Image: railpackImage, Command: []string{"npm", "run", "worker"}}
	h.set(1, spec)
	if err := h.pass(t); err != nil { // this runtime inspects no images
		t.Fatal(err)
	}
	old := h.only(t)
	if !slices.Equal(old.cfg.Cmd, spec.Command) {
		t.Fatalf("command %q", old.cfg.Cmd)
	}
	h.images()
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	if h.only(t).ID != old.ID {
		t.Fatal("the running container was replaced")
	}

	spec.Env = map[string]string{"A": "1"}
	h.set(2, spec)
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	if c := h.only(t); c.ID == old.ID || !slices.Equal(c.cfg.Cmd, []string{"npm run worker"}) {
		t.Fatalf("after a deploy, command %q", c.cfg.Cmd)
	}
}

// only is the one container there is.
func (h *harness) only(t *testing.T) *fakeContainer {
	t.Helper()
	h.rt.mu.Lock()
	defer h.rt.mu.Unlock()
	if len(h.rt.containers) != 1 {
		t.Fatalf("%d containers", len(h.rt.containers))
	}
	for _, c := range h.rt.containers {
		return c
	}
	return nil
}
