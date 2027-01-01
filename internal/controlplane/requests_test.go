package controlplane

import (
	"context"
	"errors"
	"testing"
	"time"

	"google.golang.org/grpc"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/jointoken"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/workload"
)

// requestStream is the node's end of WatchRequests in a test.
type fakeRequestStream struct {
	grpc.ServerStream
	ctx  context.Context
	sent chan *agentv1.WatchRequestsResponse
}

func (s *fakeRequestStream) Context() context.Context { return s.ctx }

func (s *fakeRequestStream) Send(m *agentv1.WatchRequestsResponse) error {
	s.sent <- m
	return nil
}

func TestServiceLogs(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	cp := newControlPlane(t, func() time.Time { return now })
	ctx := context.Background()
	store := cp.store
	if err := store.AddJoinToken(ctx, state.JoinToken{ID: "tok", SecretHash: jointoken.HashSecret("s"), CreatedAt: now,
		ExpiresAt: now.Add(time.Hour), UsesLeft: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.EnrollNode(ctx, "tok", "s", now, state.Node{ID: "n1", EnrolledAt: now}); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.CreateProject(ctx, "shop"); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.PutService(ctx, "shop", "", workload.Spec{Name: "web", Image: "nginx"}, state.ServiceOptions{}); err != nil {
		t.Fatal(err)
	}

	// The node is not connected yet.
	if _, err := cp.ServiceLogs(ctx, "shop", "", "web", LogQuery{Lines: 100}); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("offline: %v", err)
	}

	svc := &agentService{cp: cp}
	nodeCtx, disconnect := context.WithCancel(context.WithValue(ctx, nodeIDKey{}, "n1"))
	stream := &fakeRequestStream{ctx: nodeCtx, sent: make(chan *agentv1.WatchRequestsResponse, 1)}
	done := make(chan error, 1)
	go func() { done <- svc.WatchRequests(&agentv1.WatchRequestsRequest{}, stream) }()
	// Wait for the stream to be attached.
	for i := 0; ; i++ {
		cp.requests.mu.Lock()
		attached := cp.requests.nodes["n1"] != nil
		cp.requests.mu.Unlock()
		if attached {
			break
		}
		if i > 1000 {
			t.Fatal("stream never attached")
		}
		time.Sleep(time.Millisecond)
	}

	// The node answers the request it gets; a reply from another node, or
	// to a request that is not pending, is refused.
	go func() {
		req := <-stream.sent
		if req.GetLogs().GetWorkload() != "shop-web" || req.GetLogs().GetLines() != MaxLogLines {
			t.Errorf("request = %v", req)
		}
		other := context.WithValue(ctx, nodeIDKey{}, "n2")
		if _, err := svc.Reply(other, &agentv1.ReplyRequest{Id: req.GetId()}); err == nil {
			t.Error("another node answered")
		}
		if _, err := svc.Reply(nodeCtx, &agentv1.ReplyRequest{
			Id: req.GetId(),
			Reply: &agentv1.ReplyRequest_Logs{Logs: &agentv1.LogsReply{
				Logs: "listening\n", ContainerState: "running", FailedDeploy: 2, FailedLogs: "panic\n",
			}},
		}); err != nil {
			t.Error(err)
		}
		if _, err := svc.Reply(nodeCtx, &agentv1.ReplyRequest{Id: req.GetId()}); err == nil {
			t.Error("answered twice")
		}
	}()
	logs, err := cp.ServiceLogs(ctx, "shop", "", "web", LogQuery{Lines: 50_000})
	if err != nil {
		t.Fatal(err)
	}
	if logs.Logs != "listening\n" || logs.ContainerState != "running" || logs.FailedDeploy != 2 || logs.FailedLogs != "panic\n" {
		t.Fatalf("logs = %+v", logs)
	}

	// A node's error comes back as unavailable.
	go func() {
		req := <-stream.sent
		_, _ = svc.Reply(nodeCtx, &agentv1.ReplyRequest{Id: req.GetId(), Error: "docker is down"})
	}()
	if _, err := cp.ServiceLogs(ctx, "shop", "", "web", LogQuery{Lines: 0}); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("node error: %v", err)
	}

	disconnect()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if _, err := cp.ServiceLogs(ctx, "shop", "", "web", LogQuery{Lines: 10}); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("after disconnect: %v", err)
	}
}
