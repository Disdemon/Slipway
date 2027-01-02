package controlplane

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/state"
)

// Alerts: see docs/adr/0014-observability.md.

// EventAlert is published when an alert fires or resolves.
const EventAlert = "alert"

const (
	// AlertInterval is how often the rules are checked.
	AlertInterval = 30 * time.Second
	// The values below are the rules' built-in ones; an admin or a project
	// can change them (see alertrules.go).

	// AlertGrace is how long a service must be down, or a node away,
	// before it alerts, so a restart or a short network blip does not.
	AlertGrace = 2 * time.Minute
	// RestartLoopCount restarts within RestartLoopWindow is a restart loop.
	RestartLoopCount  = 3
	RestartLoopWindow = 10 * time.Minute
	// DiskFull, MemoryHigh and CPUHigh are the percentages of a disk, of a
	// memory limit and of a CPU limit that alert.
	DiskFull   = 90
	MemoryHigh = 90
	CPUHigh    = 90
	// CPUHighFor is how long a service must be that busy: a burst of
	// requests is not a problem.
	CPUHighFor = 10 * time.Minute
	// cpuClear is how many points under its threshold a service must get
	// before a CPU alert resolves, so one that hovers there does not flap.
	cpuClear = 5
	// ErrorRate is the percentage of requests over ErrorRateWindow that
	// fail on the server which alerts, once there are errorRateRequests:
	// one failure of three says little.
	ErrorRate         = 10
	ErrorRateWindow   = 5 * time.Minute
	errorRateRequests = 20
)

// troubleOver is how long after a service ran out of memory, or was
// restarted because it did not answer, its alert resolves: long enough that
// one that happens again and again is one alert.
const troubleOver = 30 * time.Minute

// sampleAge is how old a sample may be and still say what a service uses
// now.
const sampleAge = 5 * time.Minute

// ListAlerts returns firing alerts, then resolved ones, newest first: of these
// projects and of servers, or all if projects is nil.
func (cp *ControlPlane) ListAlerts(ctx context.Context, firingOnly bool, projects []string) ([]state.Alert, error) {
	return cp.store.ListAlerts(ctx, firingOnly, projects, 200)
}

// alertState is what the checks remember between rounds.
type alertState struct {
	mu sync.Mutex
	// seen is when a condition that needs AlertGrace was first seen.
	seen map[string]time.Time
}

// held reports whether a condition has held for d, and keeps only the
// conditions seen this round.
func (s *alertState) held(now time.Time, current map[string]bool, key string, d time.Duration) bool {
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
	return now.Sub(first) >= d
}

// forgetOthers forgets the conditions not seen this round, except those of the
// rules that could not be looked at.
func (s *alertState) forgetOthers(current, unknown map[string]bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for k := range s.seen {
		if rule, _, _ := strings.Cut(k, "|"); !current[k] && !unknown[rule] {
			delete(s.seen, k)
		}
	}
}

