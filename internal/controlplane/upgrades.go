package controlplane

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	agentv1 "github.com/Disdemon/Slipway/gen/go/slipway/agent/v1"
	"github.com/Disdemon/Slipway/internal/state"
	"github.com/Disdemon/Slipway/internal/upgrade"
	"github.com/Disdemon/Slipway/internal/version"
)

// UpgradeConfig is how slipd upgrades itself and the servers' agents. See
// docs/adr/0029-self-upgrade.md.
type UpgradeConfig struct {
	// Blocked says why this slipd cannot replace itself, such as not
	// running under systemd; empty when it can. The servers' agents can
	// still be upgraded to slipd's own version.
	Blocked string
	// Source is where releases come from.
	Source upgrade.Source
	// Plan is the fixed part of every plan: the binary, its unit, the
	// version URL, the database and the Postgres image.
	Plan upgrade.Plan
	// CheckReleases looks for a newer release once a day.
	CheckReleases bool
	// Launch replaces upgrade.ApplyUnit, and UnderWay asks whether that is at
	// work, for tests.
	Launch   func(ctx context.Context, path string) error
	UnderWay func(ctx context.Context) bool
}

// How long a server's agent has to come back after it is asked to upgrade,
// and how often slipd looks. Tests shorten them.
var (
	AgentUpgradeTimeout = 3 * time.Minute
	agentUpgradePoll    = time.Second
)

// AgentReconnectGrace is how long after slipd starts a rollout waits for
// servers that are not connected: their agents lost slipd when it restarted
// on the new version and come back on their own within seconds. A server
// still away after it is skipped as offline. Tests shorten it.
var AgentReconnectGrace = 90 * time.Second

// How often slipd looks how far an upgrade of itself is, and how long nothing
// must be at work on it before slipd ends it: what carries it out starts with
// the server, perhaps a little later than slipd. Tests shorten them.
var (
	upgradePoll = 2 * time.Second
	upgradeLeft = time.Minute
)

// upgrades is what slipd keeps in memory about upgrades.
type upgrades struct {
	cfg      UpgradeConfig
	dataDir  string
	hostname string

	mu        sync.Mutex
	latest    *upgrade.Release
	checkedAt *time.Time
	checkErr  string
	// busy is set while slipd itself is downloading or rolling out.
	busy bool
	// bundle is slipd's own release, for the agents.
	bundle *upgrade.Bundle
}

func newUpgrades(cfg UpgradeConfig, dataDir string) *upgrades {
	host, _ := os.Hostname()
	return &upgrades{cfg: cfg, dataDir: dataDir, hostname: host}
}

// UpgradeInfo is what slipd knows of versions and upgrades.
type UpgradeInfo struct {
	// Version is the running slipd's.
	Version string `json:"version"`
	// Latest is the newest release, when slipd has looked.
	Latest     *upgrade.Release `json:"latest,omitempty"`
	Available  bool             `json:"available"`
	CheckedAt  *time.Time       `json:"checked_at,omitempty"`
	CheckError string           `json:"check_error,omitempty"`
	// Blocked says why slipd cannot upgrade itself here.
	Blocked string `json:"blocked,omitempty"`
	// Status is the last or current upgrade.
	Status  *upgrade.Status `json:"status,omitempty"`
	Servers []ServerVersion `json:"servers"`
}

// ServerVersion is the agent version a server runs.
type ServerVersion struct {
	NodeID    string `json:"node_id"`
	Hostname  string `json:"hostname"`
	Version   string `json:"version"`
	Connected bool   `json:"connected"`
}

