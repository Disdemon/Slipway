package controlplane

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"time"

	agentv1 "github.com/Disdemon/Slipway/gen/go/slipway/agent/v1"
	"github.com/Disdemon/Slipway/internal/state"
)

// Alerts: see docs/adr/0014-observability.md.

// EventAlert is published when an alert fires or resolves.
const EventAlert = "alert"

const (
	// AlertInterval is how often the rules are checked.
	AlertInterval = 30 * time.Second
	// AlertGrace is how long a service must be down, or a node away,
	// before it alerts, so a restart or a short network blip does not.
	AlertGrace = 2 * time.Minute
	// RestartLoopCount restarts within RestartLoopWindow is a restart loop.
	RestartLoopCount  = 3
	RestartLoopWindow = 10 * time.Minute
	// DiskFull and MemoryHigh are the shares of disk and of a memory limit
	// that alert.
	DiskFull   = 0.9
	MemoryHigh = 0.9
)

// AlertRule is one of the built-in rules.
type AlertRule struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Enabled     bool   `json:"enabled"`
}

// Rule IDs.
const (
	RuleServiceDown  = "service_down"
	RuleDeployFailed = "deploy_failed"
	RuleRestartLoop  = "restart_loop"
	RuleNodeOffline  = "node_offline"
	RuleDiskFull     = "disk_full"
	RuleMemoryHigh   = "memory_high"
	RuleBackupFailed = "backup_failed"
	RuleCronFailed   = "cron_failed"
	RuleCronSkipped  = "cron_skipped"
)

// AlertRules are the built-in rules, in the order they are shown.
var AlertRules = []AlertRule{
	{ID: RuleServiceDown, Name: "Service down", Description: "A service's container has stopped or failed for 2 minutes."},
	{ID: RuleDeployFailed, Name: "Deploy failed", Description: "A service's newest deploy failed, until one succeeds."},
	{ID: RuleRestartLoop, Name: "Restart loop", Description: "A container restarted 3 or more times in 10 minutes."},
	{ID: RuleNodeOffline, Name: "Server offline", Description: "A server's agent has not been connected for 2 minutes."},
	{ID: RuleDiskFull, Name: "Disk almost full", Description: "A server's disk is more than 90% full."},
	{ID: RuleMemoryHigh, Name: "Memory near limit", Description: "A service uses more than 90% of its memory limit."},
	{ID: RuleBackupFailed, Name: "Backup failed", Description: "A database's newest backup failed, until one succeeds."},
	{ID: RuleCronFailed, Name: "Cron job failed", Description: "A cron job's newest run failed or timed out, and has no retries left, until a run succeeds."},
	{ID: RuleCronSkipped, Name: "Cron run skipped or missed", Description: "A cron job's newest run was skipped because the last one still ran, or missed, until a run finishes."},
	{ID: RuleUptimeDown, Name: "Site down", Description: "An uptime check failed twice in a row from most of the places that run it."},
	{ID: RuleCertExpiring, Name: "Certificate expiring", Description: "A site's TLS certificate expires within 14 days, or has expired."},
	{ID: RuleDrillFailed, Name: "Restore drill failed", Description: "A database's newest restore drill failed, until one passes."},
	{ID: RulePITRBehind, Name: "Point-in-time recovery behind", Description: "A database's write-ahead log has waited 15 minutes to reach the bucket, or its newest base backup failed."},
}

func knownRule(id string) bool {
	for _, r := range AlertRules {
		if r.ID == id {
			return true
		}
	}
	return false
}

// ListAlertRules returns the built-in rules and whether each is on.
func (cp *ControlPlane) ListAlertRules(ctx context.Context) ([]AlertRule, error) {
	set, err := cp.store.AlertRules(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]AlertRule, len(AlertRules))
	for i, r := range AlertRules {
		r.Enabled = true
		if on, ok := set[r.ID]; ok {
			r.Enabled = on
		}
		out[i] = r
	}
	return out, nil
}

// SetAlertRule switches a rule on or off. Switching one off resolves its
// alerts at the next check.
func (cp *ControlPlane) SetAlertRule(ctx context.Context, id string, enabled bool) (AlertRule, error) {
	if !knownRule(id) {
		return AlertRule{}, fmt.Errorf("%w: no alert rule %q", state.ErrNotFound, id)
	}
	if err := cp.store.SetAlertRule(ctx, id, enabled); err != nil {
		return AlertRule{}, err
	}
	rules, err := cp.ListAlertRules(ctx)
	if err != nil {
		return AlertRule{}, err
	}
	for _, r := range rules {
		if r.ID == id {
			return r, nil
		}
	}
	return AlertRule{}, nil
}

