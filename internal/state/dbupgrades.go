package state

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Disdemon/DokForge/internal/dbcare"
	"github.com/Disdemon/DokForge/internal/workload"
)

// Moving a database to a newer version. The new version runs beside it as a
// service of its own, the helper, with a volume of its own. Once that has all
// the data, the helper goes and the database takes over its volume. See
// docs/adr/0119-database-care.md.

// UpgradeStatus is how far an upgrade is.
type UpgradeStatus string

// The statuses.
const (
	// UpgradeStarting: the new version starts; the database runs as before.
	UpgradeStarting UpgradeStatus = "starting"
	// UpgradeCopying: the data is copied. Unless it is a practice, the
	// database takes no writes meanwhile.
	UpgradeCopying UpgradeStatus = "copying"
	// UpgradeSwitching: the helper goes, and the database starts on its data.
	UpgradeSwitching UpgradeStatus = "switching"
	// UpgradeUndoing: it did not work, and the database goes on as it was.
	UpgradeUndoing UpgradeStatus = "undoing"
	// UpgradeReturning: it worked, but somebody wants the old one back.
	UpgradeReturning UpgradeStatus = "returning"
	UpgradeSucceeded UpgradeStatus = "succeeded"
	UpgradeFailed    UpgradeStatus = "failed"
	UpgradeReturned  UpgradeStatus = "returned"
)

// Active reports whether the upgrade is not over.
func (s UpgradeStatus) Active() bool {
	return s != UpgradeSucceeded && s != UpgradeFailed && s != UpgradeReturned
}

// Upgrade is one move of a database to a newer version, or a practice of it.
type Upgrade struct {
	Number   int           `json:"number"`
	Practice bool          `json:"practice,omitempty"`
	From     string        `json:"from"`
	To       string        `json:"to"`
	Status   UpgradeStatus `json:"status"`
	// Message says why it failed.
	Message string `json:"message,omitempty"`
	// Objects and Rows are what the copy was found to have.
	Objects   int64     `json:"objects,omitempty"`
	Rows      int64     `json:"rows,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	// CopyingAt is when the copying began, which unless this is a practice is
	// when the database stopped taking writes, and CopiedAt when the data was
	// all there.
	CopyingAt  *time.Time `json:"copying_at,omitempty"`
	CopiedAt   *time.Time `json:"copied_at,omitempty"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
	// Cleanup is the state of the data that is left over, CopyKept or
	// CopyDeleting: the old data after an upgrade, the newer after going back.
	Cleanup      string `json:"cleanup,omitempty"`
	CleanupError string `json:"cleanup_error,omitempty"`
	// Away is set when the old data is on a server that the database has left
	// since, so that it cannot go back to it.
	Away bool `json:"away,omitempty"`

	// ID is random, for the server; NodeID is that server.
	ID     string `json:"-"`
	NodeID string `json:"-"`
	// Helper is the service that runs the new version, and HelperID its ID.
	Helper   string `json:"-"`
	HelperID string `json:"-"`
	// OldVolume and NewVolume are the names in the environment.
	OldVolume string `json:"-"`
	NewVolume string `json:"-"`
	// PITR is the point-in-time recovery to turn on again.
	PITR *PITRSettings `json:"-"`
}

// upgradeRow is a row of database_upgrades as JSON.
type upgradeRow struct {
	Upgrade
	FromVersion string        `json:"from_version"`
	ToVersion   string        `json:"to_version"`
	RowID       string        `json:"id"`
	RowNode     string        `json:"node_id"`
	RowHelper   string        `json:"helper"`
	RowHelperID string        `json:"helper_id"`
	RowOld      string        `json:"old_volume"`
	RowNew      string        `json:"new_volume"`
	RowPITR     *PITRSettings `json:"pitr"`
}

