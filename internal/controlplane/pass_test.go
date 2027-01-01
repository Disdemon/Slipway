package controlplane

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/status"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/pki"
	"github.com/Disdemon/DokForge/internal/state"
)

// brokenStore is a database where some look-ups go wrong: ask says how, with an
// error or a panic.
type brokenStore struct {
	state.Store
	ask func(what string) error
}

func (b brokenStore) ExpiredPreviews(ctx context.Context, now time.Time) ([]state.Preview, error) {
	if err := b.ask("previews"); err != nil {
		return nil, err
	}
	return b.Store.ExpiredPreviews(ctx, now)
}

func (b brokenStore) ExpirePlans(ctx context.Context, before, stale, now time.Time) error {
	if err := b.ask("plans"); err != nil {
		return err
	}
	return b.Store.ExpirePlans(ctx, before, stale, now)
}

func (b brokenStore) SecretStores(ctx context.Context) ([]state.StoreToSync, error) {
	if err := b.ask("secret stores"); err != nil {
		return nil, err
	}
	return b.Store.SecretStores(ctx)
}

func (b brokenStore) CronAlerts(ctx context.Context) ([]state.CronAlert, error) {
	if err := b.ask("cron alerts"); err != nil {
		return nil, err
	}
	return b.Store.CronAlerts(ctx)
}

func (b brokenStore) EnrollNode(ctx context.Context, tokenID, secret string, now time.Time, n state.Node) (state.Change, error) {
	if err := b.ask("enroll"); err != nil {
		return state.Change{}, err
	}
	return b.Store.EnrollNode(ctx, tokenID, secret, now, n)
}

// A panic in one of the things dokd does by itself ends neither dokd nor the
// others, and is tried again.
func TestPanicDoesNotStopDokd(t *testing.T) {
	defer func(d time.Duration) { afterPanic = d }(afterPanic)
	afterPanic = 10 * time.Millisecond
	cp := newControlPlane(t, nil)
	var mu sync.Mutex
	asked := map[string]int{}
	cp.store = brokenStore{cp.store, func(what string) error {
		mu.Lock()
		defer mu.Unlock()
		asked[what]++
		if what == "previews" || what == "secret stores" && asked[what] < 3 {
			panic(what)
		}
		return nil
	}}
	ctx, cancel := context.WithCancel(t.Context())
	ended := make(chan struct{})
	go func() { defer close(ended); cp.Run(ctx) }()
	for start := time.Now(); ; time.Sleep(10 * time.Millisecond) {
		mu.Lock()
		ok := asked["previews"] > 0 && asked["plans"] > 0 && asked["secret stores"] >= 3
		mu.Unlock()
		if ok {
			break
		}
		if time.Since(start) > 10*time.Second {
			t.Fatalf("looked up %v", asked)
		}
	}
	cancel()
	<-ended
}

// Nor does one in a server's call, which gets an error.
func TestPanicInACall(t *testing.T) {
	cp := newControlPlane(t, nil)
	cp.store = brokenStore{cp.store, func(string) error { panic("enroll") }}
	tok, err := cp.CreateJoinToken(t.Context(), 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := cp.NewGRPCServer()
	go srv.Serve(lis)
	defer srv.Stop()
	conn, err := grpc.NewClient(lis.Addr().String(), grpc.WithTransportCredentials(credentials.NewTLS(&tls.Config{
		MinVersion:         tls.VersionTLS13,
		InsecureSkipVerify: true, // this test is about what the call ends with
	})))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_, csr, err := pki.NewNodeKey()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := agentv1.NewAgentServiceClient(conn).Enroll(t.Context(), &agentv1.EnrollRequest{Token: tok.Token, CsrDer: csr}); status.Code(err) != codes.Internal {
		t.Errorf("a call that panics ends with %v", err)
	}
	if err := cp.streamPanics(nil, nil, nil, func(any, grpc.ServerStream) error { panic("stream") }); status.Code(err) != codes.Internal {
		t.Errorf("a stream that panics ends with %v", err)
	}
	want := errors.New("as it was")
	if err := cp.streamPanics(nil, nil, nil, func(any, grpc.ServerStream) error { return want }); err != want {
		t.Errorf("a stream's own error became %v", err)
	}
}
