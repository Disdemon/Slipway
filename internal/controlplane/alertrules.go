package controlplane

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/Disdemon/DokForge/internal/state"
)

// The built-in alert rules and what can be tuned about each: see
// docs/adr/0054-telegram-and-alert-thresholds.md.

// Rule IDs. The uptime and restore drill ones are with their checks.
const (
	RuleServiceDown  = "service_down"
	RuleDeployFailed = "deploy_failed"
	RuleRestartLoop  = "restart_loop"
	RuleNodeOffline  = "node_offline"
	RuleDiskFull     = "disk_full"
	RuleClockOff     = "clock_off"
	RuleMemoryHigh   = "memory_high"
	RuleCPUHigh      = "cpu_high"
	RuleBackupFailed = "backup_failed"
	// RuleCPBackup is about the backups of DokForge itself.
	RuleCPBackup     = "control_plane_backup"
	RuleCronFailed   = "cron_failed"
	RuleCronSkipped  = "cron_skipped"
	RuleOutOfMemory  = "out_of_memory"
	RuleNotAnswering = "not_answering"
	RuleErrorRate    = "error_rate"
	RuleImageHoles   = "image_holes"
	RuleSecretsStale = "secrets_stale"
	RuleNoSecondCopy = "no_second_copy"
	// RuleUpdate is news rather than trouble: it is sent once for each new
	// release, never stored and never resolved. See tellOfRelease.
	RuleUpdate = "update_available"
)

// What a rule is about. A project can tune the rules about its services,
// not the ones about servers, which projects share.
const (
	ScopeProject = "project"
	ScopeServer  = "server"
)

// Where a rule's value comes from.
const (
	FromDefault = "default"
	FromGlobal  = "global"
	FromProject = "project"
)

// thresholdRange is a rule's number and what it may be.
type thresholdRange struct {
	unit          string // percent, restarts or days
	def, min, max int
}

// holdRange is how long a rule's condition must hold, and what that may be.
type holdRange struct {
	def, min, max time.Duration
}

// maxHold is the longest a condition can be asked to hold.
const maxHold = 24 * time.Hour

// maxRestartWindow bounds the restart loop's window: every check loads that
// much of every service's samples, so one project's setting costs them all.
const maxRestartWindow = time.Hour

// maxErrorWindow does the same for the requests an error rate is taken over.
const maxErrorWindow = time.Hour

// AlertRule is one of the built-in rules, with the values in effect.
type AlertRule struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Enabled     bool   `json:"enabled"`
	Scope       string `json:"scope"`
	EnabledFrom string `json:"enabled_from"`
	// Threshold is nil for rules that have no number to tune.
	Threshold     *int   `json:"threshold,omitempty"`
	Unit          string `json:"unit,omitempty"`
	ThresholdFrom string `json:"threshold_from,omitempty"`
	// ForSeconds is how long the condition must hold, nil for rules that
	// fire on an event. For a restart loop and an error rate it is the
	// window restarts or requests are counted over.
	ForSeconds *int   `json:"for_seconds,omitempty"`
	ForFrom    string `json:"for_from,omitempty"`

	limit    *thresholdRange
	hold     *holdRange
	describe func(limit int, hold time.Duration) string
}

func text(s string) func(int, time.Duration) string {
	return func(int, time.Duration) string { return s }
}

func percentRule(def int) *thresholdRange {
	return &thresholdRange{unit: "percent", def: def, min: 1, max: 99}
}

// after writes " for 2 minutes", or nothing when a condition need not hold.
func after(d time.Duration) string {
	if d <= 0 {
		return ""
	}
	return " for " + periodText(d)
}

// periodText writes a duration for people: 90 seconds, 2 minutes, 1 hour.
func periodText(d time.Duration) string {
	n, unit := int(d/time.Second), "second"
	switch {
	case d > 0 && d%time.Hour == 0:
		n, unit = int(d/time.Hour), "hour"
	case d > 0 && d%time.Minute == 0:
		n, unit = int(d/time.Minute), "minute"
	}
	return count(n, unit)
}

// count writes "1 day" or "3 days".
func count(n int, unit string) string {
	if n != 1 {
		unit += "s"
	}
	return strconv.Itoa(n) + " " + unit
}