// upgradesColumn is a database's upgrades that still matter, and its newest.
const upgradesColumn = `coalesce((SELECT jsonb_agg(to_jsonb(u) ORDER BY u.number) FROM database_upgrades u
	WHERE u.service_id = s.id AND (u.finished_at IS NULL OR u.cleanup <> '' OR u.pitr IS NOT NULL
	  OR u.number = (SELECT max(number) FROM database_upgrades WHERE service_id = s.id))), '[]'::jsonb)`

func scanUpgrades(raw []byte) ([]Upgrade, error) {
	var rows []upgradeRow
	if err := json.Unmarshal(raw, &rows); err != nil {
		return nil, err
	}
	var out []Upgrade
	for _, r := range rows {
		u := r.Upgrade
		u.From, u.To, u.ID, u.NodeID = r.FromVersion, r.ToVersion, r.RowID, r.RowNode
		u.Helper, u.HelperID, u.OldVolume, u.NewVolume, u.PITR = r.RowHelper, r.RowHelperID, r.RowOld, r.RowNew, r.RowPITR
		out = append(out, u)
	}
	return out, nil
}

// ActiveUpgrade is the upgrade the database is in the middle of, or nil.
func (s Service) ActiveUpgrade() *Upgrade {
	for i := range s.Upgrades {
		if s.Upgrades[i].Status.Active() {
			return &s.Upgrades[i]
		}
	}
	return nil
}

// LeftVolume is the volume an upgrade that is over left behind.
func (u Upgrade) LeftVolume() string {
	if u.Status == UpgradeSucceeded && !u.Practice {
		return u.OldVolume
	}
	return u.NewVolume
}

// LeftVolumes are the volumes on the server, without DokForge's prefix, that
// go with the data an upgrade left behind: the data, and the log waiting to be
// shipped beside it.
func (s Service) LeftVolumes(u Upgrade) []string {
	prefix, data := environmentPrefix(s.Project, s.Environment)+"-", u.LeftVolume()
	return []string{prefix + data, prefix + walVolume(s.Name, data)}
}

// HelperVolumes are the helper's volumes on the server.
func (s Service) HelperVolumes(u Upgrade) []string {
	return []string{environmentPrefix(s.Project, s.Environment) + "-" + u.NewVolume}
}

// HelperWorkload is what the helper runs as on the server.
func (s Service) HelperWorkload(u Upgrade) string {
	return Service{Project: s.Project, Environment: s.Environment, Name: u.Helper}.WorkloadName()
}

// dataVolume is the name of the volume with a database's data.
func (s Service) dataVolume() string {
	if s.Database != nil {
		for _, v := range s.Spec.Volumes {
			if v.Path == s.Database.DataPath() {
				return v.Name
			}
		}
	}
	return ""
}

// walVolume is the volume where the log of the data in a volume waits to be
// shipped. Data that came from another cluster has a log of its own: files of
// both may have the same names.
func walVolume(service, data string) string {
	if data == "" || data == DatabaseVolume || data == DatabaseVolumeName(service) {
		return WALVolumeName(service)
	}
	return data + "-wal"
}

// newerVersion reports whether version b is newer than a, or the same on
// another system, such as 17 and 17-alpine.
func newerVersion(a, b string) bool {
	na, nb := strings.TrimSuffix(a, "-alpine"), strings.TrimSuffix(b, "-alpine")
	if na == nb {
		return a != b
	}
	pa, pb := strings.Split(na, "."), strings.Split(nb, ".")
	for i := range min(len(pa), len(pb)) {
		x, _ := strconv.Atoi(pa[i])
		y, _ := strconv.Atoi(pb[i])
		if x != y {
			return y > x
		}
	}
	// 17 is any 17: 17.6 is not older, nor the other way round.
	return true
}

// practiceLasts is how long a practice is good for.
const practiceLasts = 7 * 24 * time.Hour

