package controlplane

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/beside"
)

// Turning the other platform on a shared server off, and deleting it, once
// DokForge has the ports. See docs/adr/0124-removing-the-other-platform.md.

// OldPlatform is all there is of the other platform on a server.
type OldPlatform struct {
	Platform string `json:"platform"`
	Title    string `json:"title"`
	// Off is since when it is turned off.
	Off *time.Time `json:"off,omitempty"`
	// Doing is off, on or delete while that is under way, and Failed why the
	// last one did not work completely.
	Doing  string `json:"doing,omitempty"`
	Failed string `json:"failed,omitempty"`
	// Gone is that it was deleted, except for Kept.
	Gone bool     `json:"gone,omitempty"`
	Kept []string `json:"kept,omitempty"`
	// Apps are what it runs, without the platform itself, whose parts are in
	// Core.
	Apps []OldPlatformApp `json:"apps"`
	Core []OldPlatformApp `json:"core"`
	// Others are swarm services of somebody else's, which stay.
	Others []string `json:"others"`
	// Folder has the platform's settings, and the files it wrote for its
	// apps.
	Folder string `json:"folder"`
}

// OldPlatformApp is something the other platform runs.
type OldPlatformApp struct {
	Name string `json:"name"`
	// Title is what people call it, if the name is made up, as Coolify's are.
	Title string `json:"title,omitempty"`
	// Part is the service of its Compose file.
	Part    string `json:"part,omitempty"`
	Running bool   `json:"running"`
	// Volumes and Folders are where its data is.
	Volumes []string `json:"volumes"`
	Folders []string `json:"folders"`
	// Project, Environment and Service are what it became here; empty if it is
	// only there.
	Project     string `json:"project,omitempty"`
	Environment string `json:"environment,omitempty"`
	Service     string `json:"service,omitempty"`
	// CopiedAt is when its data last came over, and Note what did not.
	CopiedAt *time.Time `json:"copied_at,omitempty"`
	Note     string     `json:"note,omitempty"`
}

// OldPlatform looks at all of the other platform on a server.
func (cp *ControlPlane) OldPlatform(ctx context.Context, nodeID string) (OldPlatform, error) {
	return cp.oldPlatform(ctx, nodeID, &agentv1.OldPlatformRequest{Action: agentv1.OldPlatformRequest_ACTION_LOOK})
}

// ChangeOldPlatform turns the other platform off or on, or deletes it with the
// volumes named and, if folder is set, its folder. It returns once that began.
func (cp *ControlPlane) ChangeOldPlatform(ctx context.Context, nodeID, do string, volumes []string, folder bool) (OldPlatform, error) {
	req := &agentv1.OldPlatformRequest{Volumes: volumes, Folder: folder}
	switch do {
	case "off":
		req.Action = agentv1.OldPlatformRequest_ACTION_OFF
	case "on":
		req.Action = agentv1.OldPlatformRequest_ACTION_ON
	case "delete":
		req.Action = agentv1.OldPlatformRequest_ACTION_DELETE
	default:
		return OldPlatform{}, invalidArg("do is off, on or delete, not %q", do)
	}
	if err := cp.oldMoves.busy(nodeID); err != nil {
		return OldPlatform{}, err
	}
	if do != "delete" && (len(volumes) > 0 || folder) {
		return OldPlatform{}, invalidArg("volumes and folder are only for delete")
	}
	out, err := cp.oldPlatform(ctx, nodeID, req)
	if err == nil {
		cp.log.Info("the other platform on a shared server", "node_id", nodeID, "do", do, "volumes", len(volumes), "folder", folder)
		cp.emitNode(EventNode, nodeID)
	}
	return out, err
}

