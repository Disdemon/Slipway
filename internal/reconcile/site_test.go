package reconcile

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"path"
	"slices"
	"strings"
	"testing"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/docker"
	"github.com/Disdemon/DokForge/internal/sites"
	"github.com/Disdemon/DokForge/internal/workload"
)

// siteDocker is a fakeRuntime whose images hold websites: by folder, the text
// of their index.html, or -> and where the folder leads as a link.
type siteDocker struct {
	*fakeRuntime
	pages map[string]string
}

func (d *siteDocker) ImageWorkdir(context.Context, string) (string, error) { return "/app", nil }

func (d *siteDocker) ArchiveFrom(_ context.Context, id, folder string) (io.ReadCloser, error) {
	d.record("copy %s from %s", folder, id)
	page, ok := d.pages[d.containers[id].Image+folder]
	if !ok {
		return nil, docker.ErrNotFound
	}
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	if to, ok := strings.CutPrefix(page, "->"); ok {
		_ = tw.WriteHeader(&tar.Header{Name: path.Base(folder), Typeflag: tar.TypeSymlink, Linkname: to})
	} else {
		_ = tw.WriteHeader(&tar.Header{Name: path.Base(folder) + "/", Typeflag: tar.TypeDir})
		_ = tw.WriteHeader(&tar.Header{Name: path.Base(folder) + "/index.html", Typeflag: tar.TypeReg, Size: int64(len(page))})
		_, _ = tw.Write([]byte(page))
	}
	_ = tw.Close()
	return io.NopCloser(&buf), nil
}

type siteHarness struct {
	*testing.T
	d        *siteDocker
	w        *Workloads
	desired  Desired
	switches int
	report   *agentv1.ReportStatusRequest
}

func newSiteHarness(t *testing.T) *siteHarness {
	h := &siteHarness{T: t, d: &siteDocker{fakeRuntime: newFakeRuntime(), pages: map[string]string{
		"site:1/app/dist": "one", "site:2/app/dist": "two", "link:1/app/dist": "->build/client", "link:1/app/build/client": "linked",
	}}}
	h.d.networks["none"] = true // Docker always has it
	h.w = &Workloads{Runtime: h.d, NodeID: "node1", Desired: func() Desired { return h.desired }, Log: slog.New(slog.DiscardHandler),
		Sites: &sites.Store{Dir: t.TempDir()}, ProbeInterval: time.Millisecond, MinUptime: time.Millisecond}
	h.w.OnStatus = func(r *agentv1.ReportStatusRequest) { h.report = r }
	h.w.OnSwitch = func(context.Context) error { h.switches++; return nil }
	return h
}

func (h *siteHarness) deploy(number uint64, spec workload.Spec) *agentv1.WorkloadStatus {
	h.Helper()
	spec.Name = "web"
	h.desired = Desired{Known: true, Workloads: []workload.Spec{spec}, Deploys: map[string]uint64{"web": number}}
	return h.pass()
}

func (h *siteHarness) pass() *agentv1.WorkloadStatus {
	h.Helper()
	h.d.calls, h.switches = nil, 0
	_ = h.w.Reconcile(context.Background())
	return h.report.GetWorkloads()[0]
}

func siteSpec(image string) workload.Spec {
	return workload.Spec{Image: image, Site: &workload.Site{Folder: "dist"}}
}

func (h *siteHarness) wantSite(st *agentv1.WorkloadStatus, spec workload.Spec) {
	h.Helper()
	spec.Name = "web"
	if st.GetState() != agentv1.WorkloadState_WORKLOAD_STATE_RUNNING || st.GetSpecHash() != spec.Hash() || st.GetContainerId() != "" {
		h.Fatalf("status %v", st)
	}
	if cur, ok := h.w.Sites.Current("web"); !ok || cur.Version != spec.Hash() {
		h.Fatalf("on disk: %+v %v", cur, ok)
	}
	if s, ok := h.w.Site("web"); !ok || s.Dir != "/run/dokforge/sites/web" {
		h.Fatalf("the proxy serves %+v %v", s, ok)
	}
	if len(h.d.containers) != 0 {
		h.Fatalf("containers left: %v", h.d.calls)
	}
}

func TestSiteIsServedWithoutAContainer(t *testing.T) {
	h := newSiteHarness(t)
	st := h.deploy(1, siteSpec("site:1"))
	h.wantSite(st, siteSpec("site:1"))
	if slices.ContainsFunc(h.d.calls, func(c string) bool { return strings.HasPrefix(c, "start") }) {
		t.Errorf("something was started: %v", h.d.calls)
	}
	if h.switches != 1 {
		t.Errorf("the proxy was told %d times", h.switches)
	}
	// Nothing to do, also for an agent that has just started.
	h.w.sites, h.w.serving = nil, nil
	h.wantSite(h.pass(), siteSpec("site:1"))
	if len(h.d.calls) != 0 || h.switches != 0 {
		t.Errorf("a settled pass did %v", h.d.calls)
	}
	// A new version needs no reload of the proxy; another fallback does.
	h.wantSite(h.deploy(2, siteSpec("site:2")), siteSpec("site:2"))
	if h.switches != 0 {
		t.Error("the proxy was told of new files")
	}
	spa := siteSpec("site:2")
	spa.Site.Fallback = workload.SiteIndex
	h.wantSite(h.deploy(3, spa), spa)
	if s, _ := h.w.Site("web"); h.switches != 1 || s.Fallback != workload.SiteIndex {
		t.Errorf("told %d times, %+v", h.switches, s)
	}
	// Back to what is still here: no image is needed.
	h.wantSite(h.deploy(4, siteSpec("site:2")), siteSpec("site:2"))
	if len(h.d.calls) != 0 {
		t.Errorf("going back did %v", h.d.calls)
	}
	// The folder may be a link.
	h.wantSite(h.deploy(5, siteSpec("link:1")), siteSpec("link:1"))

	h.desired = Desired{Known: true}
	if err := h.w.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	if names, _ := h.w.Sites.Workloads(); len(names) != 0 {
		t.Errorf("a deleted service's website stayed: %v", names)
	}
	if _, ok := h.w.Site("web"); ok {
		t.Error("a deleted service's website is served")
	}
}