// ListAlerts returns firing alerts, then resolved ones, newest first.
func (cp *ControlPlane) ListAlerts(ctx context.Context, firingOnly bool) ([]state.Alert, error) {
	return cp.store.ListAlerts(ctx, firingOnly, 200)
}

// alertState is what the checks remember between rounds.
type alertState struct {
	mu sync.Mutex
	// seen is when a condition that needs AlertGrace was first seen.
	seen map[string]time.Time
}

// held reports whether a condition has held for AlertGrace, and keeps
// only the conditions seen this round.
func (s *alertState) held(now time.Time, current map[string]bool, key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.seen == nil {
		s.seen = map[string]time.Time{}
	}
	first, ok := s.seen[key]
	if !ok {
		first = now
		s.seen[key] = now
	}
	current[key] = true
	return now.Sub(first) >= AlertGrace
}

func (s *alertState) forgetOthers(current map[string]bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for k := range s.seen {
		if !current[k] {
			delete(s.seen, k)
		}
	}
}

// CheckAlerts evaluates every rule once: conditions that started fire, and
// firing alerts whose condition ended resolve. Both are sent to the
// alert channels.
func (cp *ControlPlane) CheckAlerts(ctx context.Context) error {
	now := cp.now()
	rules, err := cp.ListAlertRules(ctx)
	if err != nil {
		return err
	}
	on := map[string]bool{}
	for _, r := range rules {
		on[r.ID] = r.Enabled
	}
	found, err := cp.conditions(ctx, now)
	if err != nil {
		return err
	}
	firing, err := cp.store.ListAlerts(ctx, true, 500)
	if err != nil {
		return err
	}
	planned, err := cp.plannedDowntime(ctx)
	if err != nil {
		return err
	}
	isFiring := map[string]bool{}
	var errs []error
	changed := false
	for _, a := range firing {
		id := a.Rule + "|" + a.Key
		isFiring[id] = true
		if _, still := found[id]; still && on[a.Rule] {
			continue
		}
		resolved, ok, err := cp.store.ResolveAlert(ctx, a.ID, now)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if ok {
			changed = true
			// A rule switched off ends its alerts quietly, and so does
			// maintenance mode: nothing recovered.
			if on[a.Rule] && !planned[id] {
				cp.sendAlert(ctx, resolved)
			}
		}
	}
	for id, a := range found {
		if isFiring[id] || !on[a.Rule] {
			continue
		}
		fired, created, err := cp.store.FireAlert(ctx, a, now)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if created {
			changed = true
			// The AI looks into it at once, so a diagnosis, and maybe a
			// plan, is waiting when someone opens the page.
			if cp.investigate(ctx, fired) {
				fired.Investigating = true
				fired.Message += " Slipway's AI is investigating: its diagnosis, and any fix it proposes, will be on the service's Diagnosis tab."
			}
			cp.sendAlert(ctx, fired)
		}
	}
	if changed {
		cp.events.Publish(Event{Kind: EventAlert})
	}
	return errors.Join(errs...)
}

// plannedDowntime names the outage alerts, by rule|key, of services in
// maintenance mode.
func (cp *ControlPlane) plannedDowntime(ctx context.Context) (map[string]bool, error) {
	services, err := cp.store.ListServices(ctx, "", "")
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, svc := range services {
		if svc.Maintaining() {
			out[RuleServiceDown+"|"+svc.ID] = true
		}
	}
	checks, err := cp.store.ListUptimeChecks(ctx)
	if err != nil {
		return nil, err
	}
	maintained := maintainedHosts(services)
	for _, c := range checks {
		if maintenanceOf(maintained, c).Enabled {
			out[RuleUptimeDown+"|check|"+strconv.FormatInt(c.ID, 10)] = true
		}
	}
	return out, nil
}

