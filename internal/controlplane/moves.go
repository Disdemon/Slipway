package controlplane

import (
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"
	"time"

	agentv1 "github.com/Disdemon/Slipway/gen/go/slipway/agent/v1"
	"github.com/Disdemon/Slipway/internal/mesh"
	"github.com/Disdemon/Slipway/internal/state"
	"github.com/Disdemon/Slipway/internal/workload"
)

// Moving a service to another server with its files. The agents copy; slipd
// tells each its part, takes the move to its next step when they report, and
// sends the service back where it was if a step fails. See
// docs/adr/0060-moving-a-service.md.

const (
	// moveOffline is how long a server a move needs may be gone before the
	// service goes back to running where it was.
	moveOffline = 5 * time.Minute
	// movePrepare is the longest the new server may take to get ready. The
	// service runs meanwhile.
	movePrepare = 30 * time.Minute
	// moveStart is how long the service may take to run on its new server,
	// not counting the time that server is not connected.
	moveStart = 15 * time.Minute
)

// findServer finds a server by its ID or host name.
func (cp *ControlPlane) findServer(ctx context.Context, name string) (state.Node, error) {
	nodes, err := cp.store.ListNodes(ctx)
	if err != nil {
		return state.Node{}, err
	}
	var found []state.Node
	for _, n := range nodes {
		if n.ID == name {
			return n, nil
		}
		if n.Hostname == name && name != "" {
			found = append(found, n)
		}
	}
	switch len(found) {
	case 0:
		return state.Node{}, fmt.Errorf("server %q: %w", name, ErrNotFound)
	case 1:
		return found[0], nil
	}
	return state.Node{}, &invalidArgError{fmt.Errorf("%d servers are called %s; use the ID of one of them", len(found), name)}
}

// MoveService begins moving a service, with its files, to another server. With
// useCopy it starts there on the copy that an older move left.
func (cp *ControlPlane) MoveService(ctx context.Context, project, env, name, to string, useCopy bool) (ServiceView, error) {
	target, err := cp.findServer(ctx, to)
	if err != nil {
		return ServiceView{}, err
	}
	cur, err := cp.store.GetService(ctx, project, env, name)
	if err != nil {
		return ServiceView{}, storeErr(err)
	}
	for _, id := range []string{cur.NodeID, target.ID} {
		switch {
		case id == "":
		case !cp.connected(id):
			return ServiceView{}, &invalidArgError{fmt.Errorf("server %s is not connected; a move needs both servers", cp.serverName(ctx, id))}
		case cp.hub.lacksMoves(id):
			return ServiceView{}, &invalidArgError{fmt.Errorf("server %s runs an agent too old to move services; upgrade it first", cp.serverName(ctx, id))}
		}
	}
	svc, change, err := cp.store.StartMove(ctx, project, env, name, target.ID, useCopy, cp.now())
	if err != nil {
		return ServiceView{}, storeErr(err)
	}
	cp.changed(svc, change)
	cp.log.Info("move started", "service", svc.Label(), "from", cur.NodeID, "to", target.ID)
	return cp.view(svc, cp.reports.workloads(svc.NodeID)), nil
}

// CancelMove stops a move, and starts the service again where it was. Once
// the new server was told to start it, only force does, and only while that
// server is away: whoever asks says that it is off and stays off.
func (cp *ControlPlane) CancelMove(ctx context.Context, project, env, name string, force bool) (ServiceView, error) {
	if force {
		cur, err := cp.store.GetService(ctx, project, env, name)
		if err != nil {
			return ServiceView{}, storeErr(err)
		}
		if m := cur.ActiveMove(); m != nil && (m.Status == state.MoveStarting || m.Status == state.MoveReturning) {
			return cp.abandonMove(ctx, cur, *m)
		}
	}
	svc, change, err := cp.store.CancelMove(ctx, project, env, name, cp.now())
	if err != nil {
		return ServiceView{}, storeErr(err)
	}
	cp.changed(svc, change)
	cp.log.Info("move canceled", "service", svc.Label())
	return cp.view(svc, cp.reports.workloads(svc.NodeID)), nil
}