func TestSiteThatFailsLeavesTheOldOne(t *testing.T) {
	h := newSiteHarness(t)
	for _, c := range []struct{ folder, want string }{
		{"", "Name it under Settings → Website"}, {"nope", "has no folder /app/nope"},
	} {
		st := h.deploy(1, workload.Spec{Image: "site:1", Site: &workload.Site{Folder: c.folder}})
		if st.GetState() != agentv1.WorkloadState_WORKLOAD_STATE_FAILED || !strings.Contains(st.GetFailedMessage(), c.want) || len(h.d.containers) != 0 {
			t.Errorf("folder %q: %v", c.folder, st)
		}
	}
	h.deploy(2, siteSpec("site:1"))
	st := h.deploy(3, siteSpec("missing:1"))
	good := siteSpec("site:1")
	good.Name = "web"
	if st.GetFailedDeploy() != 3 || st.GetSpecHash() != good.Hash() || st.GetState() != agentv1.WorkloadState_WORKLOAD_STATE_RUNNING {
		t.Fatalf("status %v", st)
	}
	if st = h.pass(); st.GetFailedDeploy() != 3 || len(h.d.calls) != 0 {
		t.Errorf("tried again: %v %v", st, h.d.calls)
	}
	if _, ok := h.w.Site("web"); !ok {
		t.Error("the old one is not served")
	}
	// It is not stopped for a replica's turn or for what a deploy waits for.
	h.desired.Deploys["web"], h.desired.Hold = 4, map[string]bool{"web": true}
	if st = h.pass(); st.GetMessage() != "waiting for the replicas before it to deploy" || len(h.d.calls) != 0 {
		t.Errorf("held: %v %v", st, h.d.calls)
	}
	h.desired.Hold, h.desired.Waiting = nil, map[string]string{"web": "waiting for db"}
	if st = h.pass(); st.GetMessage() != "waiting for db" || st.GetState() != agentv1.WorkloadState_WORKLOAD_STATE_RUNNING {
		t.Errorf("waiting: %v", st)
	}
}

func TestSiteAndContainerTakeTurns(t *testing.T) {
	h := newSiteHarness(t)
	app := workload.Spec{Image: "site:1"}
	h.deploy(1, app)
	if h.w.Serving("web") == "" {
		t.Fatal("no container serves")
	}
	// The container serves until the website is ready.
	h.w.OnSwitch = func(context.Context) error {
		h.switches++
		if _, ok := h.w.Site("web"); !ok || !slices.ContainsFunc(containersOf(h), docker.Container.Running) {
			t.Error("the container went before the proxy moved to the website")
		}
		return nil
	}
	h.wantSite(h.deploy(2, siteSpec("site:1")), siteSpec("site:1"))
	if h.switches != 1 {
		t.Errorf("the proxy was told %d times", h.switches)
	}
	// And back: the website serves until the container does, and one that
	// fails leaves it.
	h.w.OnSwitch = nil
	h.d.failStart["bad:1"] = true
	bad := h.deploy(3, workload.Spec{Image: "bad:1"})
	if _, ok := h.w.Site("web"); !ok || bad.GetFailedDeploy() != 3 || bad.GetState() != agentv1.WorkloadState_WORKLOAD_STATE_RUNNING {
		t.Fatalf("status %v", bad)
	}
	if st := h.deploy(4, app); st.GetContainerId() == "" || h.w.Serving("web") == "" {
		t.Fatalf("status %v", st)
	}
	if _, ok := h.w.Site("web"); ok {
		t.Error("the website is still served")
	}
	if names, _ := h.w.Sites.Workloads(); len(names) != 0 {
		t.Errorf("files left: %v", names)
	}
}

func containersOf(h *siteHarness) []docker.Container {
	cs, _ := h.d.ListContainers(context.Background(), nil)
	return cs
}

func TestSiteAfterAnAgentThatStoppedMidway(t *testing.T) {
	h := newSiteHarness(t)
	// Its container to copy from is still there.
	_, _ = h.d.CreateContainer(context.Background(), "dokforge-web-files", docker.ContainerConfig{Image: "site:1",
		Labels: map[string]string{LabelManaged: "true", LabelNode: "node1", LabelWorkload: "web"}})
	h.wantSite(h.deploy(1, siteSpec("site:1")), siteSpec("site:1"))

	// So is the app's, though the website is already served.
	id, _ := h.d.CreateContainer(context.Background(), "dokforge-web-old", docker.ContainerConfig{Image: "site:1",
		Labels: map[string]string{LabelManaged: "true", LabelNode: "node1", LabelWorkload: "web", LabelSpecHash: "old"}})
	_ = h.d.StartContainer(context.Background(), id)
	h.w.OnSwitch = func(context.Context) error { return errors.New("the proxy is away") }
	h.pass()
	if len(h.d.containers) != 1 {
		t.Error("the container went though the proxy did not move")
	}
	h.w.OnSwitch = func(context.Context) error { return nil }
	h.wantSite(h.pass(), siteSpec("site:1"))
}
