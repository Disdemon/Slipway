package agent_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/agent"
	"github.com/Disdemon/DokForge/internal/controlplane"
	"github.com/Disdemon/DokForge/internal/gitsource"
	"github.com/Disdemon/DokForge/internal/jointoken"
	"github.com/Disdemon/DokForge/internal/pgtest"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/state/statetest"
	"github.com/Disdemon/DokForge/internal/workload"
)

func TestMain(m *testing.M) {
	// The stand-ins for git hosts are on this machine.
	gitsource.DefaultClient = &http.Client{Timeout: 30 * time.Second}
	pgtest.Main(m)
}

var quiet = slog.New(slog.DiscardHandler)

var info = &agentv1.NodeInfo{Hostname: "web-1", Os: "linux", Arch: "amd64", AgentVersion: "test"}

type cluster struct {
	cp    *controlplane.ControlPlane
	store state.Store
	addr  string
}

// startCluster runs a control plane with a real TLS listener on loopback.
func startCluster(t *testing.T) *cluster { return startClusterWith(t, nil) }

// startClusterWith is startCluster with changes to the control plane's
// configuration.
func startClusterWith(t *testing.T, configure func(*controlplane.Config)) *cluster {
	t.Helper()
	dir := t.TempDir()
	store := statetest.Open(t)
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	cfg := controlplane.Config{
		DataDir:       dir,
		Hosts:         []string{"127.0.0.1"},
		AgentEndpoint: lis.Addr().String(),
		Logger:        quiet,
	}
	if configure != nil {
		configure(&cfg)
	}
	cp, err := controlplane.New(cfg, store)
	if err != nil {
		t.Fatal(err)
	}
	srv := cp.NewGRPCServer()
	go srv.Serve(lis)
	t.Cleanup(srv.Stop)
	return &cluster{cp: cp, store: store, addr: lis.Addr().String()}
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

	if err := c.cp.RemoveNode(context.Background(), id.NodeID, nil); err != nil {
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

func TestServicesFlowToAgentAndStatusFlowsBack(t *testing.T) {
	c := startCluster(t)
	dataDir := t.TempDir()
	id, err := agent.Join(ctx(t), c.addr, c.token(t, 1), dataDir, info)
	if err != nil {
		t.Fatal(err)
	}
	a, _ := runAgent(t, ctx(t), dataDir)
	waitForGeneration(t, a, 1)

	spec := workload.Spec{Name: "web", Image: "nginx:1.27", Env: map[string]string{"MODE": "prod"}}
	svc, err := c.cp.PutService(context.Background(), "default", "", spec, state.ServiceOptions{
		Domains: []state.Domain{{Host: "web.example.com", Port: 8080}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if svc.NodeID != id.NodeID {
		t.Fatalf("service placed on %q, want the only node %s", svc.NodeID, id.NodeID)
	}
	gen := c.generation(t, id.NodeID)
	waitForGeneration(t, a, gen)
	got := a.Current().GetWorkloads()
	want := svc.Workload()
	if len(got) != 1 || got[0].GetName() != "default-web" || workload.FromProto(got[0]).Hash() != want.Hash() {
		t.Fatalf("agent received %v", got)
	}
	routes := a.Current().GetRoutes()
	if len(routes) != 1 || routes[0].GetDomain() != "web.example.com" || routes[0].GetWorkload() != "default-web" || routes[0].GetPort() != 8080 {
		t.Fatalf("agent received routes %v", routes)
	}

	// What the reconciler would report after starting the container.
	a.SetStatus(&agentv1.ReportStatusRequest{Generation: gen, Workloads: []*agentv1.WorkloadStatus{{
		Name:        "default-web",
		State:       agentv1.WorkloadState_WORKLOAD_STATE_RUNNING,
		ContainerId: "abc123",
		SpecHash:    want.Hash(),
	}}, Proxy: &agentv1.ProxyStatus{State: agentv1.WorkloadState_WORKLOAD_STATE_RUNNING}})
	deadline := time.Now().Add(10 * time.Second)
	for {
		services, err := c.cp.ListServices(context.Background(), "default", "")
		if err != nil {
			t.Fatal(err)
		}
		if st := services[0].Status; st != nil {
			if st.State != "running" || st.ContainerID != "abc123" || !st.Current {
				t.Fatalf("status = %+v", st)
			}
			if p := c.proxyStatus(t, id.NodeID); p == nil || p.State != "running" {
				t.Fatalf("proxy status = %+v", p)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("status never arrived: %+v", services)
		}
		time.Sleep(20 * time.Millisecond)
	}

	// Invalid services are refused by the control plane.
	_, err = c.cp.PutService(context.Background(), "default", "", workload.Spec{Name: "Bad Name", Image: "x"}, state.ServiceOptions{})
	if !errors.Is(err, controlplane.ErrInvalidArgument) {
		t.Fatalf("invalid service: err = %v", err)
	}

	// Deleting the service empties the node's desired state.
	if err := c.cp.DeleteService(context.Background(), "default", "", "web"); err != nil {
		t.Fatal(err)
	}
	waitForGeneration(t, a, c.generation(t, id.NodeID))
	if n := len(a.Current().GetWorkloads()); n != 0 {
		t.Fatalf("agent still has %d workloads", n)
	}
}

// proxyStatus returns what a node last reported about its edge proxy.
func (c *cluster) proxyStatus(t *testing.T, nodeID string) *controlplane.ProxyStatus {
	t.Helper()
	nodes, err := c.cp.ListNodes(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range nodes {
		if n.ID == nodeID {
			return n.Proxy
		}
	}
	return nil
}

// generation returns a node's current desired-state generation.
func (c *cluster) generation(t *testing.T, nodeID string) uint64 {
	t.Helper()
	nodes, err := c.cp.ListNodes(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range nodes {
		if n.ID == nodeID {
			return n.Generation
		}
	}
	t.Fatalf("node %s not found", nodeID)
	return 0
}

// TestFailedDeployRollsBack drives the deploy flow across the gRPC API: the
// agent's report settles deploys, and a failure rolls the service back.
func TestFailedDeployRollsBack(t *testing.T) {
	c := startCluster(t)
	dataDir := t.TempDir()
	id, err := agent.Join(ctx(t), c.addr, c.token(t, 1), dataDir, info)
	if err != nil {
		t.Fatal(err)
	}
	a, _ := runAgent(t, ctx(t), dataDir)
	bg := context.Background()

	put := func(image string) controlplane.ServiceView {
		t.Helper()
		svc, err := c.cp.PutService(bg, "default", "", workload.Spec{Name: "web", Image: image}, state.ServiceOptions{})
		if err != nil {
			t.Fatal(err)
		}
		waitForGeneration(t, a, c.generation(t, id.NodeID))
		if d := a.Current().GetWorkloads()[0].GetDeploy(); d != uint64(svc.Deploy.Number) {
			t.Fatalf("agent got deploy %d, want %d", d, svc.Deploy.Number)
		}
		return svc
	}
	report := func(st *agentv1.WorkloadStatus) {
		st.Name = "default-web"
		a.SetStatus(&agentv1.ReportStatusRequest{Generation: c.generation(t, id.NodeID), Workloads: []*agentv1.WorkloadStatus{st}})
	}
	waitDeploy := func(number int, status state.DeployStatus) []state.Deploy {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for {
			ds, err := c.cp.ListDeploys(bg, "default", "", "web")
			if err != nil {
				t.Fatal(err)
			}
			for _, d := range ds {
				if d.Number == number && d.Status == status {
					return ds
				}
			}
			if time.Now().After(deadline) {
				t.Fatalf("deploy #%d never became %s: %+v", number, status, ds)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}

	v1 := put("app:1")
	report(&agentv1.WorkloadStatus{State: agentv1.WorkloadState_WORKLOAD_STATE_RUNNING, SpecHash: v1.Workload().Hash()})
	waitDeploy(1, state.DeploySucceeded)

	v2 := put("app:2")
	report(&agentv1.WorkloadStatus{
		State: agentv1.WorkloadState_WORKLOAD_STATE_RUNNING, SpecHash: v1.Workload().Hash(),
		FailedSpecHash: v2.Workload().Hash(), FailedDeploy: 2, FailedMessage: "health check did not pass",
	})
	waitDeploy(2, state.DeployFailed)
	ds := waitDeploy(3, state.DeployPending)
	if ds[0].Number != 3 || !ds[0].Automatic || ds[0].RollbackOf != 1 || ds[0].Spec.Image != "app:1" {
		t.Fatalf("rollback deploy = %+v", ds[0])
	}
	// The audit entry is written just after the rollback deploy.
	var es []state.AuditEntry
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		var err error
		es, err = c.cp.Audit(bg, state.AuditFilter{Action: "deploy.auto_rollback"})
		if err != nil {
			t.Fatal(err)
		}
		if len(es) > 0 || time.Now().After(deadline) {
			break
		}
	}
	if len(es) != 1 || es[0].ActorKind != state.ActorSystem || !strings.Contains(string(es[0].Details), `"to_deploy":1`) {
		t.Fatalf("rollback audit entries %+v", es)
	}
	// The node is told to run app:1 again, which it still does.
	waitForGeneration(t, a, c.generation(t, id.NodeID))
	if w := a.Current().GetWorkloads()[0]; w.GetImage() != "app:1" || w.GetDeploy() != 3 {
		t.Fatalf("agent has %v", w)
	}
	report(&agentv1.WorkloadStatus{State: agentv1.WorkloadState_WORKLOAD_STATE_RUNNING, SpecHash: v1.Workload().Hash()})
	waitDeploy(3, state.DeploySucceeded)

	// Rolling back by hand needs an earlier deploy that succeeded.
	if _, err := c.cp.Rollback(bg, "default", "", "web", 2); !errors.Is(err, controlplane.ErrInvalidArgument) {
		t.Fatalf("rollback to a failed deploy: %v", err)
	}
}

func TestRepoint(t *testing.T) {
	c := startCluster(t)
	dataDir := t.TempDir()
	if _, err := agent.Repoint(dataDir, "new.example.com:7443"); !errors.Is(err, agent.ErrNotEnrolled) {
		t.Fatalf("before joining: %v", err)
	}
	id, err := agent.Join(ctx(t), c.addr, c.token(t, 1), dataDir, info)
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"", "new.example.com", ":7443"} {
		if _, err := agent.Repoint(dataDir, bad); err == nil {
			t.Errorf("repointed to %q", bad)
		}
	}
	old, err := agent.Repoint(dataDir, "new.example.com:7443")
	if err != nil || old != c.addr {
		t.Fatalf("repoint: %q %v", old, err)
	}
	got, err := agent.LoadIdentity(dataDir)
	if err != nil || got.Server != "new.example.com:7443" || got.NodeID != id.NodeID {
		t.Fatalf("after repoint: %+v %v", got, err)
	}
}

// One byte that is not text, or much output at once, must not keep the rest of
// a report from dokd.
func TestReportWithBadBytesAndMuchOutputArrives(t *testing.T) {
	c := startCluster(t)
	dataDir := t.TempDir()
	if _, err := agent.Join(ctx(t), c.addr, c.token(t, 1), dataDir, info); err != nil {
		t.Fatal(err)
	}
	a, _ := runAgent(t, ctx(t), dataDir)
	waitForGeneration(t, a, 1)
	if _, err := c.cp.PutService(context.Background(), "default", "", workload.Spec{Name: "web", Image: "nginx"}, state.ServiceOptions{}); err != nil {
		t.Fatal(err)
	}
	st := &agentv1.ReportStatusRequest{Workloads: []*agentv1.WorkloadStatus{{
		Name: "default-web", State: agentv1.WorkloadState_WORKLOAD_STATE_RUNNING, Message: "it said \xff\xfe",
	}}}
	for i := range 150 { // over the 4 MiB dokd takes, and over 100 of a kind
		st.CronRuns = append(st.CronRuns, &agentv1.CronRunStatus{JobId: fmt.Sprintf("job-%d", i), Number: 1,
			State: agentv1.CronRunState_CRON_RUN_STATE_SUCCEEDED, Output: strings.Repeat("line\n", 10_000)})
	}
	a.SetStatus(st)
	deadline := time.Now().Add(15 * time.Second)
	for {
		services, err := c.cp.ListServices(context.Background(), "default", "")
		if err != nil {
			t.Fatal(err)
		}
		if services[0].Status != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the report never arrived")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// The config files of a few apps are more than gRPC's own limit of 4 MiB.
func TestLargeDesiredStateArrives(t *testing.T) {
	c := startCluster(t)
	dataDir := t.TempDir()
	id, err := agent.Join(ctx(t), c.addr, c.token(t, 1), dataDir, info)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 12 {
		spec := workload.Spec{Name: fmt.Sprintf("app-%d", i), Image: "nginx", Env: map[string]string{"CONFIG": strings.Repeat("x", 500<<10)},
			Files: []workload.File{{Path: "/etc/app.conf", Variable: "CONFIG"}}}
		if _, err := c.cp.PutService(context.Background(), "default", "", spec, state.ServiceOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	a, _ := runAgent(t, ctx(t), dataDir)
	waitForGeneration(t, a, c.generation(t, id.NodeID))
	if n := len(a.Current().GetWorkloads()); n != 12 {
		t.Fatalf("%d workloads arrived", n)
	}
	// What dokd plans goes by its clock.
	if d := time.Since(a.Now()).Abs(); d > 5*time.Second {
		t.Fatalf("the agent's idea of dokd's time is %s off", d)
	}
}