func (cp *ControlPlane) abandonMove(ctx context.Context, cur state.Service, m state.Move) (ServiceView, error) {
	there := cp.serverName(ctx, m.ToNode)
	if cp.connected(m.ToNode) {
		return ServiceView{}, &invalidArgError{fmt.Errorf("server %s is connected, so Slipway stops %s there itself before it starts it again on %s. If that never happens, switch %s off and try again",
			there, cur.Name, cp.serverName(ctx, m.FromNode), there)}
	}
	// A server that is only out of touch for a moment, such as while slipd
	// restarts, still runs the service.
	if away := cp.goneFor(m.ToNode); away < moveOffline {
		return ServiceView{}, &invalidArgError{fmt.Errorf("server %s has been away for less than %d minutes and may come back; it may still run %s. Try again after that",
			there, int(moveOffline.Minutes()), cur.Name)}
	}
	svc, change, ok, err := cp.store.AbandonMove(ctx, cur.ID, m.Number, "it was taken back while "+there+" was off", cp.now())
	if err != nil {
		return ServiceView{}, storeErr(err)
	}
	if ok {
		cp.changed(svc, change)
		cp.uptimeChanged(svc.Project)
		cp.log.Warn("move abandoned; the new server is said to be off", "service", svc.Label(), "from", m.FromNode, "to", m.ToNode)
	}
	return cp.view(svc, cp.reports.workloads(svc.NodeID)), nil
}

// CleanUpMoves deletes the copies of a service's files that its moves left
// on other servers, which also stop passing its visitors on. While a domain
// still points at one of them, or while one may be the only copy, only force
// does.
func (cp *ControlPlane) CleanUpMoves(ctx context.Context, project, env, name string, force bool) (ServiceView, error) {
	if !force {
		cur, err := cp.store.GetService(ctx, project, env, name)
		if err != nil {
			return ServiceView{}, storeErr(err)
		}
		// All of it at once: force answers every reason, so none may stay
		// unsaid.
		reasons, err := cp.notYet(ctx, cur)
		if err != nil {
			return ServiceView{}, err
		}
		if len(reasons) > 0 {
			return ServiceView{}, &invalidArgError{fmt.Errorf("%s. To clean up all the same, use force", strings.Join(reasons, ". Also, "))}
		}
	}
	svc, change, err := cp.store.CleanUpMoves(ctx, project, env, name, force, cp.now())
	if err != nil {
		return ServiceView{}, storeErr(err)
	}
	cp.changed(svc, change)
	cp.log.Info("cleaning up after a move", "service", svc.Label())
	return cp.view(svc, cp.reports.workloads(svc.NodeID)), nil
}

// notYet says why what a service's moves left should stay for now.
func (cp *ControlPlane) notYet(ctx context.Context, svc state.Service) ([]string, error) {
	var out []string
	kept := slices.ContainsFunc(svc.Moves, func(m state.Move) bool { return m.Cleanup == state.CopyKept })
	switch {
	case svc.Strayed():
		out = append(out, fmt.Sprintf("the copy of %s's files on the other server may be the only one with what is in it, and deleting it is final", svc.Name))
	case kept && svc.NodeID != "" && !cp.connected(svc.NodeID):
		out = append(out, fmt.Sprintf("server %s, which has the files %s uses, is not connected, so the old copy may turn out to be the only one", cp.serverName(ctx, svc.NodeID), svc.Name))
	}
	visited, err := cp.stillVisited(ctx, svc)
	if visited != "" {
		out = append(out, visited+" still points at the old server, so its visitors would get an error. Change its DNS first")
	}
	return out, err
}

// servedBy are the nodes whose proxies answer a service's domains: those
// that run it, and those it moved off.
func servedBy(svc state.Service) []string {
	var out []string
	for _, p := range svc.Placements() {
		if p.NodeID != "" && !slices.Contains(out, p.NodeID) {
			out = append(out, p.NodeID)
		}
	}
	return append(out, svc.Forwarders()...)
}

