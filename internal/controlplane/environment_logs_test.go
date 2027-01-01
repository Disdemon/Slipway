package controlplane

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/workload"
)

func TestEnvironmentLogsAndMetrics(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	cp := newControlPlane(t, func() time.Time { return now })
	ctx := context.Background()
	enrollTestNode(t, cp, "n1")
	enrollTestNode(t, cp, "n2")
	for name, node := range map[string]string{"web": "n1", "api": "n1", "far": "n2"} {
		if _, err := cp.PutService(ctx, "default", "", workload.Spec{Name: name, Image: "nginx"}, state.ServiceOptions{PinnedNode: node}); err != nil {
			t.Fatal(err)
		}
	}
	svc := &agentService{cp: cp}
	nodeCtx, disconnect := context.WithCancel(context.WithValue(ctx, nodeIDKey{}, "n1"))
	defer disconnect()
	stream := &fakeRequestStream{ctx: nodeCtx, sent: make(chan *agentv1.WatchRequestsResponse, 1)}
	go func() { _ = svc.WatchRequests(&agentv1.WatchRequestsRequest{}, stream) }()
	since := make(chan string, 8)
	go func() {
		for req := range stream.sent {
			l := req.GetLogs()
			text := map[string]string{
				"default-web": "2026-12-22T11:00:01.5Z one\n2026-12-22T11:00:04Z four\r\n",
				"default-api": "2026-12-22T11:00:02Z two\nno time\n2026-12-22T11:00:03Z\n",
			}[l.GetWorkload()]
			if l.GetSince() != "" {
				since <- l.GetWorkload() + " " + l.GetSince()
				text = ""
			}
			_, _ = svc.Reply(nodeCtx, &agentv1.ReplyRequest{Id: req.GetId(), Reply: &agentv1.ReplyRequest_Logs{Logs: &agentv1.LogsReply{Logs: text}}})
		}
	}()
	waitFor(t, func() bool { return cp.requests.connected("n1") })

	got, err := cp.EnvironmentLogs(ctx, "default", "", EnvLogQuery{})
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, l := range got.Lines {
		lines = append(lines, l.Service+":"+l.Line)
	}
	if want := "web:one|api:two|api:no time|api:|web:four"; strings.Join(lines, "|") != want {
		t.Errorf("lines %q", lines)
	}
	if got.After["web"] != "2026-12-22T11:00:04Z" || got.After["api"] != "2026-12-22T11:00:03Z" {
		t.Errorf("after %v", got.After)
	}
	// A server that is away does not hide the others.
	if len(got.Unavailable) != 1 || got.Unavailable[0].Service != "far" {
		t.Errorf("unavailable %+v", got.Unavailable)
	}
	// What came since is asked of each service from its own last line.
	next, err := cp.EnvironmentLogs(ctx, "default", "", EnvLogQuery{Services: []string{"web", "api"}, After: got.After})
	if err != nil || len(next.Lines) != 0 || next.After["web"] != got.After["web"] || len(next.Unavailable) != 0 {
		t.Errorf("next %+v, %v", next, err)
	}
	asked := map[string]bool{<-since: true, <-since: true}
	if !asked["default-web 2026-12-22T11:00:04Z"] || !asked["default-api 2026-12-22T11:00:03Z"] {
		t.Errorf("asked since %v", asked)
	}
	if _, err := cp.EnvironmentLogs(ctx, "default", "", EnvLogQuery{After: map[string]string{"web": "x"}}); !errors.Is(err, ErrInvalidArgument) {
		t.Errorf("a bad time: %v", err)
	}
	if _, err := cp.EnvironmentLogs(ctx, "default", "nope", EnvLogQuery{}); !errors.Is(err, ErrNotFound) {
		t.Errorf("no such environment: %v", err)
	}

	if err := cp.store.SaveMetrics(ctx, "n1", nil, []state.WorkloadSample{
		{Workload: "default-web", At: now.Add(-time.Minute), CPU: 12.3456, MemoryUsed: 100, NetRx: 5},
		{Workload: "default-api", At: now.Add(-time.Minute), CPU: 1, MemoryUsed: 900},
	}); err != nil {
		t.Fatal(err)
	}
	m, err := cp.EnvironmentMetrics(ctx, "default", "", "1h")
	if err != nil || m.Step != 60 || len(m.Services) != 3 {
		t.Fatalf("metrics %+v, %v", m, err)
	}
	// The hungriest first; one without readings last.
	if m.Services[0].Service != "api" || m.Services[1].Service != "web" || m.Services[1].CPU[0] != 12.35 || m.Services[1].NetRx[0] != 5 || len(m.Services[2].At) != 0 {
		t.Errorf("metrics %+v", m.Services)
	}
	if _, err := cp.EnvironmentMetrics(ctx, "default", "", "2y"); !errors.Is(err, ErrInvalidArgument) {
		t.Errorf("bad range: %v", err)
	}
}

func TestJoinSearches(t *testing.T) {
	at := func(s int64) time.Time { return time.Unix(s, 0).UTC() }
	entry := func(s int64) LogLine { return LogLine{Time: at(s), Line: at(s).Format("05")} }
	from := at(20)
	away := []DrainTest{{Server: "c", Error: "not connected"}}
	got := joinSearches([]state.Service{{Name: "a"}, {Name: "b"}}, []LogSearch{
		{Entries: []LogLine{entry(20), entry(40)}, MoreBefore: &from, Unavailable: away},
		{Entries: []LogLine{entry(10), entry(30)}, Unavailable: away},
	}, 0)
	var s []string
	for _, e := range got.Entries {
		s = append(s, e.Service+e.Line)
	}
	// b's 10 waits: a was only looked at back to 20.
	if strings.Join(s, " ") != "a20 b30 a40" || got.MoreBefore == nil || !got.MoreBefore.Equal(from) || len(got.Unavailable) != 1 {
		t.Errorf("%v, %+v", s, got)
	}
	got = joinSearches([]state.Service{{Name: "a"}}, []LogSearch{{Entries: []LogLine{entry(1), entry(2), entry(3)}}}, 2)
	if len(got.Entries) != 2 || !got.MoreBefore.Equal(at(2)) {
		t.Errorf("limited: %+v", got)
	}
}