// Upgrade returns the versions and the last upgrade.
func (cp *ControlPlane) Upgrade(ctx context.Context) (UpgradeInfo, error) {
	u := cp.upgrades
	st, err := upgrade.ReadStatus(u.dataDir)
	if err != nil {
		return UpgradeInfo{}, err
	}
	nodes, err := cp.ListNodes(ctx)
	if err != nil {
		return UpgradeInfo{}, err
	}
	info := UpgradeInfo{Version: version.Version, Blocked: u.cfg.Blocked, Status: st, Servers: []ServerVersion{}}
	for _, n := range nodes {
		info.Servers = append(info.Servers, ServerVersion{NodeID: n.ID, Hostname: n.Hostname, Version: n.AgentVersion, Connected: n.Connected})
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	info.Latest, info.CheckedAt, info.CheckError = u.latest, u.checkedAt, u.checkErr
	info.Available = u.latest != nil && upgrade.Newer(u.latest.Version, version.Version)
	return info, nil
}

// StartUpgrade upgrades slipd to a release, the latest when to is empty,
// and then the servers' agents. It returns once the release is being
// downloaded; the status follows the rest.
func (cp *ControlPlane) StartUpgrade(ctx context.Context, to, by string) (*upgrade.Status, error) {
	u := cp.upgrades
	if u.cfg.Blocked != "" {
		return nil, unavailableError{u.cfg.Blocked}
	}
	if m := cp.oldMoves.any(); m != nil {
		return nil, fmt.Errorf("%w: %s is moving over from the other platform right now, and an upgrade would break that off; try again when it is done", ErrConflict, m.move.Services[0])
	}
	if to == "" {
		rel, err := u.cfg.Source.Latest(ctx)
		if err != nil {
			return nil, unavailableError{err.Error()}
		}
		u.setLatest(&rel, "", cp.now())
		to = rel.Version
	}
	if !upgrade.ValidVersion(to) {
		return nil, fmt.Errorf("%w: %q is not a release version, such as v1.2.3", ErrInvalidArgument, to)
	}
	if to == version.Version {
		return nil, fmt.Errorf("%w: slipd already runs %s", ErrInvalidArgument, to)
	}
	if upgrade.ValidVersion(version.Version) && upgrade.Newer(version.Version, to) {
		return nil, fmt.Errorf("%w: %s is older than the running %s; Slipway upgrades, it does not go back", ErrInvalidArgument, to, version.Version)
	}
	st := &upgrade.Status{ID: upgrade.NewID(), From: version.Version, To: to, StartedBy: by, StartedAt: cp.now()}
	if err := u.claim(); err != nil {
		return nil, err
	}
	plan := u.cfg.Plan
	plan.DataDir = u.dataDir
	prep := upgrade.Prepare{
		Source:   u.cfg.Source,
		Version:  to,
		Plan:     plan,
		From:     version.Version,
		Launch:   u.cfg.Launch,
		Progress: func(*upgrade.Status) { cp.emit(EventSettings, "", "", "") },
		Backup:   cp.backupBeforeUpgrade,
	}
	st.State = upgrade.StateDownloading
	if err := upgrade.WriteStatus(u.dataDir, st); err != nil {
		u.release()
		return nil, err
	}
	go func() {
		defer u.release()
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Minute)
		defer cancel()
		if err := upgrade.Start(ctx, prep, st); err != nil {
			cp.log.Error("upgrade", "to", to, "err", err)
			cp.auditSystem(ctx, "slipd.upgrade_failed", "", "", "", map[string]any{"from": st.From, "to": to, "reason": err.Error()})
			return
		}
		cp.log.Info("upgrade started; slipd stops next", "to", to)
	}()
	return st, nil
}

// UpgradeServers upgrades the agents of the servers that run another
// version than slipd's, in waves.
func (cp *ControlPlane) UpgradeServers(ctx context.Context, by string) (*upgrade.Status, error) {
	u := cp.upgrades
	if !upgrade.ValidVersion(version.Version) {
		return nil, fmt.Errorf("%w: this slipd was built from source (%s), so there is no release to give the servers", ErrInvalidArgument, version.Version)
	}
	if err := u.claim(); err != nil {
		return nil, err
	}
	st := &upgrade.Status{ID: upgrade.NewID(), To: version.Version, StartedBy: by, StartedAt: cp.now(), State: upgrade.StateServers}
	if err := upgrade.WriteStatus(u.dataDir, st); err != nil {
		u.release()
		return nil, err
	}
	go func() {
		defer u.release()
		cp.rollout(context.WithoutCancel(ctx), st)
	}()
	return st, nil
}

// claim marks slipd busy with an upgrade, or says one is under way.
func (u *upgrades) claim() error {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.busy {
		return fmt.Errorf("%w: an upgrade is already under way", ErrConflict)
	}
	if st, _ := upgrade.ReadStatus(u.dataDir); st != nil && upgrade.Active(st.State) {
		return fmt.Errorf("%w: an upgrade is already under way", ErrConflict)
	}
	u.busy = true
	return nil
}

