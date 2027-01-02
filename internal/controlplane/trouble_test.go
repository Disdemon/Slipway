package controlplane

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/workload"
)

func TestTroubleOf(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	at := func(ago time.Duration) int64 { return now.Add(-ago).Unix() }
	const mib = 1 << 20
	for _, c := range []struct {
		name    string
		t       *agentv1.ContainerTrouble
		memory  int64
		want    string
		ongoing bool
	}{
		{"none", nil, 0, "", false},
		{"out of memory", &agentv1.ContainerTrouble{ExitedAt: at(time.Minute), ExitCode: 137, OutOfMemory: true}, 512 * mib,
			"It ran out of memory and was restarted. Its limit is 512.0 MiB.", false},
		{"without a limit", &agentv1.ContainerTrouble{ExitedAt: at(time.Minute), ExitCode: 137, OutOfMemory: true}, 0,
			"It ran out of memory and was restarted. The server had none left for it.", false},
		{"a process", &agentv1.ContainerTrouble{ProcessKilledAt: at(time.Minute)}, 512 * mib,
			"It ran out of memory, and one of its processes was stopped. Its limit is 512.0 MiB.", false},
		{"crash", &agentv1.ContainerTrouble{ExitedAt: at(time.Hour), ExitCode: 3}, 0, "It crashed with exit code 3 and was restarted.", false},
		{"a good exit", &agentv1.ContainerTrouble{ExitedAt: at(time.Hour)}, 0, "", false},
		{"long over", &agentv1.ContainerTrouble{ExitedAt: at(25 * time.Hour), ExitCode: 3}, 0, "", false},
		{"the newest", &agentv1.ContainerTrouble{ExitedAt: at(time.Hour), ExitCode: 3, RestartedAt: at(time.Minute)}, 0,
			"It stopped answering, so DokForge restarted it.", false},
		{"silent now", &agentv1.ContainerTrouble{ExitedAt: at(time.Second), ExitCode: 3, UnansweredSince: at(time.Hour), UnansweredError: "GET / on port 80: timeout",
			Restarts: 5, GaveUp: true}, 0,
			"It runs but does not answer (GET / on port 80: timeout). Restarting it 5 times did not help, so DokForge leaves it running.", true},
		{"loop", &agentv1.ContainerTrouble{ExitedAt: at(time.Second), ExitCode: 3, RetryAt: at(-time.Minute)}, 0,
			"It keeps crashing with exit code 3. DokForge stops it and tries again every 5 minutes.", true},
		{"memory loop", &agentv1.ContainerTrouble{ExitedAt: at(time.Second), ExitCode: 137, OutOfMemory: true, RetryAt: at(-time.Minute)}, 512 * mib,
			"It keeps running out of memory. Its limit is 512.0 MiB. DokForge stops it and tries again every 5 minutes.", true},
	} {
		got := troubleOf(c.t, c.memory, "It", now)
		if c.want == "" {
			if got != nil {
				t.Errorf("%s: %+v", c.name, got)
			}
			continue
		}
		if got == nil || got.Text != c.want || got.Ongoing != c.ongoing {
			t.Errorf("%s: %+v, want %q", c.name, got, c.want)
		}
	}
}

func TestTroubleAlerts(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	cp, _ := observeSetup(t, &now)
	ctx := context.Background()
	defer cp.hub.unsubscribe(cp.hub.subscribe("n1", now, true, true, true, true, true, true, true, true, true, true), now)
	report := func(st agentv1.WorkloadState, tr *agentv1.ContainerTrouble) string {
		t.Helper()
		cp.reports.set("n1", &agentv1.ReportStatusRequest{Workloads: []*agentv1.WorkloadStatus{{Name: "shop-web", State: st, Trouble: tr}}}, now)
		if err := checkAndSend(cp); err != nil {
			t.Fatal(err)
		}
		list, err := cp.ListAlerts(ctx, true, nil)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, a := range list {
			out = append(out, a.Rule+": "+a.Message)
		}
		slices.Sort(out)
		return strings.Join(out, "\n")
	}
	running, failed := agentv1.WorkloadState_WORKLOAD_STATE_RUNNING, agentv1.WorkloadState_WORKLOAD_STATE_FAILED

	oom := &agentv1.ContainerTrouble{ExitedAt: now.Unix(), ExitCode: 137, OutOfMemory: true}
	if got := report(running, oom); got != "out_of_memory: shop/web ran out of memory and was restarted. The server had none left for it." {
		t.Errorf("out of memory: %q", got)
	}
	now = now.Add(troubleOver + time.Minute)
	if got := report(running, oom); got != "" {
		t.Errorf("long after: %q", got)
	}
	silent := &agentv1.ContainerTrouble{UnansweredSince: now.Add(-2 * time.Hour).Unix(), UnansweredError: "no answer"}
	if got := report(running, silent); got != "not_answering: shop/web runs but does not answer (no answer)." {
		t.Errorf("silent: %q", got)
	}

	// A crash loop is one outage, also while it is tried again.
	loop := &agentv1.ContainerTrouble{ExitedAt: now.Unix(), ExitCode: 3, RetryAt: now.Add(5 * time.Minute).Unix()}
	report(failed, loop)
	want := "service_down: shop/web keeps crashing with exit code 3. DokForge stops it and tries again every 5 minutes."
	for _, st := range []agentv1.WorkloadState{failed, running, failed} {
		now = now.Add(AlertGrace)
		if got := report(st, loop); got != want {
			t.Errorf("crash loop, %v: %q", st, got)
		}
	}
	if got := report(running, nil); got != "" {
		t.Errorf("recovered: %q", got)
	}

	v, err := cp.GetService(ctx, "shop", "", "web")
	if err != nil || v.Status == nil || v.Status.Trouble != nil {
		t.Fatalf("%+v %v", v.Status, err)
	}
	report(running, &agentv1.ContainerTrouble{ExitedAt: now.Unix(), ExitCode: 3})
	if v, _ = cp.GetService(ctx, "shop", "", "web"); v.Status.Trouble == nil || v.Status.Trouble.Kind != TroubleExited {
		t.Errorf("the service does not say so: %+v", v.Status)
	}
}

func TestDatabasesAreLeftAlone(t *testing.T) {
	svc := func(db *state.Database) state.Service {
		return state.Service{ID: "1", Project: "shop", Environment: "production", Name: "db", Database: db, Spec: workload.Spec{Image: "postgres:17"}}
	}
	for _, db := range []*state.Database{nil, {Engine: state.EnginePostgres}} {
		s := svc(db)
		doc := desiredState(state.Node{ID: "n1"}, []state.Service{s}, nil, nil, "")
		got := workload.FromProto(doc.Workloads[0])
		w := s.Workload()
		if got.LeftAlone() != (db != nil) || got.Hash() != w.Hash() {
			t.Errorf("database %v: left alone %v, hash changed %v", db != nil, got.LeftAlone(), got.Hash() != w.Hash())
		}
	}
}
