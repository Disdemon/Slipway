package agent

import (
	"context"
	"strings"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
)

func TestTextOnly(t *testing.T) {
	in := &agentv1.ReportStatusRequest{Generation: 7,
		Workloads: []*agentv1.WorkloadStatus{{Name: "web", Message: "probe said \xff\xfe"}},
		Builds:    []*agentv1.BuildStatus{{Workload: "web", LogTail: "caf\xe9\n"}, {Workload: "ok", LogTail: "café\n"}},
		Proxy:     &agentv1.ProxyStatus{Message: "bad \xc3"},
	}
	var sent *agentv1.ReportStatusRequest
	invoker := func(_ context.Context, _ string, req, _ any, _ *grpc.ClientConn, _ ...grpc.CallOption) error {
		sent = req.(*agentv1.ReportStatusRequest)
		return nil
	}
	if err := textOnly(context.Background(), "", in, nil, nil, invoker); err != nil {
		t.Fatal(err)
	}
	if _, err := proto.Marshal(sent); err != nil {
		t.Fatalf("cannot be sent: %v", err)
	}
	if sent.GetGeneration() != 7 || sent.GetWorkloads()[0].GetMessage() != "probe said \uFFFD" || sent.GetBuilds()[0].GetLogTail() != "caf\uFFFD\n" ||
		sent.GetBuilds()[1].GetLogTail() != "café\n" || sent.GetProxy().GetMessage() != "bad \uFFFD" {
		t.Errorf("sent %v", sent)
	}
	if in.GetBuilds()[0].GetLogTail() != "caf\xe9\n" {
		t.Error("the agent's own status was changed")
	}

	// One that is fine goes as it is.
	if err := textOnly(context.Background(), "", sent, nil, nil, func(_ context.Context, _ string, req, _ any, _ *grpc.ClientConn, _ ...grpc.CallOption) error {
		if req != any(sent) {
			t.Error("copied")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestTextOnlyInMaps(t *testing.T) {
	w := &agentv1.Workload{Env: map[string]string{"A": "ok", "B\xff": "x\xff"}}
	trimText(w.ProtoReflect(), 0)
	if len(w.GetEnv()) != 2 || w.GetEnv()["A"] != "ok" || w.GetEnv()["B\uFFFD"] != "x\uFFFD" {
		t.Errorf("env = %q", w.GetEnv())
	}
}

func TestFitReport(t *testing.T) {
	small := &agentv1.ReportStatusRequest{CronRuns: []*agentv1.CronRunStatus{{JobId: "a", Output: strings.Repeat("x", 200<<10)}}}
	if fitReport(small, maxReportBytes) != small {
		t.Error("a small report was changed")
	}
	big := &agentv1.ReportStatusRequest{}
	for range 60 {
		big.CronRuns = append(big.CronRuns, &agentv1.CronRunStatus{JobId: "job", Number: 3, ExitCode: 1, Output: strings.Repeat("é", 120<<10) + "the end"})
	}
	got := fitReport(big, maxReportBytes)
	if n := proto.Size(got); n > maxReportBytes || n < maxReportBytes/4 {
		t.Fatalf("%d bytes", n)
	}
	for _, r := range got.GetCronRuns() {
		if r.GetJobId() != "job" || r.GetNumber() != 3 || r.GetExitCode() != 1 || !strings.HasSuffix(r.GetOutput(), "the end") {
			t.Fatalf("run %s", r.GetJobId())
		}
	}
	if len(big.GetCronRuns()[0].GetOutput()) < 200<<10 {
		t.Error("the agent's own status was changed")
	}
}
