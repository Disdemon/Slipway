package controlplane

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Disdemon/Slipway/internal/backup"
	"github.com/Disdemon/Slipway/internal/state"
)

// Copying a database from another server. See docs/adr/0104-moving-in.md.

const (
	copyTimeout = 6 * time.Hour
	// copyOutput is how much of what the tools say is kept: its end.
	copyOutput = 4 << 10
)

// How a DataCopy is doing.
const (
	CopyRunning   = "running"
	CopySucceeded = "succeeded"
	CopyFailed    = "failed"
)

// DataCopy is a database's last copy from another server. slipd keeps it in
// memory: a restart ends one that runs, and forgets it.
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
	cp.copies.mu.Lock()
	defer cp.copies.mu.Unlock()
	d := cp.copies.last[svc.ID]
	if o != nil {
		d.Old = platformTitle(o.Platform)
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
		end := d
		end.Status, end.Message = run(ctx)
		at := cp.now()
		end.FinishedAt = &at
		cp.copies.set(svc.ID, end)
		action := "database.copy_done"
		if svc.Database == nil {
			action = "service.copy_done"
		}
		cp.auditSystem(ctx, action, svc.Project, svc.Environment, svc.Name, map[string]any{"from": d.From, "status": end.Status})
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
	said := tail(string(out), 6)
	for _, secret := range append(slices.Collect(maps.Values(svc.Secrets)), password) {
		if len(secret) > 3 {
			said = strings.ReplaceAll(said, secret, "…")
		}
	}
	switch {
	case ctx.Err() != nil:
		return CopyFailed, "It took longer than " + fmt.Sprint(int(copyTimeout.Hours())) + " hours, so it was stopped. " + partial
	case err != nil:
		return CopyFailed, "It broke off: " + err.Error() + ". " + partial
	case code == 0:
		return CopySucceeded, ""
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