// upgradeable says why a database cannot move to a newer version now.
func upgradeable(svc Service) error {
	invalid := func(format string, args ...any) error {
		return kindError(ErrInvalid, fmt.Errorf(format, args...))
	}
	conflict := func(format string, args ...any) error {
		return kindError(ErrConflict, fmt.Errorf(format, args...))
	}
	switch d := svc.Database; {
	case d == nil || d.KeepsFiles():
		return invalid("%s is not a database", svc.Label())
	case !dbcare.CanUpgrade(d.Engine):
		return invalid("MongoDB cannot be moved to a newer version this way: create a new database of that version, and copy the data of %s into it", svc.Name)
	case svc.Preview:
		return invalid("a preview's databases are thrown away with it")
	case svc.Failover.Active():
		return errNotAlone(svc, "moving to a newer version")
	case svc.NodeID == "" || svc.Restoring() || svc.Deploy.Status != DeploySucceeded:
		return conflict("%s has to run first, with its last deploy done", svc.Label())
	}
	return steady(svc)
}

// StartUpgrade implements Store.
func (s *PostgresStore) StartUpgrade(ctx context.Context, project, env, name, to string, practice bool, now time.Time) (Service, Change, error) {
	env = environmentName(env)
	var svc Service
	var change Change
	err := s.placementTx(ctx, func(tx pgx.Tx) error {
		cur, err := s.getService(ctx, tx, project, env, name, true)
		if err != nil {
			return err
		}
		if err := upgradeable(cur); err != nil {
			return err
		}
		d := Database{Engine: cur.Database.Engine, Version: to}
		if strings.TrimSpace(to) == "" {
			return kindError(ErrInvalid, errors.New("say which version to move to"))
		}
		if d, err = d.Normalized(); err != nil {
			return kindError(ErrInvalid, err)
		}
		if !newerVersion(cur.Database.Version, d.Version) {
			return kindError(ErrInvalid, fmt.Errorf("%s runs version %s, which is newer than %s; a database cannot go back to an older version", cur.Label(), cur.Database.Version, d.Version))
		}
		var busy, practised bool
		var number int
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM backups WHERE service_id = $1 AND status IN ('queued', 'running')),
			EXISTS (SELECT 1 FROM database_upgrades WHERE service_id = $1 AND practice AND status = 'succeeded'
			  AND from_version = $2 AND to_version = $3 AND finished_at > $4),
			(SELECT coalesce(max(number), 0) + 1 FROM database_upgrades WHERE service_id = $1)`,
			cur.ID, cur.Database.Version, d.Version, now.Add(-practiceLasts)).Scan(&busy, &practised, &number); err != nil {
			return err
		}
		switch {
		case busy:
			return kindError(ErrConflict, fmt.Errorf("a backup or a restore of %s is under way; wait until it is done", cur.Label()))
		case !practice && !practised:
			return kindError(ErrConflict, fmt.Errorf("practise the move to %s first: it copies the data while everything goes on, and shows whether it works and how long it takes", d.Version))
		}
		helper := strings.TrimRight(name[:min(len(name), 32-len("-next"))], "-") + "-next"
		volume, err := s.freshVolume(ctx, tx, project, env, DatabaseVolumeName(name), number+1)
		if err != nil {
			return err
		}
		all, err := s.listServices(ctx, tx, "p.name = $1 AND e.name = $2", project, env)
		if err != nil {
			return err
		}
		for _, o := range all {
			if o.Name == helper {
				return kindError(ErrConflict, fmt.Errorf("the service %s has the name that the newer version of %s needs meanwhile; rename or remove it first", helper, name))
			}
		}
		spec := workload.Spec{Name: helper, Env: map[string]string{}, MemoryBytes: cur.Spec.MemoryBytes, CPUMillis: cur.Spec.CPUMillis}
		for k, v := range cur.Spec.Env {
			spec.Env[k] = strings.ReplaceAll(v, "${{"+name+".", "${{"+helper+".")
		}
		made, change1, err := s.putServiceTx(ctx, tx, project, env, spec, serviceSettings{database: &d, pinnedNode: cur.NodeID,
			initialSecrets: maps.Clone(cur.Secrets), dataVolume: volume}, now, deployMeta{message: "for moving " + name + " to " + d.Version})
		if err != nil {
			return err
		}
		if made.NodeID != cur.NodeID {
			return kindError(ErrConflict, fmt.Errorf("the server of %s has no room for the newer version beside it", cur.Label()))
		}
		change = change1
		if _, err := tx.Exec(ctx, `INSERT INTO database_upgrades (service_id, number, id, practice, from_version, to_version, node_id,
			  helper_id, helper, old_volume, new_volume, status, created_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, 'starting', $12)`,
			cur.ID, number, randomHex(12), practice, cur.Database.Version, d.Version, cur.NodeID, made.ID, helper, cur.dataVolume(), volume, now); err != nil {
			return err
		}
		what := "move to version " + d.Version + " started"
		if practice {
			what = "practice of the move to version " + d.Version + " started"
		}
		if err := recordConfigChange(ctx, tx, cur.ID, []string{what}, now); err != nil {
			return err
		}
		svc, err = s.getServiceByID(ctx, tx, cur.ID)
		return err
	})
	return svc, change, err
}

// PractisedVersions implements Store.
func (s *PostgresStore) PractisedVersions(ctx context.Context, serviceID, from string, now time.Time) ([]string, error) {
	rows, err := s.pool.Query(ctx, `SELECT DISTINCT to_version FROM database_upgrades WHERE service_id = $1 AND practice AND status = 'succeeded'
		AND from_version = $2 AND finished_at > $3 ORDER BY 1`, serviceID, from, now.Add(-practiceLasts))
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	return nonNilStrings(out), err
}

// UpgradeStep is what changes when an upgrade goes on.
type UpgradeStep struct {
	To      UpgradeStatus
	Message string
	// Objects and Rows, if Counted, are what the copy has.
	Counted       bool
	Objects, Rows int64
	// Cleanup is what becomes of the data that is left over.
	Cleanup string
}

// StepUpgrade implements Store. It does nothing, and says so, when the
// upgrade is not at from any more.
func (s *PostgresStore) StepUpgrade(ctx context.Context, serviceID string, number int, from UpgradeStatus, st UpgradeStep, now time.Time) (Change, bool, error) {
	var change Change
	done := false
	err := s.placementTx(ctx, func(tx pgx.Tx) error {
		var node string
		err := tx.QueryRow(ctx, `UPDATE database_upgrades SET status = $4,
			  message = CASE WHEN $5 <> '' THEN $5 ELSE message END,
			  objects = CASE WHEN $6 THEN $7 ELSE objects END, rows = CASE WHEN $6 THEN $8 ELSE rows END,
			  copying_at = CASE WHEN $4 = 'copying' THEN $9 ELSE copying_at END,
			  copied_at = CASE WHEN $6 THEN $9 ELSE copied_at END,
			  finished_at = CASE WHEN $4 IN ('succeeded', 'failed', 'returned') THEN coalesce(finished_at, $9) END,
			  cleanup = $10, cleanup_error = ''
			WHERE service_id = $1 AND number = $2 AND status = $3 RETURNING node_id`,
			serviceID, number, string(from), string(st.To), st.Message, st.Counted, st.Objects, st.Rows, now, st.Cleanup).Scan(&node)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		done = true
		change.Nodes = appendNode(change.Nodes, node)
		return bumpNodes(ctx, tx, change.Nodes)
	})
	return change, done, err
}

// DropUpgradeHelper implements Store: the service that ran the new version
// goes. Its volume stays.
func (s *PostgresStore) DropUpgradeHelper(ctx context.Context, serviceID string, number int) (Change, error) {
	var change Change
	err := s.placementTx(ctx, func(tx pgx.Tx) error {
		var node string
		err := tx.QueryRow(ctx, `DELETE FROM services WHERE id = (SELECT helper_id FROM database_upgrades WHERE service_id = $1 AND number = $2)
			RETURNING coalesce(node_id, '')`, serviceID, number).Scan(&node)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if node != "" {
			change.Nodes = []string{node}
		}
		return bumpNodes(ctx, tx, change.Nodes)
	})
	return change, err
}

// OnUpgraded reports whether the database runs, or is told to run, on what an
// upgrade made.
func (s Service) OnUpgraded(u Upgrade) bool { return s.dataVolume() == u.NewVolume }

// TakeUpgrade implements Store: the database runs the new version on the new
// data, or with back the old one on the old data. Its point-in-time recovery
// goes off, since its log is of other data from then on.
func (s *PostgresStore) TakeUpgrade(ctx context.Context, serviceID string, number int, back bool, now time.Time) (Service, Change, error) {
	var svc Service
	var change Change
	err := s.placementTx(ctx, func(tx pgx.Tx) error {
		cur, err := s.getServiceByID(ctx, tx, serviceID)
		if err != nil {
			return err
		}
		// The row is locked by whoever changes it, as in changeService.
		if cur, err = s.getService(ctx, tx, cur.Project, cur.Environment, cur.Name, true); err != nil {
			return err
		}
		i := slices.IndexFunc(cur.Upgrades, func(u Upgrade) bool { return u.Number == number })
		if i < 0 {
			return kindError(ErrNotFound, errors.New("no such upgrade"))
		}
		u := cur.Upgrades[i]
		if cur.OnUpgraded(u) != back {
			svc = cur
			return nil
		}
		version, volume := u.To, u.NewVolume
		if back {
			version, volume = u.From, u.OldVolume
		}
		d := *cur.Database
		d.Version = version
		old := cur.dataVolume()
		spec := cur.Spec
		spec.Image, spec.Digest = "", ""
		spec.Volumes = slices.DeleteFunc(slices.Clone(spec.Volumes), func(v workload.Volume) bool { return v.Name == old })
		settings := settingsOf(cur)
		settings.database, settings.dataVolume = &d, volume
		if cur.PITR != nil {
			raw, err := json.Marshal(cur.PITR)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, "UPDATE database_upgrades SET pitr = $3 WHERE service_id = $1 AND number = $2", cur.ID, number, raw); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, "UPDATE services SET pitr = NULL WHERE id = $1", cur.ID); err != nil {
				return err
			}
		}
		message := "moved from version " + u.From + " to " + u.To
		if back {
			message = "went back to version " + u.From
		}
		if svc, change, err = s.putServiceTx(ctx, tx, cur.Project, cur.Environment, spec, settings, now, deployMeta{upgrade: true, message: message}); err != nil {
			return err
		}
		// Without that volume it would begin with nothing, and look fine.
		if _, err := tx.Exec(ctx, "UPDATE services SET needs_data = true WHERE id = $1", cur.ID); err != nil {
			return err
		}
		svc, err = s.getServiceByID(ctx, tx, cur.ID)
		return err
	})
	return svc, change, err
}

// StuckUpgrade reports whether the version that an upgrade went back to did not
// start either.
func (s Service) StuckUpgrade(u Upgrade) bool {
	back := u.Status == UpgradeUndoing && !s.OnUpgraded(u) || u.Status == UpgradeReturning && u.Message != "" && s.OnUpgraded(u)
	return back && !u.Practice && s.Deploy.Status == DeployFailed
}

// RetryUpgrade implements Store.
func (s *PostgresStore) RetryUpgrade(ctx context.Context, serviceID string, number int, now time.Time) (Service, Change, error) {
	var svc Service
	var change Change
	err := s.placementTx(ctx, func(tx pgx.Tx) error {
		cur, err := s.getServiceByID(ctx, tx, serviceID)
		if err != nil {
			return err
		}
		if cur, err = s.getService(ctx, tx, cur.Project, cur.Environment, cur.Name, true); err != nil {
			return err
		}
		if u := cur.ActiveUpgrade(); u == nil || u.Number != number || !cur.StuckUpgrade(*u) {
			svc = cur
			return nil
		}
		svc, change, err = s.putServiceTx(ctx, tx, cur.Project, cur.Environment, cur.Spec, settingsOf(cur), now,
			deployMeta{force: true, upgrade: true, message: "trying version " + cur.Database.Version + " again"})
		return err
	})
	return svc, change, err
}

// ReturnUpgrade implements Store: an upgrade that worked is undone.
func (s *PostgresStore) ReturnUpgrade(ctx context.Context, project, env, name string, now time.Time) (Service, Change, error) {
	return s.changeUpgrade(ctx, project, env, name, func(tx pgx.Tx, cur Service, u Upgrade) error {
		switch {
		case u.Practice || u.Status != UpgradeSucceeded || u.Cleanup != CopyKept || !cur.OnUpgraded(u):
			return kindError(ErrConflict, fmt.Errorf("there is no older version of %s to go back to", cur.Label()))
		case cur.Failover.Active():
			return errNotAlone(cur, "going back to an older version")
		case u.NodeID != cur.NodeID:
			return kindError(ErrConflict, fmt.Errorf("the data of version %s is on the server that %s ran on before, not on the one it runs on now; move it back there first", u.From, cur.Label()))
		}
		var busy bool
		if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM backups WHERE service_id = $1 AND status IN ('queued', 'running'))", cur.ID).Scan(&busy); err != nil {
			return err
		}
		if busy {
			return kindError(ErrConflict, fmt.Errorf("a backup or a restore of %s is under way; wait until it is done", cur.Label()))
		}
		_, err := tx.Exec(ctx, "UPDATE database_upgrades SET status = 'returning', finished_at = NULL, message = '', cleanup = '' WHERE service_id = $1 AND number = $2", cur.ID, u.Number)
		return err
	})
}

// CleanUpgrade implements Store: the data an upgrade left behind goes.
func (s *PostgresStore) CleanUpgrade(ctx context.Context, project, env, name string, now time.Time) (Service, Change, error) {
	return s.changeUpgrade(ctx, project, env, name, func(tx pgx.Tx, cur Service, _ Upgrade) error {
		tag, err := tx.Exec(ctx, "UPDATE database_upgrades SET cleanup = 'deleting', cleanup_error = '' WHERE service_id = $1 AND cleanup = 'kept' AND finished_at IS NOT NULL", cur.ID)
		if err == nil && tag.RowsAffected() == 0 {
			err = kindError(ErrConflict, fmt.Errorf("no older data of %s is left", cur.Label()))
		}
		return err
	})
}

// changeUpgrade changes a database's newest upgrade that is over.
func (s *PostgresStore) changeUpgrade(ctx context.Context, project, env, name string, fn func(tx pgx.Tx, cur Service, u Upgrade) error) (Service, Change, error) {
	var svc Service
	var change Change
	err := s.placementTx(ctx, func(tx pgx.Tx) error {
		cur, err := s.getService(ctx, tx, project, environmentName(env), name, true)
		if err != nil {
			return err
		}
		if err := steady(cur); err != nil {
			return err
		}
		var u Upgrade
		for _, o := range cur.Upgrades {
			if !o.Practice {
				u = o
			}
		}
		if err := fn(tx, cur, u); err != nil {
			return err
		}
		change.Nodes = appendPlacementNodes(change.Nodes, cur)
		if u.NodeID != "" {
			change.Nodes = appendNode(change.Nodes, u.NodeID)
		}
		if svc, err = s.getServiceByID(ctx, tx, cur.ID); err != nil {
			return err
		}
		return bumpNodes(ctx, tx, change.Nodes)
	})
	return svc, change, err
}

// UpgradeCleaned implements Store: a server deleted what an upgrade left, or
// said why it could not.
func (s *PostgresStore) UpgradeCleaned(ctx context.Context, serviceID string, number int, failure string) (Change, error) {
	var change Change
	err := s.placementTx(ctx, func(tx pgx.Tx) error {
		var node string
		err := tx.QueryRow(ctx, `UPDATE database_upgrades SET cleanup = CASE WHEN $3::text = '' THEN '' ELSE 'kept' END, cleanup_error = $3
			WHERE service_id = $1 AND number = $2 AND cleanup = 'deleting' RETURNING node_id`, serviceID, number, failure).Scan(&node)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		change.Nodes = []string{node}
		return bumpNodes(ctx, tx, change.Nodes)
	})
	return change, err
}

// Upgrading implements Store: the databases with an upgrade that something is
// still to be done for. An empty node is every server.
func (s *PostgresStore) Upgrading(ctx context.Context, nodeID string) ([]Service, error) {
	return s.listServices(ctx, s.pool, `s.id IN (SELECT service_id FROM database_upgrades WHERE ($1 = '' OR node_id = $1)
		AND (finished_at IS NULL OR cleanup = 'deleting' OR pitr IS NOT NULL))`, nodeID)
}

// UpgradeLog implements Store.
func (s *PostgresStore) UpgradeLog(ctx context.Context, serviceID string) ([]string, error) {
	rows, err := s.pool.Query(ctx, `SELECT object_key FROM wal_segments WHERE service_id = $1
		UNION SELECT object_key FROM backups WHERE service_id = $1 AND kind = 'base' AND object_key <> ''`, serviceID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// LogAfresh implements Store.
func (s *PostgresStore) LogAfresh(ctx context.Context, serviceID string, number int, keep bool, now time.Time) (Change, error) {
	var change Change
	err := s.placementTx(ctx, func(tx pgx.Tx) error {
		cur, err := s.getServiceByID(ctx, tx, serviceID)
		if err != nil {
			return err
		}
		for _, q := range []string{"DELETE FROM wal_segments WHERE service_id = $1", "DELETE FROM backups WHERE service_id = $1 AND kind = 'base'",
			"DELETE FROM pitr_status WHERE service_id = $1"} {
			if keep {
				break
			}
			if _, err := tx.Exec(ctx, q, serviceID); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE services s SET pitr = coalesce(s.pitr, u.pitr), updated_at = $3 FROM database_upgrades u
			WHERE s.id = $1 AND u.service_id = s.id AND u.number = $2`, serviceID, number, now); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "UPDATE database_upgrades SET pitr = NULL WHERE service_id = $1", serviceID); err != nil {
			return err
		}
		change.Nodes = appendPlacementNodes(change.Nodes, cur)
		return bumpNodes(ctx, tx, change.Nodes)
	})
	return change, err
}

