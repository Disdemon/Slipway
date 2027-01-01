package controlplane

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/sysupdate"
)

// Updates of servers' operating systems: see docs/adr/0075-server-updates.md.

// NodeSystem is a server's operating system and how current it is.
type NodeSystem struct {
	Name     string     `json:"name"`
	Kernel   string     `json:"kernel"`
	BootedAt *time.Time `json:"booted_at,omitempty"`
	// Unsupported says why DokForge cannot install updates on it.
	Unsupported string     `json:"unsupported,omitempty"`
	CheckedAt   *time.Time `json:"checked_at,omitempty"`
	CheckError  string     `json:"check_error,omitempty"`
	// Updates counts what can be installed: Security fix holes, and Docker
	// are Docker's own, which restart every app.
	Updates  int `json:"updates"`
	Security int `json:"security"`
	Docker   int `json:"docker"`
	// RestartRequired is set when something installed waits for a restart.
	RestartRequired bool `json:"restart_required"`
	// Automatic is set when the system installs security updates by itself.
	Automatic bool `json:"automatic"`
	// ControlPlane is set for the server dokd runs on.
	ControlPlane bool `json:"control_plane"`
	Installing   bool `json:"installing"`
}

// SystemUpdate is one package that can be updated.
type SystemUpdate struct {
	Name     string `json:"name"`
	From     string `json:"from"`
	To       string `json:"to"`
	Security bool   `json:"security"`
	Docker   bool   `json:"docker"`
}

// SystemInstall is the installation that runs, or the last one.
type SystemInstall struct {
	StartedAt    time.Time  `json:"started_at"`
	FinishedAt   *time.Time `json:"finished_at,omitempty"`
	Count        int        `json:"count"`
	SecurityOnly bool       `json:"security_only"`
	Docker       bool       `json:"docker"`
	Error        string     `json:"error,omitempty"`
	Output       string     `json:"output,omitempty"`
}

// NodeSystemDetails is NodeSystem with each update, and how installing them
// goes or went.
type NodeSystemDetails struct {
	NodeSystem
	Packages []SystemUpdate `json:"packages"`
	Install  *SystemInstall `json:"install,omitempty"`
}

func systemFrom(s *agentv1.SystemStatus) *NodeSystem {
	if s == nil {
		return nil
	}
	out := &NodeSystem{Name: s.GetName(), Kernel: s.GetKernel(), Unsupported: s.GetUnsupported(), CheckError: s.GetCheckError(),
		RestartRequired: s.GetRestartRequired(), Automatic: s.GetAutomatic(), ControlPlane: s.GetControlPlane(), Updates: len(s.GetUpdates()),
		Installing: s.GetInstall() != nil && s.GetInstall().GetFinishedAt() == nil}
	if t := s.GetBootedAt(); t != nil {
		at := t.AsTime()
		out.BootedAt = &at
	}
	if t := s.GetCheckedAt(); t != nil {
		at := t.AsTime()
		out.CheckedAt = &at
	}
	for _, u := range s.GetUpdates() {
		if u.GetSecurity() {
			out.Security++
		}
		if u.GetDocker() {
			out.Docker++
		}
	}
	return out
}

func systemDetails(s *agentv1.SystemStatus) NodeSystemDetails {
	out := NodeSystemDetails{NodeSystem: *systemFrom(s), Packages: make([]SystemUpdate, 0, len(s.GetUpdates()))}
	for _, u := range s.GetUpdates() {
		out.Packages = append(out.Packages, SystemUpdate{Name: u.GetName(), From: u.GetFrom(), To: u.GetTo(), Security: u.GetSecurity(), Docker: u.GetDocker()})
	}
	if in := s.GetInstall(); in != nil {
		out.Install = &SystemInstall{StartedAt: in.GetStartedAt().AsTime(), Count: int(in.GetCount()), SecurityOnly: in.GetSecurityOnly(),
			Docker: in.GetDocker(), Error: in.GetError(), Output: in.GetOutput()}
		if t := in.GetFinishedAt(); t != nil {
			at := t.AsTime()
			out.Install.FinishedAt = &at
		}
	}
	return out
}

// cleanSystem keeps what a node says of its system in bounds.
func cleanSystem(s *agentv1.SystemStatus) {
	if s == nil {
		return
	}
	s.Name, s.Kernel = clean(s.GetName()), clean(s.GetKernel())
	s.Unsupported, s.CheckError = cleanMessage(s.GetUnsupported()), cleanMessage(s.GetCheckError())
	s.Updates = s.GetUpdates()[:min(len(s.GetUpdates()), 1000)]
	for _, u := range s.GetUpdates() {
		u.Name, u.From, u.To = clean(u.GetName()), clean(u.GetFrom()), clean(u.GetTo())
	}
	if in := s.GetInstall(); in != nil {
		in.Error = cleanMessage(in.GetError())
		out := cleanLog(in.GetOutput())
		in.Output = out[max(0, len(out)-16<<10):]
	}
}

