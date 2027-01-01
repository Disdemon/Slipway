package controlplane

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	agentv1 "github.com/Disdemon/Slipway/gen/go/slipway/agent/v1"
	"github.com/Disdemon/Slipway/internal/backup"
	"github.com/Disdemon/Slipway/internal/jointoken"
	"github.com/Disdemon/Slipway/internal/state"
	"github.com/Disdemon/Slipway/internal/workload"
)

func TestCopyFrom(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	cp := newControlPlane(t, func() time.Time { return now })
	ctx := context.Background()
	if err := cp.store.AddJoinToken(ctx, state.JoinToken{ID: "tok", SecretHash: jointoken.HashSecret("s"), CreatedAt: now,
		ExpiresAt: now.Add(time.Hour), UsesLeft: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.store.EnrollNode(ctx, "tok", "s", now, state.Node{ID: "n1", EnrolledAt: now}); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.CreateProject(ctx, "shop"); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.PutService(ctx, "shop", "", workload.Spec{Name: "web", Image: "nginx"}, state.ServiceOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.PutService(ctx, "shop", "", workload.Spec{Name: "db"}, state.ServiceOptions{Database: &state.Database{Engine: state.EnginePostgres}}); err != nil {
		t.Fatal(err)
	}
	src := backup.Source{Host: "203.0.113.10", Port: 15432, Password: "old-password"}
	if _, err := cp.CopyFrom(ctx, "shop", "", "web", src); !errors.Is(err, ErrInvalidArgument) {
		t.Errorf("into an app: %v", err)
	}
	if _, err := cp.CopyFrom(ctx, "shop", "", "db", backup.Source{Host: "203.0.113.10"}); !errors.Is(err, ErrInvalidArgument) {
		t.Errorf("without a port: %v", err)
	}
	if d, err := cp.CopyOf(ctx, "shop", "", "db"); err != nil || d.Status != "" {
		t.Errorf("before the first: %+v, %v", d, err)
	}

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
	// copied runs one copy whose command says out and ends with code.
	copied := func(out string, code int32) DataCopy {
		t.Helper()
		d, err := cp.CopyFrom(ctx, "shop", "", "db", src)
		if err != nil || d.Status != CopyRunning || d.From != "203.0.113.10:15432" {
			t.Fatalf("started: %+v, %v", d, err)
		}
		if _, err := cp.CopyFrom(ctx, "shop", "", "db", src); !errors.Is(err, ErrConflict) {
			t.Errorf("a second at the same time: %v", err)
		}
		req := <-requests.sent
		sh := req.GetShell()
		if sh.GetWorkload() != "shop-db" || strings.Contains(strings.Join(sh.GetCommand(), " "), src.Password) {
			t.Errorf("request %v", sh)
		}
		stream := &fakeShellStream{ctx: nodeCtx, in: make(chan *agentv1.ShellRequest, 4), out: make(chan *agentv1.ShellResponse, 4)}
		stream.in <- &agentv1.ShellRequest{Session: sh.GetSession()}
		go func() { _ = svc.Shell(stream) }()
		cp.requests.answer("n1", &agentv1.ReplyRequest{Id: req.GetId(), Reply: &agentv1.ReplyRequest_Shell{Shell: &agentv1.StartShellReply{}}})
		var input string
		for {
			m := <-stream.out
			input += string(m.GetInput())
			if m.GetCloseInput() {
				break
			}
		}
		if input != "203.0.113.10\n15432\n\nold-password\n\n" {
			t.Errorf("input %q", input)
		}
		if out != "" {
			stream.in <- &agentv1.ShellRequest{Output: []byte(out)}
		}
		stream.in <- &agentv1.ShellRequest{Exited: true, ExitCode: code}
		for range 5000 {
			if d, err = cp.CopyOf(ctx, "shop", "", "db"); err != nil {
				t.Fatal(err)
			}
			if d.Status != CopyRunning {
				return d
			}
			time.Sleep(time.Millisecond)
		}
		t.Fatal("it never ended")
		return d
	}
	if d := copied("", 0); d.Status != CopySucceeded || d.Message != "" || d.FinishedAt == nil {
		t.Errorf("succeeded: %+v", d)
	}
	d := copied("pg_dump: error: password \"old-password\" is wrong\n", backup.CopyUnread)
	if d.Status != CopyFailed || !strings.Contains(d.Message, "nothing here changed") || !strings.Contains(d.Message, "pg_dump: error") || strings.Contains(d.Message, src.Password) {
		t.Errorf("not read: %+v", d)
	}
	if d := copied("NOTICE: x\nslipway-copy: copied stats\nslipway-copy: users anna\n", 0); d.Status != CopySucceeded || !strings.Contains(d.Message, "came along too: stats.") ||
		!strings.Contains(d.Message, "anna") || strings.Contains(d.Message, "NOTICE") {
		t.Errorf("with others: %+v", d)
	}
	for code, want := range map[int32]string{backup.CopyIncomplete: "still only on the old server: stats.", backup.CopyNoRoom: "Nothing here changed.", backup.CopyBusy: "still runs"} {
		if d := copied("slipway-copy: failed stats\n", code); d.Status != CopyFailed || !strings.Contains(d.Message, want) {
			t.Errorf("%d: %+v", code, d)
		}
	}
	// A restart does not forget how it ended.
	last, err := cp.CopyOf(ctx, "shop", "", "db")
	if err != nil {
		t.Fatal(err)
	}
	restart := func() DataCopy {
		t.Helper()
		// It is written down just after it shows.
		time.Sleep(20 * time.Millisecond)
		cp.copies.mu.Lock()
		cp.copies.last, cp.copies.looked = nil, nil
		cp.copies.mu.Unlock()
		d, err := cp.CopyOf(ctx, "shop", "", "db")
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	if d := restart(); d.Status != last.Status || d.Message != last.Message || d.From != last.From || d.FinishedAt == nil {
		t.Errorf("after a restart: %+v, not %+v", d, last)
	}
	id := ""
	if s, err := cp.store.GetService(ctx, "shop", "", "db"); err != nil {
		t.Fatal(err)
	} else {
		id = s.ID
	}
	now = now.Add(time.Minute)
	cp.auditSystem(ctx, "database.copy_started", "shop", "production", "db", map[string]any{"service": id, "from": "203.0.113.10:15432"})
	if d := restart(); d.Status != CopyFailed || !strings.Contains(d.Message, "restarted") {
		t.Errorf("one that was running: %+v", d)
	}
	if d := copied("", 137); d.Status != CopyFailed || !strings.Contains(d.Message, "code 137") {
		t.Errorf("killed: %+v", d)
	}
}
