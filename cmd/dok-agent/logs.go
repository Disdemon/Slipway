package main

import (
	"context"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/agent"
	"github.com/Disdemon/DokForge/internal/docker"
	"github.com/Disdemon/DokForge/internal/logship"
	"github.com/Disdemon/DokForge/internal/logstore"
	"github.com/Disdemon/DokForge/internal/observe"
	"github.com/Disdemon/DokForge/internal/proxy"
	"github.com/Disdemon/DokForge/internal/reconcile"
	"github.com/Disdemon/DokForge/internal/version"
)

// newShipper makes what collects the node's logs into dataDir/logs.
func newShipper(dataDir string, dockerClient *docker.Client, a *agent.Agent, nodeID string,
	desired func() reconcile.Desired, logger *slog.Logger) (*logship.Shipper, error) {
	dir := filepath.Join(dataDir, "logs")
	store, err := logstore.Open(dir)
	if err != nil {
		return nil, err
	}
	// The disk the lines are on, which need not be Docker's.
	store.Disk = func() (uint64, uint64) { return observe.DiskUsage(dir) }
	return &logship.Shipper{
		Docker:        dockerClient,
		Store:         store,
		Labels:        map[string]string{reconcile.LabelManaged: "true", reconcile.LabelNode: nodeID},
		WorkloadLabel: reconcile.LabelWorkload,
		Settings:      func() *agentv1.LogSettings { return a.Current().GetLogs() },
		Hosts: func() map[string]string {
			out := map[string]string{}
			for _, r := range desired().Routes {
				out[strings.ToLower(r.GetDomain())] = r.GetWorkload()
			}
			return out
		},
		Maintained: func(host string) bool {
			return slices.ContainsFunc(desired().Routes, func(r *agentv1.Route) bool {
				return r.GetMaintenance() != nil && strings.EqualFold(r.GetDomain(), host)
			})
		},
		Paths: func(host, path string) (string, bool) {
			for _, r := range desired().Routes {
				if !strings.EqualFold(r.GetDomain(), host) {
					continue
				}
				for _, p := range r.GetPaths() {
					if proxy.Under(p.GetPath(), path) {
						return p.GetRoute().GetWorkload(), p.GetRoute().GetMaintenance() != nil
					}
				}
			}
			return "", false
		},
		AccessLog: filepath.Join(dataDir, "proxy", reconcile.AccessLogFile),
		Dir:       dir,
		Log:       logger,
		UserAgent: "DokForge-Logs/" + version.Version,
	}, nil
}

// logRequest answers dokd's searches of the stored logs and its drain
// tests.
func logRequest(ctx context.Context, logs *logship.Shipper, req *agentv1.WatchRequestsResponse) *agentv1.ReplyRequest {
	if logs == nil {
		return &agentv1.ReplyRequest{Error: "this server cannot store logs; see its agent's journal"}
	}
	if t := req.GetTestDrain(); t != nil {
		if err := logs.TestDrain(ctx, t.GetDrain()); err != nil {
			return &agentv1.ReplyRequest{Error: err.Error()}
		}
		return &agentv1.ReplyRequest{}
	}
	if p := req.GetTrafficPages(); p != nil {
		found, err := logs.TrafficPages(ctx, p)
		if err != nil {
			return &agentv1.ReplyRequest{Error: err.Error()}
		}
		return &agentv1.ReplyRequest{Reply: &agentv1.ReplyRequest_TrafficPages{TrafficPages: found}}
	}
	if c := req.GetLogCounts(); c != nil {
		found, err := logs.Counts(ctx, c)
		if err != nil {
			return &agentv1.ReplyRequest{Error: err.Error()}
		}
		return &agentv1.ReplyRequest{Reply: &agentv1.ReplyRequest_LogCounts{LogCounts: found}}
	}
	found, err := logs.Search(ctx, req.GetSearch())
	if err != nil {
		return &agentv1.ReplyRequest{Error: err.Error()}
	}
	return &agentv1.ReplyRequest{Reply: &agentv1.ReplyRequest_Search{Search: found}}
}