// CheckAlerts evaluates every rule once: conditions that started fire, and
// firing alerts whose condition ended resolve. Both are queued for the
// alert channels and for members' devices; alertSendLoop sends them.
func (cp *ControlPlane) CheckAlerts(ctx context.Context) error {
	now := cp.now()
	book, err := cp.ruleBook(ctx, "")
	if err != nil {
		return err
	}
	// A rule may be off for everyone, or for the alert's project.
	on := func(a state.Alert) bool { return book.rule(a.Rule, a.Project).Enabled }
	firing, err := cp.store.ListAlerts(ctx, true, nil, 500)
	if err != nil {
		return err
	}
	isFiring := map[string]state.Alert{}
	for _, a := range firing {
		isFiring[a.Rule+"|"+a.Key] = a
	}
	found, err := cp.conditions(ctx, now, book, isFiring)
	if found == nil {
		return err
	}
	errs := []error{err}
	planned, err := cp.plannedDowntime(ctx)
	errs = append(errs, err)
	changed := false
	for _, a := range firing {
		if _, still := found[a.Rule+"|"+a.Key]; still && on(a) {
			continue
		}
		// A rule switched off ends its alerts quietly, and so does
		// maintenance mode: nothing recovered.
		var to []state.AlertTarget
		if on(a) && !planned[a.Rule+"|"+a.Key] {
			if to, err = cp.alertTargets(ctx, a); err != nil {
				errs = append(errs, err)
				continue
			}
		}
		_, ok, err := cp.store.ResolveAlert(ctx, a.ID, now, to...)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		changed = changed || ok
	}
	for id, a := range found {
		if _, already := isFiring[id]; already || !on(a) {
			continue
		}
		to, err := cp.alertTargets(ctx, a)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		fired, created, err := cp.store.FireAlert(ctx, a, now, to...)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if created {
			changed = true
			// The AI looks into it at once, so a diagnosis, and maybe a
			// plan, is waiting when someone opens the page.
			if err := cp.store.ReleaseAlert(ctx, fired.ID, cp.investigate(ctx, fired), cp.now()); err != nil {
				errs = append(errs, err)
			}
		}
	}
	if changed {
		cp.sender.wake()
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
	maintained := maintainedHosts(services)
	for _, c := range checks {
		if maintenanceOf(maintained, c).Enabled {
			out[RuleUptimeDown+"|check|"+strconv.FormatInt(c.ID, 10)] = true
		}
	}
	return out, err
}

// conditions finds every rule's conditions that hold now, by rule|key.
// What is already firing keeps firing for as long as its condition holds,
// however long the rule asks it to hold before firing, so that neither a
// restart of dokd nor a longer duration resolves it.
//
// A rule that cannot be looked at does not keep the others from it: its alerts
// stay as they are, and the error is returned beside what was found. Without
// the servers or the services there is nothing to go by, and nothing is found.
func (cp *ControlPlane) conditions(ctx context.Context, now time.Time, book ruleBook, firing map[string]state.Alert) (map[string]state.Alert, error) {
	out := map[string]state.Alert{}
	add := func(a state.Alert) { out[a.Rule+"|"+a.Key] = a }
	current, unknown := map[string]bool{}, map[string]bool{}
	defer cp.alerts.forgetOthers(current, unknown)
	var errs []error
	missed := func(err error, rules ...string) {
		if err == nil {
			return
		}
		errs = append(errs, err)
		for _, r := range rules {
			unknown[r] = true
		}
	}
	lasted := func(rule, key string, d time.Duration) bool {
		id := rule + "|" + key
		long := cp.alerts.held(now, current, id, d)
		_, already := firing[id]
		return long || already
	}

	holes, err := cp.criticalHoles(ctx)
	missed(err, RuleImageHoles)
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
			if ahead := time.Duration(n.ClockAheadSeconds) * time.Second; ahead != 0 && lasted(RuleClockOff, n.ID, book.rule(RuleClockOff, "").wait()) {
				add(state.Alert{Rule: RuleClockOff, Key: n.ID, NodeID: n.ID, Subject: "server " + nodeName[n.ID],
					Message: fmt.Sprintf("The clock of server %s is %s. Sign-ins, certificates and the times in logs go by it. Turn on time synchronization on that server.",
						nodeName[n.ID], clockText(ahead))})
			}
			continue
		}
		since := n.EnrolledAt
		if n.LastSeen != nil {
			since = *n.LastSeen
		}
		grace := book.rule(RuleNodeOffline, "").wait()
		_, already := firing[RuleNodeOffline+"|"+n.ID]
		if lasted(RuleNodeOffline, n.ID, grace) && (already || now.Sub(since) >= grace) {
			add(state.Alert{Rule: RuleNodeOffline, Key: n.ID, NodeID: n.ID, Subject: "server " + nodeName[n.ID],
				Message: fmt.Sprintf("Server %s has not been connected since %s.", nodeName[n.ID], since.UTC().Format(time.RFC3339))})
		}
	}

	samples, err := cp.store.RecentNodeSamples(ctx, now.Add(-5*time.Minute))
	missed(err, RuleDiskFull, RuleCPUHigh)
	disk := book.rule(RuleDiskFull, "")
	for id, s := range samples {
		if s.DiskTotal > 0 && 100*float64(s.DiskUsed)/float64(s.DiskTotal) > float64(disk.number()) &&
			lasted(RuleDiskFull, id, disk.wait()) {
			add(state.Alert{Rule: RuleDiskFull, Key: id, NodeID: id, Subject: "server " + nodeName[id],
				Message: fmt.Sprintf("Server %s's disk is %.0f%% full: %s of %s used.", nodeName[id],
					100*float64(s.DiskUsed)/float64(s.DiskTotal), bytesText(s.DiskUsed), bytesText(s.DiskTotal))})
		}
	}

	missed(cp.uptimeConditions(ctx, now, book, lasted, add), RuleUptimeDown, RuleCertExpiring)
	missed(cp.secretStoreConditions(ctx, now, book, add), RuleSecretsStale)
	missed(cp.failoverConditions(ctx, book, lasted, add), RuleNoSecondCopy)
	missed(cp.cpBackupConditions(ctx, now, lasted, add), RuleCPBackup)

	services, err := cp.store.ListServices(ctx, "", "")
	if err != nil {
		return nil, err
	}
	byWorkload := map[string]state.Service{}
	// heard is a server that is connected and has reported since dokd
	// started; what runs on any other is not known.
	heard := func(node string) bool { return connected[node] && !cp.reports.at(node).IsZero() }
	for _, svc := range services {
		about := func(rule, msg string) state.Alert {
			return state.Alert{Rule: rule, Key: svc.ID, Subject: svc.Label(), Project: svc.Project,
				Environment: svc.Environment, Service: svc.Name, NodeID: svc.NodeID, Message: msg}
		}

		// Down: a replica's node is connected and reports its container
		// stopped or failed.
		down := false
		troubled := map[string]bool{} // rules a replica already set off
		for _, p := range svc.Placements() {
			rep := svc.AsReplica(p.Ordinal, p.NodeID)
			byWorkload[rep.WorkloadName()] = svc
			// Maintenance mode is expected downtime.
			if p.NodeID == "" || svc.Spec.Image == "" || !heard(p.NodeID) || svc.Maintaining() {
				continue
			}
			ws := cp.reports.workloads(p.NodeID)[rep.WorkloadName()]
			trouble := ws.GetTrouble()
			said := map[string]*Trouble{}
			if trouble != nil {
				said[RuleOutOfMemory] = memoryTrouble(trouble, svc.Spec.MemoryBytes, svc.Label())
				said[RuleNotAnswering] = silentTrouble(trouble, svc.Label())
			}
			for rule, t := range said {
				if t == nil || troubled[rule] || !t.Ongoing && now.Sub(t.At) > troubleOver {
					continue
				}
				troubled[rule] = true
				a := about(rule, t.Text)
				a.NodeID = p.NodeID
				add(a)
			}
			// One that runs once is not meant to run; that it failed is its
			// deploy's to tell.
			if down || svc.Spec.Once != nil {
				continue
			}
			st := ws.GetState()
			// One tried again between crashes is not up yet.
			looping := trouble.GetRetryAt() != 0
			if (looping || st == agentv1.WorkloadState_WORKLOAD_STATE_FAILED || st == agentv1.WorkloadState_WORKLOAD_STATE_STOPPED) &&
				lasted(RuleServiceDown, svc.ID, book.rule(RuleServiceDown, svc.Project).wait()) {
				down = true
				msg := svc.Label() + " is not running"
				if svc.Replicas > 1 {
					msg = fmt.Sprintf("Replica %d of %s, on %s, is not running", p.Ordinal, svc.Label(), p.NodeID)
				}
				if looping {
					msg = strings.TrimSuffix(troubleOf(trouble, svc.Spec.MemoryBytes, svc.Label(), now).Text, ".")
				} else if m := ws.GetMessage(); m != "" {
					msg += ": " + m
				}
				a := about(RuleServiceDown, msg+".")
				a.NodeID = p.NodeID
				add(a)
			}
		}

		// An alert about a server not heard from stays: the service is not
		// known to be back.
		if a, ok := firing[RuleServiceDown+"|"+svc.ID]; ok && !down && svc.Spec.Image != "" && !svc.Maintaining() && !heard(a.NodeID) &&
			slices.ContainsFunc(svc.Placements(), func(p state.ReplicaNode) bool { return p.NodeID == a.NodeID }) {
			add(a)
		}

		// Deploy failed: the newest deploy that was not an automatic
		// rollback.
		if d, ok, err := cp.newestOwnDeploy(ctx, svc); err != nil {
			missed(err, RuleDeployFailed)
		} else if ok && d.Status == state.DeployFailed {
			msg := fmt.Sprintf("Deploy #%d of %s failed", d.Number, svc.Label())
			if d.Message != "" {
				msg += ": " + d.Message
			}
			if svc.Deploy.Automatic && svc.Deploy.Number > d.Number {
				msg += fmt.Sprintf(". DokForge rolled back to deploy #%d", svc.Deploy.RollbackOf)
			}
			add(about(RuleDeployFailed, msg+"."))
		}
		// A build that failed makes no deploy, and the service runs what it
		// ran before.
		if svc.Build.Status == state.BuildFailed {
			msg := fmt.Sprintf("Build #%d of %s failed", svc.Build.Number, svc.Label())
			if svc.Build.Message != "" {
				msg += ": " + strings.TrimSuffix(svc.Build.Message, ".")
			}
			add(about(RuleDeployFailed, msg+"."))
		}
		// The next try is under way: whether it is fixed is not known yet.
		if a, ok := firing[RuleDeployFailed+"|"+svc.ID]; ok && (svc.Deploy.Status == state.DeployPending ||
			slices.Contains([]state.BuildStatus{state.BuildWaiting, state.BuildQueued, state.BuildRunning}, svc.Build.Status)) {
			add(a)
		}

		if n := holes[scanKey{svc.Project, svc.Environment, svc.Name}]; n > 0 {
			add(about(RuleImageHoles, fmt.Sprintf("The image of %s has %s that %s a fix.", svc.Label(), count(n, "critical hole"), haveOrHas(n))))
		}

		// Backup failed: the newest of a database, or of volumes that are
		// backed up.
		if svc.Database != nil || svc.VolumeBackup != nil {
			backups, err := cp.store.ListBackups(ctx, svc.Project, svc.Environment, svc.Name)
			if err != nil {
				missed(err, RuleBackupFailed, RuleDrillFailed, RulePITRBehind)
				continue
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
			if svc.Database == nil {
				continue
			}
			behind := book.rule(RulePITRBehind, svc.Project).wait()
			missed(cp.drillConditions(ctx, svc, backups, behind, func(rule, msg string) { add(about(rule, msg)) }), RuleDrillFailed, RulePITRBehind)
		}
	}

	// Restart loops, memory and CPU, from the last minutes of samples.
	recent, err := cp.store.RecentWorkloadSamples(ctx, now.Add(-max(book.longest(RuleRestartLoop), sampleAge)))
	missed(err, RuleRestartLoop, RuleMemoryHigh, RuleCPUHigh)
	type span struct {
		// counted is the newest sample counted for restarts; last is the
		// newest of all.
		counted, last state.WorkloadSample
		restarts      int
	}
	spans := map[string]*span{}
	for _, s := range recent {
		svc, ok := byWorkload[s.Workload]
		if !ok {
			continue
		}
		sp := spans[s.Workload]
		if sp == nil {
			sp = &span{}
			spans[s.Workload] = sp
		}
		sp.last = s
		if s.At.Before(now.Add(-book.rule(RuleRestartLoop, svc.Project).wait())) {
			continue
		}
		// A count that went down is a new container: count from there.
		if sp.counted.Workload != "" && s.Restarts > sp.counted.Restarts {
			sp.restarts += s.Restarts - sp.counted.Restarts
		}
		sp.counted = s
	}
	for name, sp := range spans {
		svc := byWorkload[name]
		about := func(rule, msg string) state.Alert {
			return state.Alert{Rule: rule, Key: svc.ID, Subject: svc.Label(), Project: svc.Project,
				Environment: svc.Environment, Service: svc.Name, NodeID: svc.NodeID, Message: msg}
		}
		loop := book.rule(RuleRestartLoop, svc.Project)
		if sp.restarts >= loop.number() {
			add(about(RuleRestartLoop, fmt.Sprintf("%s restarted %s in the last %s.", svc.Label(), count(sp.restarts, "time"), periodText(loop.wait()))))
		}
		l := sp.last
		if now.Sub(l.At) > sampleAge {
			continue
		}
		if memory := book.rule(RuleMemoryHigh, svc.Project); l.MemoryLimit > 0 {
			used := 100 * float64(l.MemoryUsed) / float64(l.MemoryLimit)
			if used > float64(memory.number()) && lasted(RuleMemoryHigh, svc.ID, memory.wait()) {
				add(about(RuleMemoryHigh, fmt.Sprintf("%s uses %s of its %s memory limit (%.0f%%).", svc.Label(),
					bytesText(l.MemoryUsed), bytesText(l.MemoryLimit), used)))
			}
		}
		// A sample's CPU is a share of one core: 150 is a core and a half.
		cores, of := float64(svc.Spec.CPUMillis)/1000, "CPU limit"
		if cores == 0 {
			cores, of = float64(samples[l.NodeID].CPUs), "server's CPUs"
		}
		if cpu := book.rule(RuleCPUHigh, svc.Project); cores > 0 {
			used := l.CPU / cores
			over := float64(cpu.number())
			if _, ok := firing[RuleCPUHigh+"|"+svc.ID]; ok {
				// Halved for a threshold too low to have the margin.
				over -= min(cpuClear, over/2)
			}
			if used > over && lasted(RuleCPUHigh, svc.ID, cpu.wait()) {
				add(about(RuleCPUHigh, fmt.Sprintf("%s uses %.0f%% of its %s.", svc.Label(), used, of)))
			}
		}
	}

	missed(cp.errorRates(ctx, now, book, firing, byWorkload, add), RuleErrorRate)

	// Cron jobs whose newest finished run went wrong.
	crons, err := cp.store.CronAlerts(ctx)
	missed(err, RuleCronFailed, RuleCronSkipped)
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

	for id, a := range firing {
		if _, ok := out[id]; !ok && unknown[a.Rule] {
			out[id] = a
		}
	}
	return out, errors.Join(errs...)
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