// moveState adds a node's parts in moves to its desired state: what it
// measures, copies or deletes, which of its workloads stay stopped
// meanwhile, and the domains it passes on. It returns the services whose
// domains those are.
func (cp *ControlPlane) moveState(ctx context.Context, doc *agentv1.DesiredState, services []state.Service) ([]state.Service, error) {
	id := doc.GetNodeId()
	moving, err := cp.store.ServicesMoving(ctx, id)
	if err != nil {
		return nil, err
	}
	var passing []state.Service
	for _, svc := range moving {
		name := svc.WorkloadName()
		for _, m := range svc.Moves {
			step, ok := stepOf(m, id)
			if !ok {
				continue
			}
			mv := &agentv1.Move{Workload: name, Number: uint64(m.Number), Id: m.ID, Step: step, ServiceId: svc.ID, UseCopy: m.UseCopy}
			for _, v := range m.Volumes {
				mv.Volumes = append(mv.Volumes, &agentv1.BackupVolume{Name: v, Volume: workload.DockerVolumeName(v)})
			}
			switch step {
			case agentv1.MoveStep_MOVE_STEP_MEASURE, agentv1.MoveStep_MOVE_STEP_SEND:
				mv.Peer = m.ToNode
			case agentv1.MoveStep_MOVE_STEP_PREPARE, agentv1.MoveStep_MOVE_STEP_RECEIVE:
				mv.Peer, mv.Image = m.FromNode, svc.Spec.Image
				for _, v := range svc.ReplacedVolumes() {
					mv.Replace = append(mv.Replace, workload.DockerVolumeName(v))
				}
			case agentv1.MoveStep_MOVE_STEP_CLEANUP:
				// Files that were there before the move do not have its label.
				mv.OnlyMoved = m.Status == state.MoveFailed && !m.UseCopy
			}
			doc.Moves = append(doc.Moves, mv)
		}
		if m := svc.ActiveMove(); m != nil && m.FromNode == id {
			for _, w := range doc.Workloads {
				switch {
				case w.GetName() != name:
				case m.Status == state.MoveReturning:
					w.Stopped = "It starts once " + cp.serverName(ctx, m.ToNode) + " has stopped it."
				case svc.OfflineForMove():
					w.Stopped = "It is being moved to " + cp.serverName(ctx, m.ToNode) + "."
				}
			}
		}
		if !slices.Contains(svc.Forwarders(), id) || slices.ContainsFunc(services, func(s state.Service) bool { return s.ID == svc.ID }) {
			continue
		}
		passing = append(passing, svc)
		for _, d := range svc.Domains {
			r := route(svc, name, d)
			port := strconv.FormatUint(uint64(r.GetPort()), 10)
			for _, p := range svc.Placements() {
				w := svc.AsReplica(p.Ordinal, p.NodeID).WorkloadName()
				if a := cp.reports.workloads(p.NodeID)[w].GetAddress(); a != "" {
					r.RemoteUpstreams = append(r.RemoteUpstreams, net.JoinHostPort(a, port))
				}
			}
			doc.Routes = append(doc.Routes, r)
		}
	}
	return passing, nil
}

// stepOf is what a node does for a move, if anything.
func stepOf(m state.Move, nodeID string) (agentv1.MoveStep, bool) {
	switch {
	case m.Cleanup == state.CopyDeleting && nodeID == m.LeftOn():
		return agentv1.MoveStep_MOVE_STEP_CLEANUP, true
	case m.Status == state.MovePreparing && nodeID == m.FromNode:
		return agentv1.MoveStep_MOVE_STEP_MEASURE, true
	case m.Status == state.MovePreparing && nodeID == m.ToNode:
		return agentv1.MoveStep_MOVE_STEP_PREPARE, true
	case m.Status == state.MoveCopying && nodeID == m.FromNode:
		return agentv1.MoveStep_MOVE_STEP_SEND, true
	case m.Status == state.MoveCopying && nodeID == m.ToNode:
		return agentv1.MoveStep_MOVE_STEP_RECEIVE, true
	case m.Status == state.MoveReturning && nodeID == m.ToNode:
		return agentv1.MoveStep_MOVE_STEP_RELEASE, true
	}
	return 0, false
}

// moveAddresses says where the node that receives a service's files asks for
// them.
func moveAddresses(doc *agentv1.DesiredState, view state.MeshView, p mesh.Plan) {
	for _, mv := range doc.Moves {
		if s := mv.GetStep(); s != agentv1.MoveStep_MOVE_STEP_PREPARE && s != agentv1.MoveStep_MOVE_STEP_RECEIVE {
			continue
		}
		for _, n := range view.Nodes {
			if n.ID == mv.GetPeer() {
				mv.Address = net.JoinHostPort(p.NodeAddress(n.Index), strconv.Itoa(mesh.MovePort))
			}
		}
	}
}

// reported is what a node last said about its part in a move, if it has one.
func (cp *ControlPlane) reported(svc state.Service, m state.Move, nodeID string) *agentv1.MoveStatus {
	step, ok := stepOf(m, nodeID)
	if !ok {
		return nil
	}
	for _, st := range cp.reports.moves(nodeID) {
		if st.GetWorkload() == svc.WorkloadName() && st.GetId() == m.ID && st.GetStep() == step {
			return st
		}
	}
	return nil
}

