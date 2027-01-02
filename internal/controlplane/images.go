package controlplane

import (
	"context"
	"errors"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/workload"
)

// Image cleanup on nodes: see docs/adr/0025-image-cleanup.md.

// PruneTimeout is how long dokd waits for a cleanup a user asked for.
const PruneTimeout = 10 * time.Minute

// Cleanup is how a node's last image cleanup went.
type Cleanup struct {
	At time.Time `json:"at"`
	// Trigger is what started it: daily, disk (the disk passed 80% full) or
	// request.
	Trigger       string `json:"trigger"`
	ImagesRemoved int    `json:"images_removed"`
	// BytesFreed is the disk space the deleted images held alone.
	BytesFreed int64  `json:"bytes_freed"`
	Error      string `json:"error,omitempty"`
}

func cleanupFrom(r *agentv1.PruneReport) *Cleanup {
	if r == nil {
		return nil
	}
	return &Cleanup{
		At:            r.GetTime().AsTime(),
		Trigger:       r.GetTrigger(),
		ImagesRemoved: int(r.GetImagesRemoved()),
		BytesFreed:    int64(min(r.GetBytesFreed(), 1<<62)),
		Error:         r.GetError(),
	}
}

// cleanPrune keeps what a node reports about a cleanup in bounds.
func cleanPrune(r *agentv1.PruneReport) {
	if r == nil {
		return
	}
	switch r.GetTrigger() {
	case "daily", "disk", "request":
	default:
		r.Trigger = ""
	}
	r.Error = cleanMessage(r.GetError())
}

// imageState tells a node which images it may delete: the images of the
// last deploys of its services stay, and of the rest only the ones DokForge
// built or some deploy named may go.
func (cp *ControlPlane) imageState(ctx context.Context, doc *agentv1.DesiredState, services []state.Service) error {
	ids := make([]string, 0, len(services))
	keep := []string{}
	for _, svc := range services {
		ids = append(ids, svc.ID)
		if svc.Spec.Image != "" {
			keep = append(keep, svc.Spec.PinnedImage())
			if svc.Failover.Active() {
				keep = append(keep, svc.Workload().Image)
			}
		}
	}
	recent, err := cp.store.RecentDeployImages(ctx, ids)
	if err != nil {
		return err
	}
	known, err := cp.store.DeployedImages(ctx)
	if err != nil {
		return err
	}
	settings := &agentv1.ImageSettings{Keep: append(keep, recent...)}
	for _, img := range known {
		if !workload.IsBuiltImage(img) {
			settings.Known = append(settings.Known, img)
		}
	}
	doc.Images = settings
	return nil
}

// PruneNode asks a node to delete the images it may delete now, and
// returns how it went.
func (cp *ControlPlane) PruneNode(ctx context.Context, nodeID string) (Cleanup, error) {
	if _, err := cp.store.GetNode(ctx, nodeID); err != nil {
		return Cleanup{}, storeErr(err)
	}
	rep, err := cp.requests.askWithin(ctx, nodeID, &agentv1.WatchRequestsResponse{
		Request: &agentv1.WatchRequestsResponse_Prune{Prune: &agentv1.PruneRequest{}},
	}, PruneTimeout)
	if errors.Is(err, ErrNodeOffline) {
		return Cleanup{}, unavailableError{"the server is not connected"}
	}
	if err != nil {
		return Cleanup{}, unavailableError{err.Error()}
	}
	if rep.GetError() != "" {
		return Cleanup{}, unavailableError{"the server could not clean up: " + cleanMessage(rep.GetError())}
	}
	r := rep.GetPrune()
	if r == nil {
		return Cleanup{}, unavailableError{"the server's agent is too old to clean up images; upgrade it"}
	}
	cleanPrune(r)
	cp.log.Info("image cleanup", "node_id", nodeID, "images_removed", r.GetImagesRemoved(), "bytes_freed", r.GetBytesFreed())
	return *cleanupFrom(r), nil
}
