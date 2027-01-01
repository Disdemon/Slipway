package state

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

// Moves: a service goes to another server with the files in its volumes. The
// old server keeps its copy, untouched, until someone deletes it, so a move
// that fails at any step ends with the service running where it was. See
// docs/adr/0060-moving-a-service.md.

// MoveStatus is how far a move is.
type MoveStatus string

const (
	// MovePreparing: the service runs; the new server checks that the copy
	// can work and gets the image.
	MovePreparing MoveStatus = "preparing"
	// MoveCopying: the service is stopped, and its files are being copied.
	MoveCopying MoveStatus = "copying"
	// MoveStarting: the service is starting on the new server.
	MoveStarting MoveStatus = "starting"
	// MoveReturning: the service did not start on the new server, and starts
	// again on the old one once the new one says that it has stopped it.
	MoveReturning MoveStatus = "returning"
	MoveSucceeded MoveStatus = "succeeded"
	MoveFailed    MoveStatus = "failed"
)

// Active reports whether the move goes on.
func (s MoveStatus) Active() bool {
	return s == MovePreparing || s == MoveCopying || s == MoveStarting || s == MoveReturning
}

// The state of the copy a move leaves over.
const (
	CopyKept     = "kept"
	CopyDeleting = "deleting"
)

// Move is one move of a service.
type Move struct {
	// ID is random; Number counts a service's moves.
	ID       string `json:"id"`
	Number   int    `json:"number"`
	FromNode string `json:"from_node"`
	ToNode   string `json:"to_node"`
	// Volumes are the volumes that move, by their name on a server.
	Volumes    []string   `json:"volumes,omitempty"`
	Status     MoveStatus `json:"status"`
	Message    string     `json:"message,omitempty"`
	Bytes      int64      `json:"bytes"`
	TotalBytes int64      `json:"total_bytes"`
	Files      int64      `json:"files"`
	CreatedAt  time.Time  `json:"created_at"`
	StoppedAt  *time.Time `json:"stopped_at,omitempty"`
	CopiedAt   *time.Time `json:"copied_at,omitempty"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
	// Cleanup is the state of the copy the move left over, CopyKept or
	// CopyDeleting: on FromNode if it succeeded, on ToNode if it failed.
	Cleanup string `json:"cleanup,omitempty"`
	// Stray says that the files the service has now do not come from that
	// copy, so it may be the only one with what is in it: the service wrote
	// there before it went back, or lost its other files. It is never
	// replaced, and only deleted when someone insists.
	Stray bool `json:"stray,omitempty"`
	// UseCopy moves the service, but no files: it starts on those ToNode
	// already has.
	UseCopy bool `json:"use_copy,omitempty"`
	// CleanupError is why it could not be deleted.
	CleanupError string `json:"cleanup_error,omitempty"`
	// Forwarding is true while FromNode passes requests for the service's
	// domains on to it.
	Forwarding bool `json:"forwarding,omitempty"`
}

// LeftOn is the server that has the copy the move left over.
func (m Move) LeftOn() string {
	if m.Status == MoveFailed || m.Status == MoveReturning {
		return m.ToNode
	}
	return m.FromNode
}

// settled leaves out what moves left on the server the service is on now, such
// as after its newer server was removed: those files are its own again.
func settled(moves []Move, nodeID string) []Move {
	for i, m := range moves {
		if !m.Status.Active() && nodeID != "" && m.LeftOn() == nodeID {
			moves[i].Cleanup, moves[i].CleanupError, moves[i].Forwarding, moves[i].Stray = "", "", false, false
		}
	}
	return moves
}

// ActiveMove is the move the service is in the middle of, or nil.
func (s Service) ActiveMove() *Move {
	for i := range s.Moves {
		if s.Moves[i].Status.Active() {
			return &s.Moves[i]
		}
	}
	return nil
}

// OfflineForMove reports whether the service is down because it is being
// moved.
func (s Service) OfflineForMove() bool {
	m := s.ActiveMove()
	return m != nil && m.Status != MovePreparing
}

// Forwarders are the servers that pass requests for the service's domains on
// to it, since it moved off them.
func (s Service) Forwarders() []string {
	var out []string
	for _, m := range s.Moves {
		if m.Forwarding && !slices.ContainsFunc(s.Placements(), func(p ReplicaNode) bool { return p.NodeID == m.FromNode }) {
			out = appendNode(out, m.FromNode)
		}
	}
	return out
}

// steady refuses a change to a service that is being moved.
func steady(svc Service) error {
	if err := notUpgrading(svc); err != nil {
		return err
	}
	m := svc.ActiveMove()
	if m == nil {
		return nil
	}
	return kindError(ErrConflict, fmt.Errorf("%s is being moved to another server; wait until that is done, or cancel it", svc.Label()))
}

// changeable is steady, except that a database whose way back to its older
// version does not work can still be changed, or deleted: nobody would get it
// out of that otherwise.
func changeable(svc Service) error {
	if u := svc.ActiveUpgrade(); u != nil && svc.StuckUpgrade(*u) {
		return nil
	}
	return steady(svc)
}

// notUpgrading refuses a change to a database that moves to another version: it
// would start again in the middle of it.
func notUpgrading(svc Service) error {
	u := svc.ActiveUpgrade()
	switch {
	case u == nil:
		return nil
	case u.Practice:
		return kindError(ErrConflict, fmt.Errorf("the move of %s to version %s is being practised; wait until that is done, or cancel it", svc.Label(), u.To))
	}
	return kindError(ErrConflict, fmt.Errorf("%s is being moved to another version; wait until that is done, or cancel it", svc.Label()))
}

// movesColumn is a service's moves that still matter, and its newest one.
const movesColumn = `coalesce((SELECT jsonb_agg(to_jsonb(m) ORDER BY m.number) FROM service_moves m
	WHERE m.service_id = s.id AND (m.finished_at IS NULL OR m.cleanup <> '' OR m.forwarding
	  OR m.number = (SELECT max(number) FROM service_moves WHERE service_id = s.id))), '[]'::jsonb)`

// leftOn is Move.LeftOn.
const leftOn = "CASE status WHEN 'failed' THEN to_node ELSE from_node END"

const activeMoves = "status IN ('preparing', 'copying', 'starting', 'returning')"

// notMoving keeps the services s that are not being moved.
const notMoving = "NOT EXISTS (SELECT 1 FROM service_moves m WHERE m.service_id = s.id AND m.finished_at IS NULL)"

// runningCron asks whether a cron run of a service is running.
const runningCron = "SELECT EXISTS (SELECT 1 FROM cron_runs r JOIN cron_jobs j ON j.id = r.job_id WHERE j.service_id = $1 AND r.status = 'running')"

// StartMove begins moving a service to another server. It says no to
// whatever would make the move fail, or unsafe, that is known already. With
// useCopy the service starts on the copy of its files that an older move left
// on that server, and its files here become the copy that is left.
func (s *PostgresStore) StartMove(ctx context.Context, project, env, name, to string, useCopy bool, now time.Time) (Service, Change, error) {
	var svc Service
	var change Change
	err := s.placementTx(ctx, func(tx pgx.Tx) error {
		cur, err := s.getService(ctx, tx, project, environmentName(env), name, true)
		if err != nil {
			return err
		}
		if err := s.movable(ctx, tx, cur, to, useCopy); err != nil {
			return err
		}
		var number int
		if err := tx.QueryRow(ctx, "SELECT coalesce(max(number), 0) + 1 FROM service_moves WHERE service_id = $1", cur.ID).Scan(&number); err != nil {
			return err
		}
		// What an older move left here became the service's own files again:
		// only this move says from now on whether they can go.
		if _, err := tx.Exec(ctx, "UPDATE service_moves SET cleanup = '', cleanup_error = '', stray = false, forwarding = false WHERE service_id = $1 AND "+leftOn+" = $2",
			cur.ID, cur.NodeID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx,
			`INSERT INTO service_moves (id, service_id, number, from_node, to_node, volumes, status, use_copy, created_at) VALUES ($1, $2, $3, $4, $5, $6, 'preparing', $7, $8)`,
			newID("mov"), cur.ID, number, cur.NodeID, to, movingVolumes(cur), useCopy, now); err != nil {
			return err
		}
		change.Nodes = []string{cur.NodeID, to}
		if err := bumpNodes(ctx, tx, change.Nodes); err != nil {
			return err
		}
		svc, err = s.getServiceByID(ctx, tx, cur.ID)
		return err
	})
	return svc, change, err
}

// movingVolumes are the names on a server of the volumes a service's container
// uses, those Slipway adds included.
func movingVolumes(svc Service) []string {
	out := []string{}
	for _, v := range svc.Workload().Volumes {
		out = append(out, v.Name)
	}
	return out
}

func (s *PostgresStore) movable(ctx context.Context, tx pgx.Tx, cur Service, to string, useCopy bool) error {
	label := cur.Label()
	invalid := func(format string, args ...any) error { return kindError(ErrInvalid, fmt.Errorf(format, args...)) }
	conflict := func(format string, args ...any) error { return kindError(ErrConflict, fmt.Errorf(format, args...)) }
	switch {
	case cur.Preview:
		return invalid("%s is a preview; previews are not moved", label)
	case cur.Failover.Active():
		return conflict("%s has a second copy on another server; make that the main copy instead of moving it, or turn it off first", label)
	case cur.Autoscale != nil:
		return invalid("%s scales automatically, on servers Slipway chooses itself; turn that off, and scale it to 1, to move it", label)
	case cur.Replicas > 1:
		return invalid("%s runs as %d replicas on several servers, which Slipway places itself; scale it to 1 to move it", label, cur.Replicas)
	case cur.NodeID == "":
		return invalid("%s is not on a server yet", label)
	case cur.NodeID == to:
		return invalid("%s is on that server already", label)
	case cur.Restoring():
		return conflict("%s is being restored; wait until that is done", label)
	case cur.Spec.Image == "":
		return conflict("%s has not been built yet", label)
	case cur.Deploy.Status == DeployPending:
		return conflict("%s is being deployed; wait until that is done", label)
	}
	if err := steady(cur); err != nil {
		return err
	}
	volumes := movingVolumes(cur)
	var copied *Move
	for i, m := range cur.Moves {
		if m.Cleanup == CopyKept && m.LeftOn() == to {
			copied = &cur.Moves[i]
		}
	}
	switch {
	case useCopy && copied == nil:
		return conflict("that server has no copy of the files of %s", label)
	case copied != nil && copied.CopiedAt == nil && (useCopy || cur.strayOn(to)):
		return conflict("the copy on that server may not be whole, because a move to it broke off while it was copying, so %s cannot run on it. It may still have files that are nowhere else, so it is not replaced either. If you do not need them, delete it first with: slip move --clean-up --force %s", label, cur.Name)
	case useCopy:
		for _, v := range volumes {
			if !slices.Contains(copied.Volumes, v) {
				return conflict("the copy on that server does not have the volume %s", v)
			}
		}
	case copied != nil && cur.strayOn(to):
		return conflict("that server has a copy of the files of %s that may be the only one with what is in it, and moving there would replace it. To run %s on that copy, use: slip move --use-copy %s SERVER. If you do not need it, delete it first with: slip move --clean-up --force %s",
			label, cur.Name, cur.Name, cur.Name)
	}
	var arch [2]string
	for i, id := range []string{cur.NodeID, to} {
		var name string
		var meshed bool
		err := tx.QueryRow(ctx, "SELECT arch, coalesce(nullif(hostname, ''), id), mesh_index IS NOT NULL AND mesh_key <> '' FROM nodes WHERE id = $1", id).
			Scan(&arch[i], &name, &meshed)
		if errors.Is(err, pgx.ErrNoRows) {
			return kindError(ErrNotFound, fmt.Errorf("server %s does not exist", id))
		}
		if err != nil {
			return err
		}
		if !meshed && len(volumes) > 0 && !useCopy {
			return invalid("server %s is not on the private network between your servers, which the files are copied over", name)
		}
	}
	others, err := s.listServices(ctx, tx, "s.node_id = $1 AND s.id <> $2", cur.NodeID, cur.ID)
	if err != nil {
		return err
	}
	for _, o := range others {
		for _, v := range movingVolumes(o) {
			if slices.Contains(volumes, v) {
				return invalid("%s shares files with %s, and only one of them can move", label, o.Label())
			}
		}
	}
	if cur.Database != nil && !cur.Database.KeepsFiles() && !useCopy && arch[0] != "" && arch[1] != "" && arch[0] != arch[1] {
		return invalid("a database's files only work on the same kind of processor, and the servers have %s and %s; back it up and restore it into a new database there instead", arch[0], arch[1])
	}
	var busy bool
	if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM backups WHERE service_id = $1 AND status IN ('queued', 'running'))", cur.ID).Scan(&busy); err != nil {
		return err
	}
	if busy {
		return conflict("a backup or restore of %s is running; wait until that is done", label)
	}
	if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM service_moves WHERE service_id = $1 AND cleanup = 'deleting' AND "+leftOn+" = $2)", cur.ID, to).Scan(&busy); err != nil {
		return err
	}
	if busy {
		return conflict("an older copy of %s is still being deleted on that server; try again in a moment", label)
	}
	if err := tx.QueryRow(ctx, runningCron, cur.ID).Scan(&busy); err != nil {
		return err
	}
	if busy {
		return conflict("a cron job of %s is running; wait until that is done", label)
	}
	if err := s.fits(ctx, tx, cur.AsReplica(1, to)); err != nil {
		return invalid("that server cannot run it alongside its other services: %w", err)
	}
	return nil
}

// moveTx changes a service's active move, which must be the one numbered and
// be in one of the given states. ok is false if it no longer is.
func (s *PostgresStore) moveTx(ctx context.Context, serviceID string, number int, in []MoveStatus,
	fn func(tx pgx.Tx, svc Service, m Move) (Change, error)) (svc Service, change Change, ok bool, err error) {
	err = s.placementTx(ctx, func(tx pgx.Tx) error {
		cur, err := s.scanService(tx.QueryRow(ctx, serviceSelect+" WHERE s.id = $1 FOR UPDATE OF s", serviceID))
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		m := cur.ActiveMove()
		if m == nil || m.Number != number || !slices.Contains(in, m.Status) {
			svc = cur
			return nil
		}
		if change, err = fn(tx, cur, *m); err != nil {
			return err
		}
		if err := bumpNodes(ctx, tx, change.Nodes); err != nil {
			return err
		}
		ok = true
		svc, err = s.getServiceByID(ctx, tx, serviceID)
		return err
	})
	return svc, change, ok, err
}

// BeginMoveCopy stops the service so its files can be copied: the new server
// is ready for them. It waits, with ok false, while a deploy or a cron run of
// the service goes on, which could start a container that writes to them.
func (s *PostgresStore) BeginMoveCopy(ctx context.Context, serviceID string, number int, now time.Time) (Service, Change, bool, error) {
	busy := false
	svc, change, ok, err := s.moveTx(ctx, serviceID, number, []MoveStatus{MovePreparing}, func(tx pgx.Tx, svc Service, m Move) (Change, error) {
		if busy = svc.Deploy.Status == DeployPending; busy {
			return Change{}, nil
		}
		if err := tx.QueryRow(ctx, runningCron, serviceID).Scan(&busy); err != nil || busy {
			return Change{}, err
		}
		change := Change{Nodes: []string{m.FromNode, m.ToNode}}
		_, err := tx.Exec(ctx, "UPDATE service_moves SET status = 'copying', stopped_at = $3 WHERE service_id = $1 AND number = $2", serviceID, number, now)
		return change, err
	})
	return svc, change, ok && !busy, err
}

// ReplacedVolumes are the volumes an older move left on the server the active
// one goes to, which it may replace. Others there are not this service's.
func (s Service) ReplacedVolumes() []string {
	m := s.ActiveMove()
	if m == nil {
		return nil
	}
	var out []string
	for _, o := range s.Moves {
		if o.Number < m.Number && o.Cleanup == CopyKept && !o.Stray && o.LeftOn() == m.ToNode {
			for _, v := range o.Volumes {
				if !slices.Contains(out, v) {
					out = append(out, v)
				}
			}
		}
	}
	return out
}

// strayOn reports whether a server has a copy of the service's files that may
// be the only one with what is in it.
func (s Service) strayOn(nodeID string) bool {
	return slices.ContainsFunc(s.Moves, func(m Move) bool { return m.Cleanup == CopyKept && m.Stray && m.LeftOn() == nodeID })
}

// MoveCopied places the service on its new server: its files are there and
// the same.
func (s *PostgresStore) MoveCopied(ctx context.Context, serviceID string, number int, bytes, files int64, now time.Time) (Service, Change, bool, error) {
	return s.moveTx(ctx, serviceID, number, []MoveStatus{MoveCopying}, func(tx pgx.Tx, svc Service, m Move) (Change, error) {
		change := Change{Nodes: []string{m.FromNode, m.ToNode}}
		if err := relocate(ctx, tx, serviceID, m.FromNode, m.ToNode, now); err != nil {
			return change, err
		}
		// The copy replaced what an older move had left there, or is that.
		if _, err := tx.Exec(ctx, "UPDATE service_moves SET cleanup = '', cleanup_error = '', stray = false WHERE service_id = $1 AND number < $2 AND "+leftOn+" = $3",
			serviceID, number, m.ToNode); err != nil {
			return change, err
		}
		_, err := tx.Exec(ctx,
			`UPDATE service_moves SET status = 'starting', copied_at = $3, bytes = $4, total_bytes = $4, files = $5, forwarding = $6
			 WHERE service_id = $1 AND number = $2`, serviceID, number, now, bytes, files, len(svc.Domains) > 0)
		return change, err
	})
}

// relocate places a service on another server, its pin with it.
func relocate(ctx context.Context, tx pgx.Tx, serviceID, from, to string, now time.Time) error {
	_, err := tx.Exec(ctx,
		`UPDATE services SET node_id = $3, updated_at = $4,
		   pinned_node_id = CASE WHEN pinned_node_id = $2 THEN $3 ELSE pinned_node_id END WHERE id = $1`, serviceID, from, to, now)
	return err
}

// MoveArrived ends a move that worked: the service runs on its new server.
func (s *PostgresStore) MoveArrived(ctx context.Context, serviceID string, number int, now time.Time) (Service, Change, bool, error) {
	return s.moveTx(ctx, serviceID, number, []MoveStatus{MoveStarting}, func(tx pgx.Tx, svc Service, m Move) (Change, error) {
		change := Change{Nodes: []string{m.FromNode, m.ToNode}}
		cleanup := ""
		if len(m.Volumes) > 0 {
			cleanup = CopyKept
		}
		if _, err := tx.Exec(ctx, "UPDATE service_moves SET status = 'succeeded', finished_at = $3, cleanup = $4, stray = use_copy, message = '' WHERE service_id = $1 AND number = $2",
			serviceID, number, now, cleanup); err != nil {
			return change, err
		}
		if m.UseCopy {
			// It went back to older files: what it wrote since is only in the
			// copies on the other servers.
			if _, err := tx.Exec(ctx, "UPDATE service_moves SET stray = true WHERE service_id = $1 AND cleanup = 'kept'", serviceID); err != nil {
				return change, err
			}
		}
		// It serves its domains here itself again.
		_, err := tx.Exec(ctx, "UPDATE service_moves SET forwarding = false WHERE service_id = $1 AND from_node = $2", serviceID, m.ToNode)
		return change, err
	})
}

// FailMove ends a move that did not work, with the service back on the server
// it was on, whose files were never touched. If the new server was told to
// start it, the move is only returning until MoveReturned.
func (s *PostgresStore) FailMove(ctx context.Context, serviceID string, number int, message string, now time.Time) (Service, Change, bool, error) {
	return s.moveTx(ctx, serviceID, number, []MoveStatus{MovePreparing, MoveCopying, MoveStarting}, func(tx pgx.Tx, svc Service, m Move) (Change, error) {
		return failMove(ctx, tx, svc, m, message, now)
	})
}

func failMove(ctx context.Context, tx pgx.Tx, svc Service, m Move, message string, now time.Time) (Change, error) {
	change := Change{Nodes: []string{m.FromNode, m.ToNode}}
	if m.Status == MoveStarting {
		if err := relocate(ctx, tx, svc.ID, m.ToNode, m.FromNode, now); err != nil {
			return change, err
		}
		_, err := tx.Exec(ctx, "UPDATE service_moves SET status = 'returning', message = $3, forwarding = false WHERE service_id = $1 AND number = $2",
			svc.ID, m.Number, message)
		return change, err
	}
	cleanup := ""
	if m.Status != MovePreparing && len(m.Volumes) > 0 && !m.UseCopy {
		cleanup = CopyDeleting
		// What an older move had left there may be replaced in part by now, so
		// nothing may count on it any more.
		if _, err := tx.Exec(ctx, "UPDATE service_moves SET copied_at = NULL WHERE service_id = $1 AND number < $2 AND "+leftOn+" = $3",
			svc.ID, m.Number, m.ToNode); err != nil {
			return change, err
		}
	}
	_, err := tx.Exec(ctx,
		"UPDATE service_moves SET status = 'failed', finished_at = $3, message = $4, cleanup = $5, forwarding = false WHERE service_id = $1 AND number = $2",
		svc.ID, m.Number, now, message, cleanup)
	return change, err
}

// MoveReturned ends a move that was returning: nothing of the service runs on
// the new server any more. The copy there is kept, since the service may have
// written to it.
func (s *PostgresStore) MoveReturned(ctx context.Context, serviceID string, number int, now time.Time) (Service, Change, bool, error) {
	return s.moveTx(ctx, serviceID, number, []MoveStatus{MoveReturning}, func(tx pgx.Tx, svc Service, m Move) (Change, error) {
		return returned(ctx, tx, svc, m, now)
	})
}

func returned(ctx context.Context, tx pgx.Tx, svc Service, m Move, now time.Time) (Change, error) {
	cleanup := ""
	if len(m.Volumes) > 0 {
		cleanup = CopyKept
	}
	_, err := tx.Exec(ctx, "UPDATE service_moves SET status = 'failed', finished_at = $3, cleanup = $4, stray = $4 <> '' WHERE service_id = $1 AND number = $2",
		svc.ID, m.Number, now, cleanup)
	return Change{Nodes: []string{m.FromNode, m.ToNode}}, err
}

// AbandonMove takes a service back from a new server that is off for good,
// and so cannot say that it has stopped it.
func (s *PostgresStore) AbandonMove(ctx context.Context, serviceID string, number int, message string, now time.Time) (Service, Change, bool, error) {
	return s.moveTx(ctx, serviceID, number, []MoveStatus{MoveStarting, MoveReturning}, func(tx pgx.Tx, svc Service, m Move) (Change, error) {
		if m.Status == MoveStarting {
			if change, err := failMove(ctx, tx, svc, m, message, now); err != nil {
				return change, err
			}
		}
		return returned(ctx, tx, svc, m, now)
	})
}

// CancelMove stops a move before the service is told to start on its new
// server.
func (s *PostgresStore) CancelMove(ctx context.Context, project, env, name string, now time.Time) (Service, Change, error) {
	cur, err := s.GetService(ctx, project, env, name)
	if err != nil {
		return cur, Change{}, err
	}
	m := cur.ActiveMove()
	if m == nil {
		return cur, Change{}, kindError(ErrConflict, fmt.Errorf("%s is not being moved", cur.Label()))
	}
	svc, change, ok, err := s.moveTx(ctx, cur.ID, m.Number, []MoveStatus{MovePreparing, MoveCopying}, func(tx pgx.Tx, svc Service, m Move) (Change, error) {
		return failMove(ctx, tx, svc, m, "canceled", now)
	})
	if err == nil && !ok {
		err = kindError(ErrConflict, fmt.Errorf("%s was already told to start on its new server; if it does not start there, it goes back by itself", cur.Label()))
	}
	return svc, change, err
}

// SetMoveProgress records how much of a move's files is copied. It reports
// whether that changed.
func (s *PostgresStore) SetMoveProgress(ctx context.Context, serviceID string, number int, bytes, total int64) (bool, error) {
	tag, err := s.pool.Exec(ctx,
		`UPDATE service_moves SET bytes = $3, total_bytes = greatest(total_bytes, $4)
		 WHERE service_id = $1 AND number = $2 AND `+activeMoves+` AND (bytes <> $3 OR total_bytes < $4)`, serviceID, number, bytes, total)
	return tag.RowsAffected() > 0, err
}

// CleanUpMoves deletes the copies a service's moves left on other servers,
// and stops those servers passing its domains' requests on. It refuses when
// such a copy may be the only one with what is in it; force deletes it all the
// same, but never while the service has no other files.
func (s *PostgresStore) CleanUpMoves(ctx context.Context, project, env, name string, force bool, now time.Time) (Service, Change, error) {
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
		var numbers []int
		for _, m := range cur.Moves {
			if m.Cleanup != CopyKept && !m.Forwarding {
				continue
			}
			if m.Cleanup == CopyKept {
				if err := s.spare(ctx, tx, cur, m); err != nil {
					return err
				}
			}
			numbers = append(numbers, m.Number)
			change.Nodes = appendNode(change.Nodes, m.LeftOn())
		}
		if len(numbers) == 0 {
			return kindError(ErrConflict, fmt.Errorf("%s left nothing on another server", cur.Label()))
		}
		if cur.Strayed() && !force {
			return kindError(ErrConflict, fmt.Errorf("the copy %s left may be the only one with what is in it; clean up with force to delete it all the same", cur.Label()))
		}
		change.Nodes = appendNode(change.Nodes, cur.NodeID)
		if err := bumpNodes(ctx, tx, change.Nodes); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx,
			`UPDATE service_moves SET forwarding = false, cleanup_error = '', cleanup = CASE cleanup WHEN 'kept' THEN 'deleting' ELSE cleanup END
			 WHERE service_id = $1 AND number = ANY($2)`, cur.ID, numbers); err != nil {
			return err
		}
		svc, err = s.getServiceByID(ctx, tx, cur.ID)
		return err
	})
	return svc, change, err
}

// Strayed reports whether a copy that the service's moves left may be the only
// one with what is in it.
func (s Service) Strayed() bool {
	return slices.ContainsFunc(s.Moves, func(m Move) bool { return m.Cleanup == CopyKept && m.Stray })
}

// spare refuses to delete a copy that something needs.
func (s *PostgresStore) spare(ctx context.Context, tx pgx.Tx, cur Service, m Move) error {
	if cur.NodeID == "" && m.CopiedAt == nil {
		return kindError(ErrConflict, fmt.Errorf("%s is not on a server, and the copy may have files that are nowhere else, although it may not be whole. Start %s on a server first, then clean up", cur.Label(), cur.Name))
	}
	if cur.NodeID == "" {
		return kindError(ErrConflict, fmt.Errorf("%s is not on a server, so the copy may be the only one with its files. Pin it to the server that has the copy to run it there", cur.Label()))
	}
	others, err := s.listServices(ctx, tx, "s.node_id = $1 AND s.id <> $2", m.LeftOn(), cur.ID)
	if err != nil {
		return err
	}
	for _, o := range others {
		for _, v := range movingVolumes(o) {
			if slices.Contains(m.Volumes, v) {
				return kindError(ErrConflict, fmt.Errorf("%s uses the volume %s of the old copy", o.Label(), v))
			}
		}
	}
	return nil
}

// MoveCleaned records that a server deleted the copy a move left there, or
// why it could not; the copy is then there to delete again.
func (s *PostgresStore) MoveCleaned(ctx context.Context, serviceID string, number int, failure string) (Change, error) {
	var change Change
	err := s.placementTx(ctx, func(tx pgx.Tx) error {
		var node string
		err := tx.QueryRow(ctx,
			`UPDATE service_moves SET cleanup = CASE WHEN $3::text = '' THEN '' ELSE 'kept' END, cleanup_error = $3
			 WHERE service_id = $1 AND number = $2 AND cleanup = 'deleting' RETURNING `+leftOn, serviceID, number, failure).Scan(&node)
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

// ServicesMoving lists the services with a move a server still has a part in:
// one that goes on, a copy to delete, or requests to pass on. An empty id is
// every server.
func (s *PostgresStore) ServicesMoving(ctx context.Context, nodeID string) ([]Service, error) {
	return s.listServices(ctx, s.pool,
		`s.id IN (SELECT service_id FROM service_moves WHERE ($1 = '' OR from_node = $1 OR to_node = $1)
		   AND (`+activeMoves+` OR cleanup = 'deleting' OR forwarding))`, nodeID)
}

// leaveMoves settles the moves a server that is being removed has a part in.
// It refuses while a service is on its way off it: the files are only there.
// It also refuses while a service may be running on it although the old server
// has its files too: starting it there would make it run twice.
func (s *PostgresStore) leaveMoves(ctx context.Context, tx pgx.Tx, nodeID string, now time.Time) (Change, error) {
	var out Change
	services, err := s.listServices(ctx, tx,
		"s.id IN (SELECT service_id FROM service_moves WHERE (from_node = $1 OR to_node = $1) AND "+activeMoves+")", nodeID)
	if err != nil {
		return out, err
	}
	for _, svc := range services {
		m := svc.ActiveMove()
		if m.FromNode == nodeID {
			return out, kindError(ErrConflict, fmt.Errorf("%s is being moved off this server; wait until that is done, or cancel it", svc.Label()))
		}
		if m.Status == MoveStarting || m.Status == MoveReturning {
			return out, kindError(ErrConflict, fmt.Errorf("%s is being moved to this server and may be running on it; wait until that is done. If the server is off for good, take the service back first with: slip move --cancel --force %s", svc.Label(), svc.Name))
		}
		change, err := failMove(ctx, tx, svc, *m, "the server it was moving to was removed", now)
		if err != nil {
			return out, err
		}
		for _, id := range change.Nodes {
			out.Nodes = appendNode(out.Nodes, id)
		}
	}
	if _, err := tx.Exec(ctx,
		`UPDATE service_moves SET cleanup = '', stray = false, forwarding = false
		 WHERE NOT `+activeMoves+` AND `+leftOn+` = $1`, nodeID); err != nil {
		return out, err
	}
	// The services on this server lose the files they have here. What their
	// moves left elsewhere may be all there is of them now, so a clean-up
	// that still waits for its server must not happen any more. Only what a
	// copy that broke off made goes on being deleted. A copy that may not be
	// whole can still have files that are nowhere else.
	rows, err := tx.Query(ctx,
		`UPDATE service_moves SET cleanup = 'kept', stray = true
		 WHERE (cleanup = 'kept' OR cleanup <> '' AND copied_at IS NOT NULL) AND service_id IN (SELECT id FROM services WHERE node_id = $1) RETURNING `+leftOn, nodeID)
	if err != nil {
		return out, err
	}
	spared, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return out, err
	}
	for _, id := range spared {
		out.Nodes = appendNode(out.Nodes, id)
	}
	return out, bumpNodes(ctx, tx, out.Nodes)
}
