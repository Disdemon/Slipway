package controlplane

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/logstore"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/workload"
)

func TestCheckDrain(t *testing.T) {
	d, err := checkDrain(DrainRequest{URL: " https://logs.example.com/ingest "})
	if err != nil || d.Name != "logs.example.com" || d.Format != "ndjson" || !d.App || !d.HTTP {
		t.Fatalf("defaults: %+v %v", d, err)
	}
	for _, ok := range []string{"http://127.0.0.1:8088/x", "http://10.0.0.5/", "http://vector.shop.internal:9000", "http://localhost"} {
		if _, err := checkDrain(DrainRequest{URL: ok}); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	for name, req := range map[string]DrainRequest{
		"no URL":             {},
		"metadata, plain":    {URL: "http://metadata.google.internal/computeMetadata/v1/"},
		"metadata, dotted":   {URL: "https://Metadata.Google.Internal./x"},
		"metadata's address": {URL: "http://169.254.169.254/latest/meta-data/"},
		"not http":           {URL: "syslog://logs.example.com"},
		"plain to the world": {URL: "http://logs.example.com"},
		"format":             {URL: "https://a.example", Format: "xml"},
		"header name":        {URL: "https://a.example", Headers: map[string]string{"X Y": "1"}},
		"header value":       {URL: "https://a.example", Headers: map[string]string{"X-Y": "a\r\nB: c"}},
		"host header":        {URL: "https://a.example", Headers: map[string]string{"host": "b.example"}},
	} {
		if _, err := checkDrain(req); err == nil {
			t.Errorf("%s was taken", name)
		}
	}
}

func TestShownDrainURL(t *testing.T) {
	for in, want := range map[string]string{
		"https://logs.example.com":                  "https://logs.example.com",
		"https://user:pw@logs.example.com/in/token": "https://logs.example.com/…",
		"https://logs.example.com?key=secret":       "https://logs.example.com/…",
	} {
		if got := shownDrainURL(in); got != want {
			t.Errorf("%s shown as %s, want %s", in, got, want)
		}
	}
}

func TestMergeLogsLeavesNoHoles(t *testing.T) {
	nodes := []state.Node{{ID: "a", Hostname: "alpha"}, {ID: "b"}, {ID: "c"}}
	entry := func(at int64, line string) *agentv1.LogEntry {
		return &agentv1.LogEntry{TimeNanos: at, Stream: "stdout", Line: line}
	}
	got := mergeLogs(nodes, []*agentv1.LogSearchReply{
		{Entries: []*agentv1.LogEntry{entry(10, "a10"), entry(30, "a30\x1b[0m\tend")}},
		{Entries: []*agentv1.LogEntry{entry(20, "b20"), entry(40, "b40")}, MoreBeforeNanos: 20},
		nil,
	}, []string{"", "", "not connected"}, 10)
	if len(got.Damaged) != 0 {
		t.Errorf("damaged = %+v", got.Damaged)
	}
	if d := mergeLogs(nodes[:1], []*agentv1.LogSearchReply{{Damaged: 2}}, []string{""}, 10).Damaged; len(d) != 1 ||
		d[0].Server != "alpha" || !strings.HasPrefix(d[0].Error, "2 files") {
		t.Errorf("damaged = %+v", d)
	}
	var lines []string
	for _, e := range got.Entries {
		lines = append(lines, e.Server+":"+e.Line)
	}
	// a10 is older than what b looked back to: it waits for the next page.
	if want := "b:b20 alpha:a30\tend b:b40"; strings.Join(lines, " ") != want {
		t.Errorf("lines = %q", lines)
	}
	if got.MoreBefore == nil || got.MoreBefore.UnixNano() != 20 {
		t.Errorf("more before %v", got.MoreBefore)
	}
	if len(got.Unavailable) != 1 || got.Unavailable[0].Server != "c" {
		t.Errorf("unavailable = %+v", got.Unavailable)
	}
}

func TestSearchAsksTheNodesAndTheyLearnTheSettings(t *testing.T) {
	cp := newControlPlane(t, nil)
	ctx := context.Background()
	enrollTestNode(t, cp, "n1")
	enrollTestNode(t, cp, "n2")
	if _, err := cp.PutService(ctx, "default", "", workload.Spec{Name: "web", Image: "nginx:1.27"}, state.ServiceOptions{PinnedNode: "n1"}); err != nil {
		t.Fatal(err)
	}

	svc := &agentService{cp: cp}
	nodeCtx, disconnect := context.WithCancel(context.WithValue(ctx, nodeIDKey{}, "n1"))
	defer disconnect()
	stream := &fakeRequestStream{ctx: nodeCtx, sent: make(chan *agentv1.WatchRequestsResponse, 1)}
	go func() { _ = svc.WatchRequests(&agentv1.WatchRequestsRequest{}, stream) }()
	asked := make(chan *agentv1.LogSearchRequest, 1)
	go func() {
		for req := range stream.sent {
			asked <- req.GetSearch()
			_, _ = svc.Reply(nodeCtx, &agentv1.ReplyRequest{Id: req.GetId(), Reply: &agentv1.ReplyRequest_Search{Search: &agentv1.LogSearchReply{
				Entries: []*agentv1.LogEntry{{TimeNanos: time.Now().UnixNano(), Stream: "stdout", Line: "hello"}}}}})
		}
	}()
	waitFor(t, func() bool { return cp.requests.connected("n1") })

	got, err := cp.SearchLogs(ctx, "default", "", "web", LogSearchQuery{Search: "hel", Fields: []logstore.Filter{{Field: "level", Op: "=", Value: "error"}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Entries) != 1 || got.Entries[0].Line != "hello" || got.Entries[0].Server != "n1" {
		t.Errorf("entries = %+v", got.Entries)
	}
	if len(got.Unavailable) != 1 || got.Unavailable[0].Error != "not connected" {
		t.Errorf("unavailable = %+v", got.Unavailable)
	}
	req := <-asked
	web, err := cp.store.GetService(ctx, "default", "", "web")
	if err != nil {
		t.Fatal(err)
	}
	if req.GetQuery() != "hel" || req.GetServiceId() != web.ID || req.GetBudgetMillis() == 0 || req.GetFields()[0].GetValue() != "error" {
		t.Errorf("request = %v", req)
	}
	if _, err := cp.SearchLogs(ctx, "default", "", "web", LogSearchQuery{Source: "nope"}); !errors.Is(err, ErrInvalidArgument) {
		t.Errorf("a bad source: %v", err)
	}

	// The settings and drains reach a node with its desired state.
	if _, err := cp.SetLogSettings(ctx, state.LogSettings{RetentionDays: 3, MaxMB: 200}); err != nil {
		t.Fatal(err)
	}
	added, err := cp.AddLogDrain(ctx, DrainRequest{URL: "https://logs.example.com/in/token", Headers: map[string]string{"X-Key": "v"}, Projects: []string{"default"}})
	if err != nil {
		t.Fatal(err)
	}
	if added.URL != "https://logs.example.com/…" || len(added.Headers) != 1 || added.Headers[0] != "X-Key" {
		t.Errorf("shown = %+v", added)
	}
	if _, err := cp.AddLogDrain(ctx, DrainRequest{URL: "https://a.example", Projects: []string{"nope"}}); !errors.Is(err, ErrInvalidArgument) {
		t.Errorf("an unknown project: %v", err)
	}
	node, services, err := cp.store.NodeServices(ctx, "n1")
	if err != nil {
		t.Fatal(err)
	}
	doc := desiredState(node, services, nil, nil, "")
	if err := cp.logState(ctx, doc, node, services); err != nil {
		t.Fatal(err)
	}
	l := doc.GetLogs()
	if l.GetRetentionDays() != 3 || l.GetMaxBytes() != 200<<20 || !l.GetHttpOff() || len(l.GetDrains()) != 1 ||
		l.GetDrains()[0].GetUrl() != "https://logs.example.com/in/token" {
		t.Errorf("logs = %v", l)
	}
	if len(l.GetSources()) != 1 || l.GetSources()[0].GetProject() != "default" || l.GetSources()[0].GetService() != "web" ||
		l.GetSources()[0].GetServiceId() != web.ID {
		t.Errorf("sources = %v", l.GetSources())
	}
	if err := cp.DeleteLogDrain(ctx, added.ID); err != nil {
		t.Fatal(err)
	}
	if err := cp.DeleteLogDrain(ctx, added.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("deleting twice: %v", err)
	}
}

func TestLogCountsAddUpServicesAndServers(t *testing.T) {
	now := time.Date(2026, 12, 25, 10, 7, 30, 0, time.UTC)
	cp := newControlPlane(t, func() time.Time { return now })
	ctx := context.Background()
	enrollTestNode(t, cp, "n1")
	for _, name := range []string{"web", "api"} {
		if _, err := cp.PutService(ctx, "default", "", workload.Spec{Name: name, Image: "nginx:1.27"}, state.ServiceOptions{PinnedNode: "n1"}); err != nil {
			t.Fatal(err)
		}
	}
	svc := &agentService{cp: cp}
	nodeCtx, disconnect := context.WithCancel(context.WithValue(ctx, nodeIDKey{}, "n1"))
	defer disconnect()
	stream := &fakeRequestStream{ctx: nodeCtx, sent: make(chan *agentv1.WatchRequestsResponse, 1)}
	go func() { _ = svc.WatchRequests(&agentv1.WatchRequestsRequest{}, stream) }()
	outdated := false
	go func() {
		for req := range stream.sent {
			c := req.GetLogCounts()
			n := int((c.GetSearch().GetUntilNanos()-c.GetSearch().GetSinceNanos()-1)/c.GetStepNanos()) + 1
			rep := &agentv1.LogCountsReply{Lines: make([]uint32, n), Errors: make([]uint32, n), Warnings: make([]uint32, n)}
			rep.Lines[0], rep.Lines[n-1], rep.Errors[n-1] = 2, 5, 1
			answer := &agentv1.ReplyRequest{Id: req.GetId(), Reply: &agentv1.ReplyRequest_LogCounts{LogCounts: rep}}
			if outdated {
				answer.Reply = nil
			}
			_, _ = svc.Reply(nodeCtx, answer)
		}
	}()
	waitFor(t, func() bool { return cp.requests.connected("n1") })

	got, err := cp.EnvironmentLogCounts(ctx, "default", "", nil, LogSearchQuery{Since: now.Add(-time.Hour), Level: "error"})
	if err != nil {
		t.Fatal(err)
	}
	last := len(got.Lines) - 1
	if got.Step != 60 || !got.From.Equal(time.Date(2026, 12, 25, 9, 7, 0, 0, time.UTC)) || last != 60 || got.Lines[0] != 4 || got.Lines[last] != 10 || got.Errors[last] != 2 || len(got.Unavailable) != 0 {
		t.Errorf("counts = %+v", got)
	}
	for _, span := range []time.Duration{time.Second, 15 * time.Minute, 24 * time.Hour, 7 * 24 * time.Hour, 400 * 24 * time.Hour} {
		got, err := cp.LogCounts(ctx, "default", "", "web", LogSearchQuery{Since: now.Add(-span)})
		if err != nil || len(got.Lines) > maxLogBars || got.From.Add(time.Duration(len(got.Lines)*got.Step)*time.Second).Before(now) {
			t.Errorf("%s: %d bars of %ds from %s, %v", span, len(got.Lines), got.Step, got.From, err)
		}
	}
	if got, err := cp.LogCounts(ctx, "default", "", "web", LogSearchQuery{}); err != nil || now.Sub(got.From) < 6*24*time.Hour {
		t.Errorf("everything kept: from %s, %v", got.From, err)
	}
	for _, bad := range []LogSearchQuery{{Since: now, Until: now}, {Level: "bad"}} {
		if _, err := cp.LogCounts(ctx, "default", "", "web", bad); !errors.Is(err, ErrInvalidArgument) {
			t.Errorf("%+v: %v", bad, err)
		}
	}
	outdated = true
	if got, err := cp.LogCounts(ctx, "default", "", "web", LogSearchQuery{}); err != nil || len(got.Unavailable) != 1 || !strings.Contains(got.Unavailable[0].Error, "another version") {
		t.Errorf("an older agent: %+v %v", got.Unavailable, err)
	}
}
