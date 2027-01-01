package controlplane

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/jointoken"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/workload"
)

// TestImageScanGate deploys images with and without known holes: one with a
// critical hole is stopped and the version before it stays, until the hole
// is accepted; one that cannot be scanned goes ahead.
func TestImageScanGate(t *testing.T) {
	now := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	cp := newControlPlane(t, func() time.Time { return now })
	ctx := state.WithActor(context.Background(), state.Actor{Name: "user:1"})
	store := cp.store
	if err := store.AddJoinToken(ctx, state.JoinToken{ID: "tok", SecretHash: jointoken.HashSecret("s"), CreatedAt: now,
		ExpiresAt: now.Add(time.Hour), UsesLeft: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.EnrollNode(ctx, "tok", "s", now, state.Node{ID: "n1", EnrolledAt: now}); err != nil {
		t.Fatal(err)
	}
	cp.hub.subscribe("n1", now, true, true, true, true, true, true, true, true, true, true)
	stream := cp.requests.attach("n1")
	if _, err := cp.CreateProject(ctx, "shop"); err != nil {
		t.Fatal(err)
	}
	get := func() state.Service {
		t.Helper()
		svc, err := store.GetService(ctx, "shop", "", "web")
		if err != nil {
			t.Fatal(err)
		}
		return svc
	}
	put := func(image string, env map[string]string) {
		t.Helper()
		if _, err := cp.PutService(ctx, "shop", "", workload.Spec{Name: "web", Image: image, Env: env}, state.ServiceOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	agent := &agentService{cp: cp}
	runs := func() {
		t.Helper()
		w := get().AsReplica(1, "n1").Workload()
		req := &agentv1.ReportStatusRequest{Workloads: []*agentv1.WorkloadStatus{
			{Name: w.Name, State: agentv1.WorkloadState_WORKLOAD_STATE_RUNNING, SpecHash: w.Hash()}}}
		if _, err := agent.ReportStatus(context.WithValue(ctx, nodeIDKey{}, "n1"), req); err != nil {
			t.Fatal(err)
		}
	}
	// scan starts what is due, answers as the server would, and waits until
	// it is recorded.
	scan := func(wantImage string, reply *agentv1.ReplyRequest) *agentv1.ScanImageRequest {
		t.Helper()
		if err := cp.sweepScans(ctx); err != nil {
			t.Fatal(err)
		}
		var asked *agentv1.ScanImageRequest
		select {
		case req := <-stream.out:
			asked = req.GetScanImage()
			reply.Id = req.GetId()
		case <-time.After(5 * time.Second):
			t.Fatal("no scan was asked for")
		}
		if asked.GetImage() != wantImage {
			t.Fatalf("asked to scan %q, not %q", asked.GetImage(), wantImage)
		}
		cp.requests.answer("n1", reply)
		for i := 0; cp.scans.running(get().ID); i++ {
			if i > 1000 {
				t.Fatal("the scan does not end")
			}
			time.Sleep(5 * time.Millisecond)
		}
		return asked
	}
	idle := func() {
		t.Helper()
		if err := cp.sweepScans(ctx); err != nil {
			t.Fatal(err)
		}
		select {
		case req := <-stream.out:
			t.Fatalf("asked to scan %v", req)
		case <-time.After(20 * time.Millisecond):
		}
	}
	found := func(id string, holes ...*agentv1.ImageHole) *agentv1.ReplyRequest {
		return &agentv1.ReplyRequest{Reply: &agentv1.ReplyRequest_ScanImage{ScanImage: &agentv1.ScanImageReply{
			ImageId: id, Holes: holes, Total: uint32(len(holes))}}}
	}
	hole := func(id, severity, fixed string) *agentv1.ImageHole {
		return &agentv1.ImageHole{Id: id, Severity: severity, Url: "https://example.org/" + id,
			Packages: []*agentv1.HolePackage{{Name: "openssl", Version: "1", FixedIn: fixed, Kind: "deb"}}}
	}
	step := func() (agentv1.PreDeployStep, string) {
		t.Helper()
		n, services, err := store.NodeServices(ctx, "n1")
		if err != nil {
			t.Fatal(err)
		}
		doc, _ := cp.placedState(ctx, n, services, nil, nil)
		return doc.GetWorkloads()[0].GetPreDeployStep(), doc.GetWorkloads()[0].GetWaiting()
	}

	// Off, nothing waits and nothing is scanned.
	put("app:1", nil)
	idle()
	runs()
	if d := get().Deploy; d.Status != state.DeploySucceeded || d.Scan != "" {
		t.Fatalf("with scanning off: %+v", d)
	}

	// On, what runs is scanned once.
	if _, err := cp.SetScanSettings(ctx, state.ScanSettings{Enabled: true, StopAt: "medium"}); err == nil {
		t.Error("medium holes stop a deploy")
	}
	if _, err := cp.SetScanSettings(ctx, state.ScanSettings{Enabled: true, StopAt: state.SeverityCritical}); err != nil {
		t.Fatal(err)
	}
	scan("app:1", found("sha256:one", hole("CVE-1", "high", "2")))
	now = now.Add(2 * time.Minute)
	idle()

	// A change that keeps the image does not wait.
	put("app:1", map[string]string{"A": "b"})
	if d := get().Deploy; d.Scan != "" {
		t.Fatalf("the image that runs waits: %+v", d)
	}
	runs()

	// A new image waits, and nothing starts it meanwhile.
	put("app:2", nil)
	runs()
	if d := get().Deploy; d.Status != state.DeployPending || d.Scan != state.ScanWaiting {
		t.Fatalf("a new image: %+v", d)
	}
	if s, why := step(); s != agentv1.PreDeployStep_PRE_DEPLOY_STEP_WAIT || why == "" {
		t.Fatalf("step = %v, %q", s, why)
	}
	stopped := get().Deploy.Number
	critical := hole("CVE-2", "critical", "2")
	scan("app:2", found("sha256:two", critical, hole("CVE-3", "critical", ""), hole("CVE-1", "high", "2")))
	svc := get()
	if svc.Spec.Image != "app:1" || !svc.Deploy.Automatic || !strings.HasSuffix(svc.Deploy.Message, "was stopped by the image scan") {
		t.Fatalf("after a stop it is %s, %+v", svc.Spec.Image, svc.Deploy)
	}
	d, err := store.GetDeploy(ctx, "shop", "", "web", stopped)
	if err != nil || d.Status != state.DeployFailed || d.Scan != state.ScanStopped ||
		d.Message != "stopped by the image scan: 1 critical hole that has a fix (CVE-2)" {
		t.Fatalf("the stopped deploy: %+v, %v", d, err)
	}
	runs()

	// What was found stays with the deploy; the service shows what it runs.
	view, err := cp.ImageScan(ctx, "shop", "", "web", stopped)
	if err != nil || view.Scan == nil || !view.Scan.Holes[0].Stops || view.Scan.Holes[1].Stops || view.Scan.Counts.Critical != 2 {
		t.Fatalf("scan of the stopped deploy: %+v, %v", view, err)
	}
	if view, err = cp.ImageScan(ctx, "shop", "", "web", 0); err != nil || view.Scan == nil || view.Scan.Image != "app:1" || view.Scan.Counts.High != 1 {
		t.Fatalf("scan of what runs: %+v, %v", view.Scan, err)
	}

	// Trying it again changes nothing; accepting the hole does, and the
	// server is not asked to look at the same image twice.
	if _, err := cp.AcceptHoles(ctx, "shop", "", "web", AcceptHoles{Deploy: stopped}); err != nil {
		t.Fatal(err)
	}
	unchanged := func() *agentv1.ReplyRequest {
		return &agentv1.ReplyRequest{Reply: &agentv1.ReplyRequest_ScanImage{ScanImage: &agentv1.ScanImageReply{ImageId: "sha256:two", Unchanged: true}}}
	}
	if asked := scan("app:2", unchanged()); asked.GetKnownId() != "sha256:two" {
		t.Errorf("known ID = %q", asked.GetKnownId())
	}
	if svc := get(); svc.Spec.Image != "app:1" {
		t.Fatalf("tried again without accepting: %+v", svc.Deploy)
	}
	runs()
	if _, err := cp.AcceptHoles(ctx, "shop", "", "web", AcceptHoles{Holes: []string{"CVE-2"}, Accept: true, Deploy: stopped}); err != nil {
		t.Fatal(err)
	}
	scan("app:2", unchanged())
	if d := get().Deploy; d.Status != state.DeployPending || d.Scan != state.ScanPassed || d.RollbackOf != 0 {
		t.Fatalf("with the hole accepted: %+v", d)
	}
	if s, why := step(); s != agentv1.PreDeployStep_PRE_DEPLOY_STEP_UNSPECIFIED || why != "" {
		t.Fatalf("step = %v, %q", s, why)
	}
	runs()
	if svc := get(); svc.Spec.Image != "app:2" || svc.Deploy.Status != state.DeploySucceeded {
		t.Fatalf("at the end: %s, %+v", svc.Spec.Image, svc.Deploy)
	}
	if _, err := cp.AcceptHoles(ctx, "shop", "", "web", AcceptHoles{Deploy: stopped}); !errors.Is(err, ErrConflict) {
		t.Errorf("deploying it over a newer version: %v", err)
	}
	list, err := cp.ImageScans(ctx)
	if err != nil || len(list) != 1 || list[0].Counts.Accepted != 1 || list[0].Counts.CriticalFixable != 0 || list[0].Image != "app:2" {
		t.Fatalf("scans = %+v, %v", list, err)
	}

	// The next day the same image has a new hole: an alert, and no change.
	now = now.Add(24 * time.Hour)
	if asked := scan("app:2", found("sha256:two", critical, hole("CVE-9", "critical", "3"))); asked.GetKnownId() != "" {
		t.Errorf("an old scan counts: %q", asked.GetKnownId())
	}
	if n, err := cp.criticalHoles(ctx); err != nil || n[scanKey{"shop", "production", "web"}] != 1 {
		t.Errorf("critical holes = %v, %v", n, err)
	}

	// A scan that cannot be had holds nothing up, and says so.
	put("app:3", nil)
	scan("app:3", &agentv1.ReplyRequest{Error: "the node does not take this request"})
	if d := get().Deploy; d.Status != state.DeployPending || d.Scan != state.ScanSkipped {
		t.Fatalf("without a scan: %+v", d)
	}
	runs()
	view, err = cp.ImageScan(ctx, "shop", "", "web", 0)
	if err != nil || !strings.Contains(view.Scan.Error, "too old") || view.Scan.ScannedAt != nil {
		t.Fatalf("scan = %+v, %v", view.Scan, err)
	}
}

func TestDescribeHoles(t *testing.T) {
	h := func(id, severity string) state.Hole { return state.Hole{ID: id, Severity: severity} }
	for want, holes := range map[string][]state.Hole{
		"1 high hole that has a fix (A)":                        {h("A", "high")},
		"1 critical and 1 high hole that have a fix (A, B)":     {h("A", "critical"), h("B", "high")},
		"4 critical holes that have a fix (A, B, C and 1 more)": {h("A", "critical"), h("B", "critical"), h("C", "critical"), h("D", "critical")},
	} {
		if got := describeHoles(holes); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}