// claimResume marks slipd busy with the upgrade it found on start, unless it
// is busy already.
func (u *upgrades) claimResume() bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.busy {
		return false
	}
	u.busy = true
	return true
}

func (u *upgrades) release() {
	u.mu.Lock()
	u.busy = false
	u.mu.Unlock()
}

func (u *upgrades) setLatest(rel *upgrade.Release, errMsg string, at time.Time) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if rel != nil {
		u.latest = rel
	}
	u.checkErr = errMsg
	u.checkedAt = &at
}

// checkReleases looks for a newer release now and then once a day.
func (cp *ControlPlane) checkReleases(ctx context.Context) {
	u := cp.upgrades
	if !u.cfg.CheckReleases || !upgrade.ValidVersion(version.Version) {
		return
	}
	wait := time.Minute
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = 24 * time.Hour
		rel, err := u.cfg.Source.Latest(ctx)
		if err != nil {
			cp.log.Warn("look for a new release", "err", err)
			u.setLatest(nil, err.Error(), cp.now())
			continue
		}
		newer := upgrade.Newer(rel.Version, version.Version)
		if newer && !rel.Security {
			// One that was skipped may have fixed something.
			since, err := u.cfg.Source.SecuritySince(ctx, version.Version)
			if err != nil {
				cp.log.Warn("look through the releases since this one", "err", err)
			}
			rel.Security = since
		}
		u.setLatest(&rel, "", cp.now())
		if newer {
			cp.log.Info("a new release is available", "version", rel.Version, "running", version.Version, "security", rel.Security)
			cp.emit(EventSettings, "", "", "")
			if err := cp.tellOfRelease(ctx, rel); err != nil {
				cp.log.Warn("tell the alert channels of a new release", "version", rel.Version, "err", err)
			}
		}
	}
}

// tellOfRelease tells the alert channels of a newer release, once: see
// docs/adr/0113-update-messages.md. If it reaches none of them, the next look
// for a release tries again.
func (cp *ControlPlane) tellOfRelease(ctx context.Context, rel upgrade.Release) error {
	told, err := upgrade.ReadTold(cp.upgrades.dataDir)
	if err != nil {
		// A file that cannot be read is written anew below.
		cp.log.Warn("read which release was told of", "err", err)
	}
	if told == rel.Version {
		return nil
	}
	book, err := cp.ruleBook(ctx, "")
	if err != nil {
		return err
	}
	if !book.rule(RuleUpdate, "").Enabled {
		return nil
	}
	a := state.Alert{Rule: RuleUpdate, Subject: rel.Version + " is out", Firing: true, StartedAt: cp.now()}
	if rel.Security {
		a.Subject += ", with a security fix"
	}
	if rel.Summary != "" {
		a.Message = rel.Summary + "\n\n"
	}
	a.Message += "You have " + version.Version + ". Nothing is installed until you start it, in Settings → Updates."
	if rel.URL != "" {
		a.Message += "\nWhat's new: " + rel.URL
	}
	if cp.sendAlert(ctx, a) == 0 {
		return nil
	}
	return upgrade.WriteTold(cp.upgrades.dataDir, rel.Version)
}

