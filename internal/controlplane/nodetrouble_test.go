package controlplane

import (
	"context"
	"crypto/ed25519"
	"crypto/x509"
	"fmt"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/timestamppb"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/desiredstate"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/workload"
)

type fakeStateStream struct {
	grpc.ServerStream
	ctx  context.Context
	sent chan *agentv1.DesiredState
	open func(*agentv1.SignedDesiredState) (*agentv1.DesiredState, error)
}

func (s *fakeStateStream) Context() context.Context { return s.ctx }

func (s *fakeStateStream) Send(m *agentv1.WatchDesiredStateResponse) error {
	ds, err := s.open(m.GetState())
	if err == nil {
		s.sent <- ds
	}
	return err
}

// watch connects n1 as an agent that asks with req.
func watch(t *testing.T, cp *ControlPlane, req *agentv1.WatchDesiredStateRequest) (sent chan *agentv1.DesiredState, stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.WithValue(context.Background(), nodeIDKey{}, "n1"))
	stream := &fakeStateStream{ctx: ctx, sent: make(chan *agentv1.DesiredState, 20),
		open: func(s *agentv1.SignedDesiredState) (*agentv1.DesiredState, error) {
			return desiredstate.Verify(cp.signingKey.Public().(ed25519.PublicKey), s)
		}}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = (&agentService{cp: cp}).WatchDesiredState(req, stream)
	}()
	stop = func() { cancel(); <-done }
	t.Cleanup(stop)
	return stream.sent, stop
}

func nextState(t *testing.T, sent chan *agentv1.DesiredState) *agentv1.DesiredState {
	t.Helper()
	select {
	case ds := <-sent:
		return ds
	case <-time.After(10 * time.Second):
		t.Fatal("no desired state was sent")
		return nil
	}
}

func bigSpec(name string, size int) workload.Spec {
	return workload.Spec{Name: name, Image: "nginx:1", Env: map[string]string{"A": strings.Repeat("x", size)}}
}

// A deploy that makes a server's state too large for its agent fails, and the
// server goes on with the rest. Sent, the agent would drop the connection and
// get nothing ever again.
func TestDeployThatMakesTheStateTooLargeFails(t *testing.T) {
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	cp, _ := observeSetup(t, &now)
	ctx := context.Background()
	web, err := cp.GetService(ctx, "shop", "", "web")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cp.store.FinishDeploy(ctx, web.ID, 1, state.DeploySucceeded, "", now); err != nil {
		t.Fatal(err)
	}
	const limit = 20 << 10
	req := &agentv1.WatchDesiredStateRequest{MaxStateBytes: stateMargin + limit, PreDeploy: true}
	sent, stop := watch(t, cp, req)
	nextState(t, sent)

	now = now.Add(time.Minute)
	if _, err := cp.PutService(ctx, "shop", "", bigSpec("web", 30<<10), state.ServiceOptions{}); err != nil {
		t.Fatal(err)
	}
	ds := nextState(t, sent)
	if len(ds.GetWorkloads()) != 1 || len(ds.GetWorkloads()[0].GetEnv()["A"]) != 0 {
		t.Fatal("the server was not sent the version before")
	}
	deploys, err := cp.ListDeploys(ctx, "shop", "", "web")
	if err != nil || len(deploys) != 3 || deploys[1].Status != state.DeployFailed || deploys[0].RollbackOf != 1 {
		t.Fatalf("deploys = %+v, %v", deploys, err)
	}
	if msg := deploys[1].Message; !strings.Contains(msg, "server box-1 come to 30.3 KiB") || !strings.Contains(msg, "20 KiB") {
		t.Errorf("message = %q", msg)
	}
	stop()

	// With nothing to fail, such as after an agent that takes less came back,
	// the server stays connected and its page says what is wrong.
	if _, err := cp.store.FinishDeploy(ctx, web.ID, 3, state.DeploySucceeded, "", now); err != nil {
		t.Fatal(err)
	}
	req = &agentv1.WatchDesiredStateRequest{MaxStateBytes: stateMargin + 10, PreDeploy: true}
	sent, _ = watch(t, cp, req)
	deadline := time.Now().Add(10 * time.Second)
	for {
		nodes, err := cp.ListNodes(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if nodes[0].Connected && nodes[0].StateTooLarge > 10 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("node = %+v", nodes[0])
		}
		time.Sleep(10 * time.Millisecond)
	}
	if len(sent) != 0 {
		t.Error("it was sent a state it does not take")
	}
}