// AlertRules are the built-in rules with their built-in values, in the
// order they are shown.
var AlertRules = defaultRules([]AlertRule{
	{ID: RuleServiceDown, Name: "Service down", Scope: ScopeProject,
		hold: &holdRange{def: AlertGrace, max: maxHold},
		describe: func(_ int, d time.Duration) string {
			return "A service's container has stopped or failed" + after(d) + "."
		}},
	{ID: RuleDeployFailed, Name: "Deploy failed", Scope: ScopeProject,
		describe: text("A service's newest build or deploy failed, until one succeeds.")},
	{ID: RuleRestartLoop, Name: "Restart loop", Scope: ScopeProject,
		limit: &thresholdRange{unit: "restarts", def: RestartLoopCount, min: 1, max: 100},
		hold:  &holdRange{def: RestartLoopWindow, min: 2 * time.Minute, max: maxRestartWindow},
		describe: func(n int, d time.Duration) string {
			return fmt.Sprintf("A container restarted %d or more times in %s.", n, periodText(d))
		}},
	{ID: RuleNodeOffline, Name: "Server offline", Scope: ScopeServer,
		hold: &holdRange{def: AlertGrace, max: maxHold},
		describe: func(_ int, d time.Duration) string {
			return "A server's agent has not been connected" + after(d) + "."
		}},
	{ID: RuleDiskFull, Name: "Disk almost full", Scope: ScopeServer,
		limit: percentRule(DiskFull),
		hold:  &holdRange{max: maxHold},
		describe: func(n int, d time.Duration) string {
			return fmt.Sprintf("A server's disk is more than %d%% full%s.", n, after(d))
		}},
	{ID: RuleClockOff, Name: "Wrong clock", Scope: ScopeServer,
		hold: &holdRange{def: 10 * time.Minute, max: maxHold},
		describe: func(_ int, d time.Duration) string {
			return "A server's clock is more than " + periodText(ClockOff) + " off" + after(d) + "."
		}},
	{ID: RuleMemoryHigh, Name: "Memory near limit", Scope: ScopeProject,
		limit: percentRule(MemoryHigh),
		hold:  &holdRange{max: maxHold},
		describe: func(n int, d time.Duration) string {
			return fmt.Sprintf("A service uses more than %d%% of its memory limit%s.", n, after(d))
		}},
	{ID: RuleCPUHigh, Name: "CPU high", Scope: ScopeProject,
		limit: percentRule(CPUHigh),
		hold:  &holdRange{def: CPUHighFor, max: maxHold},
		describe: func(n int, d time.Duration) string {
			return fmt.Sprintf("A service uses more than %d%% of its CPU%s: of its limit, or of its server's CPUs if it has none.", n, after(d))
		}},
	{ID: RuleOutOfMemory, Name: "Out of memory", Scope: ScopeProject,
		describe: text("A service, or part of it, ran out of memory and was stopped. The alert ends after " + periodText(troubleOver) + " without it happening again.")},
	{ID: RuleNotAnswering, Name: "Not answering", Scope: ScopeProject,
		describe: text("A service with a domain or a health check page stopped answering, or was restarted for that. The alert ends after " + periodText(troubleOver) + " without it happening again.")},
	{ID: RuleErrorRate, Name: "Many requests fail", Scope: ScopeProject,
		limit: percentRule(ErrorRate),
		hold:  &holdRange{def: ErrorRateWindow, min: time.Minute, max: maxErrorWindow},
		describe: func(n int, d time.Duration) string {
			return fmt.Sprintf("A service answered more than %d%% of its requests with an error of its own (status 500 to 599) over %s, and at least %d requests came in.",
				n, periodText(d), errorRateRequests)
		}},
	{ID: RuleBackupFailed, Name: "Backup failed", Scope: ScopeProject,
		describe: text("The newest backup of a database, or of a service's volumes, failed, until one succeeds.")},
	{ID: RuleCPBackup, Name: "Control-plane backup failed", Scope: ScopeServer,
		describe: text("The newest backup of DokForge itself failed, or none was made for " + periodText(cpBackupOld) + ", until one succeeds.")},
	{ID: RuleCronFailed, Name: "Cron job failed", Scope: ScopeProject,
		describe: text("A cron job's newest run failed or timed out, and has no retries left, until a run succeeds.")},
	{ID: RuleCronSkipped, Name: "Cron run skipped or missed", Scope: ScopeProject,
		describe: text("A cron job's newest run was skipped because the last one still ran, or missed, until a run finishes.")},
	{ID: RuleUptimeDown, Name: "Site down", Scope: ScopeProject,
		hold: &holdRange{max: maxHold},
		describe: func(_ int, d time.Duration) string {
			s := "An uptime check failed twice in a row from most of the places that run it"
			if d > 0 {
				s += ", and has been down for " + periodText(d)
			}
			return s + "."
		}},
	{ID: RuleCertExpiring, Name: "Certificate expiring", Scope: ScopeProject,
		limit: &thresholdRange{unit: "days", def: int(CertWarning / (24 * time.Hour)), min: 1, max: 90},
		describe: func(n int, _ time.Duration) string {
			return "A site's TLS certificate expires within " + count(n, "day") + ", or has expired."
		}},
	{ID: RuleDrillFailed, Name: "Restore drill failed", Scope: ScopeProject,
		describe: text("A database's newest restore drill failed, until one passes.")},
	{ID: RuleImageHoles, Name: "Critical hole in an image", Scope: ScopeProject,
		describe: text("Image scanning found a critical hole that has a fix in the image a service runs, until the image is renewed or the hole is accepted.")},
	{ID: RuleSecretsStale, Name: "Secrets out of date", Scope: ScopeProject,
		hold: &holdRange{def: 30 * time.Minute, min: 5 * time.Minute, max: maxHold},
		describe: func(_ int, d time.Duration) string {
			return "An environment's secrets could not be read from Infisical for " + periodText(d) + ". Its services keep the last values."
		}},
	{ID: RuleNoSecondCopy, Name: "Database without its second copy", Scope: ScopeProject,
		hold: &holdRange{def: 5 * time.Minute, min: time.Minute, max: maxHold},
		describe: func(_ int, d time.Duration) string {
			return "A database that has a second copy on another server would not have survived the loss of a server for " + periodText(d) + "."
		}},
	{ID: RulePITRBehind, Name: "Point-in-time recovery behind", Scope: ScopeProject,
		hold: &holdRange{def: PITRBehind, min: time.Minute, max: maxHold},
		describe: func(_ int, d time.Duration) string {
			return "A database's write-ahead log has waited " + periodText(d) + " to reach the bucket, or its newest base backup failed."
		}},
	{ID: RuleUpdate, Name: "New version of DokForge", Scope: ScopeServer,
		describe: text("A newer DokForge is out. One message for each version, which says whether it fixes a security problem. Not sent to PagerDuty.")},
})