// PendPasswords implements Store.
func (s *PostgresStore) PendPasswords(ctx context.Context, svc Service, secrets map[string]string) error {
	raw, err := s.keys.sealJSON(projectScope(svc.projectID), labelPendingPasswords, secrets)
	if err != nil {
		return err
	}
	tag, err := s.pool.Exec(ctx, "UPDATE services SET pending_passwords = $2 WHERE id = $1 AND pending_passwords IS NULL", svc.ID, raw)
	if err == nil && tag.RowsAffected() == 0 {
		err = kindError(ErrConflict, fmt.Errorf("the password of %s is being changed already; wait a moment", svc.Label()))
	}
	return err
}

// PasswordsPending implements Store.
func (s *PostgresStore) PasswordsPending(ctx context.Context) ([]Service, error) {
	return s.listServices(ctx, s.pool, "s.pending_passwords IS NOT NULL AND s.node_id IS NOT NULL")
}

// ForgetPending implements Store.
func (s *PostgresStore) ForgetPending(ctx context.Context, serviceID string) error {
	_, err := s.pool.Exec(ctx, "UPDATE services SET pending_passwords = NULL WHERE id = $1", serviceID)
	return err
}

// SetDatabasePasswords implements Store: the database has new passwords
// already. It and the services that refer to them start again.
func (s *PostgresStore) SetDatabasePasswords(ctx context.Context, project, env, name string, secrets map[string]string, now time.Time) (Service, Change, error) {
	var svc Service
	svc, change, err := s.changeService(WithHold(ctx, HoldNever), project, env, name, now, deployMeta{message: "password changed"},
		func(cur Service, _ *workload.Spec, settings *serviceSettings) error {
			if cur.Database == nil {
				return kindError(ErrInvalid, fmt.Errorf("%s is not a database", cur.Label()))
			}
			settings.secrets = maps.Clone(cur.Secrets)
			maps.Copy(settings.secrets, secrets)
			return nil
		})
	if err != nil {
		return svc, change, err
	}
	// The passwords are recorded, which is what counts.
	if _, err := s.pool.Exec(ctx, "UPDATE services SET password_changed_at = $2, pending_passwords = NULL WHERE id = $1", svc.ID, now); err == nil {
		svc.PasswordChangedAt = &now
	}
	return svc, change, nil
}