// conditions finds every rule's conditions that hold now, by rule|key.
func (cp *ControlPlane) conditions(ctx context.Context, now time.Time) (map[string]state.Alert, error) {
	out := map[string]state.Alert{}
	add := func(a state.Alert) { out[a.Rule+"|"+a.Key] = a }
	current := map[string]bool{}
	defer cp.alerts.forgetOthers(current)

	nodes, err := cp.ListNodes(ctx)
	if err != nil {
		return nil, err
	}
	nodeName := map[string]string{}
	connected := map[string]bool{}
	for _, n := range nodes {
		nodeName[n.ID] = n.Hostname
		if nodeName[n.ID] == "" {
			nodeName[n.ID] = n.ID
		}
		connected[n.ID] = n.Connected
		if n.Connected {
			continue
		}
		since := n.EnrolledAt
		if n.LastSeen != nil {
			since = *n.LastSeen
		}
		if cp.alerts.held(now, current, "node|"+n.ID) && now.Sub(since) >= AlertGrace {
			add(state.Alert{Rule: RuleNodeOffline, Key: n.ID, NodeID: n.ID, Subject: "server " + nodeName[n.ID],
				Message: fmt.Sprintf("Server %s has not been connected since %s.", nodeName[n.ID], since.UTC().Format(time.RFC3339))})
		}
	}

	samples, err := cp.store.RecentNodeSamples(ctx, now.Add(-5*time.Minute))
	if err != nil {
		return nil, err
	}
	for id, s := range samples {
		if s.DiskTotal > 0 && float64(s.DiskUsed)/float64(s.DiskTotal) > DiskFull {
			add(state.Alert{Rule: RuleDiskFull, Key: id, NodeID: id, Subject: "server " + nodeName[id],
				Message: fmt.Sprintf("Server %s's disk is %.0f%% full: %s of %s used.", nodeName[id],
					100*float64(s.DiskUsed)/float64(s.DiskTotal), bytesText(s.DiskUsed), bytesText(s.DiskTotal))})
		}
	}

	if err := cp.uptimeConditions(ctx, now, add); err != nil {
		return nil, err
	}

	services, err := cp.store.ListServices(ctx, "", "")
	if err != nil {
		return nil, err
	}
	byWorkload := map[string]state.Service{}
	for _, svc := range services {
		about := func(rule, msg string) state.Alert {
			return state.Alert{Rule: rule, Key: svc.ID, Subject: svc.Label(), Project: svc.Project,
				Environment: svc.Environment, Service: svc.Name, NodeID: svc.NodeID, Message: msg}
		}

		// Down: a replica's node is connected and reports its container
		// stopped or failed.
		down := false
		for _, p := range svc.Placements() {
			rep := svc.AsReplica(p.Ordinal, p.NodeID)
			byWorkload[rep.WorkloadName()] = svc
			// Maintenance mode is expected downtime.
			if down || p.NodeID == "" || svc.Spec.Image == "" || !connected[p.NodeID] || svc.Maintaining() {
				continue
			}
			ws := cp.reports.workloads(p.NodeID)[rep.WorkloadName()]
			st := ws.GetState()
			if (st == agentv1.WorkloadState_WORKLOAD_STATE_FAILED || st == agentv1.WorkloadState_WORKLOAD_STATE_STOPPED) &&
				cp.alerts.held(now, current, "down|"+svc.ID) {
				down = true
				msg := svc.Label() + " is not running"
				if svc.Replicas > 1 {
					msg = fmt.Sprintf("Replica %d of %s, on %s, is not running", p.Ordinal, svc.Label(), p.NodeID)
				}
				if m := ws.GetMessage(); m != "" {
					msg += ": " + m
				}
				a := about(RuleServiceDown, msg+".")
				a.NodeID = p.NodeID
				add(a)
			}
		}

		// Deploy failed: the newest deploy that was not an automatic
		// rollback.
		if d, ok, err := cp.newestOwnDeploy(ctx, svc); err != nil {
			return nil, err
		} else if ok && d.Status == state.DeployFailed {
			msg := fmt.Sprintf("Deploy #%d of %s failed", d.Number, svc.Label())
			if d.Message != "" {
				msg += ": " + d.Message
			}
			if svc.Deploy.Automatic && svc.Deploy.Number > d.Number {
				msg += fmt.Sprintf(". Slipway rolled back to deploy #%d", svc.Deploy.RollbackOf)
			}
			add(about(RuleDeployFailed, msg+"."))
		}

		// Backup failed: a database's newest backup.
		if svc.Database != nil {
			backups, err := cp.store.ListBackups(ctx, svc.Project, svc.Environment, svc.Name)
			if err != nil {
				return nil, err
			}
			for _, b := range backups {
				if b.Kind != state.KindBackup || b.Status == state.BackupQueued || b.Status == state.BackupRunning {
					continue
				}
				if b.Status == state.BackupFailed {
					msg := fmt.Sprintf("Backup #%d of %s failed", b.Number, svc.Label())
					if b.Message != "" {
						msg += ": " + b.Message
					}
					add(about(RuleBackupFailed, msg+"."))
				}
				break
			}
			if err := cp.drillConditions(ctx, svc, backups, func(rule, msg string) { add(about(rule, msg)) }); err != nil {
				return nil, err
			}
		}
	}

	// Restart loops and memory, from the last minutes of samples.
	recent, err := cp.store.RecentWorkloadSamples(ctx, now.Add(-RestartLoopWindow))
	if err != nil {
		return nil, err
	}
	type span struct {
		first, last state.WorkloadSample
		restarts    int
	}
	spans := map[string]*span{}
	for _, s := range recent {
		sp := spans[s.Workload]
		if sp == nil {
			spans[s.Workload] = &span{first: s, last: s}
			continue
		}
		// A count that went down is a new container: count from there.
		if s.Restarts > sp.last.Restarts {
			sp.restarts += s.Restarts - sp.last.Restarts
		}
		sp.last = s
	}
	for name, sp := range spans {
		svc, ok := byWorkload[name]
		if !ok {
			continue
		}
		about := func(rule, msg string) state.Alert {
			return state.Alert{Rule: rule, Key: svc.ID, Subject: svc.Label(), Project: svc.Project,
				Environment: svc.Environment, Service: svc.Name, NodeID: svc.NodeID, Message: msg}
		}
		if sp.restarts >= RestartLoopCount {
			add(about(RuleRestartLoop, fmt.Sprintf("%s restarted %d times in the last %d minutes.", svc.Label(), sp.restarts, int(RestartLoopWindow.Minutes()))))
		}
		l := sp.last
		if l.MemoryLimit > 0 && now.Sub(l.At) <= 5*time.Minute && float64(l.MemoryUsed)/float64(l.MemoryLimit) > MemoryHigh {
			add(about(RuleMemoryHigh, fmt.Sprintf("%s uses %s of its %s memory limit (%.0f%%).", svc.Label(),
				bytesText(l.MemoryUsed), bytesText(l.MemoryLimit), 100*float64(l.MemoryUsed)/float64(l.MemoryLimit))))
		}
	}

	// Cron jobs whose newest finished run went wrong.
	crons, err := cp.store.CronAlerts(ctx)
	if err != nil {
		return nil, err
	}
	for _, c := range crons {
		a := state.Alert{Rule: RuleCronFailed, Key: c.Job.ID, Subject: c.Service.Label() + " cron " + c.Job.Name,
			Project: c.Service.Project, Environment: c.Service.Environment, Service: c.Service.Name, NodeID: c.Run.NodeID}
		what := fmt.Sprintf("Cron job %s of %s: run #%d", c.Job.Name, c.Service.Label(), c.Run.Number)
		switch c.Run.Status {
		case state.CronFailed:
			a.Message = what + " failed"
			if c.Run.ExitCode != nil {
				a.Message += fmt.Sprintf(" with exit code %d", *c.Run.ExitCode)
			}
		case state.CronTimedOut:
			a.Message = fmt.Sprintf("%s timed out after %s", what, time.Duration(c.Run.TimeoutSeconds)*time.Second)
		case state.CronSkipped:
			a.Rule, a.Message = RuleCronSkipped, what+" was skipped"
		case state.CronMissed:
			a.Rule, a.Message = RuleCronSkipped, what+" was missed"
		default:
			continue
		}
		if c.Run.Message != "" {
			a.Message += ": " + c.Run.Message
		}
		if c.Run.Attempt > 1 {
			a.Message += fmt.Sprintf(" (after %d tries)", c.Run.Attempt)
		}
		add(a)
	}
	return out, nil
}

// newestOwnDeploy returns a service's newest deploy that is not an
// automatic rollback.
func (cp *ControlPlane) newestOwnDeploy(ctx context.Context, svc state.Service) (state.DeploySummary, bool, error) {
	if svc.Deploy.Number == 0 {
		return state.DeploySummary{}, false, nil
	}
	if !svc.Deploy.Automatic {
		return svc.Deploy, true, nil
	}
	deploys, err := cp.store.ListDeploys(ctx, svc.Project, svc.Environment, svc.Name, 10)
	if err != nil {
		return state.DeploySummary{}, false, err
	}
	for _, d := range deploys {
		if !d.Automatic {
			return d.DeploySummary, true, nil
		}
	}
	return state.DeploySummary{}, false, nil
}

// bytesText writes a size for people: 1.5 GiB.
func bytesText(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}
