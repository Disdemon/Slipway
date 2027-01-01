package controlplane

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Disdemon/DokForge/internal/backup"
	"github.com/Disdemon/DokForge/internal/state"
)

// Copying a database from another server. See docs/adr/0104-moving-in.md.

const (
	copyTimeout = 6 * time.Hour
	// copyOutput is how much of what the tools say is kept: its end.
	copyOutput = 16 << 10
)

// How a DataCopy is doing.
const (
	CopyRunning   = "running"
	CopySucceeded = "succeeded"
	CopyFailed    = "failed"
)

// DataCopy is a service's last copy from elsewhere. dokd keeps it in memory,
// and after a restart looks it up in the audit log: nobody knows then how one
// ended that was running.
type DataCopy struct {
	// Status is running, succeeded or failed; empty is that there was none.
	Status     string     `json:"status,omitempty"`
	From       string     `json:"from,omitempty"`
	StartedAt  *time.Time `json:"started_at,omitempty"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
	// Message says why it failed, or what did not come along.
	Message string `json:"message,omitempty"`
	// Old is the platform on the service's own server that its data can be
	// copied from without an address.
	Old string `json:"old,omitempty"`
}

type dataCopies struct {
	mu   sync.Mutex
	last map[string]DataCopy
	// looked are the services whose last copy was looked up after a restart.
	looked map[string]bool
}

func (c *dataCopies) set(id string, d DataCopy) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.last == nil {
		c.last = map[string]DataCopy{}
	}
	c.last[id] = d
}

// CopyOf returns the last copy of a service's data.
func (cp *ControlPlane) CopyOf(ctx context.Context, project, env, name string) (DataCopy, error) {
	svc, err := cp.store.GetService(ctx, project, env, name)
	if err != nil {
		return DataCopy{}, storeErr(err)
	}
	o, err := cp.oldApp(ctx, svc)
	if err != nil {
		return DataCopy{}, err
	}
	d, err := cp.lastCopy(ctx, svc)
	if err != nil {
		return DataCopy{}, err
	}
	if o != nil {
		d.Old = platformTitle(o.Platform)
	}
	return d, nil
}

// copyActions are the audit log's names for a copy that begins and one that ended.
func copyActions(svc state.Service) (started, done string) {
	kind := "database"
	if svc.Database == nil {
		kind = "service"
	}
	return kind + ".copy_started", kind + ".copy_done"
}

// copyDetails are what the audit log keeps of a copy.
type copyDetails struct {
	Service string `json:"service"`
	From    string `json:"from"`
	Status  string `json:"status,omitempty"`
	Message string `json:"message,omitempty"`
}

// lastCopy is a service's last copy, which another dokd may have begun.
func (cp *ControlPlane) lastCopy(ctx context.Context, svc state.Service) (DataCopy, error) {
	cp.copies.mu.Lock()
	d, known := cp.copies.last[svc.ID]
	known = known || cp.copies.looked[svc.ID]
	cp.copies.mu.Unlock()
	if known {
		return d, nil
	}
	find := func(action string) (at time.Time, out copyDetails, err error) {
		entries, err := cp.store.ListAudit(ctx, state.AuditFilter{Action: action, Project: svc.Project, Limit: 200})
		if err != nil {
			return at, out, fmt.Errorf("look up the last copy: %w", err)
		}
		for _, e := range entries {
			var c copyDetails
			if json.Unmarshal(e.Details, &c) == nil && c.Service == svc.ID {
				return e.At, c, nil
			}
		}
		return at, out, nil
	}
	started, done := copyActions(svc)
	began, from, err := find(started)
	if err != nil {
		return DataCopy{}, err
	}
	ended, how, err := find(done)
	if err != nil {
		return DataCopy{}, err
	}
	switch {
	case began.IsZero():
	case ended.Before(began):
		d = DataCopy{Status: CopyFailed, From: from.From, StartedAt: &began, FinishedAt: &began,
			Message: "DokForge restarted while it ran, so nobody saw how it ended. Copy it again."}
	default:
		d = DataCopy{Status: how.Status, From: how.From, StartedAt: &began, FinishedAt: &ended, Message: how.Message}
	}
	cp.copies.mu.Lock()
	defer cp.copies.mu.Unlock()
	// One may have begun meanwhile.
	if now, ok := cp.copies.last[svc.ID]; ok {
		return now, nil
	}
	if cp.copies.looked == nil {
		cp.copies.last, cp.copies.looked = map[string]DataCopy{}, map[string]bool{}
	}
	cp.copies.looked[svc.ID] = true
	if d.Status != "" {
		cp.copies.last[svc.ID] = d
	}
	return d, nil
}

// CopyFrom replaces a database's data with that of one on another server, of
// the same engine. It returns once the copy has begun.
func (cp *ControlPlane) CopyFrom(ctx context.Context, project, env, name string, src backup.Source) (DataCopy, error) {
	svc, err := cp.store.GetService(ctx, project, env, name)
	if err != nil {
		return DataCopy{}, storeErr(err)
	}
	if svc.Database == nil || svc.Database.KeepsFiles() {
		return DataCopy{}, invalidArg("%s is not a database this can copy into", name)
	}
	command, input, err := backup.CopyCommand(svc.Database.Engine, src)
	if err != nil {
		return DataCopy{}, &invalidArgError{err}
	}
	return cp.startCopy(ctx, svc, fmt.Sprintf("%s:%d", strings.TrimSpace(src.Host), src.Port), func(ctx context.Context) (string, string) {
		return cp.copyData(ctx, svc, command, input, src.Password)
	})
}

// startCopy runs a copy into a service on the side. It returns how it ended,
// and why.
func (cp *ControlPlane) startCopy(ctx context.Context, svc state.Service, from string, run func(ctx context.Context) (status, message string)) (DataCopy, error) {
	now := cp.now()
	d := DataCopy{Status: CopyRunning, From: from, StartedAt: &now}
	cp.copies.mu.Lock()
	if cp.copies.last[svc.ID].Status == CopyRunning {
		cp.copies.mu.Unlock()
		return DataCopy{}, fmt.Errorf("%w: a copy into %s is running already", ErrConflict, svc.Name)
	}
	if cp.copies.last == nil {
		cp.copies.last = map[string]DataCopy{}
	}
	cp.copies.last[svc.ID] = d
	cp.copies.mu.Unlock()
	go func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), copyTimeout)
		defer cancel()
		started, done := copyActions(svc)
		cp.auditSystem(ctx, started, svc.Project, svc.Environment, svc.Name, map[string]any{"service": svc.ID, "from": d.From})
		end := d
		if !cp.pass(func() { end.Status, end.Message = run(ctx) }) {
			end.Status, end.Message = CopyFailed, "DokForge made a mistake, which its log describes. "+partial
		}
		at := cp.now()
		end.FinishedAt = &at
		details := map[string]any{"service": svc.ID, "from": d.From, "status": end.Status}
		if end.Message != "" {
			details["message"] = end.Message
		}
		// Written down before it shows, so that a restart never forgets it.
		cp.auditSystem(context.WithoutCancel(ctx), done, svc.Project, svc.Environment, svc.Name, details)
		cp.copies.set(svc.ID, end)
		cp.log.Info("data copied from elsewhere", "service", svc.Label(), "status", end.Status, "took", at.Sub(now).Round(time.Second))
	}()
	return d, nil
}

func (cp *ControlPlane) copyData(ctx context.Context, svc state.Service, command []string, input, password string) (status, message string) {
	var out []byte
	code, err := cp.stream(ctx, svc.Project, svc.Environment, svc.Name, command, strings.NewReader(input), writeFunc(func(p []byte) (int, error) {
		if out = append(out, p...); len(out) > copyOutput {
			out = append([]byte(nil), out[len(out)-copyOutput:]...)
		}
		return len(p), nil
	}))
	all := string(out)
	for _, secret := range append(slices.Collect(maps.Values(svc.Secrets)), password) {
		if len(secret) > 3 {
			all = strings.ReplaceAll(all, secret, "…")
		}
	}
	notes, rest := backup.CopySaid(strings.ToValidUTF8(all, ""))
	note, said := strings.Join(notes, " "), tail(rest, 6)
	switch {
	case ctx.Err() != nil:
		return CopyFailed, "It took longer than " + fmt.Sprint(int(copyTimeout.Hours())) + " hours, so it was stopped. " + partial
	case err != nil:
		return CopyFailed, "It broke off: " + err.Error() + ". " + partial
	case code == 0:
		return CopySucceeded, note
	case code == backup.CopyIncomplete:
		return CopyFailed, strings.TrimSpace("The main database is here, but not every other one. " + note + " " + said)
	case code == backup.CopyNoRoom:
		return CopyFailed, "Nothing here changed. " + note
	case code == backup.CopyBusy:
		return CopyFailed, "A copy into this database that began earlier still runs. Try again in a few minutes, or restart the database to stop it."
	case code == backup.CopyUnread:
		return CopyFailed, "The old database could not be read, so nothing here changed. " + cmp.Or(said, "It gave no reason.")
	case code == backup.CopyUnwritten && svc.Database.Engine == state.EnginePostgres:
		return CopyFailed, "It was read, but could not be loaded, so nothing here changed. " + said
	case code == backup.CopyUnwritten:
		return CopyFailed, "It was read, but not all of it could be loaded. " + partial + " " + said
	}
	return CopyFailed, strings.TrimSpace(fmt.Sprintf("It ended with code %d. %s %s", code, partial, said))
}

const partial = "Part of the data may be here: copy it again."

// tail is the last lines of what a command said.
func tail(s string, lines int) string {
	all := strings.Split(strings.TrimSpace(strings.ToValidUTF8(s, "")), "\n")
	return strings.TrimSpace(strings.Join(all[max(0, len(all)-lines):], "\n"))
}