// settleMoves takes the moves a node has a part in, or all if nodeID is
// empty, as far as what the nodes reported allows.
func (cp *ControlPlane) settleMoves(ctx context.Context, nodeID string) {
	services, err := cp.store.ServicesMoving(ctx, nodeID)
	if err != nil {
		cp.log.Warn("moves: look them up", "err", err)
		return
	}
	for _, svc := range services {
		if err := cp.settleMove(ctx, svc); err != nil && ctx.Err() == nil {
			cp.log.Warn("moves: record a step", "service", svc.Label(), "err", err)
		}
	}
}

func (cp *ControlPlane) settleMove(ctx context.Context, svc state.Service) error {
	var errs []error
	for _, m := range svc.Moves {
		if m.Cleanup != state.CopyDeleting {
			continue
		}
		st := cp.reported(svc, m, m.LeftOn())
		failure := ""
		switch st.GetState() {
		case agentv1.MoveState_MOVE_STATE_DONE:
		case agentv1.MoveState_MOVE_STATE_FAILED:
			failure = orUnknown(st.GetMessage())
			cp.log.Warn("moves: an old copy was not deleted", "service", svc.Label(), "node_id", m.LeftOn(), "reason", failure)
		default:
			continue
		}
		change, err := cp.store.MoveCleaned(ctx, svc.ID, m.Number, failure)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		cp.changed(svc, change)
	}
	if m := svc.ActiveMove(); m != nil {
		errs = append(errs, cp.advanceMove(ctx, svc, *m))
	}
	return errors.Join(errs...)
}

func orUnknown(s string) string {
	if s == "" {
		return "the server did not say why"
	}
	return s
}

func (cp *ControlPlane) advanceMove(ctx context.Context, svc state.Service, m state.Move) error {
	from, to := cp.reported(svc, m, m.FromNode), cp.reported(svc, m, m.ToNode)
	for id, st := range map[string]*agentv1.MoveStatus{m.ToNode: to, m.FromNode: from} {
		if st.GetState() == agentv1.MoveState_MOVE_STATE_FAILED {
			return cp.failMove(ctx, svc, m, cp.serverName(ctx, id)+": "+orUnknown(st.GetMessage()))
		}
	}
	done := to.GetState() == agentv1.MoveState_MOVE_STATE_DONE
	switch m.Status {
	case state.MovePreparing:
		if _, err := cp.store.SetMoveProgress(ctx, svc.ID, m.Number, 0, int64(to.GetTotalBytes())); err != nil {
			return err
		}
		if !done {
			return nil
		}
		svc, change, ok, err := cp.store.BeginMoveCopy(ctx, svc.ID, m.Number, cp.now())
		if err != nil || !ok {
			return err
		}
		cp.log.Info("move: copying", "service", svc.Label(), "bytes", to.GetTotalBytes())
		cp.changed(svc, change)
		cp.uptimeChanged(svc.Project)
	case state.MoveCopying:
		// The old server says so when it has stopped the service. With files
		// it has, or there would be no copy; without any, this is what keeps
		// the service from running on both.
		if !done || from.GetState() != agentv1.MoveState_MOVE_STATE_DONE {
			if to == nil {
				return nil
			}
			changed, err := cp.store.SetMoveProgress(ctx, svc.ID, m.Number, int64(to.GetBytes()), int64(to.GetTotalBytes()))
			if changed {
				cp.emit(EventService, svc.Project, svc.Environment, svc.Name)
			}
			return err
		}
		svc, change, ok, err := cp.store.MoveCopied(ctx, svc.ID, m.Number, int64(to.GetBytes()), int64(to.GetFiles()), cp.now())
		if err != nil || !ok {
			return err
		}
		cp.log.Info("move: copied", "service", svc.Label(), "bytes", to.GetBytes(), "files", to.GetFiles())
		cp.changed(svc, change)
	case state.MoveStarting:
		w := svc.Workload()
		st := cp.reports.workloads(m.ToNode)[w.Name]
		hash := w.Hash()
		switch {
		case st.GetState() == agentv1.WorkloadState_WORKLOAD_STATE_RUNNING:
			// In any version: if a newer one fails there, an earlier one still
			// serves, and writes. That is the deploy's to settle, not the move's.
		case st.GetFailedSpecHash() == hash && st.GetFailedDeploy() == uint64(svc.Deploy.Number):
			return cp.failMove(ctx, svc, m, "it did not start on "+cp.serverName(ctx, m.ToNode)+": "+orUnknown(st.GetFailedMessage()))
		default:
			return nil
		}
		svc, change, ok, err := cp.store.MoveArrived(ctx, svc.ID, m.Number, cp.now())
		if err != nil || !ok {
			return err
		}
		cp.changed(svc, change)
		cp.uptimeChanged(svc.Project)
		details := map[string]any{"from": m.FromNode, "to": m.ToNode, "bytes": m.Bytes, "files": m.Files}
		if m.StoppedAt != nil {
			details["offline_seconds"] = int(cp.now().Sub(*m.StoppedAt).Seconds())
		}
		cp.auditSystem(ctx, "service.move_done", svc.Project, svc.Environment, svc.Name, details)
		cp.log.Info("move done", "service", svc.Label(), "from", m.FromNode, "to", m.ToNode)
	case state.MoveReturning:
		if !done {
			return nil
		}
		svc, change, ok, err := cp.store.MoveReturned(ctx, svc.ID, m.Number, cp.now())
		if err != nil || !ok {
			return err
		}
		cp.changed(svc, change)
		cp.uptimeChanged(svc.Project)
		cp.log.Info("move: back where it was", "service", svc.Label(), "node_id", m.FromNode)
	}
	return nil
}

