package agent

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
)

type fakeShellClient struct {
	agentv1.AgentServiceClient
	stream *fakeClientShell
}

func (f *fakeShellClient) Shell(ctx context.Context, _ ...grpc.CallOption) (grpc.BidiStreamingClient[agentv1.ShellRequest, agentv1.ShellResponse], error) {
	return f.stream, nil
}

type fakeClientShell struct {
	grpc.ClientStream
	sent   chan *agentv1.ShellRequest
	toNode chan *agentv1.ShellResponse
}

func (s *fakeClientShell) Send(m *agentv1.ShellRequest) error { s.sent <- m; return nil }
func (s *fakeClientShell) CloseSend() error                   { close(s.sent); return nil }
func (s *fakeClientShell) Recv() (*agentv1.ShellResponse, error) {
	m, ok := <-s.toNode
	if !ok {
		return nil, io.EOF
	}
	return m, nil
}

// fakeProcess prints what it reads in brackets, and exits with 7 when its
// input ends.
type fakeProcess struct {
	pr     *io.PipeReader
	pw     *io.PipeWriter
	mu     sync.Mutex
	size   [2]uint
	closed bool
}

func (p *fakeProcess) Read(b []byte) (int, error) { return p.pr.Read(b) }
func (p *fakeProcess) Write(b []byte) (int, error) {
	_, err := p.pw.Write([]byte("[" + string(b) + "]"))
	return len(b), err
}
func (p *fakeProcess) CloseInput() error { return p.pw.Close() }
func (p *fakeProcess) Resize(_ context.Context, rows, cols uint) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.size = [2]uint{rows, cols}
	return nil
}
func (p *fakeProcess) Wait(context.Context) (int, error) { return 7, nil }
func (p *fakeProcess) Close() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.closed = true
	return nil
}

