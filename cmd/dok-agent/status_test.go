package main

import (
	"testing"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
)

// A report without the workloads would say that none run.
func TestStatusWaitsForWorkloads(t *testing.T) {
	var sent []*agentv1.ReportStatusRequest
	m := &statusMerger{send: func(r *agentv1.ReportStatusRequest) { sent = append(sent, r) }}
	m.setPrune(&agentv1.PruneReport{})
	m.setBackups([]*agentv1.BackupStatus{{}})
	m.setCronRuns([]*agentv1.CronRunStatus{{}})
	m.setBuilds([]*agentv1.BuildStatus{{}})
	m.setProxy(&agentv1.ProxyStatus{})
	if len(sent) != 0 {
		t.Fatalf("sent %v", sent)
	}
	m.setWorkloads(&agentv1.ReportStatusRequest{Generation: 1})
	if len(sent) != 1 || sent[0].GetProxy() == nil || sent[0].GetLastPrune() == nil || len(sent[0].GetBackups())+len(sent[0].GetCronRuns())+len(sent[0].GetBuilds()) != 3 {
		t.Fatalf("sent %v", sent)
	}
	m.setProxy(&agentv1.ProxyStatus{})
	if len(sent) != 2 {
		t.Fatal("says nothing any more")
	}
}
