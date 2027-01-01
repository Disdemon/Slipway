package controlplane

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"

	agentv1 "github.com/Disdemon/Slipway/gen/go/slipway/agent/v1"
	"github.com/Disdemon/Slipway/internal/jointoken"
	"github.com/Disdemon/Slipway/internal/state"
	"github.com/Disdemon/Slipway/internal/upgrade"
	"github.com/Disdemon/Slipway/internal/version"
)

// fakeAgent answers upgrade requests as a node would.
type fakeAgent struct {
	id string
	// kind: "good" comes back on the new version; "bad" never does; "old"
	// does not know the request.
	kind string

	mu       sync.Mutex
	upgraded bool
	finished []bool // the keep of each FinishUpgradeRequest
}

func (a *fakeAgent) finishes() []bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]bool{}, a.finished...)
}

// connect attaches the agent's request stream and answers its requests.
func (a *fakeAgent) connect(t *testing.T, cp *ControlPlane, ctx context.Context) {
	t.Helper()
	svc := &agentService{cp: cp}
	nodeCtx := context.WithValue(ctx, nodeIDKey{}, a.id)
	sub := cp.hub.subscribe(a.id, time.Now(), true, true, true, true, true, true, true, true, true, true)
	context.AfterFunc(ctx, func() { cp.hub.unsubscribe(sub, time.Now()) })
	stream := &fakeRequestStream{ctx: nodeCtx, sent: make(chan *agentv1.WatchRequestsResponse, 4)}
	go func() { _ = svc.WatchRequests(&agentv1.WatchRequestsRequest{}, stream) }()
	running := &agentv1.ReportStatusRequest{Workloads: []*agentv1.WorkloadStatus{
		{Name: "web", State: agentv1.WorkloadState_WORKLOAD_STATE_RUNNING},
	}}
	if _, err := svc.ReportStatus(nodeCtx, running); err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			var req *agentv1.WatchRequestsResponse
			select {
			case <-ctx.Done():
				return
			case req = <-stream.sent:
			}
			reply := &agentv1.ReplyRequest{Id: req.GetId(), Reply: &agentv1.ReplyRequest_Upgrade{Upgrade: &agentv1.UpgradeAgentReply{}}}
			switch {
			case a.kind == "old":
				reply = &agentv1.ReplyRequest{Id: req.GetId(), Error: "the node does not take this request"}
			case req.GetFinishUpgrade() != nil:
				a.mu.Lock()
				a.finished = append(a.finished, req.GetFinishUpgrade().GetKeep())
				a.mu.Unlock()
			case req.GetUpgrade() != nil:
				if req.GetUpgrade().GetVersion() != version.Version || req.GetUpgrade().GetSha256() == "" || req.GetUpgrade().GetConfirmWithinSeconds() == 0 {
					reply = &agentv1.ReplyRequest{Id: req.GetId(), Error: fmt.Sprintf("bad request %v", req)}
				}
			}
			if _, err := svc.Reply(nodeCtx, reply); err != nil {
				t.Error(err)
			}
			if req.GetUpgrade() != nil && a.kind == "good" {
				// The new agent connects and reports.
				time.Sleep(5 * time.Millisecond)
				if err := cp.store.UpdateNodeInfo(ctx, a.id, state.NodeInfo{Hostname: a.id, OS: "linux", Arch: "amd64", AgentVersion: version.Version}); err != nil {
					t.Error(err)
				}
				if _, err := svc.ReportStatus(nodeCtx, running); err != nil {
					t.Error(err)
				}
				a.mu.Lock()
				a.upgraded = true
				a.mu.Unlock()
			}
		}
	}()
	for i := 0; ; i++ {
		cp.requests.mu.Lock()
		attached := cp.requests.nodes[a.id] != nil
		cp.requests.mu.Unlock()
		if attached {
			return
		}
		if i > 1000 {
			t.Fatal("stream never attached")
		}
		time.Sleep(time.Millisecond)
	}
}

