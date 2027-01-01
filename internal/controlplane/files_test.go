package controlplane

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/workload"
)

func TestConfigFiles(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	cp := newControlPlane(t, func() time.Time { return now })
	ctx := context.Background()
	enroll(t, cp, now, "n1")
	put := func(spec workload.Spec, opts state.ServiceOptions) {
		t.Helper()
		if _, err := cp.PutService(ctx, "default", "", spec, opts); err != nil {
			t.Fatal(err)
		}
	}
	put(workload.Spec{Name: "web", Image: "app:1", Env: map[string]string{"A": "1", "FILE_ETC_APP_CONF": "mine"}}, state.ServiceOptions{})
	set := func(name string, f state.FileChange) (ServiceView, error) {
		return cp.SetFile(ctx, "default", "", name, f)
	}
	must := func(v ServiceView, err error) ServiceView {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}

	v := must(set("web", state.FileChange{Path: "/etc/app.conf", Content: "url ${{web.A}}\n"}))
	if f := v.Spec.Files; len(f) != 1 || f[0].Variable != "FILE_ETC_APP_CONF_2" || v.Spec.Env["FILE_ETC_APP_CONF"] != "mine" {
		t.Fatalf("files %+v, env %v", f, v.Spec.Env)
	}
	given := func() workload.Spec {
		t.Helper()
		_, services, err := cp.store.NodeServices(ctx, "n1")
		if err != nil || len(services) == 0 {
			t.Fatal(err)
		}
		return workload.FromProto(services[0].Workload().Proto())
	}
	w := given()
	if w.Env["FILE_ETC_APP_CONF_2"] != "url 1\n" || w.ContainerEnv()["A"] != "1" || w.MissingFile() != nil {
		t.Errorf("the server gets %+v", w)
	}
	if _, ok := w.ContainerEnv()["FILE_ETC_APP_CONF_2"]; ok {
		t.Error("the app gets the file as a variable too")
	}
	hash := w.Hash()

	// New content is a new deploy, and a secret one is never shown.
	v = must(set("web", state.FileChange{Path: "/etc/app.conf", Content: "token", Secret: true}))
	if _, shown := v.Spec.Env["FILE_ETC_APP_CONF_2"]; shown || len(v.SecretKeys) != 1 || v.Deploy.Number != 3 {
		t.Errorf("env %v, secrets %v, deploy %d", v.Spec.Env, v.SecretKeys, v.Deploy.Number)
	}
	if w := given(); w.Hash() == hash || w.Env["FILE_ETC_APP_CONF_2"] != "token" {
		t.Errorf("the server gets %+v", w)
	}

	// The content cannot go while the file is there.
	if _, err := cp.SetEnv(ctx, "default", "", "web", state.EnvChange{Secrets: map[string]*string{"FILE_ETC_APP_CONF_2": nil}}); !errors.Is(err, ErrInvalidArgument) || !strings.Contains(err.Error(), "/etc/app.conf") {
		t.Errorf("removing the content: %v", err)
	}

	for _, bad := range []state.FileChange{
		{Path: "etc/app.conf"}, {Path: "/"}, {Path: "/etc/"}, {Path: "/etc/../x"}, {Path: "/proc/x"},
		{Path: "/x", Content: "a\x00b"}, {Path: "/x", Content: strings.Repeat("a", workload.MaxFileBytes+1)},
	} {
		if _, err := set("web", bad); !errors.Is(err, ErrInvalidArgument) {
			t.Errorf("%q: %v", bad.Path, err)
		}
	}

	// A copy gets the file but no secret: it says what to set, and other
	// changes still go through.
	if _, err := cp.CreateEnvironment(ctx, "default", "staging", "production"); err != nil {
		t.Fatal(err)
	}
	copied := must(cp.ChangeSettings(ctx, "default", "staging", "web", state.SettingsChange{Command: &[]string{"run"}}))
	if len(copied.Spec.Files) != 1 {
		t.Fatalf("the copy has %+v", copied.Spec.Files)
	}
	if err := copied.Workload().MissingFile(); err == nil || !strings.Contains(err.Error(), "FILE_ETC_APP_CONF_2") {
		t.Errorf("the copy: %v", err)
	}

	v = must(cp.RemoveFile(ctx, "default", "", "web", "/etc/app.conf"))
	if len(v.Spec.Files)+len(v.SecretKeys) != 0 || len(v.Spec.Env) != 2 {
		t.Errorf("after removing: %+v, secrets %v", v.Spec, v.SecretKeys)
	}
	if _, err := cp.RemoveFile(ctx, "default", "", "web", "/etc/app.conf"); !errors.Is(err, ErrNotFound) {
		t.Errorf("removing it again: %v", err)
	}
	put(workload.Spec{Name: "db"}, state.ServiceOptions{Database: &state.Database{Engine: "postgres"}})
	if _, err := set("db", state.FileChange{Path: "/x"}); !errors.Is(err, ErrInvalidArgument) {
		t.Errorf("a database: %v", err)
	}
}

