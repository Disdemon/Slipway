package main

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	agentv1 "github.com/Disdemon/Slipway/gen/go/slipway/agent/v1"
	"github.com/Disdemon/Slipway/internal/backup"
	"github.com/Disdemon/Slipway/internal/beside"
)

// oldCopyTimeout bounds copying an app's files on the server.
const oldCopyTimeout = 6 * time.Hour

// oldApps does what slipd asks about the platform this server is shared with.
// See docs/adr/0120-beside-another-platform.md.
type oldApps struct {
	manager    *beside.Manager // nil on a server that is not shared
	containers interface {
		RunningContainer(ctx context.Context, workload string) (string, error)
	}
	backups *backup.Runner

	mu     sync.Mutex
	copies map[string]*agentv1.OldAppReply // the last copy of files, by workload
}

func (o *oldApps) handle(ctx context.Context, req *agentv1.WatchRequestsResponse) *agentv1.ReplyRequest {
	if o.manager == nil {
		return &agentv1.ReplyRequest{Error: "this server is not shared with another platform"}
	}
	if t := req.GetTakePorts(); t != nil {
		if err := o.manager.Change(ctx, t.GetBack()); err != nil {
			return &agentv1.ReplyRequest{Error: err.Error()}
		}
		return &agentv1.ReplyRequest{}
	}
	out, err := o.app(ctx, req.GetOldApp())
	if err != nil {
		return &agentv1.ReplyRequest{Error: err.Error()}
	}
	return &agentv1.ReplyRequest{Reply: &agentv1.ReplyRequest_OldApp{OldApp: out}}
}

func (o *oldApps) app(ctx context.Context, r *agentv1.OldAppRequest) (*agentv1.OldAppReply, error) {
	app := beside.App{Name: r.GetName(), Part: r.GetPart()}
	switch r.GetAction() {
	case agentv1.OldAppRequest_ACTION_REACH:
		id, err := o.containers.RunningContainer(ctx, r.GetWorkload())
		if err != nil {
			return nil, err
		}
		address, network, err := o.manager.Reach(ctx, app, id)
		return &agentv1.OldAppReply{Address: address, Network: network}, err
	case agentv1.OldAppRequest_ACTION_LEAVE:
		id, err := o.containers.RunningContainer(ctx, r.GetWorkload())
		if err != nil {
			return nil, err
		}
		return &agentv1.OldAppReply{}, o.manager.Leave(ctx, id, r.GetNetwork())
	case agentv1.OldAppRequest_ACTION_COPY:
		return o.copyFiles(ctx, app, r)
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if c := o.copies[r.GetWorkload()]; c != nil {
		return c, nil
	}
	return &agentv1.OldAppReply{}, nil
}

func (o *oldApps) copyFiles(ctx context.Context, app beside.App, r *agentv1.OldAppRequest) (*agentv1.OldAppReply, error) {
	old, err := o.manager.Folders(ctx, app)
	if err != nil {
		return nil, err
	}
	var folders []backup.OldFolder
	var missing []string
	for _, f := range r.GetFolders() {
		if from, ok := old[f.GetPath()]; ok {
			folders = append(folders, backup.OldFolder{From: from, Volume: f.GetVolume()})
		} else {
			missing = append(missing, f.GetPath())
		}
	}
	if len(folders) == 0 {
		return nil, fmt.Errorf("%s keeps no files at %s in its container there", app, strings.Join(missing, ", "))
	}
	done := &agentv1.OldAppReply{State: "succeeded"}
	if len(missing) > 0 {
		done.Message = "The old one keeps nothing at " + strings.Join(missing, ", ") + ", so that stayed as it is."
	}
	running := &agentv1.OldAppReply{State: "running"}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.copies[r.GetWorkload()].GetState() == "running" {
		return running, nil
	}
	if o.copies == nil {
		o.copies = map[string]*agentv1.OldAppReply{}
	}
	o.copies[r.GetWorkload()] = running
	go func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), oldCopyTimeout)
		defer cancel()
		end := done
		if err := o.backups.CopyOld(ctx, r.GetWorkload(), folders); err != nil {
			end = &agentv1.OldAppReply{State: "failed", Message: err.Error()}
		}
		o.mu.Lock()
		defer o.mu.Unlock()
		o.copies[r.GetWorkload()] = end
	}()
	return running, nil
}
