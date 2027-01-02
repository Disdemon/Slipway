package controlplane

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"google.golang.org/protobuf/proto"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/failover"
	"github.com/Disdemon/DokForge/internal/state"
)

// Databases with a second copy on another server. Patroni in the copies'
// containers decides by itself which is the main one, whether dokd is there
// or not; dokd sets it up a step at a time, notes where the main copy is,
// and says when something is missing. See docs/adr/0109-database-failover.md.

const (
	failoverTick = 10 * time.Second
	// failoverPrepare is the longest the keepers may take to start. The
	// database runs as before meanwhile.
	failoverPrepare = 30 * time.Minute
	// failoverSwitch is the longest the database may take to be there again
	// as the first copy, before it runs alone again.
	failoverSwitch = 10 * time.Minute
	// failoverOrder bounds an order given in a container.
	failoverOrder = 30 * time.Second
	// copyHold is the longest a deploy waits for the second copy before the
	// main one takes its turn.
	copyHold = 30 * time.Minute
	// copyStuck is how long a second copy may be out of step, on a server
	// that is there, before it is made again; copyAgain is how long until
	// that is tried another time.
	copyStuck = 5 * time.Minute
	copyAgain = time.Hour
	// copyGone is how long a second copy's server must be away before the
	// main copy goes on alone without having seen the other one stop.
	copyGone = time.Minute
)

// copyMemory is what dokd holds in memory for second copies, by service ID.
type copyMemory struct {
	mu   sync.Mutex
	kick chan struct{}
	// held is since when a main copy waits for the second in a deploy,
	// behind since when the second is out of step, and again when it was
	// last made again.
	held, behind, again map[string]time.Time
	// waiting is what a database waits for before it gets its second copy.
	waiting map[string]string
	// run takes the place of order in tests.
	run func(nodeID, workload string, command []string, input string) (string, error)
}

func (m *copyMemory) wake() {
	m.mu.Lock()
	defer m.mu.Unlock()
	select {
	case m.kick <- struct{}{}:
	default: // it is awake, or not there yet
	}
}

// since returns when a condition began, by noting now if it has just. A
// condition that is over is forgotten.
func (m *copyMemory) since(of *map[string]time.Time, id string, holds bool, now time.Time) (time.Time, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	at, ok := (*of)[id]
	if !holds {
		delete(*of, id)
		return at, ok
	}
	if !ok {
		if *of == nil {
			*of = map[string]time.Time{}
		}
		at, (*of)[id] = now, now
	}
	return at, ok
}

// waits notes what a database waits for, or nothing.
func (m *copyMemory) waits(id, why string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.waiting == nil {
		m.waiting = map[string]string{}
	}
	if m.waiting[id] = why; why == "" {
		delete(m.waiting, id)
	}
}

