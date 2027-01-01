package controlplane

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/jointoken"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/workload"
)

func TestImageCleanup(t *testing.T) {
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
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
	for _, img := range []string{"nginx:1.26", "nginx:1.27"} {
		if _, err := cp.PutService(ctx, "shop", "", workload.Spec{Name: "web", Image: img}, state.ServiceOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	// One built here.
	if _, _, err := store.SetBuilder(ctx, "n1", &state.BuilderSettings{}); err != nil {
		t.Fatal(err)
	}
	git := &state.GitSource{Repository: "https://github.com/acme/api"}
	api, _, err := store.PutService(ctx, "shop", "", workload.Spec{Name: "api"}, state.ServiceOptions{Git: git}, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.QueueBuild(ctx, api.ID, state.BuildRequest{Commit: strings.Repeat("1", 40), Trigger: state.TriggerManual}, now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateBuild(ctx, "n1", api.WorkloadName(), 1, state.BuildUpdate{Status: state.BuildSucceeded}, now); err != nil {
		t.Fatal(err)
	}
	if api, err = store.GetService(ctx, "shop", "", "api"); err != nil {
		t.Fatal(err)
	}
	built := api.Spec.Image

	// The node keeps its services' current and recent images; it may
	// delete the images deploys named, built ones aside (their names say
	// they are DokForge's).
	_, services, err := store.NodeServices(ctx, "n1")
	if err != nil {
		t.Fatal(err)
	}
	doc := &agentv1.DesiredState{}
	if err := cp.imageState(ctx, doc, services); err != nil {
		t.Fatal(err)
	}
	keep := slices.Clone(doc.GetImages().GetKeep())
	slices.Sort(keep)
	keep = slices.Compact(keep)
	// Neither deploy of web has succeeded yet: only the newest stays.
	if want := []string{built, "nginx:1.27"}; !slices.Equal(keep, want) {
		t.Errorf("keep = %q, want %q", keep, want)
	}
	if want := []string{"nginx:1.26", "nginx:1.27"}; !slices.Equal(doc.GetImages().GetKnown(), want) {
		t.Errorf("known = %q, want %q", doc.GetImages().GetKnown(), want)
	}

	// Offline, and unknown, nodes cannot clean up.
	if _, err := cp.PruneNode(ctx, "n1"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("offline: %v", err)
	}
	if _, err := cp.PruneNode(ctx, "nope"); !errors.Is(err, state.ErrNotFound) {
		t.Fatalf("unknown node: %v", err)
	}

	svc := &agentService{cp: cp}
	nodeCtx, disconnect := context.WithCancel(context.WithValue(ctx, nodeIDKey{}, "n1"))
	defer disconnect()
	stream := &fakeRequestStream{ctx: nodeCtx, sent: make(chan *agentv1.WatchRequestsResponse, 1)}
	go func() { _ = svc.WatchRequests(&agentv1.WatchRequestsRequest{}, stream) }()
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

	report := &agentv1.PruneReport{Time: timestamppb.New(now), Trigger: "request", ImagesRemoved: 4, BytesFreed: 3 << 30, Error: "delete x:1:\x1b[31m busy"}
	go func() {
		req := <-stream.sent
		if req.GetPrune() == nil {
			t.Errorf("request = %v", req)
		}
		if _, err := svc.Reply(nodeCtx, &agentv1.ReplyRequest{Id: req.GetId(), Reply: &agentv1.ReplyRequest_Prune{Prune: report}}); err != nil {
			t.Error(err)
		}
	}()
	got, err := cp.PruneNode(ctx, "n1")
	if err != nil {
		t.Fatal(err)
	}
	if got.ImagesRemoved != 4 || got.BytesFreed != 3<<30 || got.Trigger != "request" || !got.At.Equal(now) || strings.Contains(got.Error, "\x1b") {
		t.Errorf("cleanup = %+v", got)
	}

	// An agent too old to know the request answers with no report.
	go func() {
		req := <-stream.sent
		_, _ = svc.Reply(nodeCtx, &agentv1.ReplyRequest{Id: req.GetId()})
	}()
	if _, err := cp.PruneNode(ctx, "n1"); !errors.Is(err, ErrUnavailable) || !strings.Contains(err.Error(), "too old") {
		t.Errorf("old agent: %v", err)
	}

	// The last cleanup a node reports shows with the node; an odd trigger
	// is dropped.
	sub := cp.Subscribe()
	defer sub.Close()
	if _, err := svc.ReportStatus(nodeCtx, &agentv1.ReportStatusRequest{LastPrune: &agentv1.PruneReport{
		Time: timestamppb.New(now), Trigger: "<script>", ImagesRemoved: 2, BytesFreed: 1024,
	}}); err != nil {
		t.Fatal(err)
	}
	nodes, err := cp.ListNodes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if c := nodes[0].LastCleanup; c == nil || c.ImagesRemoved != 2 || c.BytesFreed != 1024 || c.Trigger != "" {
		t.Errorf("last cleanup = %+v", c)
	}
	if !waitEvent(sub, EventNode) {
		t.Error("no node event for the new cleanup")
	}
}

func waitEvent(sub *Subscription, kind string) bool {
	timeout := time.After(2 * time.Second)
	for {
		select {
		case e := <-sub.C:
			if e.Kind == kind {
				return true
			}
		case <-timeout:
			return false
		}
	}
}