// PasswordsDue implements Store: the restored databases that run on data with
// older passwords than their services have.
func (s *PostgresStore) PasswordsDue(ctx context.Context) ([]Service, error) {
	return s.listServices(ctx, s.pool, "s.password_due AND s.node_id IS NOT NULL AND (s.restored_from->>'ready')::boolean")
}

// PasswordSettled implements Store.
func (s *PostgresStore) PasswordSettled(ctx context.Context, serviceID string) error {
	_, err := s.pool.Exec(ctx, "UPDATE services SET password_due = false WHERE id = $1", serviceID)
	return err
}

// NewPasswords are new ones for the passwords of a database that can be
// changed, by the names of their secrets.
func (d Database) NewPasswords() map[string]string {
	out := databaseSecrets(d)
	delete(out, "MONGO_REPLICA_KEY") // what the server signs in to itself with
	return out
}

// AppUser and AppDatabase are the user and the database that a database's
// variables name.
func (s Service) AppUser() string { return s.databaseVar("USER") }

// AppDatabase is described at AppUser.
func (s Service) AppDatabase() string { return s.databaseVar("DB", "DATABASE") }

func (s Service) databaseVar(ends ...string) string {
	if s.Database == nil {
		return ""
	}
	env := s.Resolved
	if env == nil {
		env = s.Spec.Env
	}
	for k := range engines[s.Database.Engine].plain {
		for _, end := range ends {
			if strings.HasSuffix(k, "_"+end) || end == "USER" && strings.HasSuffix(k, "_USERNAME") {
				return env[k]
			}
		}
	}
	return ""
}