func TestStartShell(t *testing.T) {
	a := &Agent{log: slog.New(slog.DiscardHandler)}
	req := &agentv1.StartShellRequest{Session: "s1", Workload: "shop-web", Command: []string{"sh"}, Tty: true}
	if rep := a.StartShell(context.Background(), req, nil); rep.GetError() != ErrNotConnected.Error() {
		t.Fatalf("not connected: %v", rep)
	}
	stream := &fakeClientShell{sent: make(chan *agentv1.ShellRequest, 8), toNode: make(chan *agentv1.ShellResponse, 8)}
	a.setClient(&fakeShellClient{stream: stream})

	// The container cannot run it.
	refuse := func(context.Context, *agentv1.StartShellRequest) (ShellProcess, error) {
		return nil, errors.New("the service has no running container on this server")
	}
	if rep := a.StartShell(context.Background(), req, refuse); rep.GetError() != "the service has no running container on this server" {
		t.Fatalf("refused: %v", rep)
	}

	pr, pw := io.Pipe()
	proc := &fakeProcess{pr: pr, pw: pw}
	var got *agentv1.StartShellRequest
	rep := a.StartShell(context.Background(), req, func(_ context.Context, r *agentv1.StartShellRequest) (ShellProcess, error) {
		got = r
		return proc, nil
	})
	if rep.GetError() != "" || rep.GetShell() == nil || got.GetWorkload() != "shop-web" {
		t.Fatalf("reply %v, started %v", rep, got)
	}
	if m := <-stream.sent; m.GetSession() != "s1" {
		t.Fatalf("first message %v", m)
	}
	stream.toNode <- &agentv1.ShellResponse{Input: []byte("ls")}
	if m := <-stream.sent; string(m.GetOutput()) != "[ls]" {
		t.Fatalf("output %v", m)
	}
	stream.toNode <- &agentv1.ShellResponse{Rows: 40, Cols: 120}
	stream.toNode <- &agentv1.ShellResponse{CloseInput: true}
	select {
	case m := <-stream.sent:
		if !m.GetExited() || m.GetExitCode() != 7 {
			t.Fatalf("end %v", m)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no end")
	}
	if _, open := <-stream.sent; open {
		t.Error("the stream was not closed")
	}
	close(stream.toNode)
	for i := 0; ; i++ {
		proc.mu.Lock()
		done := proc.closed && proc.size == [2]uint{40, 120}
		proc.mu.Unlock()
		if done {
			break
		}
		if i > 1000 {
			t.Fatalf("process size %v, closed %v", proc.size, proc.closed)
		}
		time.Sleep(time.Millisecond)
	}
}

// slowShells is a dokd that is busy when a session begins. It passes on what
// each one said, and how it ended.
type slowShells struct {
	agentv1.UnimplementedAgentServiceServer
	said chan string
}

func (s *slowShells) Shell(stream grpc.BidiStreamingServer[agentv1.ShellRequest, agentv1.ShellResponse]) error {
	if _, err := stream.Recv(); err != nil {
		return err
	}
	time.Sleep(50 * time.Millisecond)
	var out strings.Builder
	for {
		m, err := stream.Recv()
		switch {
		case err != nil:
			s.said <- out.String() + " lost: " + err.Error()
			return err
		case m.GetExited():
			s.said <- out.String() + " " + m.GetError()
			return nil
		}
		out.Write(m.GetOutput())
	}
}

// quickProcess says something and ends. It takes no input.
type quickProcess struct {
	io.Reader
	fakeProcess
	wrote chan struct{}
}

func (p *quickProcess) Read(b []byte) (int, error) { return p.Reader.Read(b) }
func (p *quickProcess) Write([]byte) (int, error) {
	close(p.wrote)
	return 0, io.ErrClosedPipe
}
func (p *quickProcess) Wait(context.Context) (int, error) { return 0, nil }

// A command that ends at once has ended, also for a dokd that reads it late,
// and not lost its connection.
func TestTheEndOfAShellArrives(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	dokd := &slowShells{said: make(chan string, 1)}
	srv := grpc.NewServer()
	agentv1.RegisterAgentServiceServer(srv, dokd)
	go func() { _ = srv.Serve(l) }()
	t.Cleanup(srv.Stop)
	conn, err := grpc.NewClient(l.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	a := &Agent{log: slog.New(slog.DiscardHandler)}
	a.setClient(agentv1.NewAgentServiceClient(conn))
	for range 5 {
		rep := a.StartShell(t.Context(), &agentv1.StartShellRequest{Session: "s1"}, func(context.Context, *agentv1.StartShellRequest) (ShellProcess, error) {
			return &quickProcess{Reader: strings.NewReader("copied")}, nil
		})
		if rep.GetError() != "" {
			t.Fatal(rep.GetError())
		}
		select {
		case said := <-dokd.said:
			if said != "copied " {
				t.Fatalf("dokd heard %q", said)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("dokd never heard of the end")
		}
	}
}

// What a command says last, as it ends before it took all its input, is the
// reason why.
func TestAShellThatTakesNoMoreInput(t *testing.T) {
	a := &Agent{log: slog.New(slog.DiscardHandler)}
	stream := &fakeClientShell{sent: make(chan *agentv1.ShellRequest, 8), toNode: make(chan *agentv1.ShellResponse, 8)}
	a.setClient(&fakeShellClient{stream: stream})
	pr, pw := io.Pipe()
	proc := &quickProcess{Reader: pr, wrote: make(chan struct{})}
	a.StartShell(t.Context(), &agentv1.StartShellRequest{Session: "s1"}, func(context.Context, *agentv1.StartShellRequest) (ShellProcess, error) {
		return proc, nil
	})
	<-stream.sent
	for range 3 {
		stream.toNode <- &agentv1.ShellResponse{Input: []byte("more")}
	}
	<-proc.wrote
	time.Sleep(20 * time.Millisecond)
	proc.mu.Lock()
	if proc.closed {
		t.Error("it was closed before it said why")
	}
	proc.mu.Unlock()
	_, _ = pw.Write([]byte("no room"))
	_ = pw.Close()
	if m := <-stream.sent; string(m.GetOutput()) != "no room" {
		t.Errorf("output %v", m)
	}
	if m := <-stream.sent; !m.GetExited() {
		t.Errorf("end %v", m)
	}
	close(stream.toNode)
}