func (cp *ControlPlane) oldPlatform(ctx context.Context, nodeID string, req *agentv1.OldPlatformRequest) (OldPlatform, error) {
	n, err := cp.store.GetNode(ctx, nodeID)
	if err != nil {
		return OldPlatform{}, storeErr(err)
	}
	st := cp.nodeStatus(n)
	platform := ""
	switch {
	case st.Beside != nil:
		platform = st.Beside.Platform
	case st.Former != nil:
		platform = st.Former.Platform
	default:
		return OldPlatform{}, invalidArg("DokForge does not share this server with another platform")
	}
	if !st.Connected {
		return OldPlatform{}, unavailableError{"the server is not connected"}
	}
	rep, err := cp.requests.ask(ctx, nodeID, &agentv1.WatchRequestsResponse{Request: &agentv1.WatchRequestsResponse_OldPlatform{OldPlatform: req}})
	if err != nil {
		return OldPlatform{}, err
	}
	if rep.GetError() != "" {
		return OldPlatform{}, &conflictMessage{cleanMessage(rep.GetError())}
	}
	p := rep.GetOldPlatform()
	if p == nil {
		return OldPlatform{}, errors.New("the server's agent is too old to do this; upgrade it")
	}
	out := OldPlatform{Platform: platform, Title: platformTitle(platform), Doing: clean(p.GetDoing()), Failed: cleanMessage(p.GetFailed()), Gone: p.GetGone(),
		Kept: cleanList(p.GetKept()), Apps: []OldPlatformApp{}, Core: []OldPlatformApp{}, Others: append([]string{}, cleanList(p.GetForeign())...), Folder: clean(p.GetFolder())}
	if p.GetOffAt() > 0 {
		at := time.Unix(p.GetOffAt(), 0).UTC()
		out.Off = &at
	}
	moved, err := cp.movedFrom(ctx, nodeID)
	if err != nil {
		return OldPlatform{}, err
	}
	for _, t := range p.GetThings() {
		a := OldPlatformApp{Name: clean(t.GetName()), Title: clean(t.GetTitle()), Part: clean(t.GetPart()), Running: t.GetRunning(),
			Volumes: append([]string{}, cleanList(t.GetVolumes())...), Folders: append([]string{}, cleanList(t.GetFolders())...)}
		if t.GetCore() {
			out.Core = append(out.Core, a)
			continue
		}
		if i := slices.IndexFunc(moved, func(m movedApp) bool { return m.app.Same(beside.App{Name: t.GetName(), Part: t.GetPart()}) }); i >= 0 {
			m := moved[i]
			a.Project, a.Environment, a.Service, a.CopiedAt, a.Note = m.project, m.env, m.service, m.copied, m.note
		}
		out.Apps = append(out.Apps, a)
	}
	// Those that are only there come first.
	slices.SortStableFunc(out.Apps, func(a, b OldPlatformApp) int {
		switch {
		case (a.Service == "") == (b.Service == ""):
			return cmp.Or(strings.Compare(cmp.Or(a.Title, a.Name), cmp.Or(b.Title, b.Name)), strings.Compare(a.Name, b.Name), strings.Compare(a.Part, b.Part))
		case a.Service == "":
			return -1
		}
		return 1
	})
	return out, nil
}

// movedApp is a service here, and what it was there.
type movedApp struct {
	app                   beside.App
	project, env, service string
	copied                *time.Time
	note                  string
}

func (cp *ControlPlane) movedFrom(ctx context.Context, nodeID string) ([]movedApp, error) {
	origins, err := cp.store.OriginsOn(ctx, nodeID)
	if err != nil {
		return nil, fmt.Errorf("look up what moved in: %w", err)
	}
	if len(origins) == 0 {
		return nil, nil
	}
	services, err := cp.store.ListServices(ctx, "", "")
	if err != nil {
		return nil, err
	}
	var out []movedApp
	for _, s := range services {
		if o, ok := origins[s.ID]; ok {
			out = append(out, movedApp{app: beside.App{Name: o.Name, Part: o.Part}, project: s.Project, env: s.Environment, service: s.Name, copied: o.CopiedAt, note: o.CopyNote})
		}
	}
	return out, nil
}
