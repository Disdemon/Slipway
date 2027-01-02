package controlplane

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/mesh"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/workload"
)

// Known holes in the images services run. A server that has the image looks
// at it when dokd asks. See docs/adr/0107-image-scanning.md.

const (
	// scanTick is how often dokd looks for deploys that wait for a scan,
	// and scanDueEvery for images that were not scanned lately.
	scanTick     = 5 * time.Second
	scanDueEvery = time.Minute
	// scanWithin is how long a server may take, its own limit and some.
	scanWithin = 11 * time.Minute
	// scanAgain is when an image is looked at again: new holes become known
	// every day. scanRetry is that after a scan that failed.
	scanAgain = 20 * time.Hour
	scanRetry = time.Hour
	// maxDueScans is how many servers do their daily scans at once.
	maxDueScans = 4
)

// scanState is the scans under way.
type scanState struct {
	mu sync.Mutex
	// nodes and services have one, by ID.
	nodes, services map[string]bool
	dueAt           time.Time
}

func (s *scanState) start(node, service string, limit int) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.nodes == nil {
		s.nodes, s.services = map[string]bool{}, map[string]bool{}
	}
	if s.nodes[node] || s.services[service] || limit > 0 && len(s.nodes) >= limit {
		return false
	}
	s.nodes[node], s.services[service] = true, true
	return true
}

func (s *scanState) end(node, service string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.nodes, node)
	delete(s.services, service)
}

func (s *scanState) running(service string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.services[service]
}