// defaultRules fills in each rule's built-in values.
func defaultRules(rules []AlertRule) []AlertRule {
	for i := range rules {
		rules[i] = rules[i].with(nil, nil)
	}
	return rules
}

// with returns the rule with what was changed for everyone, and then what a
// project changed, applied over its built-in values. Either may be nil.
func (r AlertRule) with(global, project *state.AlertRuleSetting) AlertRule {
	r.Enabled, r.EnabledFrom = true, FromDefault
	r.Threshold, r.Unit, r.ThresholdFrom = nil, "", ""
	r.ForSeconds, r.ForFrom = nil, ""
	var limit int
	var hold time.Duration
	if r.limit != nil {
		limit, r.Unit, r.ThresholdFrom = r.limit.def, r.limit.unit, FromDefault
	}
	if r.hold != nil {
		hold, r.ForFrom = r.hold.def, FromDefault
	}
	apply := func(s *state.AlertRuleSetting, from string) {
		if s == nil {
			return
		}
		// Switched off for everyone stays off: a project can only switch a
		// rule off.
		if s.Enabled != nil && !*s.Enabled && r.Enabled {
			r.Enabled, r.EnabledFrom = false, from
		}
		if s.Threshold != nil && r.limit != nil {
			limit, r.ThresholdFrom = *s.Threshold, from
		}
		if s.ForSeconds != nil && r.hold != nil {
			hold, r.ForFrom = time.Duration(*s.ForSeconds)*time.Second, from
		}
	}
	apply(global, FromGlobal)
	if r.Scope == ScopeProject {
		apply(project, FromProject)
	}
	if r.limit != nil {
		r.Threshold = &limit
	}
	if r.hold != nil {
		secs := int(hold / time.Second)
		r.ForSeconds = &secs
	}
	r.Description = r.describe(limit, hold)
	return r
}

// number and wait are the rule's values in effect, zero for one it has not.
func (r AlertRule) number() int {
	if r.Threshold == nil {
		return 0
	}
	return *r.Threshold
}

func (r AlertRule) wait() time.Duration {
	if r.ForSeconds == nil {
		return 0
	}
	return time.Duration(*r.ForSeconds) * time.Second
}

func findRule(id string) (AlertRule, bool) {
	i := slices.IndexFunc(AlertRules, func(r AlertRule) bool { return r.ID == id })
	if i < 0 {
		return AlertRule{}, false
	}
	return AlertRules[i], true
}

func knownRule(id string) bool {
	_, ok := findRule(id)
	return ok
}

