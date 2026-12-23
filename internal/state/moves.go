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
			moves[i].Cleanup, moves[i].CleanupError, moves[i].Forwarding = "", "", false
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
	m := svc.ActiveMove()
	if m == nil {
		return nil
	}
	return kindError(ErrConflict, fmt.Errorf("%s is being moved to another server; wait until that is done, or cancel it", svc.Label()))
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
// whatever would make the move fail, or unsafe, that is known already.
func (s *PostgresStore) StartMove(ctx context.Context, project, env, name, to string, now time.Time) (Service, Change, error) {
	var svc Service
	var change Change
	err := s.placementTx(ctx, func(tx pgx.Tx) error {
		cur, err := s.getService(ctx, tx, project, environmentName(env), name, true)
		if err != nil {
			return err
		}
		if err := s.movable(ctx, tx, cur, to); err != nil {
			return err
		}
		var number int
		if err := tx.QueryRow(ctx, "SELECT coalesce(max(number), 0) + 1 FROM service_moves WHERE service_id = $1", cur.ID).Scan(&number); err != nil {
			return err
		}
		// What an older move left here became the service's own files again:
		// only this move says from now on whether they can go.
		if _, err := tx.Exec(ctx, "UPDATE service_moves SET cleanup = '', cleanup_error = '', forwarding = false WHERE service_id = $1 AND "+leftOn+" = $2",
			cur.ID, cur.NodeID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx,
			`INSERT INTO service_moves (id, service_id, number, from_node, to_node, volumes, status, created_at) VALUES ($1, $2, $3, $4, $5, $6, 'preparing', $7)`,
			newID("mov"), cur.ID, number, cur.NodeID, to, movingVolumes(cur), now); err != nil {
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

func (s *PostgresStore) movable(ctx context.Context, tx pgx.Tx, cur Service, to string) error {
	label := cur.Label()
	invalid := func(format string, args ...any) error { return kindError(ErrInvalid, fmt.Errorf(format, args...)) }
	conflict := func(format string, args ...any) error { return kindError(ErrConflict, fmt.Errorf(format, args...)) }
	switch {
	case cur.Preview:
		return invalid("%s is a preview; previews are not moved", label)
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
		if !meshed && len(volumes) > 0 {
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
	if cur.Database != nil && arch[0] != "" && arch[1] != "" && arch[0] != arch[1] {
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
		if o.Number < m.Number && o.Cleanup == CopyKept && o.LeftOn() == m.ToNode {
			for _, v := range o.Volumes {
				if !slices.Contains(out, v) {
					out = append(out, v)
				}
			}
		}
	}
	return out
}

// MoveCopied places the service on its new server: its files are there and
// the same.
func (s *PostgresStore) MoveCopied(ctx context.Context, serviceID string, number int, bytes, files int64, now time.Time) (Service, Change, bool, error) {
	return s.moveTx(ctx, serviceID, number, []MoveStatus{MoveCopying}, func(tx pgx.Tx, svc Service, m Move) (Change, error) {
		change := Change{Nodes: []string{m.FromNode, m.ToNode}}
		if err := relocate(ctx, tx, serviceID, m.FromNode, m.ToNode, now); err != nil {
			return change, err
		}
		// The copy replaced what an older move had left there.
		if _, err := tx.Exec(ctx, "UPDATE service_moves SET cleanup = '', cleanup_error = '' WHERE service_id = $1 AND number < $2 AND "+leftOn+" = $3",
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
		if _, err := tx.Exec(ctx, "UPDATE service_moves SET status = 'succeeded', finished_at = $3, cleanup = $4, message = '' WHERE service_id = $1 AND number = $2",
			serviceID, number, now, cleanup); err != nil {
			return change, err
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
	if m.Status != MovePreparing && len(m.Volumes) > 0 {
		cleanup = CopyDeleting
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
	_, err := tx.Exec(ctx, "UPDATE service_moves SET status = 'failed', finished_at = $3, cleanup = $4 WHERE service_id = $1 AND number = $2",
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
// such a copy may be the only one there is; only for a service that runs
// elsewhere does force delete it all the same.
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
			return kindError(ErrConflict, fmt.Errorf("%s is no longer on the server it moved to, so the copy on the other one may be the only one with its files. Check that it has them, then clean up with force", cur.Label()))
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

// Strayed reports whether the service has left the server it last moved to by
// other means than a move, such as when that server was removed. Its files did
// not come along then.
func (s Service) Strayed() bool {
	for _, m := range slices.Backward(s.Moves) {
		if m.Status == MoveSucceeded {
			return m.ToNode != s.NodeID && len(m.Volumes) > 0
		}
	}
	return false
}

// spare refuses to delete a copy that something needs.
func (s *PostgresStore) spare(ctx context.Context, tx pgx.Tx, cur Service, m Move) error {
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
func (s *PostgresStore) leaveMoves(ctx context.Context, tx pgx.Tx, nodeID string, now time.Time) error {
	services, err := s.listServices(ctx, tx,
		"s.id IN (SELECT service_id FROM service_moves WHERE (from_node = $1 OR to_node = $1) AND "+activeMoves+")", nodeID)
	if err != nil {
		return err
	}
	for _, svc := range services {
		m := svc.ActiveMove()
		if m.FromNode == nodeID {
			return kindError(ErrConflict, fmt.Errorf("%s is being moved off this server; wait until that is done, or cancel it", svc.Label()))
		}
		if m.Status == MoveStarting || m.Status == MoveReturning {
			return kindError(ErrConflict, fmt.Errorf("%s is being moved to this server and may be running on it; wait until that is done. If the server is off for good, take the service back first with: slip move --cancel --force %s", svc.Label(), svc.Name))
		}
		change, err := failMove(ctx, tx, svc, *m, "the server it was moving to was removed", now)
		if err != nil {
			return err
		}
		if err := bumpNodes(ctx, tx, change.Nodes); err != nil {
			return err
		}
	}
	_, err = tx.Exec(ctx,
		`UPDATE service_moves SET cleanup = '', forwarding = false
		 WHERE NOT `+activeMoves+` AND `+leftOn+` = $1`, nodeID)
	return err
}
