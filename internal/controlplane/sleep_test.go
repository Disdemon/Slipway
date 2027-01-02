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

func TestSleepReachesTheServer(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	cp, subs := predeployCluster(t, &now, []string{"n1"})
	ctx := context.Background()
	if _, err := cp.PutService(ctx, "shop", "", workload.Spec{Name: "web", Image: "nginx"},
		state.ServiceOptions{Domains: []state.Domain{{Host: "shop.example.com"}}}); err != nil {
		t.Fatal(err)
	}
	v, err := cp.SetSleep(ctx, "shop", "", "web", 15)
	if err != nil || v.SleepAfter != 15 || v.CannotSleep != "" {
		t.Fatalf("%+v %v", v, err)
	}
	if got := given(t, cp, "n1")["shop-web"].GetSleepAfterSeconds(); got != 900 {
		t.Fatalf("the server got %d seconds", got)
	}

	// Asleep is not down: it says so, and nobody is alerted.
	cp.reports.set("n1", &agentv1.ReportStatusRequest{Workloads: []*agentv1.WorkloadStatus{{Name: "shop-web", SpecHash: v.Workload().Hash(),
		State: agentv1.WorkloadState_WORKLOAD_STATE_ASLEEP, Sleep: &agentv1.SleepStatus{AsleepSince: now.Unix(), WokenAt: now.Add(-time.Hour).Unix(), WakeMillis: 1200}}}}, now)
	for range 3 {
		now = now.Add(AlertGrace)
		if err := checkAndSend(cp); err != nil {
			t.Fatal(err)
		}
	}
	if list, err := cp.ListAlerts(ctx, true, nil); err != nil || len(list) != 0 {
		t.Fatalf("alerts: %+v %v", list, err)
	}
	v, err = cp.GetService(ctx, "shop", "", "web")
	if err != nil || v.Status == nil || v.Status.State != "asleep" || v.Status.Sleep == nil || v.Status.Sleep.AsleepSince == nil || v.Status.Sleep.WakeMillis != 1200 {
		t.Fatalf("%+v %v", v.Status, err)
	}

	// Several replicas do not sleep, whatever the setting says.
	if _, err := cp.ScaleService(ctx, "shop", "", "web", 2); err != nil {
		t.Fatal(err)
	}
	for name, w := range given(t, cp, "n1") {
		if w.GetSleepAfterSeconds() != 0 {
			t.Errorf("%s may sleep", name)
		}
	}
	if _, err := cp.ScaleService(ctx, "shop", "", "web", 1); err != nil {
		t.Fatal(err)
	}

	// An older agent cannot do it, and turning it off always works.
	cp.hub.unsubscribe(subs["n1"], now)
	cp.hub.subscribe("n1", now, true, true, true, true, true, true, false, true, true, true)
	if _, err := cp.SetSleep(ctx, "shop", "", "web", 30); !errors.Is(err, ErrInvalidArgument) || !strings.Contains(err.Error(), "upgrade") {
		t.Errorf("an old agent: %v", err)
	}
	if v, err := cp.GetService(ctx, "shop", "", "web"); err != nil || v.CannotSleep == "" {
		t.Errorf("an old agent: %q %v", v.CannotSleep, err)
	}
	if v, err := cp.SetSleep(ctx, "shop", "", "web", 0); err != nil || v.SleepAfter != 0 {
		t.Errorf("off: %+v %v", v, err)
	}
}

func TestWakeService(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	cp, _ := predeployCluster(t, &now, []string{"n1"})
	ctx := context.Background()
	putWeb(t, cp, "web", "nginx", nil)
	if _, err := cp.WakeService(ctx, "shop", "", "web"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("nobody to ask: %v", err)
	}

	nodeCtx, disconnect := context.WithCancel(context.WithValue(ctx, nodeIDKey{}, "n1"))
	defer disconnect()
	requests := &fakeRequestStream{ctx: nodeCtx, sent: make(chan *agentv1.WatchRequestsResponse, 1)}
	go func() { _ = (&agentService{cp: cp}).WatchRequests(&agentv1.WatchRequestsRequest{}, requests) }()
	for i := 0; !cp.requests.connected("n1"); i++ {
		if i > 1000 {
			t.Fatal("stream never attached")
		}
		time.Sleep(time.Millisecond)
	}
	for _, problem := range []string{"", "it did not answer"} {
		go func() {
			ask := <-requests.sent
			if got := ask.GetWake().GetWorkload(); got != "shop-web" {
				t.Errorf("asked to wake %q", got)
			}
			cp.requests.answer("n1", &agentv1.ReplyRequest{Id: ask.GetId(), Error: problem})
		}()
		_, err := cp.WakeService(ctx, "shop", "", "web")
		if (err != nil) != (problem != "") || err != nil && !strings.Contains(err.Error(), problem) {
			t.Errorf("%q: %v", problem, err)
		}
	}
}
