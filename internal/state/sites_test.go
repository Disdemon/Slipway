package state

import (
	"errors"
	"strings"
	"testing"

	"github.com/Disdemon/DokForge/internal/workload"
)

func TestSiteTakesWhatItsBuildFound(t *testing.T) {
	s := openStore(t)
	enroll(t, s, "n1", t0)
	if _, _, err := s.SetBuilder(ctx, "n1", &BuilderSettings{}); err != nil {
		t.Fatal(err)
	}
	svc, err := putGit(t, s, workload.Spec{Name: "web"}, GitSource{Repository: "https://github.com/acme/web"}, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	vite := &workload.FoundSite{Framework: "vite", Folder: "/app/dist", Assets: "assets", Index: true}
	build := func(number int, found *workload.FoundSite) Service {
		t.Helper()
		if _, _, err := s.QueueBuild(ctx, svc.ID, BuildRequest{Commit: sha1, Trigger: TriggerManual}, t0); err != nil {
			t.Fatal(err)
		}
		out, err := s.UpdateBuild(ctx, "n1", "default-web", number, BuildUpdate{Status: BuildSucceeded, Site: found}, t0)
		if err != nil || !out.Deployed {
			t.Fatalf("build %d: %+v %v", number, out, err)
		}
		finish(t, s, svc, out.Service.Deploy.Number, DeploySucceeded, "")
		return out.Service
	}
	// It says so before anyone asks for it.
	if got := build(1, vite); got.Spec.Site != nil || got.Build.Site == nil || *got.Build.Site != *vite {
		t.Fatalf("after a build: %+v %+v", got.Spec.Site, got.Build.Site)
	}
	if b, err := s.GetBuild(ctx, "default", "", "web", 1); err != nil || b.Site == nil || b.Site.Folder != "/app/dist" {
		t.Fatalf("the build: %+v %v", b, err)
	}
	on, _, err := s.ChangeSettings(ctx, "default", "", "web", SettingsChange{Site: &workload.Site{Folder: " "}}, t0)
	if err != nil || on.Deploy.Number != 2 || on.Spec.Site == nil || on.Spec.Site.Resolved().Folder != "/app/dist" || on.Spec.Site.Folder != "" {
		t.Fatalf("turned on: %+v %+v %v", on.Deploy, on.Spec.Site, err)
	}
	if why := on.CannotSleep(); !strings.Contains(why, "website") {
		t.Errorf("it may sleep: %q", why)
	}
	finish(t, s, svc, 2, DeploySucceeded, "")
	// Each version has its own, and one that has none says so.
	if got := build(2, &workload.FoundSite{Folder: "/app/build"}); got.Spec.Site.Resolved().Folder != "/app/build" {
		t.Errorf("a new version: %+v", got.Spec.Site.Resolved())
	}
	if got := build(3, nil); got.Spec.Site == nil || got.Spec.Site.Found != nil {
		t.Errorf("a version that is no website: %+v", got.Spec.Site)
	}
	back, _, err := s.Rollback(ctx, "default", "", "web", 2, t0)
	if err != nil || back.Spec.Site.Resolved().Folder != "/app/dist" {
		t.Errorf("back to the first: %+v %v", back.Spec.Site, err)
	}
	finish(t, s, svc, back.Deploy.Number, DeploySucceeded, "")
	deploys, err := s.ListDeploys(ctx, "default", "", "web", 10)
	if err != nil {
		t.Fatal(err)
	}
	changes := strings.Join(allChanges(deploys), "\n")
	for _, want := range []string{"served without a container", "website: files from /app/dist, unknown addresses show index.html"} {
		if !strings.Contains(changes, want) {
			t.Errorf("the changes do not say %q: %q", want, changes)
		}
	}

	if _, _, err := s.SetAutoscale(ctx, "default", "", "web", &Autoscale{Min: 1, Max: 3, CPUPercent: 70}, nil, t0); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "without a container") {
		t.Errorf("automatic scaling: %v", err)
	}
	ports := []workload.Port{{HostPort: 8080, ContainerPort: 80}}
	if _, _, err := s.ChangeSettings(ctx, "default", "", "web", SettingsChange{Ports: &ports}, t0); !errors.Is(err, ErrInvalid) {
		t.Errorf("a server port: %v", err)
	}
	off, _, err := s.ChangeSettings(ctx, "default", "", "web", SettingsChange{RunContainer: true}, t0)
	if err != nil || off.Spec.Site != nil {
		t.Errorf("turned off: %+v %v", off.Spec.Site, err)
	}
}

// allChanges are what each deploy says it changed.
func allChanges(deploys []Deploy) []string {
	var out []string
	for _, d := range deploys {
		out = append(out, strings.Join(d.Changes, "; "))
	}
	return out
}

// TestSiteIsNotScanned checks that holes in an image nothing runs of stop no
// deploy, and that such a deploy says nothing for one that does run it.
func TestSiteIsNotScanned(t *testing.T) {
	s := openStore(t)
	enroll(t, s, "n1", t0)
	if err := s.SetScanSettings(ctx, ScanSettings{Enabled: true, StopAt: SeverityCritical}, t0); err != nil {
		t.Fatal(err)
	}
	put := func(site *workload.Site) Service {
		t.Helper()
		svc, _, err := s.PutService(ctx, "default", "", workload.Spec{Name: "web", Image: "app:1", Site: site}, ServiceOptions{}, t0)
		if err != nil {
			t.Fatal(err)
		}
		return svc
	}
	svc := put(&workload.Site{Folder: "/site"})
	if svc.Deploy.Scan != "" {
		t.Errorf("its deploy waits: %q", svc.Deploy.Scan)
	}
	finish(t, s, svc, 1, DeploySucceeded, "")
	if due, err := s.DueScans(ctx, t0, t0); err != nil || len(due) != 0 {
		t.Errorf("due: %v %v", due, err)
	}
	if svc = put(nil); svc.Deploy.Scan != ScanWaiting {
		t.Errorf("the same image in a container does not wait: %q", svc.Deploy.Scan)
	}
}