// ruleBook is what was changed for the rules, read once a check.
type ruleBook struct {
	global   map[string]state.AlertRuleSetting
	projects map[string]map[string]state.AlertRuleSetting
}

// rule returns a rule as it applies to a project; "" is no project, such as
// for a server.
func (b ruleBook) rule(id, project string) AlertRule {
	def, _ := findRule(id)
	var g, p *state.AlertRuleSetting
	if s, ok := b.global[id]; ok {
		g = &s
	}
	if s, ok := b.projects[project][id]; ok {
		p = &s
	}
	return def.with(g, p)
}

// longest is the longest a rule's condition is asked to hold anywhere.
func (b ruleBook) longest(id string) time.Duration {
	d := b.rule(id, "").wait()
	for project := range b.projects {
		d = max(d, b.rule(id, project).wait())
	}
	return d
}

// list returns every rule as it applies to everyone, or, for a project, the
// ones it can tune.
func (b ruleBook) list(project string) []AlertRule {
	out := []AlertRule{}
	for _, r := range AlertRules {
		if project == "" || r.Scope == ScopeProject {
			out = append(out, b.rule(r.ID, project))
		}
	}
	return out
}

func (cp *ControlPlane) ruleBook(ctx context.Context, project string) (ruleBook, error) {
	global, err := cp.store.AlertRules(ctx)
	if err != nil {
		return ruleBook{}, err
	}
	projects, err := cp.store.ProjectAlertRules(ctx, project)
	if err != nil {
		return ruleBook{}, err
	}
	return ruleBook{global: global, projects: projects}, nil
}

// ListAlertRules returns the built-in rules as they apply to everyone.
func (cp *ControlPlane) ListAlertRules(ctx context.Context) ([]AlertRule, error) {
	global, err := cp.store.AlertRules(ctx)
	if err != nil {
		return nil, err
	}
	return ruleBook{global: global}.list(""), nil
}

// ProjectAlertRules returns the rules a project can tune, as they apply to
// it.
func (cp *ControlPlane) ProjectAlertRules(ctx context.Context, project string) ([]AlertRule, error) {
	if err := cp.projectExists(ctx, project); err != nil {
		return nil, err
	}
	book, err := cp.ruleBook(ctx, project)
	if err != nil {
		return nil, err
	}
	return book.list(project), nil
}

func (cp *ControlPlane) projectExists(ctx context.Context, name string) error {
	projects, err := cp.store.ListProjects(ctx)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(projects, func(p state.Project) bool { return p.Name == name }) {
		return fmt.Errorf("%w: project %s does not exist", state.ErrNotFound, name)
	}
	return nil
}

// Optional is a JSON field that may be left out, keeping what is there, or
// be null, going back to the value it would inherit.
type Optional[T any] struct {
	Set   bool
	Value *T
}

// UnmarshalJSON implements json.Unmarshaler.
func (o *Optional[T]) UnmarshalJSON(b []byte) error {
	o.Set = true
	return json.Unmarshal(b, &o.Value)
}

// AlertRulePatch changes a rule, for everyone or for one project.
type AlertRulePatch struct {
	// Enabled switches the rule. For a project, true means only that the
	// project does not switch it off.
	Enabled    *bool         `json:"enabled,omitempty"`
	Threshold  Optional[int] `json:"threshold"`
	ForSeconds Optional[int] `json:"for_seconds"`
}

// check refuses values the rule cannot have.
func (p AlertRulePatch) check(r AlertRule) error {
	if p.Enabled == nil && !p.Threshold.Set && !p.ForSeconds.Set {
		return errors.New("give enabled, threshold or for_seconds")
	}
	if v := p.Threshold.Value; v != nil {
		switch {
		case r.limit == nil:
			return fmt.Errorf("the rule %s has no threshold", r.ID)
		case *v < r.limit.min || *v > r.limit.max:
			return fmt.Errorf("the threshold of %s is from %d to %d %s", r.ID, r.limit.min, r.limit.max, r.limit.unit)
		}
	}
	if v := p.ForSeconds.Value; v != nil {
		if r.hold == nil {
			return fmt.Errorf("the rule %s fires on an event, so it has no duration", r.ID)
		}
		lo, hi := int(r.hold.min/time.Second), int(r.hold.max/time.Second)
		if *v < lo || *v > hi {
			from := "0"
			if lo > 0 {
				from = periodText(r.hold.min)
			}
			return fmt.Errorf("the duration of %s is from %s to %s", r.ID, from, periodText(r.hold.max))
		}
	}
	return nil
}

