package main

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"slices"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/docker"
	"github.com/Disdemon/DokForge/internal/logship"
	"github.com/Disdemon/DokForge/internal/logstore"
	"github.com/Disdemon/DokForge/internal/observe"
	"github.com/Disdemon/DokForge/internal/reconcile"
	"github.com/Disdemon/DokForge/internal/tracing"
	"github.com/Disdemon/DokForge/internal/workload"
)

// newRecorder starts what records the requests of the workloads that ask for
// it, into dataDir/traces. Without logs it does not know whose they are.
func newRecorder(ctx context.Context, dataDir string, dockerClient *docker.Client, workloads *reconcile.Workloads, edge *reconcile.Proxy,
	logs *logship.Shipper, desired func() reconcile.Desired, logger *slog.Logger) (*tracing.Recorder, error) {
	if logs == nil {
		return nil, errors.New("this server stores no logs")
	}
	dir := filepath.Join(dataDir, "traces")
	store, err := logstore.Open(dir)
	if err != nil {
		return nil, err
	}
	store.Disk = func() (uint64, uint64) { return observe.DiskUsage(dir) }
	// Docker mounts the packages from here, by a full path.
	kits, err := filepath.Abs(filepath.Join(dataDir, "trace-packages"))
	if err != nil {
		return nil, err
	}
	socket := filepath.Join(edge.Dir, reconcile.TraceSocket)
	if err := os.MkdirAll(edge.Dir, 0o700); err != nil {
		return nil, err
	}
	if err := os.Remove(socket); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	l, err := net.Listen("unix", socket)
	if err != nil {
		return nil, err
	}
	_ = os.Chmod(socket, 0o666) // the folder is only open to the agent and the proxy
	senders := &reconcile.Senders{Runtime: dockerClient, NodeID: workloads.NodeID}
	wanted := func(name string) bool {
		return slices.ContainsFunc(desired().Workloads, func(s workload.Spec) bool { return s.Name == name && s.Trace != nil })
	}
	r := &tracing.Recorder{Store: store, Sender: senders.Workload, Owner: logs.Owner, Wanted: wanted, How: senders.How, Log: logger,
		Workloads: func(service string) []string {
			var out []string
			for _, s := range desired().Workloads {
				if s.Trace != nil && logs.Owner(s.Name) == service {
					out = append(out, s.Name)
				}
			}
			return out
		}}
	workloads.TraceDir, workloads.TraceTo, edge.Tracing = kits, edge.Name, true
	logs.Trace = r.Proxied
	logs.Traced = func() bool {
		return slices.ContainsFunc(desired().Workloads, func(s workload.Spec) bool { return s.Trace != nil })
	}
	go r.Run(ctx)
	go func() {
		if err := r.Serve(ctx, l); err != nil {
			logger.Error("apps cannot send what they record", "err", err)
		}
	}()
	return r, nil
}

// traceRequest answers dokd's search of the recorded requests.
func traceRequest(ctx context.Context, r *tracing.Recorder, req *agentv1.TraceSearchRequest) *agentv1.ReplyRequest {
	if r == nil {
		return &agentv1.ReplyRequest{Error: "this server cannot record requests; see its agent's journal"}
	}
	found, err := r.Search(ctx, req)
	if err != nil {
		return &agentv1.ReplyRequest{Error: err.Error()}
	}
	return &agentv1.ReplyRequest{Reply: &agentv1.ReplyRequest_Traces{Traces: found}}
}
