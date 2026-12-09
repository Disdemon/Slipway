package agent_test

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	agentv1 "github.com/Disdemon/Slipway/gen/go/slipway/agent/v1"
	"github.com/Disdemon/Slipway/internal/agent"
	"github.com/Disdemon/Slipway/internal/controlplane"
	"github.com/Disdemon/Slipway/internal/jointoken"
	"github.com/Disdemon/Slipway/internal/state"
)

var quiet = slog.New(slog.DiscardHandler)

var info = &agentv1.NodeInfo{Hostname: "web-1", Os: "linux", Arch: "amd64", AgentVersion: "test"}

type cluster struct {
	cp   *controlplane.ControlPlane
	addr string
}

// startCluster runs a control plane with a real TLS listener on loopback.
func startCluster(t *testing.T) *cluster {
	t.Helper()
	dir := t.TempDir()
	store, err := state.OpenFileStore(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	cp, err := controlplane.New(controlplane.Config{
		DataDir:       dir,
		Hosts:         []string{"127.0.0.1"},
		AgentEndpoint: lis.Addr().String(),
		Logger:        quiet,
	}, store)
	if err != nil {
		t.Fatal(err)
	}
	srv := cp.NewGRPCServer()
	go srv.Serve(lis)
	t.Cleanup(srv.Stop)
	return &cluster{cp: cp, addr: lis.Addr().String()}
}

func (c *cluster) token(t *testing.T, uses int) string {
	t.Helper()
	tok, err := c.cp.CreateJoinToken(context.Background(), time.Hour, uses)
	if err != nil {
		t.Fatal(err)
	}
	return tok.Token
}

func ctx(t *testing.T) context.Context {
	c, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)
	return c
}

// runAgent starts an agent and returns it with a channel that receives Run's
// result.
func runAgent(t *testing.T, ctx context.Context, dataDir string) (*agent.Agent, <-chan error) {
	t.Helper()
	a, err := agent.New(dataDir, info, quiet)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx) }()
	return a, done
}

func waitForGeneration(t *testing.T, a *agent.Agent, want uint64) {
	t.Helper()
	deadline := time.After(10 * time.Second)
	for {
		changed := a.Changed()
		if cur := a.Current(); cur != nil && cur.GetGeneration() >= want {
			if cur.GetGeneration() != want {
				t.Fatalf("generation = %d, want %d", cur.GetGeneration(), want)
			}
			return
		}
		select {
		case <-changed:
		case <-deadline:
			t.Fatalf("timed out waiting for generation %d (have %v)", want, a.Current())
		}
	}
}