// over applies the patch to what was already changed.
func (p AlertRulePatch) over(s state.AlertRuleSetting) state.AlertRuleSetting {
	if p.Enabled != nil {
		s.Enabled = p.Enabled
	}
	if p.Threshold.Set {
		s.Threshold = p.Threshold.Value
	}
	if p.ForSeconds.Set {
		s.ForSeconds = p.ForSeconds.Value
	}
	return s
}

func ruleToChange(id string) (AlertRule, error) {
	r, ok := findRule(id)
	if !ok {
		return AlertRule{}, fmt.Errorf("%w: no alert rule %q", state.ErrNotFound, id)
	}
	return r, nil
}

// SetAlertRule changes a rule for everyone. Switching one off resolves its
// alerts at the next check.
func (cp *ControlPlane) SetAlertRule(ctx context.Context, id string, patch AlertRulePatch) (AlertRule, error) {
	def, err := ruleToChange(id)
	if err != nil {
		return AlertRule{}, err
	}
	if err := patch.check(def); err != nil {
		return AlertRule{}, &invalidArgError{err}
	}
	cp.ruleMu.Lock()
	defer cp.ruleMu.Unlock()
	global, err := cp.store.AlertRules(ctx)
	if err != nil {
		return AlertRule{}, err
	}
	s := global[id]
	s.Rule = id
	s = patch.over(s)
	// Switched on with nothing else changed is how a rule starts out.
	if s.Enabled != nil && *s.Enabled && s.Threshold == nil && s.ForSeconds == nil {
		s.Enabled = nil
	}
	if err := cp.store.SetAlertRule(ctx, s); err != nil {
		return AlertRule{}, err
	}
	return def.with(&s, nil), nil
}

// ResetAlertRule puts a rule back to its built-in values, switched on, for
// everyone.
func (cp *ControlPlane) ResetAlertRule(ctx context.Context, id string) (AlertRule, error) {
	def, err := ruleToChange(id)
	if err != nil {
		return AlertRule{}, err
	}
	cp.ruleMu.Lock()
	defer cp.ruleMu.Unlock()
	if err := cp.store.SetAlertRule(ctx, state.AlertRuleSetting{Rule: id}); err != nil {
		return AlertRule{}, err
	}
	return def, nil
}

// SetProjectAlertRule changes a rule for one project.
func (cp *ControlPlane) SetProjectAlertRule(ctx context.Context, project, id string, patch AlertRulePatch) (AlertRule, error) {
	def, err := ruleToChange(id)
	if err != nil {
		return AlertRule{}, err
	}
	if def.Scope != ScopeProject {
		return AlertRule{}, &invalidArgError{fmt.Errorf("the rule %s is about servers, which projects share: change it for everyone", id)}
	}
	if err := patch.check(def); err != nil {
		return AlertRule{}, &invalidArgError{err}
	}
	if err := cp.projectExists(ctx, project); err != nil {
		return AlertRule{}, err
	}
	cp.ruleMu.Lock()
	defer cp.ruleMu.Unlock()
	book, err := cp.ruleBook(ctx, project)
	if err != nil {
		return AlertRule{}, err
	}
	s := book.projects[project][id]
	s.Rule = id
	s = patch.over(s)
	// A project cannot switch a rule on, only leave it as everyone has it.
	if s.Enabled != nil && *s.Enabled {
		s.Enabled = nil
	}
	if err := cp.store.SetProjectAlertRule(ctx, project, s); err != nil {
		return AlertRule{}, err
	}
	return cp.projectRule(ctx, project, id)
}

// ResetProjectAlertRule drops what a project changed for a rule, so it gets
// what everyone gets.
func (cp *ControlPlane) ResetProjectAlertRule(ctx context.Context, project, id string) (AlertRule, error) {
	def, err := ruleToChange(id)
	if err != nil {
		return AlertRule{}, err
	}
	if def.Scope != ScopeProject {
		return AlertRule{}, &invalidArgError{fmt.Errorf("the rule %s is about servers, which projects share", id)}
	}
	cp.ruleMu.Lock()
	defer cp.ruleMu.Unlock()
	if err := cp.store.SetProjectAlertRule(ctx, project, state.AlertRuleSetting{Rule: id}); err != nil {
		return AlertRule{}, err
	}
	return cp.projectRule(ctx, project, id)
}

func (cp *ControlPlane) projectRule(ctx context.Context, project, id string) (AlertRule, error) {
	book, err := cp.ruleBook(ctx, project)
	if err != nil {
		return AlertRule{}, err
	}
	return book.rule(id, project), nil
}