func TestStateLimit(t *testing.T) {
	if got := stateLimit(&agentv1.WatchDesiredStateRequest{}); got >= 4<<20 || got < 3<<20 {
		t.Errorf("an old agent is sent up to %d bytes", got)
	}
	if got := stateLimit(&agentv1.WatchDesiredStateRequest{MaxStateBytes: 32 << 20}); got >= 32<<20 || got < 31<<20 {
		t.Errorf("a new agent is sent up to %d bytes", got)
	}
}

func TestUntilReconnect(t *testing.T) {
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	const day = 24 * time.Hour
	for left, want := range map[time.Duration]time.Duration{
		365 * day:       335 * day,
		40 * day:        10 * day,
		30*day + 1:      day,
		20 * day:        day, // an old agent renewed as it connected
		10 * time.Hour:  5 * time.Hour,
		2 * time.Minute: time.Minute,
	} {
		if got := untilReconnect(&x509.Certificate{NotAfter: now.Add(left)}, now); got != want {
			t.Errorf("with %s left: %s, want %s", left, got, want)
		}
	}
}

func TestReportWithMoreThanAHundredCronRuns(t *testing.T) {
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	cp, _ := observeSetup(t, &now)
	svc := &agentService{cp: cp}
	node := context.WithValue(context.Background(), nodeIDKey{}, "n1")
	req := &agentv1.ReportStatusRequest{Generation: 9}
	for i := range maxReported + 200 {
		req.CronRuns = append(req.CronRuns, &agentv1.CronRunStatus{JobId: fmt.Sprint("job-", i), Number: 1})
	}
	if _, err := svc.ReportStatus(node, req); err != nil {
		t.Fatal(err)
	}
	if got := cp.reports.last("n1"); got.GetGeneration() != 9 || len(got.GetCronRuns()) != maxReported {
		t.Errorf("generation %d, %d runs", got.GetGeneration(), len(got.GetCronRuns()))
	}
}

func TestServerWithAWrongClock(t *testing.T) {
	now := time.Date(2026, 12, 11, 12, 0, 30, 0, time.UTC)
	cp, _ := observeSetup(t, &now)
	ctx := context.Background()
	cp.hub.subscribe("n1", now, true, true, true, true, true, true, true, true, true, true)
	svc := &agentService{cp: cp}
	node := context.WithValue(ctx, nodeIDKey{}, "n1")
	// measure is the report a server sends each minute, by its own clock.
	measure := func(ahead time.Duration) {
		t.Helper()
		clock := now.Add(ahead)
		if _, err := svc.ReportMetrics(node, &agentv1.ReportMetricsRequest{SentAt: timestamppb.New(clock), Samples: []*agentv1.MetricsSample{
			{Time: clock.Truncate(time.Minute).Unix(), Node: &agentv1.NodeMetrics{CpuPercent: 10, DiskTotal: 4}}}}); err != nil {
			t.Fatal(err)
		}
	}
	status := func() NodeStatus {
		t.Helper()
		nodes, err := cp.ListNodes(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return nodes[0]
	}
	alert := func() string {
		t.Helper()
		if err := cp.CheckAlerts(ctx); err != nil {
			t.Fatal(err)
		}
		alerts, err := cp.ListAlerts(ctx, true, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range alerts {
			if a.Rule == RuleClockOff {
				return a.Message
			}
		}
		return ""
	}

	measure(20 * time.Second)
	if got := status().ClockAheadSeconds; got != 0 || alert() != "" {
		t.Fatalf("20 seconds count as %d", got)
	}
	for range 12 {
		now = now.Add(time.Minute)
		measure(-3 * time.Hour)
		if got := status().ClockAheadSeconds; got != -3*3600 {
			t.Fatalf("clock ahead by %d seconds", got)
		}
		alert()
	}
	if got := alert(); !strings.Contains(got, "box-1 is 3 hours behind") {
		t.Fatalf("alert = %q", got)
	}
	// What it measured is kept, at the time it really was.
	m, err := cp.NodeMetrics(ctx, "n1", "")
	if err != nil || len(m.Points) != 13 {
		t.Fatalf("%d points, %v", len(m.Points), err)
	}

	now = now.Add(time.Minute)
	measure(0)
	if got := status().ClockAheadSeconds; got != 0 || alert() != "" {
		t.Fatalf("still off by %d", got)
	}
}