// resumeUpgrade picks up an upgrade when slipd starts: it records how the
// step that replaced slipd went, and goes on with the servers.
func (cp *ControlPlane) resumeUpgrade(ctx context.Context) {
	u := cp.upgrades
	worked := cp.now()
	for {
		st, err := upgrade.ReadStatus(u.dataDir)
		if err != nil {
			cp.log.Error("read the upgrade status", "err", err)
			return
		}
		if st == nil {
			return
		}
		switch st.State {
		case upgrade.StateUpgrading, upgrade.StateRollingBack:
			// The step that replaces slipd started this slipd, or is putting
			// the old one back, and has not finished checking it.
			if u.underWay(ctx) {
				worked = cp.now()
			} else if cp.now().Sub(worked) > upgradeLeft {
				if err := cp.settleUpgrade(ctx, st); err != nil {
					cp.log.Error("write the upgrade status", "err", err)
					return
				}
				continue
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(upgradePoll):
			}
			continue
		case upgrade.StateDownloading:
			if !u.isBusy() {
				st.Finish(upgrade.StateFailed, "slipd restarted while it was downloading the release; start the upgrade again", cp.now())
				_ = upgrade.WriteStatus(u.dataDir, st)
			}
			return
		case upgrade.StateServers:
			if st.To != version.Version {
				st.Finish(upgrade.StateFailed, fmt.Sprintf("slipd runs %s, not %s", version.Version, st.To), cp.now())
				_ = upgrade.WriteStatus(u.dataDir, st)
				return
			}
			cp.recordUpgrade(ctx, st)
			// The status file says this rollout is under way: it is the one
			// to resume, not one to refuse.
			if !u.claimResume() {
				return
			}
			defer u.release()
			cp.rollout(ctx, st)
			return
		default:
			cp.recordUpgrade(ctx, st)
			return
		}
	}
}

// settleUpgrade ends an upgrade that was cut off and that nothing takes up
// again: slipd before v0.5.0 forgot one when the server went down. This slipd
// has started, and its database is the one it needs, or it would not have.
func (cp *ControlPlane) settleUpgrade(ctx context.Context, st *upgrade.Status) error {
	u := cp.upgrades
	if st.To == version.Version && st.State == upgrade.StateUpgrading {
		st.State, st.Step = upgrade.StateServers, ""
	} else {
		st.Finish(upgrade.StateFailed, "the upgrade was cut off, perhaps by a restart of the server; slipd "+version.Version+" is running", cp.now())
	}
	cp.log.Warn("the upgrade was cut off", "from", st.From, "to", st.To, "running", version.Version)
	upgrade.Forget(ctx, upgrade.Plan{DataDir: u.dataDir}, upgrade.HostSystem{Log: io.Discard})
	return upgrade.WriteStatus(u.dataDir, st)
}

func (u *upgrades) underWay(ctx context.Context) bool {
	if u.cfg.UnderWay != nil {
		return u.cfg.UnderWay(ctx)
	}
	return upgrade.UnderWay(ctx)
}

func (u *upgrades) isBusy() bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.busy
}

// recordUpgrade puts the outcome of slipd's own upgrade in the audit log,
// once.
func (cp *ControlPlane) recordUpgrade(ctx context.Context, st *upgrade.Status) {
	if st.Recorded || st.From == "" {
		return
	}
	details := map[string]any{"from": st.From, "to": st.To, "started_by": st.StartedBy}
	action := "slipd.upgrade"
	switch st.State {
	case upgrade.StateRolledBack:
		action, details["reason"] = "slipd.upgrade_rolled_back", st.Message
	case upgrade.StateFailed:
		action, details["reason"] = "slipd.upgrade_failed", st.Message
	}
	cp.auditSystem(ctx, action, "", "", "", details)
	st.Recorded = true
	if err := upgrade.WriteStatus(cp.upgrades.dataDir, st); err != nil {
		cp.log.Error("write the upgrade status", "err", err)
	}
	cp.log.Info("upgrade", "outcome", action, "from", st.From, "to", st.To, "reason", st.Message)
}