func TestJoinWatchAndCache(t *testing.T) {
	c := startCluster(t)
	dataDir := t.TempDir()

	id, err := agent.Join(ctx(t), c.addr, c.token(t, 1), dataDir, info)
	if err != nil {
		t.Fatalf("join: %v", err)
	}
	if !strings.HasPrefix(id.NodeID, "node-") {
		t.Fatalf("node ID = %q", id.NodeID)
	}

	runCtx, stop := context.WithCancel(ctx(t))
	a, done := runAgent(t, runCtx, dataDir)
	waitForGeneration(t, a, 1)

	// The control plane sees the node as connected.
	nodes, err := c.cp.ListNodes(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(nodes) != 1 || nodes[0].ID != id.NodeID || nodes[0].Hostname != "web-1" || !nodes[0].Connected {
		t.Fatalf("nodes = %+v", nodes)
	}

	// A change is pushed to the connected agent.
	if _, err := c.cp.UpdateDesiredState(context.Background(), id.NodeID); err != nil {
		t.Fatal(err)
	}
	waitForGeneration(t, a, 2)

	stop()
	if err := <-done; err != nil {
		t.Fatalf("Run returned %v after cancel, want nil", err)
	}

	// A new agent process starts from the verified cache, before connecting.
	restarted, err := agent.New(dataDir, info, quiet)
	if err != nil {
		t.Fatal(err)
	}
	if got := restarted.Current().GetGeneration(); got != 2 {
		t.Fatalf("cached generation = %d, want 2", got)
	}
}

func TestTamperedCacheIsIgnored(t *testing.T) {
	c := startCluster(t)
	dataDir := t.TempDir()
	if _, err := agent.Join(ctx(t), c.addr, c.token(t, 1), dataDir, info); err != nil {
		t.Fatal(err)
	}
	runCtx, stop := context.WithCancel(ctx(t))
	a, done := runAgent(t, runCtx, dataDir)
	waitForGeneration(t, a, 1)
	stop()
	<-done

	cache := filepath.Join(dataDir, "desired-state.pb")
	raw, err := os.ReadFile(cache)
	if err != nil {
		t.Fatal(err)
	}
	raw[len(raw)-1] ^= 0xff // flip bits in the signature
	if err := os.WriteFile(cache, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	restarted, err := agent.New(dataDir, info, quiet)
	if err != nil {
		t.Fatal(err)
	}
	if restarted.Current() != nil {
		t.Fatalf("tampered cache was accepted: %v", restarted.Current())
	}
}

func TestTokenIsSingleUse(t *testing.T) {
	c := startCluster(t)
	tok := c.token(t, 1)
	if _, err := agent.Join(ctx(t), c.addr, tok, t.TempDir(), info); err != nil {
		t.Fatalf("first join: %v", err)
	}
	_, err := agent.Join(ctx(t), c.addr, tok, t.TempDir(), info)
	if status.Code(errors.Unwrap(err)) != codes.Unauthenticated {
		t.Fatalf("second join: err = %v, want Unauthenticated", err)
	}
}

func TestWrongSecretRejected(t *testing.T) {
	c := startCluster(t)
	tok, err := jointoken.Parse(c.token(t, 1))
	if err != nil {
		t.Fatal(err)
	}
	other, err := jointoken.Generate(tok.CAFingerprint)
	if err != nil {
		t.Fatal(err)
	}
	tok.Secret = other.Secret
	_, err = agent.Join(ctx(t), c.addr, tok.String(), t.TempDir(), info)
	if status.Code(errors.Unwrap(err)) != codes.Unauthenticated {
		t.Fatalf("err = %v, want Unauthenticated", err)
	}
}

func TestJoinRefusesServerWithOtherCA(t *testing.T) {
	c := startCluster(t)
	impostor := startCluster(t)
	// A genuine token for c, sent to a server with a different CA: the agent
	// must refuse it before sending the token.
	_, err := agent.Join(ctx(t), impostor.addr, c.token(t, 1), t.TempDir(), info)
	if err == nil || !strings.Contains(err.Error(), "did not present the CA") {
		t.Fatalf("err = %v, want the CA pin to fail", err)
	}
}

func TestJoinTwiceRefused(t *testing.T) {
	c := startCluster(t)
	dataDir := t.TempDir()
	if _, err := agent.Join(ctx(t), c.addr, c.token(t, 2), dataDir, info); err != nil {
		t.Fatal(err)
	}
	_, err := agent.Join(ctx(t), c.addr, c.token(t, 1), dataDir, info)
	if err == nil || !strings.Contains(err.Error(), "already joined") {
		t.Fatalf("err = %v, want already joined", err)
	}
}

func TestRemovedNodeIsRejected(t *testing.T) {
	c := startCluster(t)
	dataDir := t.TempDir()
	id, err := agent.Join(ctx(t), c.addr, c.token(t, 1), dataDir, info)
	if err != nil {
		t.Fatal(err)
	}
	a, done := runAgent(t, ctx(t), dataDir)
	waitForGeneration(t, a, 1)

	if err := c.cp.RemoveNode(context.Background(), id.NodeID); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if !errors.Is(err, agent.ErrRejected) {
			t.Fatalf("Run returned %v, want ErrRejected", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("agent kept running after its node was removed")
	}
}

func TestNodeFromOtherClusterRejected(t *testing.T) {
	a := startCluster(t)
	b := startCluster(t)
	dataDir := t.TempDir()
	if _, err := agent.Join(ctx(t), a.addr, a.token(t, 1), dataDir, info); err != nil {
		t.Fatal(err)
	}
	// Point the enrolled node at cluster b: it must not trust b's server.
	node := filepath.Join(dataDir, "node.json")
	raw, err := os.ReadFile(node)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(node, []byte(strings.Replace(string(raw), a.addr, b.addr, 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	runCtx, stop := context.WithTimeout(ctx(t), 2*time.Second)
	defer stop()
	ag, done := runAgent(t, runCtx, dataDir)
	if err := <-done; err != nil {
		t.Fatalf("Run returned %v, want nil after timeout", err)
	}
	if ag.Current() != nil {
		t.Fatal("agent accepted state from a server outside its cluster")
	}
}
