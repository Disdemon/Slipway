package controlplane

import (
	"context"
	"crypto/tls"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/status"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/gitsource"
	"github.com/Disdemon/DokForge/internal/pgtest"
	"github.com/Disdemon/DokForge/internal/state/statetest"
)

func TestMain(m *testing.M) {
	// The stand-ins for git hosts are on this machine.
	gitsource.DefaultClient = &http.Client{Timeout: 30 * time.Second}
	pgtest.Main(m)
}

func newControlPlane(t *testing.T, now func() time.Time) *ControlPlane {
	t.Helper()
	dir := t.TempDir()
	store := statetest.Open(t)
	cp, err := New(Config{
		DataDir:       dir,
		Hosts:         []string{"127.0.0.1"},
		AgentEndpoint: "panel.example.com:7443",
		Logger:        slog.New(slog.DiscardHandler),
		Now:           now,
	}, store)
	if err != nil {
		t.Fatal(err)
	}
	return cp
}

func TestCreateJoinTokenLimits(t *testing.T) {
	cp := newControlPlane(t, nil)
	ctx := context.Background()

	tok, err := cp.CreateJoinToken(ctx, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if tok.Uses != 1 || tok.JoinCommand == "" {
		t.Fatalf("defaults: %+v", tok)
	}
	for _, c := range []struct {
		ttl  time.Duration
		uses int
	}{
		{time.Second, 1},
		{MaxTokenTTL + time.Hour, 1},
		{time.Hour, MaxTokenUses + 1},
		{time.Hour, -1},
	} {
		if _, err := cp.CreateJoinToken(ctx, c.ttl, c.uses); !errors.Is(err, ErrInvalidArgument) {
			t.Errorf("ttl=%s uses=%d: err = %v, want ErrInvalidArgument", c.ttl, c.uses, err)
		}
	}
}

func TestServerCertRenewedBeforeExpiry(t *testing.T) {
	now := time.Now()
	cp := newControlPlane(t, func() time.Time { return now })
	first, err := cp.currentServerCert()
	if err != nil {
		t.Fatal(err)
	}
	if again, _ := cp.currentServerCert(); again != first {
		t.Fatal("certificate reissued while still fresh")
	}
	now = first.Leaf.NotAfter.Add(-serverCertRenewBefore + time.Minute)
	renewed, err := cp.currentServerCert()
	if err != nil {
		t.Fatal(err)
	}
	if renewed == first || !renewed.Leaf.NotAfter.After(first.Leaf.NotAfter) {
		t.Fatal("certificate was not renewed near expiry")
	}
}

func TestCallsWithoutNodeCertificateRefused(t *testing.T) {
	cp := newControlPlane(t, nil)
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := cp.NewGRPCServer()
	go srv.Serve(lis)
	defer srv.Stop()

	conn, err := grpc.NewClient(lis.Addr().String(), grpc.WithTransportCredentials(credentials.NewTLS(&tls.Config{
		MinVersion:         tls.VersionTLS13,
		InsecureSkipVerify: true, // this test is about the server refusing us
	})))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	client := agentv1.NewAgentServiceClient(conn)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	stream, err := client.WatchDesiredState(ctx, &agentv1.WatchDesiredStateRequest{})
	if err == nil {
		_, err = stream.Recv()
	}
	if status.Code(err) != codes.Unauthenticated {
		t.Fatalf("WatchDesiredState: err = %v, want Unauthenticated", err)
	}
	if _, err := client.RenewCertificate(ctx, &agentv1.RenewCertificateRequest{}); status.Code(err) != codes.Unauthenticated {
		t.Fatalf("RenewCertificate: err = %v, want Unauthenticated", err)
	}
	if _, err := client.Enroll(ctx, &agentv1.EnrollRequest{Token: "garbage"}); status.Code(err) != codes.Unauthenticated {
		t.Fatalf("Enroll with a bad token: err = %v, want Unauthenticated", err)
	}
}

func TestCleanInfo(t *testing.T) {
	long := make([]rune, 400)
	for i := range long {
		long[i] = 'é'
	}
	got := cleanInfo(&agentv1.NodeInfo{Hostname: "web\x1b[31m-1\n", Os: string(long)})
	if got.Hostname != "web-1" {
		t.Errorf("Hostname = %q", got.Hostname)
	}
	if n := len([]rune(got.OS)); n != 253 {
		t.Errorf("OS has %d runes, want 253", n)
	}
}