// rollout upgrades every connected server whose agent runs another version
// than slipd: one server first, then the rest in waves of about a quarter,
// each waiting for the one before. It stops at the first server whose new
// agent does not come back healthy; that server goes back to its old agent.
func (cp *ControlPlane) rollout(ctx context.Context, st *upgrade.Status) {
	u := cp.upgrades
	var mu sync.Mutex
	save := func() {
		mu.Lock()
		defer mu.Unlock()
		if err := upgrade.WriteStatus(u.dataDir, st); err != nil {
			cp.log.Error("write the upgrade status", "err", err)
		}
		cp.emit(EventSettings, "", "", "")
	}
	stop := func(state, msg string) {
		mu.Lock()
		st.Finish(state, msg, cp.now())
		mu.Unlock()
		save()
	}
	bundle, err := cp.agentBundle(ctx)
	if err != nil {
		stop(upgrade.StateServersStopped, "could not get slip-agent "+version.Version+": "+err.Error())
		return
	}
	nodes, err := cp.ListNodes(ctx)
	if err != nil {
		stop(upgrade.StateServersStopped, err.Error())
		return
	}
	// The servers whose agent was being upgraded when slipd stopped.
	half := map[string]bool{}
	for _, s := range st.Servers {
		half[s.NodeID] = s.State == upgrade.ServerUpgrading
	}
	if away := behindOffline(nodes, half); len(away) > 0 && cp.now().Before(cp.started.Add(AgentReconnectGrace)) {
		mu.Lock()
		st.Step = fmt.Sprintf("Waiting for %d %s to connect again", len(away), plural(len(away), "server", "servers"))
		mu.Unlock()
		save()
		if !cp.awaitReconnect(ctx, away, cp.started.Add(AgentReconnectGrace)) {
			stop(upgrade.StateServersStopped, "slipd stopped while it waited for the servers to connect again")
			return
		}
		if nodes, err = cp.ListNodes(ctx); err != nil {
			stop(upgrade.StateServersStopped, err.Error())
			return
		}
	}
	// This server last: its edge proxy serves the dashboard.
	slices.SortStableFunc(nodes, func(a, b NodeStatus) int {
		al, bl := a.Hostname == u.hostname, b.Hostname == u.hostname
		if al != bl {
			if al {
				return 1
			}
			return -1
		}
		return strings.Compare(a.Hostname, b.Hostname)
	})
	st.Servers = nil
	var todo []int
	for _, n := range nodes {
		if n.AgentVersion == version.Version {
			// It has the new one, and puts the old one back unless it is told
			// to keep it.
			if half[n.ID] && n.Connected && cp.finishAgentUpgrade(ctx, n.ID, true) {
				st.Servers = append(st.Servers, upgrade.Server{NodeID: n.ID, Hostname: n.Hostname, State: upgrade.ServerDone})
			}
			continue
		}
		s := upgrade.Server{NodeID: n.ID, Hostname: n.Hostname, From: n.AgentVersion, State: upgrade.ServerWaiting}
		if !n.Connected {
			s.State, s.Message = upgrade.ServerSkipped, "offline; upgrade it from Settings once it is back"
		} else if _, ok := bundle.Agent(n.Arch); !ok {
			s.State, s.Message = upgrade.ServerSkipped, "the release has no slip-agent for "+n.Arch
		} else {
			todo = append(todo, len(st.Servers))
		}
		st.Servers = append(st.Servers, s)
	}
	size := max(1, (len(todo)+3)/4)
	var waves [][]int
	if len(todo) > 0 {
		waves = append(waves, todo[:1])
		for rest := todo[1:]; len(rest) > 0; {
			n := min(size, len(rest))
			waves = append(waves, rest[:n])
			rest = rest[n:]
		}
	}
	for w, wave := range waves {
		for _, i := range wave {
			st.Servers[i].Wave = w
		}
	}
	st.State, st.Step = upgrade.StateServers, ""
	save()

	for w, wave := range waves {
		mu.Lock()
		st.Step = fmt.Sprintf("Upgrading the servers: wave %d of %d", w+1, len(waves))
		if w == 0 {
			st.Step = "Upgrading the first server"
		}
		mu.Unlock()
		save()
		var wg sync.WaitGroup
		for _, i := range wave {
			wg.Go(func() {
				mu.Lock()
				s := st.Servers[i]
				st.Servers[i].State = upgrade.ServerUpgrading
				mu.Unlock()
				save()
				state, msg := cp.upgradeAgent(ctx, s, bundle)
				mu.Lock()
				st.Servers[i].State, st.Servers[i].Message = state, msg
				mu.Unlock()
				save()
			})
		}
		wg.Wait()
		for _, i := range wave {
			if s := st.Servers[i]; s.State == upgrade.ServerRolledBack {
				left := 0
				for _, later := range waves[w+1:] {
					left += len(later)
				}
				for _, later := range waves[w+1:] {
					for _, j := range later {
						st.Servers[j].State, st.Servers[j].Message = upgrade.ServerSkipped, "left on its version after "+s.Hostname+" failed"
					}
				}
				after := "no servers were left"
				switch {
				case left == 1:
					after = "the 1 server after it was left as it is"
				case left > 1:
					after = fmt.Sprintf("the %d servers after it were left as they are", left)
				}
				stop(upgrade.StateServersStopped, fmt.Sprintf("%s's new agent %s; it was put back on %s, and %s",
					s.Hostname, s.Message, cmpStr(s.From, "its old agent"), after))
				return
			}
		}
	}
	stop(upgrade.StateDone, "")
}

