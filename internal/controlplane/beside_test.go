package controlplane

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/jointoken"
	"github.com/Disdemon/DokForge/internal/movein"
	"github.com/Disdemon/DokForge/internal/state"
)

func TestMovingInOnTheSameServer(t *testing.T) {
	now := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	cp := newControlPlane(t, func() time.Time { return now })
	ctx := state.WithActor(context.Background(), state.Actor{Name: "user:1"})
	if err := cp.store.AddJoinToken(ctx, state.JoinToken{ID: "tok", SecretHash: jointoken.HashSecret("s"), CreatedAt: now,
		ExpiresAt: now.Add(time.Hour), UsesLeft: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.store.EnrollNode(ctx, "tok", "s", now, state.Node{ID: "n1", EnrolledAt: now}); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.SetBuilder(ctx, "n1", &state.BuilderSettings{}); err != nil {
		t.Fatal(err)
	}
	cp.hub.subscribe("n1", now, true, true, true, true, true, true, true, true, true, true)
	stream := cp.requests.attach("n1")
	agent := &agentService{cp: cp}
	report := func(b *agentv1.BesideStatus) {
		t.Helper()
		if _, err := agent.ReportStatus(context.WithValue(ctx, nodeIDKey{}, "n1"), &agentv1.ReportStatusRequest{
			Proxy: &agentv1.ProxyStatus{State: agentv1.WorkloadState_WORKLOAD_STATE_RUNNING, Beside: b}}); err != nil {
			t.Fatal(err)
		}
	}
	// answer gives the node's answer to the next request.
	answer := func(check func(*agentv1.WatchRequestsResponse) *agentv1.ReplyRequest) {
		go func() {
			req := <-stream.out
			rep := check(req)
			rep.Id = req.GetId()
			_, _ = agent.Reply(context.WithValue(ctx, nodeIDKey{}, "n1"), rep)
		}()
	}

	b, err := os.ReadFile("../movein/testdata/dokploy.json")
	if err != nil {
		t.Fatal(err)
	}
	var answers map[string]json.RawMessage
	if err := json.Unmarshal(b, &answers); err != nil {
		t.Fatal(err)
	}
	// The cache runs on another server of Dokploy's.
	const cache = "/api/redis.one?redisId=rd_demo0001"
	answers[cache] = json.RawMessage(strings.Replace(string(answers[cache]), "{", `{"server": {"name": "worker-2", "ipAddress": "203.0.113.9"},`, 1))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a, ok := answers[r.URL.RequestURI()]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
		}
		_, _ = w.Write(a)
	}))
	defer srv.Close()

	if _, err := cp.ReadMoveIn(ctx, MoveInRequest{Node: "n1", Address: srv.URL, Key: "k"}); err == nil || !strings.Contains(err.Error(), "does not share") {
		t.Errorf("a server that is not shared: %v", err)
	}
	report(&agentv1.BesideStatus{Platform: "dokploy", Here: []string{"dash.example.com"}, There: []string{"shop.example.com", "not a domain"}, Others: []string{"old.example.com"}})
	if _, err := cp.ReadMoveIn(ctx, MoveInRequest{Node: "n1", Platform: "coolify", Address: srv.URL, Key: "k"}); err == nil {
		t.Error("the wrong platform was read")
	}
	survey, err := cp.ReadMoveIn(ctx, MoveInRequest{Node: "n1", Address: srv.URL, Key: "k"})
	if err != nil || survey.Node != "n1" || survey.Platform != "dokploy" {
		t.Fatalf("%+v %v", survey, err)
	}
	p := survey.Projects[0]
	e := p.Environments[0]
	res, err := cp.MakeMoveIn(ctx, survey.ID, MoveInMake{Project: p.ID, Environment: e.ID, Into: "shop"})
	if err != nil {
		t.Fatal(err)
	}
	var item *movein.Item
	for _, it := range e.Items {
		if it.Service == "main-db" {
			item = it
		}
	}
	db, err := cp.store.GetService(ctx, "shop", e.Here, "main-db")
	if err != nil || db.PinnedNode != "n1" || len(db.Spec.Ports) != 0 {
		t.Fatalf("db %+v %v", db, err)
	}
	if o, err := cp.store.OriginOf(ctx, db.ID); err != nil || o != (state.Origin{NodeID: "n1", Platform: "dokploy", Name: item.Hosts[0]}) {
		t.Errorf("origin %+v %v", o, err)
	}
	away, err := cp.store.GetService(ctx, "shop", e.Here, "cache")
	if err != nil || away.PinnedNode != "" {
		t.Errorf("one from another server: %+v %v", away, err)
	}
	if _, err := cp.store.OriginOf(ctx, away.ID); !errors.Is(err, state.ErrNotFound) {
		t.Errorf("its data is not on this one: %v", err)
	}
	for _, r := range res {
		for _, d := range r.Databases {
			svc, err := cp.store.GetService(ctx, r.Project, e.Here, d.Service)
			if err != nil {
				t.Fatal(err)
			}
			if o, err := cp.store.OriginOf(ctx, svc.ID); err != nil || o.Part != d.Service || o.Name == "" {
				t.Errorf("origin of %s: %+v %v", d.Service, o, err)
			}
		}
	}
	if d, err := cp.CopyOf(ctx, "shop", e.Here, "main-db"); err != nil || d.Old != "Dokploy" || d.Status != "" {
		t.Errorf("copy %+v %v", d, err)
	}

	// A copy the server cannot make says why.
	answer(func(req *agentv1.WatchRequestsResponse) *agentv1.ReplyRequest {
		if r := req.GetOldApp(); r.GetAction() != agentv1.OldAppRequest_ACTION_REACH || r.GetName() != item.Hosts[0] || r.GetWorkload() != db.WorkloadName() {
			t.Errorf("asked %v", req)
		}
		return &agentv1.ReplyRequest{Error: "it does not run"}
	})
	if d, err := cp.CopyOld(ctx, "shop", e.Here, "main-db"); err != nil || d.Status != CopyRunning || d.From != "Dokploy" {
		t.Fatalf("copy %+v %v", d, err)
	}
	waitFor(t, func() bool {
		d, _ := cp.CopyOf(ctx, "shop", e.Here, "main-db")
		return d.Status == CopyFailed && strings.Contains(d.Message, "Nothing here changed: it does not run")
	})

	// The domains.
	node := func() *NodeBeside {
		t.Helper()
		nodes, err := cp.ListNodes(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return nodes[0].Beside
	}
	if got := node(); got.Title != "Dokploy" || !slices.Equal(got.Domains, []BesideDomain{{Host: "dash.example.com", Here: true}, {Host: "shop.example.com"}}) {
		t.Errorf("beside %+v", got)
	}
	for host, here := range map[string]bool{"old.example.com": true, "dash.example.com": false} {
		if _, err := cp.SwitchDomain(ctx, "n1", host, here); err == nil {
			t.Errorf("%s was switched to %v", host, here)
		}
	}
	before, _ := cp.store.GetNode(ctx, "n1")
	if _, err := cp.SwitchDomain(ctx, "n1", "Shop.example.com", true); err != nil {
		t.Fatal(err)
	}
	after, err := cp.store.GetNode(ctx, "n1")
	if err != nil || after.Generation <= before.Generation || !slices.Equal(after.Switched, []string{"shop.example.com"}) {
		t.Errorf("node %+v %v", after, err)
	}
	if got := desiredState(after, nil, nil, nil, "").GetProxy().GetSwitched(); !slices.Equal(got, after.Switched) {
		t.Errorf("the server is told %v", got)
	}
	report(&agentv1.BesideStatus{Platform: "dokploy", Here: []string{"dash.example.com", "shop.example.com"}, WithoutCertificate: []string{"dash.example.com"}})
	if got := node().Domains; !slices.Equal(got, []BesideDomain{{Host: "dash.example.com", Here: true, NoCertificate: true}, {Host: "shop.example.com", Here: true, Switched: true}}) {
		t.Errorf("domains %+v", got)
	}
	if _, err := cp.SwitchDomain(ctx, "n1", "shop.example.com", false); err != nil {
		t.Error(err)
	}

	// The ports.
	answer(func(req *agentv1.WatchRequestsResponse) *agentv1.ReplyRequest {
		if req.GetTakePorts() == nil || req.GetTakePorts().GetBack() {
			t.Errorf("asked %v", req)
		}
		return &agentv1.ReplyRequest{Error: "a swarm service"}
	})
	cp.portsAfter = 50 * time.Millisecond
	settled := func() *NodeBeside {
		t.Helper()
		for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
			if b := node(); !b.Moving {
				return b
			}
		}
		t.Fatal("the ports never settle")
		return nil
	}
	if st, err := cp.TakePorts(ctx, "n1", true); err != nil || !st.Beside.Moving {
		t.Errorf("%+v %v", st.Beside, err)
	}
	if _, err := cp.TakePorts(ctx, "n1", true); err == nil {
		t.Error("taken while they change hands")
	}
	if b := settled(); b.Failed != "a swarm service" || b.Ports {
		t.Errorf("%+v", b)
	}
	answer(func(*agentv1.WatchRequestsResponse) *agentv1.ReplyRequest {
		report(&agentv1.BesideStatus{Platform: "dokploy", Ports: true})
		return &agentv1.ReplyRequest{}
	})
	if _, err := cp.TakePorts(ctx, "n1", true); err != nil {
		t.Error(err)
	}
	if b := settled(); b.Failed != "" || !b.Ports {
		t.Errorf("%+v", b)
	}
	if _, err := cp.TakePorts(ctx, "n1", true); err == nil {
		t.Error("taken twice")
	}
	if _, err := cp.SwitchDomain(ctx, "n1", "shop.example.com", false); err == nil {
		t.Error("a domain switched back to a proxy that is stopped")
	}

	// The platform itself.
	copiedAt := now.Add(time.Hour)
	if err := cp.store.SetCopied(ctx, db.ID, "the database logs stayed there", copiedAt); err != nil {
		t.Fatal(err)
	}
	answer(func(req *agentv1.WatchRequestsResponse) *agentv1.ReplyRequest {
		if req.GetOldPlatform().GetAction() != agentv1.OldPlatformRequest_ACTION_LOOK {
			t.Errorf("asked %v", req)
		}
		return &agentv1.ReplyRequest{Reply: &agentv1.ReplyRequest_OldPlatform{OldPlatform: &agentv1.OldPlatformReply{Folder: "/etc/dokploy", Things: []*agentv1.OldThing{
			{Name: "dokploy", Core: true, Running: true}, {Name: item.Hosts[0], Running: true, Volumes: []string{"main-db-data"}}, {Name: "x0abc", Title: "bot", Running: true}}}}}
	})
	old, err := cp.OldPlatform(ctx, "n1")
	if err != nil || len(old.Core) != 1 || len(old.Apps) != 2 || old.Apps[0].Title != "bot" || old.Apps[0].Service != "" {
		t.Fatalf("%+v %v", old, err)
	}
	if a := old.Apps[1]; a.Service != "main-db" || a.Project != "shop" || a.CopiedAt == nil || !a.CopiedAt.Equal(copiedAt) || a.Note != "the database logs stayed there" {
		t.Errorf("%+v", a)
	}
	if _, err := cp.ChangeOldPlatform(ctx, "n1", "burn", nil, false); err == nil {
		t.Error("it does what nobody knows")
	}
	if _, err := cp.ChangeOldPlatform(ctx, "n1", "off", []string{"x"}, false); err == nil {
		t.Error("turning it off deletes volumes")
	}
	answer(func(req *agentv1.WatchRequestsResponse) *agentv1.ReplyRequest {
		if r := req.GetOldPlatform(); r.GetAction() != agentv1.OldPlatformRequest_ACTION_DELETE || !r.GetFolder() || !slices.Equal(r.GetVolumes(), []string{"main-db-data"}) {
			t.Errorf("asked %v", req)
		}
		return &agentv1.ReplyRequest{Error: "turn Dokploy off first"}
	})
	if _, err := cp.ChangeOldPlatform(ctx, "n1", "delete", []string{"main-db-data"}, true); err == nil || !strings.Contains(err.Error(), "off first") {
		t.Errorf("%v", err)
	}
	report(&agentv1.BesideStatus{Platform: "dokploy", Ports: true, Gone: true, Kept: []string{"the folder /etc/dokploy"}})
	nodes, err := cp.ListNodes(ctx)
	if err != nil || nodes[0].Beside != nil || nodes[0].Former == nil || nodes[0].Former.Title != "Dokploy" || len(nodes[0].Former.Kept) != 1 {
		t.Errorf("%+v %v", nodes, err)
	}
}
