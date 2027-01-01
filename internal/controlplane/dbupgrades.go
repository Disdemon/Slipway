package controlplane

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/backup"
	"github.com/Disdemon/DokForge/internal/dbcare"
	"github.com/Disdemon/DokForge/internal/dbdata"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/workload"
)

// Moving a database to a newer version. See docs/adr/0119-database-care.md.

const (
	careTick = 5 * time.Second
	// helperStart is how long the newer version may take to run.
	helperStart = 15 * time.Minute
	// careOrder is how long a command that copies no data may take.
	careOrder = 5 * time.Minute
	// stuckWait is how long after the older version did not start it is tried
	// again.
	stuckWait = 5 * time.Minute
	// countWait is how long counting may take.
	countWait = 30 * time.Minute
)

// careMemory is what dokd remembers of the databases it looks after: the
// copies that run. A restart ends them, and undoes what they were for.
type careMemory struct {
	mu   sync.Mutex
	jobs map[string]context.CancelFunc
	kick chan struct{}
	// again is when something that did not work is tried again, and how long
	// it waited.
	again map[string]retry
	// run replaces running a command in a service's container, in tests.
	run func(ctx context.Context, service string, c dbcare.Command) (string, int, error)
}

type retry struct {
	at   time.Time
	wait time.Duration
}

// due reports whether to try something again that did not work: after wait,
// and each time twice as long, up to an hour.
func (m *careMemory) due(key string, now time.Time, wait time.Duration) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, known := m.again[key]
	if known && now.Before(r.at) {
		return false
	}
	if known {
		wait = min(2*r.wait, time.Hour)
	}
	if m.again == nil {
		m.again = map[string]retry{}
	}
	m.again[key] = retry{now.Add(wait), wait}
	return known
}

// waiting reports whether the next try of something is not yet.
func (m *careMemory) waiting(key string, now time.Time) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return now.Before(m.again[key].at)
}

func (m *careMemory) settled(key string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.again, key)
}

// begin takes a job, unless somebody has it.
func (m *careMemory) begin(key string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.jobs[key] != nil {
		return false
	}
	if m.jobs == nil {
		m.jobs = map[string]context.CancelFunc{}
	}
	m.jobs[key] = func() {}
	return true
}

func (m *careMemory) wake() {
	m.mu.Lock()
	kick := m.kick
	m.mu.Unlock()
	select {
	case kick <- struct{}{}:
	default:
	}
}

func jobOf(svc state.Service, u state.Upgrade) string { return fmt.Sprintf("%s/%d", svc.ID, u.Number) }

func (m *careMemory) running(key string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.jobs[key] != nil
}

func (m *careMemory) end(key string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if cancel := m.jobs[key]; cancel != nil {
		cancel()
		delete(m.jobs, key)
	}
}

// tellService runs a command in a service's container and returns what it
// printed and its exit code.
func (cp *ControlPlane) tellService(ctx context.Context, svc state.Service, name string, c dbcare.Command, wait time.Duration) (string, int, error) {
	if cp.care.run != nil {
		return cp.care.run(ctx, name, c)
	}
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	var out []byte
	code, err := cp.stream(ctx, svc.Project, svc.Environment, name, c.Args, strings.NewReader(c.Input), writeFunc(func(p []byte) (int, error) {
		if out = append(out, p...); len(out) > 256<<10 {
			out = append([]byte(nil), out[len(out)-128<<10:]...)
		}
		return len(p), nil
	}))
	if err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		err = unavailableError{"the database took too long to answer"}
	}
	return string(out), code, err
}

// tellDatabase is tellService for a command the database has to take.
func (cp *ControlPlane) tellDatabase(ctx context.Context, svc state.Service, c dbcare.Command) (string, error) {
	out, code, err := cp.tellService(ctx, svc, svc.Name, c, careOrder)
	if err != nil {
		return "", err
	}
	if code != 0 {
		return "", &conflictMessage{cmp.Or(hideSecrets(lastLine(out), svc), fmt.Sprintf("the database refused, with exit code %d", code))}
	}
	return out, nil
}

