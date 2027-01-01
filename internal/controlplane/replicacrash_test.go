package controlplane

import (
	"context"
	"strings"
	"testing"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/workload"
)

// Replica 1 takes the new version, passes its check and then crashes until its
// agent stops it, while replicas 2 and 3 wait for their turn: the deploy
// fails, and rolls back, rather than stay under way.
func TestReplicaCrashesDuringDeploy(t *testing.T) {
	now := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	cp, _ := predeployCluster(t, &now, []string{"n1", "n2", "n3"})
	ctx := context.Background()
	putWeb(t, cp, "web", "app:1", nil)
	if _, err := cp.ScaleService(ctx, "shop", "", "web", 3); err != nil {
		t.Fatal(err)
	}
	agent := &agentService{cp: cp}
	report := func(ordinal int, st agentv1.WorkloadState, trouble *agentv1.ContainerTrouble) {
		t.Helper()
		svc := service(t, cp, "web")
		p := svc.Placements()[ordinal-1]
		w := svc.AsReplica(p.Ordinal, p.NodeID).Workload()
		if _, err := agent.ReportStatus(context.WithValue(ctx, nodeIDKey{}, p.NodeID), &agentv1.ReportStatusRequest{
			Workloads: []*agentv1.WorkloadStatus{{Name: w.Name, State: st, SpecHash: w.Hash(), ContainerId: "c", Trouble: trouble}}}); err != nil {
			t.Fatal(err)
		}
	}
	running, failed := agentv1.WorkloadState_WORKLOAD_STATE_RUNNING, agentv1.WorkloadState_WORKLOAD_STATE_FAILED
	for i := 1; i <= 3; i++ {
		report(i, running, nil)
	}
	if _, err := cp.PutService(ctx, "shop", "", workload.Spec{Name: "web", Image: "app:2"}, state.ServiceOptions{}); err != nil {
		t.Fatal(err)
	}
	deploy := service(t, cp, "web").Deploy.Number
	report(1, running, nil) // it passed its check
	// Docker not answering for a moment is no verdict on the deploy.
	report(1, failed, nil)
	if svc := service(t, cp, "web"); svc.Deploy.Number != deploy || svc.Deploy.Status != state.DeployPending {
		t.Fatalf("deploy #%d is %s: %s", svc.Deploy.Number, svc.Deploy.Status, svc.Deploy.Message)
	}
	report(1, failed, &agentv1.ContainerTrouble{ExitedAt: now.Unix(), ExitCode: 3, RetryAt: now.Add(5 * time.Minute).Unix()})
	deploys, err := cp.ListDeploys(ctx, "shop", "", "web")
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range deploys {
		if d.Number == deploy && (d.Status != state.DeployFailed || !strings.Contains(d.Message, "in replica 1, started and then kept crashing, the last time with exit code 3")) {
			t.Errorf("deploy #%d is %s: %s", d.Number, d.Status, d.Message)
		}
	}
	if svc := service(t, cp, "web"); svc.Spec.Image != "app:1" || svc.Deploy.RollbackOf == 0 {
		t.Errorf("it runs %s, deploy %+v", svc.Spec.Image, svc.Deploy)
	}
}