// failMove ends a move that did not work: the service runs again where it
// was, on files the move only read. If it may run on the new server, that one
// stops it first.
func (cp *ControlPlane) failMove(ctx context.Context, svc state.Service, m state.Move, reason string) error {
	after, change, ok, err := cp.store.FailMove(ctx, svc.ID, m.Number, reason, cp.now())
	if err != nil || !ok {
		return err
	}
	cp.changed(after, change)
	cp.uptimeChanged(svc.Project)
	cp.auditSystem(ctx, "service.move_failed", svc.Project, svc.Environment, svc.Name,
		map[string]any{"from": m.FromNode, "to": m.ToNode, "during": string(m.Status), "reason": reason})
	cp.log.Warn("move failed", "service", svc.Label(), "from", m.FromNode, "to", m.ToNode, "during", m.Status, "reason", reason)
	return nil
}

// goneFor is how long a server has not been connected, 0 if it is.
func (cp *ControlPlane) goneFor(nodeID string) time.Duration {
	connected, seen := cp.hub.status(nodeID)
	if connected {
		return 0
	}
	since := cp.started
	if seen != nil && seen.After(since) {
		since = *seen
	}
	return cp.now().Sub(since)
}

// sweepMoves ends the moves that no longer get anywhere.
func (cp *ControlPlane) sweepMoves(ctx context.Context) {
	cp.settleMoves(ctx, "")
	services, err := cp.store.ServicesMoving(ctx, "")
	if err != nil {
		cp.log.Warn("moves: look them up", "err", err)
		return
	}
	for _, svc := range services {
		m := svc.ActiveMove()
		if m == nil {
			continue
		}
		if reason := cp.stuck(ctx, *m); reason != "" {
			if err := cp.failMove(ctx, svc, *m, reason); err != nil {
				cp.log.Warn("moves: end one", "service", svc.Label(), "err", err)
			}
		}
	}
}

// stuck says why a move will not go on, or nothing.
func (cp *ControlPlane) stuck(ctx context.Context, m state.Move) string {
	now := cp.now()
	switch m.Status {
	case state.MoveReturning:
		return "" // until the new server says that it has stopped it
	case state.MoveStarting:
		// While the new server is away the service may well be running
		// there, with visitors and new data: it is not taken back, and gets
		// its time again once that server is back and has said how it is.
		since, ok := cp.hub.connectedSince(m.ToNode)
		if !ok || m.CopiedAt == nil || cp.reports.at(m.ToNode).Before(since) {
			return ""
		}
		if m.CopiedAt.After(since) {
			since = *m.CopiedAt
		}
		if now.Sub(since) > moveStart {
			return fmt.Sprintf("it was not running on %s after %d minutes", cp.serverName(ctx, m.ToNode), int(moveStart.Minutes()))
		}
		return ""
	}
	for _, id := range []string{m.FromNode, m.ToNode} {
		if cp.goneFor(id) > moveOffline {
			return fmt.Sprintf("server %s was not connected for %d minutes", cp.serverName(ctx, id), int(moveOffline.Minutes()))
		}
	}
	if m.Status == state.MovePreparing && now.Sub(m.CreatedAt) > movePrepare {
		return fmt.Sprintf("%s was not ready after %d minutes", cp.serverName(ctx, m.ToNode), int(movePrepare.Minutes()))
	}
	return ""
}