// An agent that would leave the files out gets no new version that has some.
func TestConfigFilesOldAgent(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	cp, subs := predeployCluster(t, &now, []string{"n1"})
	ctx := context.Background()
	cp.hub.unsubscribe(subs["n1"], now)
	cp.hub.subscribe("n1", now, true, true, true, false, true, true, true, true, true, true)
	putWeb(t, cp, "plain", "app:1", nil)
	if _, err := cp.PutService(ctx, "shop", "", workload.Spec{Name: "web", Image: "app:1", Env: map[string]string{"CONF": "x"},
		Files: []workload.File{{Path: "/etc/app.conf", Variable: "CONF"}}}, state.ServiceOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := given(t, cp, "n1"); len(got) != 1 {
		t.Errorf("an old agent is given %v", got)
	}
	svc, err := cp.store.GetService(ctx, "shop", "", "web")
	if err != nil {
		t.Fatal(err)
	}
	if svc.Deploy.Status != state.DeployFailed || !strings.Contains(svc.Deploy.Message, "too old for config files") {
		t.Errorf("the deploy is %s: %s", svc.Deploy.Status, svc.Deploy.Message)
	}
}

// Nor one that runs as someone else, or starts another program.
func TestEntrypointOldAgent(t *testing.T) {
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	cp, subs := predeployCluster(t, &now, []string{"n1"})
	ctx := context.Background()
	cp.hub.unsubscribe(subs["n1"], now)
	cp.hub.subscribe("n1", now, true, true, true, true, true, true, true, true, false, true)
	putWeb(t, cp, "plain", "app:1", nil)
	if _, err := cp.PutService(ctx, "shop", "", workload.Spec{Name: "web", Image: "app:1", User: "1000"}, state.ServiceOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := given(t, cp, "n1"); len(got) != 1 {
		t.Errorf("an old agent is given %v", got)
	}
	svc, err := cp.store.GetService(ctx, "shop", "", "web")
	if err != nil {
		t.Fatal(err)
	}
	if svc.Deploy.Status != state.DeployFailed || !strings.Contains(svc.Deploy.Message, "too old for an entrypoint or user") {
		t.Errorf("the deploy is %s: %s", svc.Deploy.Status, svc.Deploy.Message)
	}
}

// Nor one with container settings.
func TestContainerSettingsOldAgent(t *testing.T) {
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	cp, _ := predeployCluster(t, &now, []string{"n1"})
	ctx := context.Background()
	cp.hub.appliesContainer("n1", false)
	put := func(name string) state.Service {
		t.Helper()
		if _, err := cp.PutService(ctx, "shop", "", workload.Spec{Name: name, Image: "app:1", Container: &workload.Container{WorkDir: "/app"}}, state.ServiceOptions{}); err != nil {
			t.Fatal(err)
		}
		_ = given(t, cp, "n1")
		svc, err := cp.store.GetService(ctx, "shop", "", name)
		if err != nil {
			t.Fatal(err)
		}
		return svc
	}
	if svc := put("web"); svc.Deploy.Status != state.DeployFailed || !strings.Contains(svc.Deploy.Message, "too old for container settings") {
		t.Errorf("the deploy is %s: %s", svc.Deploy.Status, svc.Deploy.Message)
	}
	cp.hub.appliesContainer("n1", true)
	if svc := put("api"); svc.Deploy.Status == state.DeployFailed {
		t.Errorf("a new agent refused it: %s", svc.Deploy.Message)
	}
}

// Nor one that asks for its old version to stop first, which the agent would
// run beside the new one.
func TestStopFirstOldAgent(t *testing.T) {
	now := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	cp, _ := predeployCluster(t, &now, []string{"n1"})
	ctx := context.Background()
	cp.hub.stopsFirst("n1", false)
	put := func(name string, volumes ...workload.Volume) state.Service {
		t.Helper()
		if _, err := cp.PutService(ctx, "shop", "", workload.Spec{Name: name, Image: "app:1", StopFirst: true, Volumes: volumes}, state.ServiceOptions{}); err != nil {
			t.Fatal(err)
		}
		_ = given(t, cp, "n1")
		svc, err := cp.store.GetService(ctx, "shop", "", name)
		if err != nil {
			t.Fatal(err)
		}
		return svc
	}
	if svc := put("bot"); svc.Deploy.Status != state.DeployFailed || !strings.Contains(svc.Deploy.Message, "too old for stopping the old version") {
		t.Errorf("the deploy is %s: %s", svc.Deploy.Status, svc.Deploy.Message)
	}
	// Every agent stops one with files first.
	if svc := put("files", workload.Volume{Name: "data", Path: "/data"}); svc.Deploy.Status == state.DeployFailed {
		t.Errorf("refused for nothing: %s", svc.Deploy.Message)
	}
	cp.hub.stopsFirst("n1", true)
	if svc := put("worker"); svc.Deploy.Status == state.DeployFailed {
		t.Errorf("a new agent refused it: %s", svc.Deploy.Message)
	}
}

// Nor a restart, for which it would keep the container it has.
func TestRestartOldAgent(t *testing.T) {
	now := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	cp, _ := predeployCluster(t, &now, []string{"n1"})
	ctx := context.Background()
	cp.hub.restarts("n1", false)
	restart := func(name string) state.Service {
		t.Helper()
		if _, err := cp.PutService(ctx, "shop", "", workload.Spec{Name: name, Image: "app:1"}, state.ServiceOptions{}); err != nil {
			t.Fatal(err)
		}
		if _, err := cp.Redeploy(ctx, "shop", "", name); err != nil {
			t.Fatal(err)
		}
		_ = given(t, cp, "n1")
		svc, err := cp.store.GetService(ctx, "shop", "", name)
		if err != nil {
			t.Fatal(err)
		}
		return svc
	}
	if svc := restart("web"); svc.Deploy.Status != state.DeployFailed || !strings.Contains(svc.Deploy.Message, "too old for restarting a service") {
		t.Errorf("the restart is %s: %s", svc.Deploy.Status, svc.Deploy.Message)
	}
	cp.hub.restarts("n1", true)
	svc := restart("api")
	if svc.Deploy.Status != state.DeployPending {
		t.Errorf("a new agent refused it: %s", svc.Deploy.Message)
	}
	// The container from before it does not count as the restart.
	report := func(hash string) state.DeployStatus {
		t.Helper()
		agent := &agentService{cp: cp}
		if _, err := agent.ReportStatus(context.WithValue(ctx, nodeIDKey{}, "n1"), &agentv1.ReportStatusRequest{Workloads: []*agentv1.WorkloadStatus{{
			Name: svc.WorkloadName(), State: agentv1.WorkloadState_WORKLOAD_STATE_RUNNING, SpecHash: hash}}}); err != nil {
			t.Fatal(err)
		}
		got, err := cp.store.GetService(ctx, "shop", "", "api")
		if err != nil {
			t.Fatal(err)
		}
		return got.Deploy.Status
	}
	w := svc.Workload()
	old := w
	old.Restarted = 0
	if got := report(old.Hash()); got != state.DeployPending {
		t.Errorf("with the old container the restart is %s", got)
	}
	if got := report(w.Hash()); got != state.DeploySucceeded {
		t.Errorf("with the new one it is %s", got)
	}
}

// Nor a website without a container, whose image it would run.
func TestSiteOldAgent(t *testing.T) {
	now := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	cp, _ := predeployCluster(t, &now, []string{"n1"})
	ctx := context.Background()
	put := func(name string) (state.Service, map[string]*agentv1.Workload) {
		t.Helper()
		if _, err := cp.PutService(ctx, "shop", "", workload.Spec{Name: name, Image: "app:1", Site: &workload.Site{Folder: "/site"}}, state.ServiceOptions{}); err != nil {
			t.Fatal(err)
		}
		got := given(t, cp, "n1")
		svc, err := cp.store.GetService(ctx, "shop", "", name)
		if err != nil {
			t.Fatal(err)
		}
		return svc, got
	}
	cp.hub.servesSites("n1", false)
	if svc, got := put("old"); svc.Deploy.Status != state.DeployFailed || !strings.Contains(svc.Deploy.Message, "too old for websites without a container") || len(got) != 0 {
		t.Errorf("the deploy is %s: %s, and the agent gets %v", svc.Deploy.Status, svc.Deploy.Message, got)
	}
	cp.hub.servesSites("n1", true)
	svc, got := put("web")
	if svc.Deploy.Status == state.DeployFailed || got["shop-web"].GetSite().GetFolder() != "/site" || got["shop-web"].GetSite().GetFallback() != workload.SiteNotFound {
		t.Errorf("a new agent: %s, %v", svc.Deploy.Message, got)
	}
}

func TestFoundSiteFromAnAgent(t *testing.T) {
	for _, c := range []struct {
		in   *agentv1.FoundSite
		want bool
	}{
		{nil, false}, {&agentv1.FoundSite{Folder: "/app/dist", Assets: "assets"}, true}, {&agentv1.FoundSite{Folder: "dist"}, false},
		{&agentv1.FoundSite{Folder: "/"}, false}, {&agentv1.FoundSite{Folder: "/app", Assets: "../x"}, false}, {&agentv1.FoundSite{Folder: "/app", Assets: "{env.HOME}"}, false},
	} {
		if got := foundSite(c.in); (got != nil) != c.want {
			t.Errorf("%v is %+v", c.in, got)
		}
	}
}