// upgradeCluster makes a control plane on v1.1.0 with slip-agent v1.1.0
// for amd64 in its data directory, and nodes on v1.0.0.
func upgradeCluster(t *testing.T, nodes ...string) *ControlPlane {
	t.Helper()
	old := version.Version
	version.Version = "v1.1.0"
	t.Cleanup(func() { version.Version = old })
	AgentUpgradeTimeout, agentUpgradePoll = 300*time.Millisecond, 5*time.Millisecond
	t.Cleanup(func() { AgentUpgradeTimeout, agentUpgradePoll = 3*time.Minute, time.Second })
	AgentReconnectGrace = 20 * time.Millisecond
	t.Cleanup(func() { AgentReconnectGrace = 90 * time.Second })

	cp := newControlPlane(t, nil)
	dir := upgrade.ReleaseDir(cp.upgrades.dataDir, "v1.1.0")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	agent := []byte("slip-agent v1.1.0")
	if err := os.WriteFile(filepath.Join(dir, "slip-agent-linux-amd64"), agent, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, upgrade.SumsFile), []byte(sha(agent)+"  slip-agent-linux-amd64\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	now := time.Now()
	if len(nodes) > 0 {
		if err := cp.store.AddJoinToken(ctx, state.JoinToken{ID: "tok", SecretHash: jointoken.HashSecret("s"), CreatedAt: now,
			ExpiresAt: now.Add(time.Hour), UsesLeft: len(nodes)}); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range nodes {
		if _, err := cp.store.EnrollNode(ctx, "tok", "s", now, state.Node{ID: id, Hostname: id, OS: "linux", Arch: "amd64", AgentVersion: "v1.0.0", EnrolledAt: now}); err != nil {
			t.Fatal(err)
		}
	}
	return cp
}

func waitUpgrade(t *testing.T, cp *ControlPlane) *upgrade.Status {
	t.Helper()
	for i := 0; ; i++ {
		st, err := upgrade.ReadStatus(cp.upgrades.dataDir)
		if err != nil {
			t.Fatal(err)
		}
		if st != nil && !upgrade.Active(st.State) && !cp.upgrades.isBusy() {
			return st
		}
		if i > 2000 {
			t.Fatalf("the upgrade did not finish: %+v", st)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestUpgradeServers(t *testing.T) {
	cp := upgradeCluster(t, "a", "b", "c", "d", "e", "old", "offline")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	agents := map[string]*fakeAgent{}
	for _, id := range []string{"a", "b", "c", "d", "e", "old"} {
		kind := "good"
		if id == "old" {
			kind = "old"
		}
		agents[id] = &fakeAgent{id: id, kind: kind}
		agents[id].connect(t, cp, ctx)
	}

	// slipd was upgraded: on start it records that and upgrades the servers,
	// the first alone, then waves of a quarter.
	if err := upgrade.WriteStatus(cp.upgrades.dataDir, &upgrade.Status{ID: "u1", From: "v1.0.0", To: "v1.1.0", StartedBy: "owner@example.test",
		StartedAt: time.Now(), State: upgrade.StateServers}); err != nil {
		t.Fatal(err)
	}
	cp.resumeUpgrade(ctx)
	st := waitUpgrade(t, cp)
	if st.State != upgrade.StateDone || !st.Recorded {
		t.Fatalf("status = %+v", st)
	}
	got := map[string]string{}
	waves := map[string]int{}
	for _, s := range st.Servers {
		got[s.Hostname] = s.State
		waves[s.Hostname] = s.Wave
	}
	want := map[string]string{"a": "done", "b": "done", "c": "done", "d": "done", "e": "done", "old": "skipped", "offline": "skipped"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("servers = %v, want %v", got, want)
	}
	// Six to do: "a" first, then waves of two.
	if fmt.Sprint(waves) != fmt.Sprint(map[string]int{"a": 0, "b": 1, "c": 1, "d": 2, "e": 2, "old": 3, "offline": 0}) {
		t.Errorf("waves = %v", waves)
	}
	for _, id := range []string{"a", "b", "c", "d", "e"} {
		if f := agents[id].finishes(); len(f) != 1 || !f[0] {
			t.Errorf("%s was told %v", id, f)
		}
	}
	for _, s := range st.Servers {
		if s.Hostname == "old" && !strings.Contains(s.Message, "too old") {
			t.Errorf("old: %q", s.Message)
		}
	}
	entries, err := cp.Audit(ctx, state.AuditFilter{Action: "slipd.upgrade"})
	if err != nil || len(entries) != 1 || entries[0].ActorKind != state.ActorSystem || !strings.Contains(string(entries[0].Details), `"started_by":"owner@example.test"`) {
		t.Errorf("slipd upgrade entries = %+v, %v", entries, err)
	}
	if entries, _ := cp.Audit(ctx, state.AuditFilter{Action: "server.upgrade"}); len(entries) != 5 {
		t.Errorf("%d server upgrade entries", len(entries))
	}
	// Recorded once: picking the status up again adds nothing.
	cp.resumeUpgrade(ctx)
	if entries, _ := cp.Audit(ctx, state.AuditFilter{Action: "slipd.upgrade"}); len(entries) != 1 {
		t.Errorf("%d slipd upgrade entries after a second start", len(entries))
	}

	info, err := cp.Upgrade(ctx)
	if err != nil || info.Version != "v1.1.0" || len(info.Servers) != 7 || info.Status.ID != "u1" {
		t.Errorf("info = %+v, %v", info, err)
	}

	// Nothing is behind but "old", which cannot upgrade itself.
	st2, err := cp.UpgradeServers(ctx, "owner@example.test")
	if err != nil {
		t.Fatal(err)
	}
	if done := waitUpgrade(t, cp); done.ID != st2.ID || done.State != upgrade.StateDone {
		t.Errorf("second rollout = %+v", done)
	}
}

// An upgrade that was cut off by a restart of the server, and that nothing takes
// up again, ends with the slipd that runs. One that is at work is left alone.
func TestResumeUpgradeCutOff(t *testing.T) {
	cp := upgradeCluster(t)
	poll, left := upgradePoll, upgradeLeft
	upgradePoll, upgradeLeft = time.Millisecond, 20*time.Millisecond
	t.Cleanup(func() { upgradePoll, upgradeLeft = poll, left })
	ctx := context.Background()
	for _, tc := range []struct{ from, to, state, want string }{
		{"v1.0.0", "v1.1.0", upgrade.StateUpgrading, upgrade.StateDone},
		{"v1.1.0", "v1.2.0", upgrade.StateUpgrading, upgrade.StateFailed},
		{"v1.1.0", "v1.2.0", upgrade.StateRollingBack, upgrade.StateFailed},
	} {
		plan := upgrade.PlanPath(cp.upgrades.dataDir)
		if err := errors.Join(upgrade.WriteStatus(cp.upgrades.dataDir, &upgrade.Status{ID: tc.state + tc.to, From: tc.from, To: tc.to, State: tc.state, StartedAt: time.Now()}),
			os.WriteFile(plan, []byte("{}"), 0o600)); err != nil {
			t.Fatal(err)
		}
		cp.upgrades.cfg.UnderWay = func(context.Context) bool { return true }
		busy, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
		cp.resumeUpgrade(busy)
		cancel()
		if st, err := upgrade.ReadStatus(cp.upgrades.dataDir); err != nil || st.State != tc.state {
			t.Errorf("%+v: while it is at work: %+v, %v", tc, st, err)
		}

		cp.upgrades.cfg.UnderWay = func(context.Context) bool { return false }
		cp.resumeUpgrade(ctx)
		if st := waitUpgrade(t, cp); st.State != tc.want || !st.Recorded {
			t.Errorf("%+v: %+v", tc, st)
		}
		if _, err := os.Stat(plan); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%+v: the plan was kept: %v", tc, err)
		}
	}
}

// A server whose agent was upgraded just before slipd stopped is told to keep
// it. Otherwise it would put the old one back some minutes later.
func TestRolloutResumesConfirm(t *testing.T) {
	cp := upgradeCluster(t, "a", "b")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	agents := map[string]*fakeAgent{}
	for _, id := range []string{"a", "b"} {
		if err := cp.store.UpdateNodeInfo(ctx, id, state.NodeInfo{Hostname: id, OS: "linux", Arch: "amd64", AgentVersion: version.Version}); err != nil {
			t.Fatal(err)
		}
		agents[id] = &fakeAgent{id: id, kind: "good"}
		agents[id].connect(t, cp, ctx)
	}
	if err := upgrade.WriteStatus(cp.upgrades.dataDir, &upgrade.Status{ID: "u1", From: "v1.0.0", To: "v1.1.0", StartedAt: time.Now(), State: upgrade.StateServers,
		Servers: []upgrade.Server{{NodeID: "a", Hostname: "a", State: upgrade.ServerUpgrading}, {NodeID: "b", Hostname: "b", State: upgrade.ServerDone}}}); err != nil {
		t.Fatal(err)
	}
	cp.resumeUpgrade(ctx)
	if st := waitUpgrade(t, cp); st.State != upgrade.StateDone || len(st.Servers) != 1 || st.Servers[0].State != upgrade.ServerDone {
		t.Errorf("status = %+v", st)
	}
	if a, b := agents["a"].finishes(), agents["b"].finishes(); len(a) != 1 || !a[0] || len(b) != 0 {
		t.Errorf("a was told %v, b %v", a, b)
	}
}

func TestUpgradeServersStops(t *testing.T) {
	cp := upgradeCluster(t, "a", "b", "c", "d", "e")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	agents := map[string]*fakeAgent{}
	for _, id := range []string{"a", "b", "c", "d", "e"} {
		kind := "good"
		if id == "b" {
			kind = "bad"
		}
		agents[id] = &fakeAgent{id: id, kind: kind}
		agents[id].connect(t, cp, ctx)
	}
	if _, err := cp.UpgradeServers(ctx, "owner@example.test"); err != nil {
		t.Fatal(err)
	}
	// One at a time.
	if _, err := cp.UpgradeServers(ctx, "owner@example.test"); !errors.Is(err, ErrConflict) {
		t.Errorf("second rollout: %v", err)
	}
	st := waitUpgrade(t, cp)
	if st.State != upgrade.StateServersStopped || !strings.Contains(st.Message, "b's new agent") || !strings.Contains(st.Message, "the 2 servers after it were left") {
		t.Fatalf("status = %+v", st)
	}
	got := map[string]string{}
	for _, s := range st.Servers {
		got[s.Hostname] = s.State
	}
	// a first; b and c in the second wave (c finished); d and e left.
	want := map[string]string{"a": "done", "b": "rolled_back", "c": "done", "d": "skipped", "e": "skipped"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("servers = %v, want %v", got, want)
	}
	if f := agents["b"].finishes(); len(f) != 1 || f[0] {
		t.Errorf("b was told %v, want to go back", f)
	}
	if f := agents["d"].finishes(); len(f) != 0 {
		t.Errorf("d was told %v", f)
	}
	if entries, _ := cp.Audit(ctx, state.AuditFilter{Action: "server.upgrade_rolled_back"}); len(entries) != 1 || !strings.Contains(string(entries[0].Details), `"hostname":"b"`) {
		t.Errorf("rolled back entries = %+v", entries)
	}
}

// A rollout right after slipd restarts waits for the servers whose agents
// lost it to connect again, and skips only those that stay away.
func TestUpgradeServersWaitsForReconnect(t *testing.T) {
	cp := upgradeCluster(t, "a", "late", "gone")
	AgentReconnectGrace = time.Second
	cp.started = time.Now()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a := &fakeAgent{id: "a", kind: "good"}
	a.connect(t, cp, ctx)
	if _, err := cp.UpgradeServers(ctx, "owner@example.test"); err != nil {
		t.Fatal(err)
	}
	for i := 0; ; i++ {
		st, _ := upgrade.ReadStatus(cp.upgrades.dataDir)
		if st != nil && st.Step == "Waiting for 2 servers to connect again" {
			break
		}
		if i > 1000 {
			t.Fatalf("the rollout did not wait: %+v", st)
		}
		time.Sleep(time.Millisecond)
	}
	late := &fakeAgent{id: "late", kind: "good"}
	late.connect(t, cp, ctx)
	st := waitUpgrade(t, cp)
	if st.State != upgrade.StateDone {
		t.Fatalf("status = %+v", st)
	}
	got := map[string]string{}
	for _, s := range st.Servers {
		got[s.Hostname] = s.State + suffixMsg(s.Message)
	}
	want := map[string]string{"a": "done", "late": "done", "gone": "skipped: offline; upgrade it from Settings once it is back"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("servers = %v, want %v", got, want)
	}
	if time.Since(cp.started) < AgentReconnectGrace {
		t.Errorf("gone was skipped before the grace ended")
	}

	// Long after slipd started, a rollout does not wait.
	cp.started = time.Now().Add(-time.Hour)
	began := time.Now()
	if _, err := cp.UpgradeServers(ctx, "owner@example.test"); err != nil {
		t.Fatal(err)
	}
	if st := waitUpgrade(t, cp); st.State != upgrade.StateDone || time.Since(began) > AgentReconnectGrace/2 {
		t.Errorf("second rollout = %+v after %s", st, time.Since(began))
	}
}

func suffixMsg(msg string) string {
	if msg == "" {
		return ""
	}
	return ": " + msg
}

func TestStartUpgradeRefuses(t *testing.T) {
	cp := upgradeCluster(t)
	ctx := context.Background()
	for _, tc := range []struct{ to, want string }{
		{"v1.1.0", "already runs"},
		{"v1.0.9", "older"},
		{"1.2", "not a release"},
	} {
		if _, err := cp.StartUpgrade(ctx, tc.to, "me"); !errors.Is(err, ErrInvalidArgument) || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v", tc.to, err)
		}
	}
	cp.upgrades.cfg.Blocked = "not here"
	if _, err := cp.StartUpgrade(ctx, "v1.2.0", "me"); !errors.Is(err, ErrUnavailable) {
		t.Errorf("blocked: %v", err)
	}
	cp.upgrades.cfg.Blocked = ""
	if err := upgrade.WriteStatus(cp.upgrades.dataDir, &upgrade.Status{ID: "x", To: "v1.2.0", State: upgrade.StateUpgrading}); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.StartUpgrade(ctx, "v1.2.0", "me"); !errors.Is(err, ErrConflict) {
		t.Errorf("under way: %v", err)
	}

	// A built-from-source slipd has no release for the servers.
	version.Version = "dev"
	if _, err := cp.UpgradeServers(ctx, "me"); !errors.Is(err, ErrInvalidArgument) {
		t.Errorf("dev: %v", err)
	}
}

type fakeBinaryStream struct {
	grpc.ServerStream
	ctx context.Context
	buf bytes.Buffer
}

func (s *fakeBinaryStream) Context() context.Context { return s.ctx }
func (s *fakeBinaryStream) Send(m *agentv1.GetAgentBinaryResponse) error {
	s.buf.Write(m.GetChunk())
	return nil
}

func TestGetAgentBinary(t *testing.T) {
	cp := upgradeCluster(t, "a")
	svc := &agentService{cp: cp}
	ctx := context.WithValue(context.Background(), nodeIDKey{}, "a")
	s := &fakeBinaryStream{ctx: ctx}
	if err := svc.GetAgentBinary(&agentv1.GetAgentBinaryRequest{Version: "v1.1.0", Arch: "amd64"}, s); err != nil {
		t.Fatal(err)
	}
	if s.buf.String() != "slip-agent v1.1.0" {
		t.Errorf("sent %q", s.buf.String())
	}
	for _, req := range []*agentv1.GetAgentBinaryRequest{{Version: "v1.0.0", Arch: "amd64"}, {Version: "v1.1.0", Arch: "arm64"}} {
		if err := svc.GetAgentBinary(req, &fakeBinaryStream{ctx: ctx}); err == nil {
			t.Errorf("%v was served", req)
		}
	}
}

func sha(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}
