package controlplane

import (
	"context"
	"errors"
	"io"
	"slices"
	"testing"
	"time"

	"google.golang.org/grpc"

	agentv1 "github.com/Disdemon/Slipway/gen/go/slipway/agent/v1"
	"github.com/Disdemon/Slipway/internal/jointoken"
	"github.com/Disdemon/Slipway/internal/state"
	"github.com/Disdemon/Slipway/internal/workload"
)

// fakeShellStream is the node's end of a Shell stream in a test.
type fakeShellStream struct {
	grpc.ServerStream
	ctx context.Context
	in  chan *agentv1.ShellRequest
	out chan *agentv1.ShellResponse
}

func (s *fakeShellStream) Context() context.Context { return s.ctx }

func (s *fakeShellStream) Recv() (*agentv1.ShellRequest, error) {
	select {
	case m, ok := <-s.in:
		if !ok {
			return nil, io.EOF
		}
		return m, nil
	case <-s.ctx.Done():
		return nil, s.ctx.Err()
	}
}

func (s *fakeShellStream) Send(m *agentv1.ShellResponse) error {
	s.out <- m
	return nil
}

func TestShell(t *testing.T) {
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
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

	// Only databases have a console.
	if _, err := cp.OpenShell(ctx, "shop", "", "web", ShellOptions{Console: true}); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("console of an app: %v", err)
	}
	// The node is not connected.
	if _, err := cp.OpenShell(ctx, "shop", "", "web", ShellOptions{}); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("offline: %v", err)
	}
	cp.shells.mu.Lock()
	if cp.shells.open != 0 {
		t.Fatalf("%d sessions still counted", cp.shells.open)
	}
	cp.shells.mu.Unlock()

	svc := &agentService{cp: cp}
	nodeCtx, disconnect := context.WithCancel(context.WithValue(ctx, nodeIDKey{}, "n1"))
	defer disconnect()
	requests := &fakeRequestStream{ctx: nodeCtx, sent: make(chan *agentv1.WatchRequestsResponse, 1)}
	go func() { _ = svc.WatchRequests(&agentv1.WatchRequestsRequest{}, requests) }()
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

	// The node has no running container.
	go func() {
		req := <-requests.sent
		cp.requests.answer("n1", &agentv1.ReplyRequest{Id: req.GetId(), Error: "the service has no running container on this server"})
	}()
	if _, err := cp.OpenShell(ctx, "shop", "", "web", ShellOptions{}); !errors.Is(err, ErrConflict) || err.Error() != "the service has no running container on this server" {
		t.Fatalf("not running: %v", err)
	}

	// A session: the node opens the stream, then replies.
	stream := &fakeShellStream{ctx: nodeCtx, in: make(chan *agentv1.ShellRequest, 4), out: make(chan *agentv1.ShellResponse, 4)}
	handled := make(chan error, 1)
	go func() {
		req := <-requests.sent
		sh := req.GetShell()
		if sh.GetWorkload() != "shop-web" || !slices.Equal(sh.GetCommand(), defaultShell) || !sh.GetTty() || sh.GetRows() != 24 || sh.GetCols() != 80 {
			t.Errorf("request %v", sh)
		}
		// Another node cannot take the session.
		other := &fakeShellStream{ctx: context.WithValue(ctx, nodeIDKey{}, "n2"), in: make(chan *agentv1.ShellRequest, 1)}
		other.in <- &agentv1.ShellRequest{Session: sh.GetSession()}
		if err := svc.Shell(other); err == nil {
			t.Error("another node took the session")
		}
		stream.in <- &agentv1.ShellRequest{Session: sh.GetSession()}
		go func() { handled <- svc.Shell(stream) }()
		cp.requests.answer("n1", &agentv1.ReplyRequest{Id: req.GetId(), Reply: &agentv1.ReplyRequest_Shell{Shell: &agentv1.StartShellReply{}}})
	}()
	sh, err := cp.OpenShell(ctx, "shop", "", "web", ShellOptions{TTY: true, Rows: 24, Cols: 80})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sh.Write([]byte("ls\r")); err != nil {
		t.Fatal(err)
	}
	if m := <-stream.out; string(m.GetInput()) != "ls\r" {
		t.Errorf("input %v", m)
	}
	if err := sh.Resize(40, 120); err != nil {
		t.Fatal(err)
	}
	if m := <-stream.out; m.GetRows() != 40 || m.GetCols() != 120 {
		t.Errorf("resize %v", m)
	}
	stream.in <- &agentv1.ShellRequest{Output: []byte("app.js\r\n")}
	if out, end, err := sh.Recv(); string(out) != "app.js\r\n" || end != nil || err != nil {
		t.Fatalf("recv %q %v %v", out, end, err)
	}
	stream.in <- &agentv1.ShellRequest{Exited: true, ExitCode: 2}
	if out, end, err := sh.Recv(); out != nil || end == nil || end.ExitCode != 2 || err != nil {
		t.Fatalf("exit %q %+v %v", out, end, err)
	}
	cp.shells.mu.Lock()
	if cp.shells.open != 1 {
		t.Errorf("%d sessions counted, want 1", cp.shells.open)
	}
	cp.shells.mu.Unlock()
	sh.Close()
	if err := <-handled; err != nil {
		t.Fatalf("handler: %v", err)
	}
	if _, err := sh.Write([]byte("x")); err == nil {
		t.Error("wrote to a closed session")
	}
	cp.shells.mu.Lock()
	defer cp.shells.mu.Unlock()
	if cp.shells.open != 0 {
		t.Errorf("%d sessions counted after close", cp.shells.open)
	}
}