// LoginURL is how a user of the database connects, at its private address.
func (s Service) LoginURL(user, password string) string {
	if s.Database == nil {
		return ""
	}
	e := engines[s.Database.Engine]
	return e.url(func(key string) string {
		switch {
		case key == VarPrivateHost:
			return s.PrivateHost()
		case strings.Contains(key, "PASSWORD"):
			return password
		case strings.Contains(key, "USER"):
			return user
		}
		return s.AppDatabase()
	}, e.port)
}

// NewerVersions picks from the tags of a database's image the versions that it
// can move to, the newest first: those that name a line of versions, not one
// release of it, on the same system as now.
func (d Database) NewerVersions(tags []string) []string {
	out := []string{}
	if !dbcare.CanUpgrade(d.Engine) {
		return out
	}
	dots := 1
	if d.Engine == EnginePostgres {
		dots = 0 // its releases of one major version are updates, not moves
	}
	for _, t := range tags {
		n, err := Database{Engine: d.Engine, Version: t}.Normalized()
		if err != nil || strings.Count(t, ".") > dots || strings.HasSuffix(t, "-alpine") != strings.HasSuffix(d.Version, "-alpine") ||
			t == d.Version || strings.HasPrefix(d.Version, t+".") || !newerVersion(d.Version, t) || n.Major() > 100 || slices.Contains(out, t) {
			continue
		}
		out = append(out, t)
	}
	slices.SortStableFunc(out, func(a, b string) int {
		switch {
		case a == b:
			return 0
		case newerVersion(b, a) && !newerVersion(a, b):
			return -1
		case newerVersion(a, b) && !newerVersion(b, a):
			return 1
		}
		return len(a) - len(b) // 9 before 9.1: it is the newest 9
	})
	return out
}

// CannotUpgrade says why a database cannot move to a newer version now, or
// nothing when it can.
func (s Service) CannotUpgrade() string {
	if err := upgradeable(s); err != nil {
		return err.Error()
	}
	return ""
}
