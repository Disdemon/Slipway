package controlplane

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/jointoken"
	"github.com/Disdemon/DokForge/internal/state"
)

func TestNodeSystem(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	cp := newControlPlane(t, func() time.Time { return now })
	if err := cp.store.AddJoinToken(ctx, state.JoinToken{ID: "tok", SecretHash: jointoken.HashSecret("s"), CreatedAt: now,
		ExpiresAt: now.Add(time.Hour), UsesLeft: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.store.EnrollNode(ctx, "tok", "s", now, state.Node{ID: "n1", EnrolledAt: now}); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.NodeSystemOf(ctx, "nope"); !errors.Is(err, state.ErrNotFound) {
		t.Fatalf("unknown node: %v", err)
	}
	if err := cp.RestartNode(ctx, "n1"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("offline: %v", err)
	}

	svc := &agentService{cp: cp}
	nodeCtx, disconnect := context.WithCancel(context.WithValue(ctx, nodeIDKey{}, "n1"))
	defer disconnect()
	stream := &fakeRequestStream{ctx: nodeCtx, sent: make(chan *agentv1.WatchRequestsResponse, 1)}
	go func() { _ = svc.WatchRequests(&agentv1.WatchRequestsRequest{}, stream) }()
	for i := 0; ; i++ {
		cp.requests.mu.Lock()
		attached := cp.requests.nodes["n1"] != nil
		cp.requests.mu.Unlock()
		if attached {
			break
		}
		if i > 5000 {
			t.Fatal("stream never attached")
		}
		time.Sleep(time.Millisecond)
	}

	sys := &agentv1.SystemStatus{Name: "Ubuntu\x1b[31m 24.04", Kernel: "6.8.0", CheckedAt: timestamppb.Now(), Updates: []*agentv1.SystemUpdate{
		{Name: "openssl", From: "1", To: "2", Security: true}, {Name: "docker-ce", From: "1", To: "2", Docker: true}, {Name: "vim", From: "1", To: "2"},
	}}
	report := &agentv1.ReportStatusRequest{System: sys}
	if _, err := svc.ReportStatus(nodeCtx, report); err != nil {
		t.Fatal(err)
	}
	nodes, err := cp.ListNodes(ctx)
	if err != nil || len(nodes) == 0 {
		t.Fatal(nodes, err)
	}
	if s := nodes[0].System; s == nil || s.Updates != 3 || s.Security != 1 || s.Docker != 1 || s.Installing || strings.Contains(s.Name, "\x1b") {
		t.Fatalf("summary: %+v", s)
	}

	// It passes on exactly what was asked for.
	go func() {
		req := <-stream.sent
		in := req.GetInstallUpdates()
		if in == nil || !in.GetSecurityOnly() || in.GetDocker() {
			t.Errorf("request = %v", req)
		}
		sys.Install = &agentv1.SystemInstall{StartedAt: timestamppb.Now(), Count: 1, SecurityOnly: true}
		_, _ = svc.Reply(nodeCtx, &agentv1.ReplyRequest{Id: req.GetId(), Reply: &agentv1.ReplyRequest_System{System: sys}})
	}()
	d, err := cp.InstallNodeUpdates(ctx, "n1", true, false)
	if err != nil || !d.Installing || d.Install == nil || d.Install.Count != 1 || len(d.Packages) != 3 {
		t.Fatalf("install: %+v %v", d, err)
	}

	// A refusal is told in the server's words.
	go func() {
		req := <-stream.sent
		if req.GetRestartMachine() == nil {
			t.Errorf("request = %v", req)
		}
		_, _ = svc.Reply(nodeCtx, &agentv1.ReplyRequest{Id: req.GetId(), Error: "updates are being installed"})
	}()
	if err := cp.RestartNode(ctx, "n1"); !errors.Is(err, ErrUnavailable) || !strings.Contains(err.Error(), "updates are being installed") {
		t.Fatalf("restart while installing: %v", err)
	}

	// Nor is a server restarted in the middle of a backup.
	report.Backups = []*agentv1.BackupStatus{{Workload: "db", Number: 1, State: agentv1.BackupState_BACKUP_STATE_RUNNING}}
	cp.reports.set("n1", report, time.Now())
	if err := cp.RestartNode(ctx, "n1"); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "backup") {
		t.Fatalf("restart during a backup: %v", err)
	}
	if _, err := cp.InstallNodeUpdates(ctx, "n1", false, true); !errors.Is(err, ErrConflict) {
		t.Fatalf("updating Docker during a backup: %v", err)
	}
}