// behindOffline returns the nodes that run another agent than slipd's and
// are not connected, and those half upgraded.
func behindOffline(nodes []NodeStatus, half map[string]bool) []string {
	var ids []string
	for _, n := range nodes {
		if !n.Connected && (n.AgentVersion != version.Version || half[n.ID]) {
			ids = append(ids, n.ID)
		}
	}
	return ids
}

// awaitReconnect waits until every node is connected or the deadline
// passes. It returns false if ctx ends first.
func (cp *ControlPlane) awaitReconnect(ctx context.Context, ids []string, deadline time.Time) bool {
	for {
		ids = slices.DeleteFunc(ids, func(id string) bool {
			connected, _ := cp.hub.status(id)
			return connected
		})
		if len(ids) == 0 || !cp.now().Before(deadline) {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(agentUpgradePoll):
		}
	}
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

func cmpStr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// upgradeAgent upgrades one server's agent and waits for it to come back
// connected, on the new version, with as many workloads running as before.
// It returns the server's new state and why.
func (cp *ControlPlane) upgradeAgent(ctx context.Context, s upgrade.Server, b *upgrade.Bundle) (string, string) {
	n, err := cp.store.GetNode(ctx, s.NodeID)
	if err != nil {
		return upgrade.ServerSkipped, "removed while waiting"
	}
	f, _ := b.Agent(n.Arch)
	before := cp.runningWorkloads(s.NodeID)
	sent := cp.now()
	confirmWithin := 2*AgentUpgradeTimeout + time.Minute
	rep, err := cp.requests.askWithin(ctx, s.NodeID, &agentv1.WatchRequestsResponse{
		Request: &agentv1.WatchRequestsResponse_Upgrade{Upgrade: &agentv1.UpgradeAgentRequest{
			Version: version.Version, Sha256: f.SHA256, Size: uint64(f.Size), ConfirmWithinSeconds: uint32(confirmWithin / time.Second),
		}},
	}, AgentUpgradeTimeout)
	switch {
	case errors.Is(err, ErrNodeOffline):
		return upgrade.ServerSkipped, "went offline before it could be upgraded"
	case err != nil:
		return upgrade.ServerSkipped, "did not answer: " + err.Error()
	case rep.GetUpgrade() == nil && rep.GetError() == "the node does not take this request":
		return upgrade.ServerSkipped, "its agent is too old to upgrade itself; run the install command on it again"
	case rep.GetError() != "":
		// Nothing was replaced.
		return upgrade.ServerSkipped, cleanMessage(rep.GetError())
	}
	details := map[string]any{"node": s.NodeID, "hostname": s.Hostname, "from": s.From, "to": version.Version}
	if why := cp.waitAgent(ctx, s.NodeID, sent, before); why != "" {
		cp.finishAgentUpgrade(ctx, s.NodeID, false)
		details["reason"] = why
		cp.auditSystem(ctx, "server.upgrade_rolled_back", "", "", "", details)
		return upgrade.ServerRolledBack, why
	}
	if !cp.finishAgentUpgrade(ctx, s.NodeID, true) {
		why := "could not be told to keep the new version"
		details["reason"] = why
		cp.auditSystem(ctx, "server.upgrade_rolled_back", "", "", "", details)
		return upgrade.ServerRolledBack, why
	}
	cp.auditSystem(ctx, "server.upgrade", "", "", "", details)
	return upgrade.ServerDone, ""
}

// waitAgent waits for a node's new agent to connect and report. It returns
// what went wrong, or "".
func (cp *ControlPlane) waitAgent(ctx context.Context, nodeID string, sent time.Time, before int) string {
	deadline := cp.now().Add(AgentUpgradeTimeout)
	why := "did not connect again"
	for {
		n, err := cp.store.GetNode(ctx, nodeID)
		if err != nil {
			return "was removed"
		}
		connected, _ := cp.hub.status(nodeID)
		running := cp.runningWorkloads(nodeID)
		switch {
		case !connected:
			why = "did not connect again"
		case n.AgentVersion != version.Version:
			why = "connected as " + cmpStr(n.AgentVersion, "an unknown version")
		case !cp.reports.at(nodeID).After(sent):
			why = "did not report what it runs"
		case running < before:
			why = fmt.Sprintf("had %d of its %d workloads running", running, before)
		default:
			return ""
		}
		if !cp.now().Before(deadline) {
			return why + " within " + AgentUpgradeTimeout.String()
		}
		select {
		case <-ctx.Done():
			return "slipd stopped while it waited"
		case <-time.After(agentUpgradePoll):
		}
	}
}

// finishAgentUpgrade tells a node to keep its new agent, or to put the old
// one back, trying for a while: a node that is not told to keep it goes
// back on its own.
func (cp *ControlPlane) finishAgentUpgrade(ctx context.Context, nodeID string, keep bool) bool {
	for range 10 {
		rep, err := cp.requests.ask(ctx, nodeID, &agentv1.WatchRequestsResponse{
			Request: &agentv1.WatchRequestsResponse_FinishUpgrade{FinishUpgrade: &agentv1.FinishUpgradeRequest{Keep: keep}},
		})
		if err == nil && rep.GetError() == "" {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(agentUpgradePoll):
		}
	}
	return false
}

func (cp *ControlPlane) runningWorkloads(nodeID string) int {
	n := 0
	for _, w := range cp.reports.workloads(nodeID) {
		if up(w) {
			n++
		}
	}
	return n
}

// agentBundle returns slipd's own release, fetching its agents if they are
// not here yet.
func (cp *ControlPlane) agentBundle(ctx context.Context) (*upgrade.Bundle, error) {
	u := cp.upgrades
	u.mu.Lock()
	b := u.bundle
	u.mu.Unlock()
	if b != nil {
		return b, nil
	}
	if !upgrade.ValidVersion(version.Version) {
		return nil, errors.New("this slipd was built from source, so there is no release to give the servers")
	}
	dir := upgrade.ReleaseDir(u.dataDir, version.Version)
	got, err := upgrade.Open(dir, version.Version)
	if err != nil || len(got.Files) == 0 || !hasAgent(got) {
		got, err = u.cfg.Source.Fetch(ctx, version.Version, dir, nil, []string{"slip-agent-linux-amd64", "slip-agent-linux-arm64"})
		if err != nil {
			return nil, err
		}
	}
	u.mu.Lock()
	u.bundle = &got
	u.mu.Unlock()
	return &got, nil
}

func hasAgent(b upgrade.Bundle) bool {
	_, amd := b.Agent("amd64")
	_, arm := b.Agent("arm64")
	return amd || arm
}

// GetAgentBinary streams slipd's own slip-agent for the node's
// architecture.
func (s *agentService) GetAgentBinary(req *agentv1.GetAgentBinaryRequest, stream agentv1.AgentService_GetAgentBinaryServer) error {
	ctx := stream.Context()
	if req.GetVersion() != version.Version {
		return status.Errorf(codes.NotFound, "slipd runs %s, not %s", version.Version, req.GetVersion())
	}
	b, err := s.cp.agentBundle(ctx)
	if err != nil {
		return status.Error(codes.Unavailable, err.Error())
	}
	f, ok := b.Agent(req.GetArch())
	if !ok {
		return status.Errorf(codes.NotFound, "the release has no slip-agent for %s", req.GetArch())
	}
	file, err := os.Open(f.Path)
	if err != nil {
		return status.Error(codes.Internal, "open slip-agent")
	}
	defer file.Close()
	buf := make([]byte, 1<<20)
	for {
		n, err := file.Read(buf)
		if n > 0 {
			if err := stream.Send(&agentv1.GetAgentBinaryResponse{Chunk: buf[:n]}); err != nil {
				return err
			}
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return status.Error(codes.Internal, "read slip-agent")
		}
	}
	s.cp.log.Info("agent binary sent", "node_id", nodeIDFrom(ctx), "version", version.Version, "arch", req.GetArch())
	return nil
}