func hideSecrets(s string, svc state.Service) string {
	for _, secret := range svc.Secrets {
		if len(secret) > 3 {
			s = strings.ReplaceAll(s, secret, "…")
		}
	}
	return s
}

// UpgradeDatabase begins moving a database to a newer version, or practises it.
func (cp *ControlPlane) UpgradeDatabase(ctx context.Context, project, env, name, to string, practice bool) (ServiceView, error) {
	svc, err := cp.store.GetService(ctx, project, env, name)
	if err != nil {
		return ServiceView{}, storeErr(err)
	}
	if err := cp.roomForCopy(ctx, svc); err != nil {
		return ServiceView{}, err
	}
	svc, change, err := cp.store.StartUpgrade(ctx, project, env, name, to, practice, cp.now())
	if err != nil {
		return ServiceView{}, storeErr(err)
	}
	cp.upgradeChanged(svc, change)
	cp.log.Info("moving a database to a newer version", "service", svc.Label(), "to", to, "practice", practice)
	return cp.view(svc, cp.reports.workloads(svc.NodeID)), nil
}

// roomForCopy refuses when the server's disk has no room for a second copy of
// a database's data: a full disk would stop the database itself.
func (cp *ControlPlane) roomForCopy(ctx context.Context, svc state.Service) error {
	if svc.Database == nil || !dbcare.CanUpgrade(svc.Database.Engine) || svc.NodeID == "" {
		return nil // StartUpgrade says why
	}
	all, err := cp.store.NodeCapacities(ctx)
	if err != nil {
		return err
	}
	node := all[svc.NodeID]
	if node.DiskTotal == 0 {
		return nil // not known
	}
	size, err := cp.databaseSize(ctx, svc)
	if err != nil {
		return err
	}
	if need, free := size+size/4+1<<30, node.DiskTotal-node.DiskUsed; need > free {
		return &conflictMessage{fmt.Sprintf("the server needs about %s free for a second copy of the data, and has %s; make room first", bytesText(need), bytesText(max(free, 0)))}
	}
	return nil
}

func (cp *ControlPlane) databaseSize(ctx context.Context, svc state.Service) (int64, error) {
	run := func(ctx context.Context, command []string, input string) (string, error) {
		out, _, err := cp.tellService(ctx, svc, svc.Name, dbcare.Command{Args: command, Input: input}, dataWait)
		return out, err
	}
	health, err := dbdata.ReadHealth(ctx, run, svc.Database.Engine)
	if err != nil {
		return 0, dataErr(err)
	}
	if health.Bytes == nil {
		return 0, nil
	}
	return *health.Bytes, nil
}

func (cp *ControlPlane) upgradeChanged(svc state.Service, change state.Change) {
	cp.changed(svc, change)
	cp.emit(EventService, svc.Project, svc.Environment, "")
	cp.care.wake()
}

// CancelDatabaseUpgrade stops an upgrade that has not switched yet. The database goes
// on as it was.
func (cp *ControlPlane) CancelDatabaseUpgrade(ctx context.Context, project, env, name string) (ServiceView, error) {
	svc, err := cp.store.GetService(ctx, project, env, name)
	if err != nil {
		return ServiceView{}, storeErr(err)
	}
	u := svc.ActiveUpgrade()
	if u == nil {
		return ServiceView{}, &conflictMessage{name + " is not being moved to another version"}
	}
	if u.Status != state.UpgradeStarting && u.Status != state.UpgradeCopying {
		return ServiceView{}, &conflictMessage{"it is too late to cancel: the database is switching already"}
	}
	change, done, err := cp.store.StepUpgrade(ctx, svc.ID, u.Number, u.Status, state.UpgradeStep{To: state.UpgradeUndoing, Message: "You cancelled it."}, cp.now())
	if err != nil {
		return ServiceView{}, storeErr(err)
	}
	if !done {
		return ServiceView{}, &conflictMessage{"it went on to the next step just now; look again"}
	}
	cp.care.end(jobOf(svc, *u))
	cp.upgradeChanged(svc, change)
	return cp.GetService(ctx, project, env, name)
}

