package state

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

// Sleeping services: stopped while nobody visits their domains. See
// docs/adr/0070-sleeping-apps.md.

// How long a service may wait for a visitor before it sleeps.
const (
	MinSleepAfter = 5           // minutes
	MaxSleepAfter = 7 * 24 * 60 // minutes
)

// CheckSleepAfter says what is wrong with a number of minutes, 0 being never.
func CheckSleepAfter(minutes int) error {
	if minutes != 0 && (minutes < MinSleepAfter || minutes > MaxSleepAfter) {
		return fmt.Errorf("a service sleeps after %d minutes to 7 days without visitors, or never", MinSleepAfter)
	}
	return nil
}

// CannotSleep says why a service does not sleep whatever its setting, or
// nothing: DokForge must see all who use it, to know when nobody does and to
// wake it when somebody comes.
func (s Service) CannotSleep() string {
	switch {
	case s.Database != nil && s.Database.KeepsFiles():
		return "file storage is used by other services, which DokForge does not see"
	case s.Database != nil:
		return "a database is used by other services, which DokForge does not see"
	case s.Spec.Site != nil:
		return "it is a website without a container, so nothing of it runs"
	case len(s.Domains) == 0:
		return "it has no domain, so nobody could wake it"
	case len(s.PathOf) > 0:
		return s.PathOf[0].Host + s.PathOf[0].Path + " leads to it, and a visitor there would not wake it"
	case slices.ContainsFunc(s.Domains, func(d Domain) bool {
		return d.Rules != nil && slices.ContainsFunc(d.Rules.Paths, func(p PathRoute) bool { return p.To(s) == s.Name })
	}):
		return "a path of its domain leads to another port of it, and a visitor there would not wake it"
	case s.Autoscale != nil:
		return "it scales automatically"
	case s.Replicas > 1:
		return "it runs as several replicas"
	case len(s.Spec.Ports) > 0:
		return "it publishes a port, and DokForge does not see who uses that"
	}
	return ""
}

func describeSleep(minutes int) string {
	if minutes == 0 {
		return "sleeps never"
	}
	return "sleeps after " + sleepText(minutes) + " without visitors"
}

func sleepText(minutes int) string {
	n, unit := minutes, "minute"
	switch {
	case minutes%(24*60) == 0:
		n, unit = minutes/(24*60), "day"
	case minutes%60 == 0:
		n, unit = minutes/60, "hour"
	}
	if n == 1 {
		return "1 " + unit
	}
	return fmt.Sprintf("%d %ss", n, unit)
}

// SetSleep implements Store: it sets after how many minutes without a visitor
// a service sleeps, 0 for never. It deploys nothing.
func (s *PostgresStore) SetSleep(ctx context.Context, project, env, name string, minutes int, now time.Time) (Service, Change, error) {
	var svc Service
	var change Change
	if err := CheckSleepAfter(minutes); err != nil {
		return svc, change, kindError(ErrInvalid, err)
	}
	err := s.placementTx(ctx, func(tx pgx.Tx) error {
		var err error
		if svc, err = s.getService(ctx, tx, project, env, name, true); err != nil {
			return err
		}
		if svc.SleepAfter == minutes {
			return nil
		}
		if why := svc.CannotSleep(); minutes != 0 && why != "" {
			return kindError(ErrInvalid, errors.New(svc.Label()+" cannot sleep: "+why))
		}
		if _, err := tx.Exec(ctx, "UPDATE services SET sleep_after = $2 WHERE id = $1", svc.ID, minutes); err != nil {
			return err
		}
		svc.SleepAfter = minutes
		if err := recordConfigChange(ctx, tx, svc.ID, []string{describeSleep(minutes)}, now); err != nil {
			return err
		}
		change.Nodes = nodesOf(svc.Placements())
		return bumpNodes(ctx, tx, change.Nodes)
	})
	return svc, change, err
}