func (cp *ControlPlane) scanLoop(ctx context.Context) {
	tick := time.NewTicker(scanTick)
	defer tick.Stop()
	for {
		if err := cp.sweepScans(ctx); err != nil && ctx.Err() == nil {
			cp.log.Error("scan images", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// sweepScans starts the scans that deploys wait for, then those that are due.
func (cp *ControlPlane) sweepScans(ctx context.Context) error {
	set, err := cp.store.ScanSettings(ctx)
	if err != nil {
		return err
	}
	gates, err := cp.store.ScanGates(ctx)
	if err != nil {
		return err
	}
	for _, svc := range gates {
		switch {
		case svc.StoppedByScan():
			// Recorded, but dokd stopped before it could end the deploy.
			cp.endStopped(ctx, svc)
		case !set.Enabled || set.StopAt == "":
			cp.settleScan(ctx, svc, state.ScanSkipped)
		default:
			cp.startScan(ctx, svc, true, 0)
		}
	}
	if !set.Enabled {
		return nil
	}
	now := cp.now()
	cp.scans.mu.Lock()
	due := now.Sub(cp.scans.dueAt) >= scanDueEvery
	if due {
		cp.scans.dueAt = now
	}
	cp.scans.mu.Unlock()
	if !due {
		return nil
	}
	services, err := cp.store.DueScans(ctx, now.Add(-scanAgain), now.Add(-scanRetry))
	if err != nil {
		return err
	}
	for _, svc := range services {
		cp.startScan(ctx, svc, false, maxDueScans)
	}
	return nil
}

// startScan has a server of a service look at its image, unless it is busy
// with another. gate says the service's deploy waits for it. It reports
// whether it did.
func (cp *ControlPlane) startScan(ctx context.Context, svc state.Service, gate bool, limit int) bool {
	placements := svc.Placements()
	i := slices.IndexFunc(placements, func(p state.ReplicaNode) bool { return p.NodeID != "" && cp.requests.connected(p.NodeID) })
	if i < 0 {
		return false // nor can it be deployed
	}
	node := placements[i]
	if !cp.scans.start(node.NodeID, svc.ID, limit) {
		return false
	}
	cp.emit(EventDeploy, svc.Project, svc.Environment, svc.Name)
	go cp.pass(func() {
		defer cp.emit(EventDeploy, svc.Project, svc.Environment, svc.Name)
		defer cp.scans.end(node.NodeID, svc.ID)
		cp.scan(ctx, svc, node, gate)
	})
	return true
}

func (cp *ControlPlane) scan(ctx context.Context, svc state.Service, node state.ReplicaNode, gate bool) {
	image := svc.AsReplica(node.Ordinal, node.NodeID).Workload().Image
	req := &agentv1.ScanImageRequest{Image: image, Source: cp.imageSource(ctx, node.NodeID, image)}
	last, err := cp.store.LastImageScan(ctx, svc.ID)
	if err == nil && last.ScannedAt != nil && cp.now().Sub(*last.ScannedAt) < scanAgain {
		req.KnownId = last.ImageID
	}
	rep, err := cp.requests.askWithin(ctx, node.NodeID,
		&agentv1.WatchRequestsResponse{Request: &agentv1.WatchRequestsResponse_ScanImage{ScanImage: req}}, scanWithin)
	if ctx.Err() != nil || errors.Is(err, ErrNodeOffline) {
		return // asked again when both are back
	}
	now := cp.now()
	out := state.ImageScan{ScanSummary: state.ScanSummary{Deploy: svc.Deploy.Number, Image: image, TriedAt: now}}
	answer := rep.GetScanImage()
	switch {
	case err != nil:
		out.Error = err.Error()
	case rep.GetError() == "the node does not take this request":
		out.Error = "the server's agent is too old to scan images; upgrade it"
	case rep.GetError() != "":
		out.Error = cleanMessage(rep.GetError())
	case answer == nil:
		out.Error = "the server did not say what it found"
	case answer.GetUnchanged():
		out.ImageID, out.Holes, out.Total, out.ListBuiltAt, out.ScannedAt = last.ImageID, last.Holes, last.Total, last.ListBuiltAt, last.ScannedAt
	default:
		out.ImageID, out.Holes, out.Total, out.ScannedAt = clean(answer.GetImageId()), holesOf(answer), int(answer.GetTotal()), &now
		if at := answer.GetListBuiltAt(); at != nil {
			t := at.AsTime()
			out.ListBuiltAt = &t
		}
	}
	saved, err := cp.store.SaveImageScan(ctx, svc.ID, out)
	if err != nil {
		cp.log.Error("record an image scan", "service", svc.Label(), "err", err)
		return
	}
	if out.Error != "" {
		cp.log.Warn("image not scanned", "service", svc.Label(), "image", image, "reason", out.Error)
	} else {
		cp.log.Info("image scanned", "service", svc.Label(), "image", image, "holes", out.Total,
			"critical", saved.Counts.Critical, "high", saved.Counts.High)
	}
	if !gate {
		return
	}
	set, err := cp.store.ScanSettings(ctx)
	switch {
	case err != nil:
		cp.log.Error("scan images", "err", err) // the deploy goes on waiting for the next try
	case out.Error != "" || !set.Enabled:
		// Holes are looked for to keep apps safe, not to keep them from being
		// mended when the list of holes cannot be had.
		cp.settleScan(ctx, svc, state.ScanSkipped)
	case len(stopping(set, saved.Holes)) > 0:
		cp.settleScan(ctx, svc, state.ScanStopped)
	default:
		cp.settleScan(ctx, svc, state.ScanPassed)
	}
}

// settleScan ends a deploy's wait for its scan.
func (cp *ControlPlane) settleScan(ctx context.Context, svc state.Service, to state.ScanGate) {
	ok, err := cp.store.SettleScanGate(ctx, svc.ID, svc.Deploy.Number, to)
	if err != nil {
		cp.log.Error("record what a scan came to", "service", svc.Label(), "err", err)
		return
	}
	if !ok {
		return // a newer deploy came meanwhile
	}
	svc.Deploy.Scan = to
	if to == state.ScanStopped {
		cp.endStopped(ctx, svc)
		return
	}
	cp.notifyReplicaNodes(ctx, svc)
}

// endStopped fails a deploy that its scan stopped; the version before it
// goes on.
func (cp *ControlPlane) endStopped(ctx context.Context, svc state.Service) {
	msg := "stopped by the image scan"
	set, err := cp.store.ScanSettings(ctx)
	if scan, serr := cp.store.ImageScan(ctx, svc.Project, svc.Environment, svc.Name, svc.Deploy.Number); err == nil && serr == nil {
		if holes := stopping(set, scan.Holes); len(holes) > 0 {
			msg += ": " + describeHoles(holes)
		}
	}
	if cp.finishDeploy(ctx, svc, state.DeployFailed, msg) {
		cp.notifyReplicaNodes(ctx, svc)
	}
}

// stopping are the holes that stop a deploy.
func stopping(set state.ScanSettings, holes []state.Hole) []state.Hole {
	var out []state.Hole
	for _, h := range holes {
		if set.Stops(h) {
			out = append(out, h)
		}
	}
	return out
}

// describeHoles writes "2 critical holes that have a fix (CVE-1, CVE-2)".
func describeHoles(holes []state.Hole) string {
	critical := 0
	var ids []string
	for _, h := range holes {
		if h.Severity == state.SeverityCritical {
			critical++
		}
		ids = append(ids, h.ID)
	}
	what := count(critical, "critical hole")
	switch high := len(holes) - critical; {
	case critical == 0:
		what = count(high, "high hole")
	case high > 0:
		what = fmt.Sprintf("%d critical and %s", critical, count(high, "high hole"))
	}
	more := ""
	if len(ids) > 3 {
		more = fmt.Sprintf(" and %d more", len(ids)-3)
		ids = ids[:3]
	}
	return fmt.Sprintf("%s that %s a fix (%s%s)", what, haveOrHas(len(holes)), strings.Join(ids, ", "), more)
}

func haveOrHas(n int) string {
	if n == 1 {
		return "has"
	}
	return "have"
}

// holesOf reads a server's answer, which is as the image's packages say.
func holesOf(answer *agentv1.ScanImageReply) []state.Hole {
	out := make([]state.Hole, 0, len(answer.GetHoles()))
	for _, h := range answer.GetHoles() {
		o := state.Hole{ID: clean(h.GetId()), Severity: h.GetSeverity(), About: clean(h.GetAbout()), Attacked: h.GetAttacked(), Packages: []state.HolePackage{}}
		if o.ID == "" {
			continue
		}
		if u := clean(h.GetUrl()); strings.HasPrefix(u, "https://") {
			o.URL = u
		}
		switch o.Severity {
		case state.SeverityCritical, state.SeverityHigh, state.SeverityMedium, state.SeverityLow:
		default:
			o.Severity = state.SeverityUnknown
		}
		for _, p := range h.GetPackages() {
			o.Packages = append(o.Packages, state.HolePackage{Name: clean(p.GetName()), Version: clean(p.GetVersion()),
				FixedIn: clean(p.GetFixedIn()), Kind: clean(p.GetKind())})
		}
		out = append(out, o)
	}
	return out
}

// imageSource is the registry a server gets an image from that DokForge built
// on another one, as its desired state says.
func (cp *ControlPlane) imageSource(ctx context.Context, nodeID, image string) string {
	if !workload.IsBuiltImage(image) {
		return ""
	}
	builders, err := cp.store.BuildNodes(ctx, []string{image})
	if err != nil || builders[image] == "" {
		return ""
	}
	view, bumped, err := cp.store.NodeMesh(ctx, nodeID)
	if err != nil {
		return ""
	}
	for _, id := range bumped {
		cp.hub.notify(id)
	}
	for _, n := range view.Nodes {
		if n.ID == builders[image] {
			return mesh.RegistryAddress(cp.mesh.NodeAddress(n.Index))
		}
	}
	return ""
}

type scanKey struct{ project, environment, service string }

// criticalHoles counts the critical holes with a fix in the images services
// run, while images are scanned.
func (cp *ControlPlane) criticalHoles(ctx context.Context) (map[scanKey]int, error) {
	set, err := cp.store.ScanSettings(ctx)
	if err != nil || !set.Enabled {
		return nil, err
	}
	scans, err := cp.store.ImageScans(ctx)
	if err != nil {
		return nil, err
	}
	out := map[scanKey]int{}
	for _, s := range scans {
		out[scanKey{s.Project, s.Environment, s.Service}] = s.Counts.CriticalFixable
	}
	return out, nil
}

// ScanSettings returns whether images are scanned, and what stops a deploy.
func (cp *ControlPlane) ScanSettings(ctx context.Context) (state.ScanSettings, error) {
	return cp.store.ScanSettings(ctx)
}

// SetScanSettings changes them.
func (cp *ControlPlane) SetScanSettings(ctx context.Context, set state.ScanSettings) (state.ScanSettings, error) {
	switch set.StopAt {
	case "", state.SeverityCritical, state.SeverityHigh:
	default:
		return set, invalidArg("stop_at is critical, high or empty, not %q", set.StopAt)
	}
	if err := cp.store.SetScanSettings(ctx, set, cp.now()); err != nil {
		return set, err
	}
	cp.log.Info("image scanning set", "on", set.Enabled, "stop_at", set.StopAt)
	return set, nil
}

// ImageScanView is what is known of the holes in a service's image.
type ImageScanView struct {
	state.ScanSettings
	// Scanning: a server looks at it now.
	Scanning bool `json:"scanning"`
	// Scan is missing until the image was looked at.
	Scan *state.ImageScan `json:"scan,omitempty"`
}

// ImageScan returns the holes in the image of a deploy, or of the version
// that runs if deploy is 0.
func (cp *ControlPlane) ImageScan(ctx context.Context, project, env, name string, deploy int) (ImageScanView, error) {
	svc, err := cp.store.GetService(ctx, project, env, name)
	if err != nil {
		return ImageScanView{}, storeErr(err)
	}
	set, err := cp.store.ScanSettings(ctx)
	if err != nil {
		return ImageScanView{}, err
	}
	out := ImageScanView{ScanSettings: set, Scanning: cp.scans.running(svc.ID)}
	scan, err := cp.store.ImageScan(ctx, project, env, name, deploy)
	if errors.Is(err, state.ErrNotFound) {
		return out, nil
	}
	if err != nil {
		return out, storeErr(err)
	}
	for i := range scan.Holes {
		scan.Holes[i].Stops = set.Stops(scan.Holes[i])
	}
	out.Scan = &scan
	return out, nil
}

// ImageScans returns the newest look at the image each service runs.
func (cp *ControlPlane) ImageScans(ctx context.Context) ([]state.ServiceScan, error) {
	return cp.store.ImageScans(ctx)
}

// StartImageScan has a server look at a service's image now.
func (cp *ControlPlane) StartImageScan(ctx context.Context, project, env, name string) (ImageScanView, error) {
	svc, err := cp.store.GetService(ctx, project, env, name)
	if err != nil {
		return ImageScanView{}, storeErr(err)
	}
	set, err := cp.store.ScanSettings(ctx)
	switch {
	case err != nil:
		return ImageScanView{}, err
	case !set.Enabled:
		return ImageScanView{}, invalidArg("image scanning is off; an admin can turn it on in Settings")
	case svc.Spec.Image == "" || svc.Deploy.Status != state.DeploySucceeded:
		return ImageScanView{}, fmt.Errorf("%w: %s runs no version whose deployment has finished", ErrConflict, svc.Label())
	case cp.scans.running(svc.ID):
	case !cp.startScan(context.WithoutCancel(ctx), svc, false, 0):
		return ImageScanView{}, unavailableError{"its server is not connected, or scans another image; try again in a minute"}
	}
	return cp.ImageScan(ctx, project, env, name, 0)
}

var holeID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{2,99}$`)

// AcceptHoles says that a service lives with some holes, or no longer.
type AcceptHoles struct {
	Holes []string `json:"holes"`
	// Accept is false to take it back.
	Accept bool `json:"accept"`
	// Deploy, if set, is a deployment the image scan stopped, to be tried
	// again now.
	Deploy int `json:"deploy,omitempty"`
}

// AcceptHoles records that, and tries a stopped deployment again if asked.
func (cp *ControlPlane) AcceptHoles(ctx context.Context, project, env, name string, req AcceptHoles) (ImageScanView, error) {
	if len(req.Holes) > 2000 {
		return ImageScanView{}, invalidArg("that is more holes than one request takes")
	}
	for _, id := range req.Holes {
		if !holeID.MatchString(id) {
			return ImageScanView{}, invalidArg("%q is not a hole's name, such as CVE-2024-1234", id)
		}
	}
	if req.Deploy > 0 {
		d, err := cp.store.GetDeploy(ctx, project, env, name, req.Deploy)
		if err != nil {
			return ImageScanView{}, storeErr(err)
		}
		if d.Scan != state.ScanStopped {
			return ImageScanView{}, invalidArg("deploy #%d was not stopped by the image scan", req.Deploy)
		}
		svc, err := cp.store.GetService(ctx, project, env, name)
		if err != nil {
			return ImageScanView{}, storeErr(err)
		}
		// After it comes the rollback that ended it. Anything else is a newer
		// version, which this one must not replace.
		if last := svc.Deploy; last.Number != req.Deploy && !last.Automatic {
			return ImageScanView{}, fmt.Errorf("%w: %s was deployed again after #%d; deploy it anew instead", ErrConflict, svc.Label(), req.Deploy)
		}
	}
	if err := cp.store.AcceptHoles(ctx, project, env, name, req.Holes, req.Accept, cp.now()); err != nil {
		return ImageScanView{}, storeErr(err)
	}
	if req.Deploy > 0 {
		if _, err := cp.Rollback(ctx, project, env, name, req.Deploy); err != nil {
			return ImageScanView{}, err
		}
	}
	return cp.ImageScan(ctx, project, env, name, req.Deploy)
}