// ReturnDatabaseUpgrade has a database go back to the version and the data it had
// before its last upgrade.
func (cp *ControlPlane) ReturnDatabaseUpgrade(ctx context.Context, project, env, name string) (ServiceView, error) {
	return cp.upgradeDo(ctx, "going back to the older version", func() (state.Service, state.Change, error) {
		return cp.store.ReturnUpgrade(ctx, project, env, name, cp.now())
	})
}

// CleanDatabaseUpgrade deletes the data that upgrades left behind.
func (cp *ControlPlane) CleanDatabaseUpgrade(ctx context.Context, project, env, name string) (ServiceView, error) {
	return cp.upgradeDo(ctx, "deleting the data an upgrade left", func() (state.Service, state.Change, error) {
		return cp.store.CleanUpgrade(ctx, project, env, name, cp.now())
	})
}

func (cp *ControlPlane) upgradeDo(_ context.Context, what string, do func() (state.Service, state.Change, error)) (ServiceView, error) {
	svc, change, err := do()
	if err != nil {
		return ServiceView{}, storeErr(err)
	}
	cp.upgradeChanged(svc, change)
	cp.log.Info(what, "service", svc.Label())
	return cp.view(svc, cp.reports.workloads(svc.NodeID)), nil
}

func (cp *ControlPlane) careLoop(ctx context.Context) {
	kick := make(chan struct{}, 1)
	cp.care.mu.Lock()
	cp.care.kick = kick
	cp.care.mu.Unlock()
	tick := time.NewTicker(careTick)
	defer tick.Stop()
	for {
		if err := cp.sweepCare(ctx); err != nil && ctx.Err() == nil {
			cp.log.Error("look after databases", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-kick:
		}
	}
}

func (cp *ControlPlane) sweepCare(ctx context.Context) error {
	due, err := cp.store.PasswordsDue(ctx)
	if err != nil {
		return err
	}
	for _, svc := range due {
		if err := cp.settlePassword(ctx, svc); err != nil && ctx.Err() == nil {
			cp.log.Warn("give a restored database its password", "service", svc.Label(), "err", err)
		}
	}
	if err := cp.sweepPending(ctx); err != nil {
		return err
	}
	services, err := cp.store.Upgrading(ctx, "")
	if err != nil {
		return err
	}
	for _, svc := range services {
		for _, u := range svc.Upgrades {
			if err := cp.tendUpgrade(ctx, svc, u); err != nil && ctx.Err() == nil {
				cp.log.Warn("move a database to a newer version", "service", svc.Label(), "status", u.Status, "err", err)
			}
		}
	}
	return nil
}

// upgradeState gives a node its part in upgrades: to say when nothing uses a
// volume any more, and to delete what is left over.
func (cp *ControlPlane) upgradeState(ctx context.Context, doc *agentv1.DesiredState) error {
	services, err := cp.store.Upgrading(ctx, doc.GetNodeId())
	if err != nil {
		return err
	}
	for _, svc := range services {
		for _, u := range svc.Upgrades {
			step, volumes, ok := upgradeStep(svc, u)
			if !ok || u.NodeID != doc.GetNodeId() {
				continue
			}
			mv := &agentv1.Move{Workload: svc.HelperWorkload(u), Number: uint64(u.Number), Id: u.ID, Step: step, ServiceId: u.HelperID}
			for _, v := range volumes {
				mv.Volumes = append(mv.Volumes, &agentv1.BackupVolume{Name: v, Volume: workload.DockerVolumeName(v)})
			}
			doc.Moves = append(doc.Moves, mv)
		}
	}
	return nil
}

func upgradeStep(svc state.Service, u state.Upgrade) (agentv1.MoveStep, []string, bool) {
	switch {
	case u.Status == state.UpgradeSwitching && !svc.OnUpgraded(u):
		return agentv1.MoveStep_MOVE_STEP_RELEASE, svc.HelperVolumes(u), true
	case !u.Status.Active() && u.Cleanup == state.CopyDeleting:
		return agentv1.MoveStep_MOVE_STEP_CLEANUP, svc.LeftVolumes(u), true
	}
	return 0, nil, false
}

func (cp *ControlPlane) upgradeReport(svc state.Service, u state.Upgrade) *agentv1.MoveStatus {
	step, _, _ := upgradeStep(svc, u)
	for _, st := range cp.reports.moves(u.NodeID) {
		if st.GetWorkload() == svc.HelperWorkload(u) && st.GetId() == u.ID && st.GetStep() == step {
			return st
		}
	}
	return nil
}

// tendUpgrade takes an upgrade one step on.
func (cp *ControlPlane) tendUpgrade(ctx context.Context, svc state.Service, u state.Upgrade) error {
	step := func(to state.UpgradeStatus, message, cleanup string) error {
		return cp.stepUpgrade(ctx, svc, u, state.UpgradeStep{To: to, Message: message, Cleanup: cleanup})
	}
	undo := func(why string) error { return step(state.UpgradeUndoing, why, "") }
	running := svc.Deploy.Status == state.DeploySucceeded && up(cp.reports.workloads(svc.NodeID)[svc.WorkloadName()])

	if u.Status.Active() && svc.NodeID == "" {
		// Its server was removed, and the data with it.
		change, err := cp.store.DropUpgradeHelper(ctx, svc.ID, u.Number)
		if err != nil {
			return err
		}
		cp.notify(change)
		return step(state.UpgradeFailed, "Its server was removed.", "")
	}
	stuck := "upgrade/" + jobOf(svc, u)
	if !svc.StuckUpgrade(u) {
		if svc.Deploy.Status == state.DeploySucceeded {
			cp.care.settled(stuck)
		}
	} else if cp.care.due(stuck, cp.now(), stuckWait) {
		// Nobody else may start it meanwhile, and what kept it from starting
		// may be over, such as a full disk.
		after, change, err := cp.store.RetryUpgrade(ctx, svc.ID, u.Number, cp.now())
		if err != nil {
			return err
		}
		cp.upgradeChanged(after, change)
		return nil
	}

	switch u.Status {
	case state.UpgradeStarting:
		helper, err := cp.store.GetService(ctx, svc.Project, svc.Environment, u.Helper)
		if errors.Is(err, state.ErrNotFound) || err == nil && helper.ID != u.HelperID {
			return undo("Its helper service was removed.")
		}
		if err != nil {
			return err
		}
		switch {
		case helper.Deploy.Status == state.DeployFailed:
			return undo("Version " + u.To + " did not start: " + cmp.Or(helper.Deploy.Message, "the server did not say why") + ".")
		case helper.Deploy.Status == state.DeploySucceeded && up(cp.reports.workloads(helper.NodeID)[helper.WorkloadName()]):
			return cp.beginCopy(ctx, svc, u)
		case cp.now().Sub(u.CreatedAt) > helperStart:
			return undo(fmt.Sprintf("Version %s did not start within %d minutes.", u.To, int(helperStart.Minutes())))
		}
		return nil

	case state.UpgradeCopying:
		if !cp.care.running(jobOf(svc, u)) {
			return undo("DokForge started again in the middle of it, so it was stopped.")
		}
		return nil

	case state.UpgradeSwitching:
		if !svc.OnUpgraded(u) {
			change, err := cp.store.DropUpgradeHelper(ctx, svc.ID, u.Number)
			if err != nil {
				return err
			}
			cp.notify(change)
			// Two databases must never run on the same data.
			if cp.upgradeReport(svc, u).GetState() != agentv1.MoveState_MOVE_STATE_DONE {
				return nil
			}
			return cp.takeUpgrade(ctx, svc, u, false)
		}
		switch {
		case svc.Deploy.Status == state.DeployFailed:
			return undo("Version " + u.To + " did not start with the data: " + cmp.Or(svc.Deploy.Message, "the server did not say why") + ".")
		case running:
			return step(state.UpgradeSucceeded, "", state.CopyKept)
		}
		return nil

	case state.UpgradeUndoing:
		change, err := cp.store.DropUpgradeHelper(ctx, svc.ID, u.Number)
		if err != nil {
			return err
		}
		cp.notify(change)
		if svc.OnUpgraded(u) {
			return cp.takeUpgrade(ctx, svc, u, true)
		}
		if !u.Practice && u.CopyingAt != nil {
			if !running {
				return nil
			}
			if _, err := cp.tellDatabase(ctx, svc, dbcare.Resume(svc.Database.Engine)); err != nil {
				return fmt.Errorf("have it take writes again: %w", err)
			}
		}
		return step(state.UpgradeFailed, "", state.CopyDeleting)

	case state.UpgradeReturning:
		switch {
		case svc.OnUpgraded(u) && u.Message == "":
			return cp.takeUpgrade(ctx, svc, u, true)
		case svc.OnUpgraded(u): // the older one did not start
			if !running {
				return nil
			}
			return step(state.UpgradeSucceeded, "", state.CopyKept)
		case svc.Deploy.Status == state.DeployFailed:
			why := "Going back did not work: version " + u.From + " did not start: " + cmp.Or(svc.Deploy.Message, "the server did not say why") + "."
			if err := step(state.UpgradeReturning, why, ""); err != nil {
				return err
			}
			return cp.takeUpgrade(ctx, svc, u, false)
		case running:
			if _, err := cp.tellDatabase(ctx, svc, dbcare.Resume(svc.Database.Engine)); err != nil {
				return fmt.Errorf("have it take writes again: %w", err)
			}
			return step(state.UpgradeReturned, "", state.CopyKept)
		}
		return nil
	}

	// It is over.
	if u.PITR != nil && svc.NodeID != "" {
		if err := cp.freshLog(ctx, svc, u); err != nil {
			return err
		}
	}
	if u.Cleanup != state.CopyDeleting {
		return nil
	}
	failure := ""
	switch st := cp.upgradeReport(svc, u); st.GetState() {
	case agentv1.MoveState_MOVE_STATE_DONE:
	case agentv1.MoveState_MOVE_STATE_FAILED:
		failure = orUnknown(st.GetMessage())
	default:
		return nil
	}
	change, err := cp.store.UpgradeCleaned(ctx, svc.ID, u.Number, failure)
	if err != nil {
		return err
	}
	cp.changed(svc, change)
	return nil
}

func (cp *ControlPlane) stepUpgrade(ctx context.Context, svc state.Service, u state.Upgrade, st state.UpgradeStep) error {
	change, done, err := cp.store.StepUpgrade(ctx, svc.ID, u.Number, u.Status, st, cp.now())
	if err != nil || !done {
		return err
	}
	cp.log.Info("moving a database to a newer version", "service", svc.Label(), "to", u.To, "practice", u.Practice, "status", st.To, "message", st.Message)
	if !st.To.Active() {
		action := "database.upgrade_done"
		if u.Practice {
			action = "database.practice_done"
		}
		cp.auditSystem(ctx, action, svc.Project, svc.Environment, svc.Name, map[string]any{
			"from": u.From, "to": u.To, "result": string(st.To), "message": cmp.Or(st.Message, u.Message)})
	}
	cp.upgradeChanged(svc, change)
	return nil
}

func (cp *ControlPlane) takeUpgrade(ctx context.Context, svc state.Service, u state.Upgrade, back bool) error {
	after, change, err := cp.store.TakeUpgrade(ctx, svc.ID, u.Number, back, cp.now())
	if err != nil {
		return err
	}
	cp.upgradeChanged(after, change)
	return nil
}

// beginCopy starts the copy, once the newer version runs. What is recorded
// first is that writes may be paused, so that they are resumed whatever
// happens.
func (cp *ControlPlane) beginCopy(ctx context.Context, svc state.Service, u state.Upgrade) error {
	key := jobOf(svc, u)
	job, cancel := context.WithTimeout(context.WithoutCancel(ctx), copyTimeout)
	cp.care.mu.Lock()
	if cp.care.jobs == nil {
		cp.care.jobs = map[string]context.CancelFunc{}
	}
	cp.care.jobs[key] = cancel
	cp.care.mu.Unlock()
	if err := cp.stepUpgrade(ctx, svc, u, state.UpgradeStep{To: state.UpgradeCopying}); err != nil {
		cp.care.end(key)
		return err
	}
	u.Status = state.UpgradeCopying
	work := func() {
		defer cp.care.end(key)
		counts, err := cp.copyForUpgrade(job, svc, u)
		if errors.Is(job.Err(), context.Canceled) {
			return // somebody cancelled it, which is recorded
		}
		done, cancel := context.WithTimeout(context.WithoutCancel(job), time.Minute)
		defer cancel()
		st := state.UpgradeStep{To: state.UpgradeSwitching}
		switch {
		case err != nil:
			st = state.UpgradeStep{To: state.UpgradeUndoing, Message: sentence(err)}
		case u.Practice:
			change, err := cp.store.DropUpgradeHelper(done, svc.ID, u.Number)
			if err != nil {
				cp.log.Warn("remove the helper of a practice", "service", svc.Label(), "err", err)
			}
			cp.notify(change)
			st = state.UpgradeStep{To: state.UpgradeSucceeded, Cleanup: state.CopyDeleting}
		}
		if counts != nil {
			st.Counted, st.Objects, st.Rows = true, int64(counts.GetObjects()), int64(counts.GetRows())
		}
		if err := cp.stepUpgrade(done, svc, u, st); err != nil {
			cp.log.Error("record a copy to a newer version", "service", svc.Label(), "err", err)
		}
	}
	if cp.care.run != nil {
		work()
	} else {
		go work()
	}
	return nil
}

// copyForUpgrade copies all the data into the helper and compares the two.
// Unless it is a practice, the database refuses writes from here on.
func (cp *ControlPlane) copyForUpgrade(ctx context.Context, svc state.Service, u state.Upgrade) (*agentv1.BackupCounts, error) {
	engine := svc.Database.Engine
	writes := ""
	if !u.Practice {
		out, err := cp.tellDatabase(ctx, svc, dbcare.Pause(engine))
		if err != nil {
			return nil, fmt.Errorf("the database could not be told to pause writes: %w", err)
		}
		writes = dbcare.ParseWrites(out)
	}
	out, code, err := cp.tellService(ctx, svc, u.Helper, dbcare.Copy(engine, svc.PrivateHost(), svc.Database.Port()), copyTimeout)
	said := hideSecrets(tail(out, 6), svc)
	switch {
	case err != nil:
		return nil, fmt.Errorf("the copying broke off: %w", err)
	case code == dbcare.Unread:
		return nil, fmt.Errorf("the data could not be read: %s", cmp.Or(said, "it gave no reason"))
	case code == dbcare.Unwritten:
		return nil, fmt.Errorf("the data did not get into version %s: %s", u.To, cmp.Or(said, "it gave no reason"))
	case code != 0:
		return nil, fmt.Errorf("the copying ended with code %d: %s", code, cmp.Or(said, "it gave no reason"))
	}
	there, err := cp.countIn(ctx, svc, u.Helper)
	if err != nil {
		return nil, fmt.Errorf("the copy could not be counted: %w", err)
	}
	here, err := cp.countIn(ctx, svc, svc.Name)
	if err != nil {
		return nil, fmt.Errorf("the database could not be counted: %w", err)
	}
	// Redis lets go of keys whose time is over while they are copied.
	if err := backup.SameCounts(engine, here, there, !u.Practice && engine != state.EngineRedis); err != nil {
		return there, err
	}
	if !u.Practice {
		out, err := cp.tellDatabase(ctx, svc, dbcare.Writes(engine))
		if err != nil {
			return there, fmt.Errorf("the database could not be asked whether anything was written: %w", err)
		}
		if now := dbcare.ParseWrites(out); now != writes || now == "" {
			return there, errors.New("something was written to the database although writes were paused, so the copy may lack it. An app may insist on writing: stop it for the move, or try again")
		}
	}
	return there, nil
}

func (cp *ControlPlane) countIn(ctx context.Context, svc state.Service, name string) (*agentv1.BackupCounts, error) {
	command, input, ok := backup.CountCommand(svc.Database.Engine)
	if !ok {
		return nil, errors.New("DokForge cannot count it")
	}
	out, code, err := cp.tellService(ctx, svc, name, dbcare.Command{Args: command, Input: input}, countWait)
	if err != nil {
		return nil, err
	}
	if code != 0 {
		return nil, errors.New(cmp.Or(hideSecrets(lastLine(out), svc), fmt.Sprintf("it ended with exit code %d", code)))
	}
	return backup.ParseCounts(out)
}

// freshLog has point-in-time recovery begin again after an upgrade. The log
// and the base backups of the data before are of no use to the data now, and
// their files would have the same names. After one that failed it is still
// the data it was, whose past stays; only the log has a gap, so the next base
// backup is made at once.
func (cp *ControlPlane) freshLog(ctx context.Context, svc state.Service, u state.Upgrade) error {
	if u.Status == state.UpgradeFailed {
		change, err := cp.store.LogAfresh(ctx, svc.ID, u.Number, true, cp.now())
		if err != nil {
			return err
		}
		cp.changed(svc, change)
		_, err = cp.queueBackup(ctx, svc.Project, svc.Environment, svc.Name,
			state.BackupRequest{Kind: state.KindBase, Trigger: state.BackupSchedule})
		return err
	}
	keys, err := cp.store.UpgradeLog(ctx, svc.ID)
	if err != nil {
		return err
	}
	storage, err := cp.store.BackupStorage(ctx)
	if err != nil && !errors.Is(err, state.ErrNotFound) {
		return err
	}
	if err == nil {
		client := cp.bucket(storage)
		for _, k := range keys {
			if err := client.Delete(ctx, storage.Prefix+k); err != nil {
				return fmt.Errorf("delete %s: %w", k, err)
			}
		}
	}
	change, err := cp.store.LogAfresh(ctx, svc.ID, u.Number, false, cp.now())
	if err != nil {
		return err
	}
	cp.changed(svc, change)
	return nil
}

// UpgradeChoice is what a database can be moved to.
type UpgradeChoice struct {
	// Versions are the newer ones, the newest first. Empty when there are
	// none, or Docker Hub does not say.
	Versions []string `json:"versions"`
	// Cannot says why it cannot move now; empty when it can.
	Cannot string `json:"cannot,omitempty"`
	// Practised are the versions whose practice counts still.
	Practised []string `json:"practised"`
}

// UpgradeChoice says which newer versions a database can move to.
func (cp *ControlPlane) UpgradeChoice(ctx context.Context, project, env, name string) (UpgradeChoice, error) {
	out := UpgradeChoice{Versions: []string{}, Practised: []string{}}
	svc, err := cp.store.GetService(ctx, project, env, name)
	if err != nil {
		return out, storeErr(err)
	}
	if svc.Database == nil {
		return out, invalidArg("%s is not a database", name)
	}
	out.Cannot = svc.CannotUpgrade()
	if !dbcare.CanUpgrade(svc.Database.Engine) {
		return out, nil
	}
	if out.Practised, err = cp.store.PractisedVersions(ctx, svc.ID, svc.Database.Version, cp.now()); err != nil {
		return out, err
	}
	image, _, _ := strings.Cut(svc.Database.Image(), ":")
	tags, err := cp.ImageTags(ctx, image)
	if err != nil {
		cp.log.Info("look up versions of a database", "image", image, "err", err)
		return out, nil
	}
	out.Versions = svc.Database.NewerVersions(tags.Results)
	return out, nil
}