func (cp *ControlPlane) failoverLoop(ctx context.Context) {
	kick := make(chan struct{}, 1)
	cp.seconds.mu.Lock()
	cp.seconds.kick = kick
	cp.seconds.mu.Unlock()
	tick := time.NewTicker(failoverTick)
	defer tick.Stop()
	for {
		if err := cp.sweepFailovers(ctx); err != nil && ctx.Err() == nil {
			cp.log.Error("look after second copies", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-kick:
		}
	}
}

func (cp *ControlPlane) sweepFailovers(ctx context.Context) error {
	services, err := cp.store.Failovers(ctx)
	if err != nil {
		return err
	}
	var wg sync.WaitGroup
	slots := make(chan struct{}, 4)
	for _, svc := range services {
		slots <- struct{}{}
		wg.Add(1)
		go cp.pass(func() {
			defer func() { <-slots; wg.Done() }()
			if err := cp.tendFailover(ctx, svc); err != nil && ctx.Err() == nil {
				cp.log.Warn("look after a second copy", "service", svc.Label(), "stage", svc.Failover.Stage, "err", err)
			}
		})
	}
	wg.Wait()
	return nil
}

// failoverReport has second copies looked after at once when a report says
// something new about one.
func (cp *ControlPlane) failoverReport(before map[string]*agentv1.WorkloadStatus, req *agentv1.ReportStatusRequest) {
	for _, w := range req.GetWorkloads() {
		old := before[w.GetName()]
		part := w.GetCopy() != nil || old.GetCopy() != nil ||
			strings.HasSuffix(w.GetName(), failover.KeeperWorkload("")) || strings.HasSuffix(w.GetName(), failover.ProxyWorkload(""))
		if part && !proto.Equal(old, w) {
			cp.seconds.wake()
			return
		}
	}
}

func cleanCopy(c *agentv1.DatabaseCopy) {
	if c == nil {
		return
	}
	c.Error, c.State = cleanMessage(c.GetError()), clean(c.GetState())
	c.Members = c.Members[:min(len(c.Members), 10)]
	for _, m := range c.Members {
		m.Name, m.Role, m.State = clean(m.GetName()), clean(m.GetRole()), clean(m.GetState())
	}
}

// failoverState gives a node its part in the second copies of the databases
// of its environments: a proxy for each, and a keeper.
func (cp *ControlPlane) failoverState(ctx context.Context, doc *agentv1.DesiredState) error {
	services, err := cp.store.NodeFailovers(ctx, doc.GetNodeId())
	if err != nil {
		return err
	}
	for _, svc := range services {
		for _, fw := range svc.FailoverWorkloads(doc.GetNodeId()) {
			w := fw.Spec.Proto()
			w.Service, w.Domain = fw.Service, state.MeshDomain(svc.Project, svc.Environment)
			w.DiscardVolumes = fw.Discard
			doc.Workloads = append(doc.Workloads, w)
		}
	}
	return nil
}

// copyState asks for how a node's copies do, and has a main copy wait in a
// deploy until the second one runs it.
func (cp *ControlPlane) copyState(doc *agentv1.DesiredState, services []state.Service) {
	copied := map[string]state.Service{}
	for _, svc := range services {
		if svc.Failover.Copied() {
			copied[svc.WorkloadName()] = svc
		}
	}
	for _, w := range doc.Workloads {
		if svc, ok := copied[w.GetName()]; ok {
			w.Copy = true
			w.Hold = w.Hold || cp.holdMain(svc)
		}
	}
}

// copyReport is what a server last said about a service's workload, and hash the
// spec it should run there.
func (cp *ControlPlane) copyReport(svc state.Service, nodeID string) (st *agentv1.WorkloadStatus, hash string) {
	w := svc.OnCopy(nodeID).Workload()
	return cp.reports.workloads(nodeID)[w.Name], w.Hash()
}

// second is the second copy, and how the main one sees it; nil if it does
// not, or has not said.
func (cp *ControlPlane) second(svc state.Service) (*state.FailoverPart, *agentv1.DatabaseMember) {
	p := svc.Failover.Other(svc.NodeID)
	if p == nil {
		return nil, nil
	}
	if !cp.connected(svc.NodeID) {
		return p, nil
	}
	name := failover.CopyName(svc.Name, p.N)
	st, _ := cp.copyReport(svc, svc.NodeID)
	for _, m := range st.GetCopy().GetMembers() {
		if m.GetName() == name {
			return p, m
		}
	}
	return p, nil
}

const patroniStreaming = "streaming"

// protected reports whether what the main copy saves is on the second too.
func (cp *ControlPlane) protected(svc state.Service) bool {
	st, _ := cp.copyReport(svc, svc.NodeID)
	p, m := cp.second(svc)
	return p != nil && p.NodeID != "" && st.GetCopy().GetMain() && m.GetState() == patroniStreaming && m.GetRole() == "sync_standby"
}

// holdMain reports whether the main copy keeps the container it has until
// the second one runs the new version: then the second takes over while the
// main one starts again.
func (cp *ControlPlane) holdMain(svc state.Service) bool {
	if !svc.Failover.SecondRuns() || svc.Standby() {
		return false
	}
	wait := func() bool {
		p, m := cp.second(svc)
		if p == nil || p.NodeID == "" || !cp.connected(p.NodeID) {
			return false
		}
		if st, hash := cp.copyReport(svc, svc.NodeID); st == nil || st.GetSpecHash() == hash {
			return false // nothing to wait with
		}
		st, hash := cp.copyReport(svc, p.NodeID)
		// The main one hears of a second that starts again only after a while:
		// both have to say that it follows.
		return st.GetSpecHash() != hash || st.GetCopy().GetState() != patroniStreaming || m.GetState() != patroniStreaming
	}()
	since, _ := cp.seconds.since(&cp.seconds.held, svc.ID, wait, cp.now())
	return wait && cp.now().Sub(since) < copyHold
}

// secondFailed reports whether the second copy failed a pending deploy, and
// why. The main one has not tried it yet.
func (cp *ControlPlane) secondFailed(svc state.Service) (string, bool) {
	if !svc.Failover.SecondRuns() {
		return "", false
	}
	p := svc.Failover.Other(svc.NodeID)
	if p == nil || p.NodeID == "" || !cp.connected(p.NodeID) {
		return "", false
	}
	st, hash := cp.copyReport(svc, p.NodeID)
	if st.GetFailedSpecHash() != hash || st.GetFailedDeploy() != uint64(svc.Deploy.Number) {
		return "", false
	}
	return "on the second copy's server: " + st.GetFailedMessage(), true
}

// order runs a command in a workload's container on a node, and returns what
// it printed. One that ends badly is an error with its last line.
func (cp *ControlPlane) order(ctx context.Context, nodeID, workload string, command []string, input string) (string, error) {
	if cp.seconds.run != nil {
		return cp.seconds.run(nodeID, workload, command, input)
	}
	ctx, cancel := context.WithTimeout(ctx, failoverOrder)
	defer cancel()
	sh, err := cp.openShellOn(ctx, nodeID, workload, ShellOptions{Command: command})
	if err != nil {
		return "", err
	}
	var out strings.Builder
	code, err := cp.streamShell(ctx, sh, strings.NewReader(input), writeFunc(func(p []byte) (int, error) {
		if out.Len()+len(p) > 1<<20 {
			return 0, errors.New("the answer is too long")
		}
		return out.Write(p)
	}))
	if err != nil {
		return "", err
	}
	if code != 0 {
		return out.String(), &conflictMessage{cmp.Or(lastLine(out.String()), "it ended with exit code "+strconv.Itoa(code))}
	}
	return out.String(), nil
}

func lastLine(s string) string {
	for _, line := range slices.Backward(strings.Split(s, "\n")) {
		if line = cleanMessage(strings.TrimSpace(line)); line != "" {
			return line
		}
	}
	return ""
}

// tendFailover takes a database one step on.
func (cp *ControlPlane) tendFailover(ctx context.Context, svc state.Service) error {
	svc, err := cp.followMain(ctx, svc)
	if err != nil {
		return err
	}
	now, f := cp.now(), svc.Failover
	switch f.Stage {
	case state.FailoverPreparing:
		why, failed, err := cp.failoverWaits(ctx, svc)
		cp.seconds.waits(svc.ID, why)
		switch {
		case err != nil:
			return err
		case failed || why != "" && now.Sub(f.Since) > failoverPrepare:
			return cp.giveUpFailover(ctx, svc, why)
		case why != "":
			return nil
		}
		if _, err := cp.order(ctx, svc.NodeID, svc.WorkloadName(), failover.Prepare, f.PrepareSQL()); err != nil {
			if now.Sub(f.Since) > failoverPrepare {
				return cp.giveUpFailover(ctx, svc, "the database could not be prepared: "+err.Error())
			}
			return err
		}
		return cp.advanceFailover(ctx, svc, state.FailoverSwitching)
	case state.FailoverSwitching:
		if !cp.connected(svc.NodeID) {
			return nil
		}
		st, hash := cp.copyReport(svc, svc.NodeID)
		switch {
		case st.GetSpecHash() == hash && st.GetCopy().GetMain():
			return cp.advanceFailover(ctx, svc, state.FailoverCopying)
		case st.GetFailedSpecHash() == hash:
			return cp.giveUpFailover(ctx, svc, "the database did not start: "+st.GetFailedMessage())
		case now.Sub(f.Since) > failoverSwitch:
			return cp.giveUpFailover(ctx, svc, "the database did not come back within "+periodText(failoverSwitch)+": "+
				cmp.Or(st.GetCopy().GetError(), st.GetMessage(), "it did not become the main copy"))
		}
	case state.FailoverCopying, state.FailoverOn:
		p, m := cp.second(svc)
		if f.Stage == state.FailoverCopying && cp.protected(svc) {
			return cp.advanceFailover(ctx, svc, state.FailoverOn)
		}
		if err := cp.releaseMain(ctx, svc); err != nil {
			return err
		}
		return cp.mendSecond(ctx, svc, p, m)
	case state.FailoverLeaving:
		return cp.leaveFailover(ctx, svc)
	}
	return nil
}

// followMain notes where the main copy is, if it is no longer where it was.
func (cp *ControlPlane) followMain(ctx context.Context, svc state.Service) (state.Service, error) {
	f := svc.Failover
	if !f.Copied() {
		return svc, nil
	}
	node, timeline := "", int64(0)
	for _, p := range f.Copies {
		if p.NodeID == "" || !cp.connected(p.NodeID) {
			continue
		}
		st, _ := cp.copyReport(svc, p.NodeID)
		if c := st.GetCopy(); c.GetMain() && int64(c.GetTimeline()) > timeline {
			node, timeline = p.NodeID, int64(c.GetTimeline())
		}
	}
	if node == "" || node == svc.NodeID && timeline == f.Timeline() {
		return svc, nil
	}
	now, change, moved, err := cp.store.SetFailoverMain(ctx, svc, node, timeline, cp.now())
	if err != nil {
		return svc, err
	}
	if moved {
		cp.changed(now, change)
		from, to := "a removed server", cp.serverName(ctx, node)
		if svc.NodeID != "" {
			from = cp.serverName(ctx, svc.NodeID)
		}
		cp.auditSystem(ctx, "failover.main_changed", svc.Project, svc.Environment, svc.Name, map[string]any{"from": from, "to": to})
		cp.log.Info("another copy is the main one now", "service", svc.Label(), "from", svc.NodeID, "to", node)
	}
	return now, nil
}

func (cp *ControlPlane) advanceFailover(ctx context.Context, svc state.Service, to state.FailoverStage) error {
	from := svc.Failover.Stage
	svc, change, err := cp.store.AdvanceFailover(ctx, svc, to, cp.now())
	if err != nil {
		return err
	}
	cp.changed(svc, change)
	cp.log.Info("second copy", "service", svc.Label(), "was", from, "is", to)
	return nil
}

// giveUpFailover has the database run alone again, as it could not be done.
func (cp *ControlPlane) giveUpFailover(ctx context.Context, svc state.Service, why string) error {
	why = cleanMessage(why)
	svc, change, err := cp.store.StopFailover(ctx, svc.Project, svc.Environment, svc.Name, why, cp.now())
	if err != nil {
		return err
	}
	cp.changed(svc, change)
	cp.auditSystem(ctx, "failover.gave_up", svc.Project, svc.Environment, svc.Name, map[string]any{"reason": why})
	cp.log.Warn("no second copy", "service", svc.Label(), "reason", why)
	return nil
}

// failoverWaits says what a database still waits for before it starts again
// as the first copy, and whether that will not come by itself.
func (cp *ControlPlane) failoverWaits(ctx context.Context, svc state.Service) (why string, failed bool, err error) {
	near, err := cp.store.MeshNeighbours(ctx, svc.NodeID)
	if err != nil {
		return "", false, err
	}
	parts := svc.Failover.Nodes()
	for _, id := range append([]string{svc.NodeID}, near...) {
		needed := slices.Contains(parts, id)
		if !cp.connected(id) {
			if needed {
				return "server " + cp.serverName(ctx, id) + " is not connected", false, nil
			}
			continue // it gets its proxy when it is back
		}
		if !needed {
			there, err := cp.store.NodeFailovers(ctx, id)
			if err != nil {
				return "", false, err
			}
			if !slices.ContainsFunc(there, func(s state.Service) bool { return s.ID == svc.ID }) {
				continue
			}
		}
		reported := cp.reports.workloads(id)
		for _, fw := range svc.FailoverWorkloads(id) {
			st, hash := reported[fw.Spec.Name], fw.Spec.Hash()
			if st.GetFailedSpecHash() == hash {
				return "server " + cp.serverName(ctx, id) + ": " + st.GetFailedMessage(), true, nil
			}
			if st.GetSpecHash() != hash || !up(st) {
				return "server " + cp.serverName(ctx, id) + " is getting ready", false, nil
			}
		}
	}
	if svc.Deploy.Status == state.DeployPending {
		return "a deploy is under way", false, nil
	}
	if _, err := cp.order(ctx, svc.NodeID, failover.KeeperWorkload(svc.WorkloadName()), failover.KeepersReady, ""); err != nil {
		return "the three servers do not reach each other yet: " + err.Error(), false, nil
	}
	return "", false, nil
}

// releaseMain tells the main copy's server once its turn in a deploy came.
func (cp *ControlPlane) releaseMain(ctx context.Context, svc state.Service) error {
	cp.seconds.mu.Lock()
	since, held := cp.seconds.held[svc.ID]
	cp.seconds.mu.Unlock()
	if !held || cp.holdMain(svc) {
		return nil
	}
	if cp.now().Sub(since) >= copyHold+2*failoverTick {
		return nil // told already
	}
	_, err := cp.UpdateDesiredState(ctx, svc.NodeID)
	return err
}

// mendSecond has a second copy that does not get in step by itself made
// again from the main one.
func (cp *ControlPlane) mendSecond(ctx context.Context, svc state.Service, p *state.FailoverPart, m *agentv1.DatabaseMember) error {
	now := cp.now()
	main, _ := cp.copyReport(svc, svc.NodeID)
	stuck := func() bool {
		if p == nil || p.NodeID == "" || !cp.connected(p.NodeID) || !cp.connected(svc.NodeID) || !main.GetCopy().GetMain() {
			return false
		}
		st, hash := cp.copyReport(svc, p.NodeID)
		if !up(st) || st.GetSpecHash() != hash || st.GetCopy().GetError() != "" || m.GetState() == patroniStreaming {
			return false
		}
		switch st.GetCopy().GetState() {
		case "running", "start failed", "stopped", "crashed":
			return true
		}
		return false // starting, or the copy is being made
	}()
	since, _ := cp.seconds.since(&cp.seconds.behind, svc.ID, stuck, now)
	if !stuck || now.Sub(since) < copyStuck {
		return nil
	}
	cp.seconds.mu.Lock()
	last, tried := cp.seconds.again[svc.ID]
	if tried && now.Sub(last) < copyAgain {
		cp.seconds.mu.Unlock()
		return nil
	}
	if cp.seconds.again == nil {
		cp.seconds.again = map[string]time.Time{}
	}
	cp.seconds.again[svc.ID] = now
	cp.seconds.mu.Unlock()
	name := svc.WorkloadName()
	if _, err := cp.order(ctx, svc.NodeID, name, failover.Again(name, failover.CopyName(svc.Name, p.N)), ""); err != nil {
		return fmt.Errorf("make the second copy again: %w", err)
	}
	cp.auditSystem(ctx, "failover.copied_again", svc.Project, svc.Environment, svc.Name, nil)
	cp.log.Info("the second copy did not get in step and is made again", "service", svc.Label())
	return nil
}

// leaveFailover has the main copy go on alone once no other one can take
// over any more.
func (cp *ControlPlane) leaveFailover(ctx context.Context, svc state.Service) error {
	name := svc.WorkloadName()
	for _, p := range svc.Failover.Copies {
		switch {
		case p.NodeID == "" || p.NodeID == svc.NodeID:
			continue
		case cp.connected(p.NodeID):
			if _, there := cp.reports.workloads(p.NodeID)[name]; there || withoutWorkloads(cp.reports.last(p.NodeID)) {
				return nil // it runs, or nobody knows yet
			}
			continue
		case cp.goneFor(p.NodeID) < copyGone || !cp.connected(svc.NodeID):
			return nil
		}
		// It may still run where dokd cannot see it.
		if _, err := cp.order(ctx, svc.NodeID, name, failover.Pause, ""); err != nil && cp.now().Sub(svc.Failover.Since) < failoverSwitch {
			return fmt.Errorf("keep the other copy from taking over: %w", err)
		}
	}
	return cp.advanceFailover(ctx, svc, state.FailoverOff)
}

// FailoverStatus is how a database's second copy does.
type FailoverStatus struct {
	// Protected is true while everything saved is on both servers.
	Protected bool `json:"protected"`
	// Waiting says what the next step waits for.
	Waiting string       `json:"waiting,omitempty"`
	Copies  []CopyStatus `json:"copies"`
	// Keepers has the servers that vote on which copy is the main one.
	Keepers []CopyStatus `json:"keepers"`
}

// CopyStatus is a copy or a vote on a server.
type CopyStatus struct {
	// NodeID is empty once the server was removed from DokForge.
	NodeID string `json:"node_id,omitempty"`
	// State is main, in_step, copying, starting, waiting, failed, away or
	// lost for a copy; ready, starting, failed, away or lost for a vote.
	State   string `json:"state"`
	Message string `json:"message,omitempty"`
	// BehindBytes is about how far a copy is behind, when it is.
	BehindBytes int64 `json:"behind_bytes,omitempty"`
}

func (cp *ControlPlane) failoverStatus(svc state.Service) *FailoverStatus {
	f := svc.Failover
	if !f.Active() {
		return nil
	}
	out := &FailoverStatus{Protected: f.Copied() && cp.protected(svc)}
	if f.Stage == state.FailoverPreparing {
		cp.seconds.mu.Lock()
		out.Waiting = cp.seconds.waiting[svc.ID]
		cp.seconds.mu.Unlock()
	}
	_, seen := cp.second(svc)
	for _, p := range f.Copies {
		c := CopyStatus{NodeID: p.NodeID}
		main := p.NodeID == svc.NodeID && p.NodeID != ""
		st, hash := cp.copyReport(svc, p.NodeID)
		switch {
		case p.NodeID == "":
			c.State = "lost"
		case !cp.connected(p.NodeID):
			c.State = "away"
		case f.Stage == state.FailoverPreparing && main:
			c.State = "main" // on its own still
		case !main && !f.SecondRuns():
			c.State = "waiting"
		case main && st.GetCopy().GetMain():
			c.State = "main"
		case st.GetFailedSpecHash() == hash:
			c.State, c.Message = "failed", st.GetFailedMessage()
		case main || !up(st):
			c.State, c.Message = "starting", cmp.Or(st.GetMessage(), st.GetCopy().GetError())
		case seen.GetState() == patroniStreaming:
			c.State, c.BehindBytes = "in_step", max(seen.GetBehindBytes(), 0)
		case st.GetCopy().GetState() == "creating replica":
			c.State = "copying"
		default:
			c.State, c.Message = "starting", st.GetCopy().GetError()
		}
		out.Copies = append(out.Copies, c)
	}
	for _, k := range f.Keepers {
		c := CopyStatus{NodeID: k.NodeID, State: "starting"}
		switch {
		case k.NodeID == "":
			c.State = "lost"
		case !cp.connected(k.NodeID):
			c.State = "away"
		default:
			for _, fw := range svc.FailoverWorkloads(k.NodeID) {
				if fw.Spec.Name != failover.KeeperWorkload(svc.WorkloadName()) {
					continue
				}
				st, hash := cp.reports.workloads(k.NodeID)[fw.Spec.Name], fw.Spec.Hash()
				switch {
				case st.GetFailedSpecHash() == hash:
					c.State, c.Message = "failed", st.GetFailedMessage()
				case st.GetSpecHash() == hash && up(st):
					c.State = "ready"
				default:
					c.Message = st.GetMessage()
				}
			}
		}
		out.Keepers = append(out.Keepers, c)
	}
	return out
}

// awayForCopies are the servers that cannot take a part in a second copy
// now: not connected, or with an agent too old.
func (cp *ControlPlane) awayForCopies(ctx context.Context) ([]string, error) {
	nodes, err := cp.store.ListNodes(ctx)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, n := range nodes {
		if !cp.connected(n.ID) || cp.hub.lacksCopies(n.ID) {
			out = append(out, n.ID)
		}
	}
	return out, nil
}

// copyServer finds a server that was chosen for a part in a second copy.
func (cp *ControlPlane) copyServer(ctx context.Context, name string) (string, error) {
	if name == "" {
		return "", nil
	}
	n, err := cp.findServer(ctx, name)
	if err != nil {
		return "", err
	}
	if cp.hub.lacksCopies(n.ID) {
		return "", &invalidArgError{fmt.Errorf("server %s runs an agent too old for a second copy of a database; upgrade it first", cp.serverName(ctx, n.ID))}
	}
	return n.ID, nil
}

// SetFailover gives a Postgres database a second copy, on servers given by
// ID or name; empty ones are chosen.
func (cp *ControlPlane) SetFailover(ctx context.Context, project, env, name, second, third string) (ServiceView, error) {
	cur, err := cp.store.GetService(ctx, project, env, name)
	if err != nil {
		return ServiceView{}, storeErr(err)
	}
	if cur.Database == nil || cur.Database.Engine != state.EnginePostgres {
		return ServiceView{}, &invalidArgError{fmt.Errorf("%s is not a Postgres database; only those can have a second copy", cur.Label())}
	}
	var want state.FailoverServers
	if want.Second, err = cp.copyServer(ctx, second); err != nil {
		return ServiceView{}, err
	}
	if want.Third, err = cp.copyServer(ctx, third); err != nil {
		return ServiceView{}, err
	}
	if cur.NodeID == "" || !cp.connected(cur.NodeID) {
		return ServiceView{}, &conflictMessage{cur.Label() + " does not run on a connected server"}
	}
	if _, err := cp.copyServer(ctx, cur.NodeID); err != nil {
		return ServiceView{}, err
	}
	away, err := cp.awayForCopies(ctx)
	if err != nil {
		return ServiceView{}, err
	}
	out, err := cp.order(ctx, cur.NodeID, cur.WorkloadName(), failover.Look, "")
	if err != nil {
		return ServiceView{}, fmt.Errorf("look at the database: %w", err)
	}
	words := strings.Fields(out)
	if len(words) != 2 || !failover.ValidCodename(words[0]) {
		return ServiceView{}, &conflictMessage{"DokForge could not tell which Debian release " + cur.Label() + " runs on"}
	}
	if words[1] != "0" {
		return ServiceView{}, &invalidArgError{fmt.Errorf("%s keeps some of its data in tablespaces of its own, outside its data volume; those cannot be copied", cur.Label())}
	}
	svc, change, err := cp.store.StartFailover(ctx, project, env, name, want, words[0], away, cp.now())
	if err != nil {
		return ServiceView{}, storeErr(err)
	}
	cp.changed(svc, change)
	cp.seconds.wake()
	cp.log.Info("second copy started", "service", svc.Label(), "nodes", svc.Failover.Nodes())
	return cp.view(svc, cp.reports.workloads(svc.NodeID)), nil
}

// RemoveFailover has a database run alone again.
func (cp *ControlPlane) RemoveFailover(ctx context.Context, project, env, name string) (ServiceView, error) {
	svc, change, err := cp.store.StopFailover(ctx, project, env, name, "", cp.now())
	if err != nil {
		return ServiceView{}, storeErr(err)
	}
	cp.changed(svc, change)
	cp.seconds.wake()
	cp.log.Info("second copy turned off", "service", svc.Label())
	return cp.view(svc, cp.reports.workloads(svc.NodeID)), nil
}

// SwitchFailover makes the second copy the main one.
func (cp *ControlPlane) SwitchFailover(ctx context.Context, project, env, name string) (ServiceView, error) {
	svc, err := cp.store.GetService(ctx, project, env, name)
	if err != nil {
		return ServiceView{}, storeErr(err)
	}
	if !svc.Failover.Copied() {
		return ServiceView{}, &conflictMessage{svc.Label() + " has no second copy"}
	}
	if !cp.protected(svc) {
		return ServiceView{}, &conflictMessage{"the second copy is not in step with the main one; wait until it is"}
	}
	main, other := svc.Failover.CopyOn(svc.NodeID), svc.Failover.Other(svc.NodeID)
	if main == nil || other == nil {
		return ServiceView{}, &conflictMessage{svc.Label() + " has no second copy"}
	}
	if _, err := cp.order(ctx, svc.NodeID, svc.WorkloadName(),
		failover.Switch(failover.CopyName(svc.Name, main.N), failover.CopyName(svc.Name, other.N)), ""); err != nil {
		return ServiceView{}, fmt.Errorf("change the main copy: %w", err)
	}
	cp.log.Info("main copy changed by hand", "service", svc.Label(), "from", main.NodeID, "to", other.NodeID)
	return cp.view(svc, cp.reports.workloads(svc.NodeID)), nil
}

// ReplaceFailover gives what a lost server had in a database's second copy
// to another one. lost is empty for a server that was removed from DokForge,
// and to for DokForge to choose.
func (cp *ControlPlane) ReplaceFailover(ctx context.Context, project, env, name, lost, to string) (ServiceView, error) {
	if lost != "" {
		n, err := cp.findServer(ctx, lost)
		if err != nil {
			return ServiceView{}, err
		}
		lost = n.ID
	}
	to, err := cp.copyServer(ctx, to)
	if err != nil {
		return ServiceView{}, err
	}
	away, err := cp.awayForCopies(ctx)
	if err != nil {
		return ServiceView{}, err
	}
	svc, change, err := cp.store.ReplaceFailover(ctx, project, env, name, lost, to, away, cp.now())
	if err != nil {
		return ServiceView{}, storeErr(err)
	}
	cp.changed(svc, change)
	cp.seconds.wake()
	cp.log.Info("a server of a second copy replaced", "service", svc.Label(), "lost", lost, "nodes", svc.Failover.Nodes())
	return cp.view(svc, cp.reports.workloads(svc.NodeID)), nil
}

// failoverConditions adds an alert for each database that should survive the
// loss of a server, and would not now.
func (cp *ControlPlane) failoverConditions(ctx context.Context, book ruleBook, lasted func(rule, key string, d time.Duration) bool, add func(state.Alert)) error {
	services, err := cp.store.Failovers(ctx)
	if err != nil {
		return err
	}
	for _, svc := range services {
		f := svc.Failover
		if f.Stage != state.FailoverOn && !(f.Stage == state.FailoverCopying && f.SwitchedAt != nil) {
			continue
		}
		st := cp.failoverStatus(svc)
		var why string
		votes := map[string]int{}
		for _, k := range st.Keepers {
			votes[k.State]++
		}
		switch {
		case !st.Protected:
			why = "Its second copy is not in step, so nothing takes over if the server of the main copy is lost."
			for _, c := range st.Copies {
				switch {
				case c.NodeID == svc.NodeID || c.NodeID != "" && c.State != "away":
				case c.NodeID == "":
					why += " The server it was on was removed from DokForge."
				default:
					why += " Its server " + cp.serverName(ctx, c.NodeID) + " is not connected."
				}
			}
		case votes["ready"] < failover.Keepers:
			why = "One of the three servers that vote on its main copy is missing. If another one is lost too, the database takes no more changes."
		default:
			continue
		}
		if !lasted(RuleNoSecondCopy, svc.ID, book.rule(RuleNoSecondCopy, svc.Project).wait()) {
			continue
		}
		add(state.Alert{Rule: RuleNoSecondCopy, Key: svc.ID, Subject: svc.Label(), Project: svc.Project, Environment: svc.Environment,
			Service: svc.Name, Message: "The database " + svc.Label() + " would not survive the loss of a server now. " + why})
	}
	return nil
}

// failoverNames are the workloads that belong to a database's second copy
// beside the copies.
func failoverNames(svc state.Service) []string {
	if !svc.Failover.Active() {
		return nil
	}
	name := svc.WorkloadName()
	return []string{failover.ProxyWorkload(name), failover.KeeperWorkload(name)}
}