// NodeSystemOf returns what a server last said of its system.
func (cp *ControlPlane) NodeSystemOf(ctx context.Context, nodeID string) (NodeSystemDetails, error) {
	if _, err := cp.store.GetNode(ctx, nodeID); err != nil {
		return NodeSystemDetails{}, storeErr(err)
	}
	s := cp.reports.system(nodeID)
	if s == nil {
		return NodeSystemDetails{}, unavailableError{"the server has not said anything of its system yet; its agent may be too old"}
	}
	return systemDetails(s), nil
}

// CheckNodeUpdates asks a server to look for updates now.
func (cp *ControlPlane) CheckNodeUpdates(ctx context.Context, nodeID string) (NodeSystemDetails, error) {
	return cp.askSystem(ctx, nodeID, "look for updates", &agentv1.WatchRequestsResponse{
		Request: &agentv1.WatchRequestsResponse_CheckSystem{CheckSystem: &agentv1.CheckSystemRequest{}},
	}, sysupdate.CheckTimeout+30*time.Second)
}

// InstallNodeUpdates starts installing updates on a server: all of them, or
// only those that fix security holes, and Docker's own only if asked.
func (cp *ControlPlane) InstallNodeUpdates(ctx context.Context, nodeID string, securityOnly, docker bool) (NodeSystemDetails, error) {
	if docker {
		if what := cp.busyWith(nodeID); what != "" {
			return NodeSystemDetails{}, fmt.Errorf("%w: updating Docker stops everything on the server, and %s; try again when that is done", ErrConflict, what)
		}
	}
	return cp.askSystem(ctx, nodeID, "install updates", &agentv1.WatchRequestsResponse{
		Request: &agentv1.WatchRequestsResponse_InstallUpdates{InstallUpdates: &agentv1.InstallUpdatesRequest{SecurityOnly: securityOnly, Docker: docker}},
	}, time.Minute)
}

// RestartNode restarts a server's machine.
func (cp *ControlPlane) RestartNode(ctx context.Context, nodeID string) error {
	if what := cp.busyWith(nodeID); what != "" {
		return fmt.Errorf("%w: %s; restart the server when that is done", ErrConflict, what)
	}
	_, err := cp.askSystem(ctx, nodeID, "restart", &agentv1.WatchRequestsResponse{
		Request: &agentv1.WatchRequestsResponse_RestartMachine{RestartMachine: &agentv1.RestartMachineRequest{}},
	}, time.Minute)
	return err
}

func (cp *ControlPlane) askSystem(ctx context.Context, nodeID, what string, req *agentv1.WatchRequestsResponse, within time.Duration) (NodeSystemDetails, error) {
	if _, err := cp.store.GetNode(ctx, nodeID); err != nil {
		return NodeSystemDetails{}, storeErr(err)
	}
	// An older agent does not know the request.
	if on, _ := cp.hub.status(nodeID); on && cp.reports.system(nodeID) == nil {
		return NodeSystemDetails{}, unavailableError{"the server's agent is too old to do this; upgrade it"}
	}
	rep, err := cp.requests.askWithin(ctx, nodeID, req, within)
	if errors.Is(err, ErrNodeOffline) {
		return NodeSystemDetails{}, unavailableError{"the server is not connected"}
	}
	if err != nil {
		return NodeSystemDetails{}, unavailableError{err.Error()}
	}
	if rep.GetError() != "" {
		return NodeSystemDetails{}, unavailableError{"the server could not " + what + ": " + cleanMessage(rep.GetError())}
	}
	s := rep.GetSystem()
	if s == nil {
		return NodeSystemDetails{}, unavailableError{"the server's agent is too old to do this; upgrade it"}
	}
	cleanSystem(s)
	cp.log.Info("server system", "node_id", nodeID, "asked_to", what)
	return systemDetails(s), nil
}

// busyWith says what runs on a server that a restart would break, or "".
func (cp *ControlPlane) busyWith(nodeID string) string {
	r := cp.reports.last(nodeID)
	switch {
	case cp.oldMoves.get(nodeID) != nil:
		return "an app is moving over from the other platform there"
	case slices.ContainsFunc(r.GetMoves(), func(m *agentv1.MoveStatus) bool {
		return m.GetState() == agentv1.MoveState_MOVE_STATE_RUNNING || m.GetState() == agentv1.MoveState_MOVE_STATE_CHECKING
	}):
		return "an app's files are being moved"
	case slices.ContainsFunc(r.GetBackups(), func(b *agentv1.BackupStatus) bool {
		return b.GetState() == agentv1.BackupState_BACKUP_STATE_RUNNING
	}):
		return "a backup or a restore is running there"
	case slices.ContainsFunc(r.GetBuilds(), func(b *agentv1.BuildStatus) bool {
		return b.GetState() == agentv1.BuildState_BUILD_STATE_RUNNING
	}):
		return "an app is being built there"
	}
	return ""
}
