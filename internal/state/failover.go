package state

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Disdemon/DokForge/internal/failover"
	"github.com/Disdemon/DokForge/internal/workload"
)

// A Postgres database with a second copy on another server, that takes over
// when the first is lost. See docs/adr/0109-database-failover.md.

// FailoverStage is how far a database is with its second copy.
type FailoverStage string

// The stages, in order.
const (
	// FailoverPreparing: the keepers start; the database runs as before.
	FailoverPreparing FailoverStage = "preparing"
	// FailoverSwitching: the database starts again as the first copy.
	FailoverSwitching FailoverStage = "switching"
	// FailoverCopying: the second copy gets the data.
	FailoverCopying FailoverStage = "copying"
	// FailoverOn: there were two copies in step.
	FailoverOn FailoverStage = "on"
	// FailoverLeaving: the second copy goes, before the first runs alone.
	FailoverLeaving FailoverStage = "leaving"
	// FailoverOff: the database runs alone, and had a second copy once.
	FailoverOff FailoverStage = "off"
)

// Failover is a database's second copy.
type Failover struct {
	Stage FailoverStage `json:"stage"`
	// Since is when the stage began.
	Since time.Time `json:"since"`
	// Message says why DokForge turned it off by itself.
	Message string `json:"message,omitempty"`
	// Copies are where the two copies run, and Keepers where the three
	// keepers do, which vote on which copy is the main one.
	Copies  []FailoverPart `json:"copies"`
	Keepers []FailoverPart `json:"keepers"`
	// SwitchedAt is when another copy last became the main one.
	SwitchedAt *time.Time `json:"switched_at,omitempty"`

	codename    string
	keeperImage string
	timeline    int64
	passwords   failoverPasswords
}

// FailoverPart is a copy or a keeper on a server.
type FailoverPart struct {
	N int `json:"n"`
	// NodeID is empty once the server was removed from DokForge.
	NodeID string `json:"node_id,omitempty"`

	gen   int
	joins bool
}

// failoverPasswords are what the copies use among themselves.
type failoverPasswords struct {
	Replication string `json:"replication"`
	Status      string `json:"status"`
}

const labelFailover = "failovers.passwords"

// minFailoverVersion is the oldest Postgres a second copy is offered for.
const minFailoverVersion = 14

// failoverColumn is a service's failovers row with its parts, or null.
const failoverColumn = `(SELECT jsonb_build_object('stage', f.stage, 'since', f.since, 'message', f.message, 'codename', f.codename,
	'keeper_image', f.keeper_image, 'timeline', f.timeline, 'switched_at', f.switched_at, 'passwords', f.passwords,
	'parts', coalesce((SELECT jsonb_agg(jsonb_build_object('kind', p.kind, 'n', p.n, 'node_id', coalesce(p.node_id, ''), 'gen', p.gen, 'joins', p.joins) ORDER BY p.kind, p.n)
	                   FROM failover_parts p WHERE p.service_id = f.service_id), '[]'::jsonb))
	FROM failovers f WHERE f.service_id = s.id)`

// openFailover reads failoverColumn.
func (s *PostgresStore) openFailover(svc *Service, raw []byte) error {
	if raw == nil {
		return nil
	}
	var row struct {
		Stage       FailoverStage   `json:"stage"`
		Since       time.Time       `json:"since"`
		Message     string          `json:"message"`
		Codename    string          `json:"codename"`
		KeeperImage string          `json:"keeper_image"`
		Timeline    int64           `json:"timeline"`
		SwitchedAt  *time.Time      `json:"switched_at"`
		Passwords   json.RawMessage `json:"passwords"`
		Parts       []struct {
			Kind   string `json:"kind"`
			N      int    `json:"n"`
			NodeID string `json:"node_id"`
			Gen    int    `json:"gen"`
			Joins  bool   `json:"joins"`
		} `json:"parts"`
	}
	if err := json.Unmarshal(raw, &row); err != nil {
		return err
	}
	f := &Failover{Stage: row.Stage, Since: row.Since, Message: row.Message, SwitchedAt: row.SwitchedAt,
		codename: row.Codename, keeperImage: row.KeeperImage, timeline: row.Timeline,
		Copies: []FailoverPart{}, Keepers: []FailoverPart{}}
	for _, p := range row.Parts {
		part := FailoverPart{N: p.N, NodeID: p.NodeID, gen: p.Gen, joins: p.Joins}
		if p.Kind == "copy" {
			f.Copies = append(f.Copies, part)
		} else {
			f.Keepers = append(f.Keepers, part)
		}
	}
	if err := s.keys.openJSON(projectScope(svc.projectID), labelFailover, row.Passwords, &f.passwords); err != nil {
		return err
	}
	svc.Failover = f
	return nil
}

// Active reports whether there is a second copy, or one on its way.
func (f *Failover) Active() bool { return f != nil && f.Stage != FailoverOff }

// Copied reports whether the database runs as one of two copies.
func (f *Failover) Copied() bool { return f.Active() && f.Stage != FailoverPreparing }

// Timeline is the newest count of main copies DokForge heard of.
func (f *Failover) Timeline() int64 { return f.timeline }

// PrepareSQL is what the database has to be told before it can be copied.
func (f *Failover) PrepareSQL() string { return failover.PrepareSQL(f.passwords.Replication) }

// Nodes are the servers with a copy or a keeper.
func (f *Failover) Nodes() []string {
	var out []string
	if f != nil {
		for _, p := range slices.Concat(f.Copies, f.Keepers) {
			out = appendNode(out, p.NodeID)
		}
	}
	return out
}

// on returns the part on a server, nil if none.
func on(parts []FailoverPart, nodeID string) *FailoverPart {
	if i := slices.IndexFunc(parts, func(p FailoverPart) bool { return p.NodeID == nodeID && nodeID != "" }); i >= 0 {
		return &parts[i]
	}
	return nil
}

// Other is the copy that is not on the given server, nil if none.
func (f *Failover) Other(nodeID string) *FailoverPart {
	if i := slices.IndexFunc(f.Copies, func(p FailoverPart) bool { return p.NodeID != nodeID }); i >= 0 {
		return &f.Copies[i]
	}
	return nil
}

// CopyOn is the copy on a server, nil if none.
func (f *Failover) CopyOn(nodeID string) *FailoverPart {
	if f == nil {
		return nil
	}
	return on(f.Copies, nodeID)
}

// SecondRuns reports whether the second copy is meant to run by now.
func (f *Failover) SecondRuns() bool {
	return f.Active() && (f.Stage == FailoverCopying || f.Stage == FailoverOn)
}

func (svc Service) failoverCluster() failover.Cluster {
	f := svc.Failover
	c := failover.Cluster{
		Workload: svc.WorkloadName(), Service: svc.Name, Domain: MeshDomain(svc.Project, svc.Environment),
		Image: failover.Image(svc.Database.Version, f.codename), KeeperImage: f.keeperImage,
		ReplicationPassword: f.passwords.Replication, StatusPassword: f.passwords.Status,
	}
	for _, p := range f.Copies {
		c.Copies = append(c.Copies, p.N)
	}
	return c
}

// withFailover makes the workload of a database that is one of two copies, or
// was. It comes last.
func (svc Service) withFailover(w workload.Spec) workload.Spec {
	f := svc.Failover
	switch {
	case f == nil || svc.Database == nil || f.Stage == FailoverPreparing:
		return w
	case f.Stage == FailoverOff:
		return failover.Off(w)
	}
	n := 0
	if p := on(f.Copies, svc.NodeID); p != nil {
		n = p.N
	} else if len(f.Copies) > 0 {
		n = f.Copies[0].N
	}
	c := svc.failoverCluster()
	out, err := c.Copy(w, n)
	if err != nil {
		// Refused when it was set; see failoverFits.
		w.Command = nil
		out, _ = c.Copy(w, n)
	}
	return out
}

// failoverFits says why a database's settings cannot go with a second copy.
func (svc Service) failoverFits() error {
	if !svc.Failover.Active() {
		return nil
	}
	plain := svc
	plain.Failover = nil
	if _, err := failover.Parameters(plain.Workload().Command); err != nil {
		return fmt.Errorf("%s has a second copy on another server: %w", svc.Label(), err)
	}
	return nil
}

// MeshName is what the service's container is reached as in its environment.
// For one of two copies, the service's own name leads to a proxy instead.
func (svc Service) MeshName() string {
	if svc.Failover.Copied() {
		if p := on(svc.Failover.Copies, svc.NodeID); p != nil {
			return failover.CopyName(svc.Name, p.N)
		}
	}
	return svc.Name
}

// Standby reports whether this is the service as its second copy, as
// NodeServices returns it for that copy's server.
func (svc Service) Standby() bool { return svc.standby }

// asSecond is the service as its copy on another server than its own.
func (svc Service) asSecond(nodeID string) Service {
	svc.NodeID, svc.standby = nodeID, true
	return svc
}

// OnCopy is the service as its copy on a server.
func (svc Service) OnCopy(nodeID string) Service {
	if nodeID == svc.NodeID {
		return svc
	}
	return svc.asSecond(nodeID)
}

// FailoverWorkload is a workload that belongs to a database's second copy,
// with the name it is reached as.
type FailoverWorkload struct {
	Service string // its host name
	Spec    workload.Spec
	// Discard is set for one whose volume goes with it.
	Discard bool
}

// FailoverWorkloads are what a server of the database's environment runs
// beside the database: a proxy, and a keeper if it has one.
func (svc Service) FailoverWorkloads(nodeID string) []FailoverWorkload {
	f := svc.Failover
	if !f.Active() || svc.Database == nil {
		return nil
	}
	c := svc.failoverCluster()
	proxy := FailoverWorkload{Service: svc.Name, Spec: c.Proxy(false)}
	if f.Stage == FailoverPreparing {
		// The name still leads to the database itself. The proxy is there
		// already, so that nothing has to be fetched once it matters.
		proxy = FailoverWorkload{Service: failover.WaitingProxyName(svc.Name), Spec: c.Proxy(true)}
	}
	out := []FailoverWorkload{proxy}
	if k := on(f.Keepers, nodeID); k != nil {
		out = append(out, FailoverWorkload{Service: failover.KeeperName(svc.Name, k.N), Spec: c.Keeper(k.N, k.gen, k.joins), Discard: true})
	}
	return out
}

// FailoverServers are the servers chosen for a second copy, and for the third
// keeper; empty ones are for DokForge to choose.
type FailoverServers struct {
	Second, Third string
}

// errNotAlone refuses a change to a database that has a second copy.
func errNotAlone(svc Service, what string) error {
	return kindError(ErrConflict, fmt.Errorf("%s has a second copy on another server, which does not go together with %s yet; turn the second copy off first", svc.Label(), what))
}

// StartFailover gives a Postgres database a second copy. codename is the
// Debian release its container runs on, and away are the servers that are
// not connected.
func (s *PostgresStore) StartFailover(ctx context.Context, project, env, name string, want FailoverServers, codename string, away []string, now time.Time) (Service, Change, error) {
	if !failover.ValidCodename(codename) {
		return Service{}, Change{}, kindError(ErrInvalid, errors.New("DokForge could not tell which Debian release the database runs on"))
	}
	return s.changeFailover(ctx, project, env, name, func(tx pgx.Tx, cur Service) error {
		if err := s.failoverable(cur); err != nil {
			return err
		}
		second, third, err := s.failoverNodes(ctx, tx, cur, want, away)
		if err != nil {
			return err
		}
		passwords, err := s.keys.sealJSON(projectScope(cur.projectID), labelFailover, failoverPasswords{Replication: password(), Status: password()})
		if err != nil {
			return err
		}
		var first, gen int
		if err := tx.QueryRow(ctx, `INSERT INTO failovers (service_id, stage, since, codename, keeper_image, copies_made, keeper_gen, passwords)
			VALUES ($1, 'preparing', $2, $3, $4, 2, 1, $5)
			ON CONFLICT (service_id) DO UPDATE SET stage = 'preparing', since = $2, message = '', codename = $3, keeper_image = $4,
			  copies_made = failovers.copies_made + 2, keeper_gen = failovers.keeper_gen + 1, passwords = $5, timeline = 0, switched_at = NULL
			RETURNING copies_made - 1, keeper_gen`,
			cur.ID, now, codename, failover.Image(cur.Database.Version, codename), passwords).Scan(&first, &gen); err != nil {
			return err
		}
		for i, node := range []string{cur.NodeID, second} {
			if _, err := tx.Exec(ctx, "INSERT INTO failover_parts (service_id, kind, n, node_id) VALUES ($1, 'copy', $2, $3)", cur.ID, first+i, node); err != nil {
				return err
			}
		}
		for i, node := range []string{cur.NodeID, second, third} {
			if _, err := tx.Exec(ctx, "INSERT INTO failover_parts (service_id, kind, n, node_id, gen) VALUES ($1, 'keeper', $2, $3, $4)", cur.ID, i+1, node, gen); err != nil {
				return err
			}
		}
		made, err := s.getServiceByID(ctx, tx, cur.ID)
		if err != nil {
			return err
		}
		if err := s.failoverNamesFree(ctx, tx, made); err != nil {
			return err
		}
		return recordConfigChange(ctx, tx, cur.ID, []string{"second copy on another server: on"}, now)
	})
}

// failoverable says why a service cannot have a second copy.
func (s *PostgresStore) failoverable(svc Service) error {
	invalid := func(format string, args ...any) error {
		return kindError(ErrInvalid, fmt.Errorf(format, args...))
	}
	switch d := svc.Database; {
	case d == nil || d.Engine != EnginePostgres:
		return invalid("%s is not a Postgres database; only those can have a second copy", svc.Label())
	case svc.Failover.Active():
		return kindError(ErrConflict, fmt.Errorf("%s has a second copy already", svc.Label()))
	case svc.Preview:
		return invalid("a preview's databases are thrown away with it; they get no second copy")
	case strings.HasSuffix(d.Version, "-alpine"):
		return invalid("%s runs on Alpine's Postgres, for which there is no second copy; make a new database without -alpine and copy the data", svc.Label())
	case major(d.Version) < minFailoverVersion:
		return invalid("a second copy needs Postgres %d or newer", minFailoverVersion)
	case svc.NodeID == "" || svc.Restoring():
		return kindError(ErrConflict, fmt.Errorf("%s does not run yet", svc.Label()))
	case svc.PITR != nil:
		return kindError(ErrConflict, fmt.Errorf("%s has point-in-time recovery on, which does not go together with a second copy yet; turn it off first", svc.Label()))
	case svc.Public != nil:
		return kindError(ErrConflict, fmt.Errorf("%s has a public port, which does not go together with a second copy yet; turn public access off first", svc.Label()))
	}
	if err := steady(svc); err != nil {
		return err
	}
	svc.Failover = nil
	if _, err := failover.Parameters(svc.Workload().Command); err != nil {
		return invalid("%s: %w", svc.Label(), err)
	}
	return nil
}

// failoverNodes picks the servers for the second copy and the third keeper.
func (s *PostgresStore) failoverNodes(ctx context.Context, tx pgx.Tx, svc Service, want FailoverServers, away []string) (second, third string, err error) {
	rows, err := tx.Query(ctx, "SELECT id FROM nodes WHERE mesh_index IS NOT NULL AND mesh_key <> ''")
	if err != nil {
		return "", "", err
	}
	meshed, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return "", "", err
	}
	byLoad, err := nodesByLoad(ctx, tx, svc)
	if err != nil {
		return "", "", err
	}
	if !slices.Contains(meshed, svc.NodeID) {
		return "", "", kindError(ErrConflict, fmt.Errorf("the server of %s is not on the private network between servers yet", svc.Label()))
	}
	taken := []string{svc.NodeID}
	pick := func(wanted, what string) (string, error) {
		if wanted != "" {
			switch {
			case slices.Contains(taken, wanted):
				return "", kindError(ErrInvalid, errors.New("the main copy, the second copy and the third vote each need a server of their own"))
			case !slices.Contains(meshed, wanted):
				return "", kindError(ErrInvalid, fmt.Errorf("server %s does not exist, or is not on the private network between servers", wanted))
			case slices.Contains(away, wanted):
				return "", kindError(ErrConflict, fmt.Errorf("server %s is not connected", wanted))
			}
			taken = append(taken, wanted)
			return wanted, nil
		}
		for _, n := range byLoad {
			if slices.Contains(meshed, n.id) && !slices.Contains(taken, n.id) && !slices.Contains(away, n.id) &&
				n.id != want.Second && n.id != want.Third {
				taken = append(taken, n.id)
				return n.id, nil
			}
		}
		return "", kindError(ErrConflict, fmt.Errorf("a database that survives a lost server needs three servers that are connected; there is none left for %s", what))
	}
	if second, err = pick(want.Second, "the second copy"); err != nil {
		return "", "", err
	}
	third, err = pick(want.Third, "the third vote")
	return second, third, err
}

// failoverNamesFree checks that nothing else is called what the containers
// beside a database with a second copy are.
func (s *PostgresStore) failoverNamesFree(ctx context.Context, tx pgx.Tx, svc Service) error {
	names := []string{failover.WaitingProxyName(svc.Name)}
	for _, p := range svc.Failover.Copies {
		names = append(names, failover.CopyName(svc.Name, p.N))
	}
	var workloads []string
	for _, k := range svc.Failover.Keepers {
		names = append(names, failover.KeeperName(svc.Name, k.N))
		for _, w := range svc.FailoverWorkloads(k.NodeID) {
			if err := w.Spec.Validate(); err != nil {
				return kindError(ErrInvalid, fmt.Errorf("the name of %s is too long for a second copy: %w", svc.Label(), err))
			}
			workloads = append(workloads, w.Spec.Name)
		}
	}
	var taken string
	err := tx.QueryRow(ctx, `SELECT name FROM placements WHERE service_id <> $1 AND (workload = ANY($2)
		OR name = ANY($3) AND environment_id = (SELECT environment_id FROM services WHERE id = $1)) LIMIT 1`, svc.ID, workloads, names).Scan(&taken)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return kindError(ErrConflict, fmt.Errorf("the service %s has a name that the second copy of %s needs; rename it first", taken, svc.Label()))
}

// StopFailover has a database run alone again, on the server of its main
// copy. message is why, when nobody asked for it.
func (s *PostgresStore) StopFailover(ctx context.Context, project, env, name, message string, now time.Time) (Service, Change, error) {
	return s.changeFailover(ctx, project, env, name, func(tx pgx.Tx, cur Service) error {
		switch f := cur.Failover; {
		case !f.Active():
			return kindError(ErrConflict, fmt.Errorf("%s has no second copy", cur.Label()))
		case f.Stage == FailoverLeaving:
			return nil
		case f.Stage == FailoverPreparing:
			// Its container was not touched yet. The row stays for its counts
			// if it had a second copy before; without one, it never had any.
			if f.Copies[0].N > 1 {
				if err := endFailover(ctx, tx, cur.ID, message, now); err != nil {
					return err
				}
			} else if _, err := tx.Exec(ctx, "DELETE FROM failovers WHERE service_id = $1", cur.ID); err != nil {
				return err
			}
		default:
			if _, err := tx.Exec(ctx, "UPDATE failovers SET stage = 'leaving', since = $2, message = $3 WHERE service_id = $1", cur.ID, now, message); err != nil {
				return err
			}
		}
		return recordConfigChange(ctx, tx, cur.ID, []string{"second copy on another server: off"}, now)
	})
}

func endFailover(ctx context.Context, tx pgx.Tx, serviceID, message string, now time.Time) error {
	if _, err := tx.Exec(ctx, "DELETE FROM failover_parts WHERE service_id = $1", serviceID); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, "UPDATE failovers SET stage = 'off', since = $2, message = $3 WHERE service_id = $1", serviceID, now, message)
	return err
}

// AdvanceFailover moves a database on from one stage to the next, unless it
// is no longer at the first.
func (s *PostgresStore) AdvanceFailover(ctx context.Context, svc Service, to FailoverStage, now time.Time) (Service, Change, error) {
	from := svc.Failover.Stage
	return s.changeFailover(ctx, svc.Project, svc.Environment, svc.Name, func(tx pgx.Tx, cur Service) error {
		switch {
		case cur.ID != svc.ID || !cur.Failover.Active() || cur.Failover.Stage != from:
			return nil
		case to == FailoverOff:
			return endFailover(ctx, tx, cur.ID, cur.Failover.Message, now)
		}
		_, err := tx.Exec(ctx, "UPDATE failovers SET stage = $2, since = $3 WHERE service_id = $1", cur.ID, to, now)
		return err
	})
}

// SetFailoverMain records which server's copy is the main one, and that
// Patroni counted timeline changes so far. An older count is ignored: it is
// from a copy that does not know yet that it was replaced. moved is true when
// it is another server than before.
func (s *PostgresStore) SetFailoverMain(ctx context.Context, svc Service, nodeID string, timeline int64, now time.Time) (out Service, change Change, moved bool, err error) {
	out, change, err = s.changeFailover(ctx, svc.Project, svc.Environment, svc.Name, func(tx pgx.Tx, cur Service) error {
		f := cur.Failover
		if cur.ID != svc.ID || !f.Copied() || f.CopyOn(nodeID) == nil || timeline < f.timeline {
			return nil
		}
		if cur.NodeID == nodeID {
			_, err := tx.Exec(ctx, "UPDATE failovers SET timeline = $2 WHERE service_id = $1", cur.ID, timeline)
			return err
		}
		if timeline == f.timeline {
			return nil // both say so: wait for the one that counts on
		}
		moved = true
		// A pin would send it back to where its data is no longer the newest.
		if _, err := tx.Exec(ctx, "UPDATE services SET node_id = $2, pinned_node_id = NULL, updated_at = $3 WHERE id = $1", cur.ID, nodeID, now); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "UPDATE failovers SET timeline = $2, switched_at = $3 WHERE service_id = $1", cur.ID, timeline, now); err != nil {
			return err
		}
		return recordConfigChange(ctx, tx, cur.ID, []string{fmt.Sprintf("main copy: %s → %s", nodeLabel(ctx, tx, cur.NodeID), nodeLabel(ctx, tx, nodeID))}, now)
	})
	return out, change, moved, err
}

// nodeLabel is a server's name for people, or its ID.
func nodeLabel(ctx context.Context, tx pgx.Tx, id string) string {
	var name string
	if err := tx.QueryRow(ctx, "SELECT coalesce(nullif(hostname, ''), id) FROM nodes WHERE id = $1", id).Scan(&name); err != nil || name == "" {
		return "a removed server"
	}
	return name
}

// ReplaceFailover gives what a lost server had, the second copy, a vote or
// both, to another one. lost is empty for a server that was removed from
// DokForge, and to for DokForge to choose.
func (s *PostgresStore) ReplaceFailover(ctx context.Context, project, env, name, lost, to string, away []string, now time.Time) (Service, Change, error) {
	return s.changeFailover(ctx, project, env, name, func(tx pgx.Tx, cur Service) error {
		f := cur.Failover
		if f == nil || f.Stage != FailoverOn && f.Stage != FailoverCopying {
			return kindError(ErrConflict, fmt.Errorf("%s has no second copy that a server can be replaced for", cur.Label()))
		}
		is := func(p FailoverPart) bool { return p.NodeID == lost }
		ci, ki := slices.IndexFunc(f.Copies, is), slices.IndexFunc(f.Keepers, is)
		switch {
		case ci < 0 && ki < 0:
			return kindError(ErrInvalid, errors.New("that server has no part in the second copy"))
		case lost != "" && lost == cur.NodeID:
			return kindError(ErrConflict, fmt.Errorf("the main copy of %s runs there; make the other one the main copy first", cur.Label()))
		}
		// The third vote is worth less than a copy: a server that only votes
		// may take the copy, as long as the votes stay on three servers.
		have := f.Nodes()
		if to == "" {
			byLoad, err := nodesByLoad(ctx, tx, cur)
			if err != nil {
				return err
			}
			for _, n := range byLoad {
				var meshed bool
				if err := tx.QueryRow(ctx, "SELECT mesh_index IS NOT NULL AND mesh_key <> '' FROM nodes WHERE id = $1", n.id).Scan(&meshed); err != nil {
					return err
				}
				if meshed && !slices.Contains(have, n.id) && !slices.Contains(away, n.id) {
					to = n.id
					break
				}
			}
			if to == "" {
				return kindError(ErrConflict, errors.New("there is no other server that is connected and has no part in it yet; add one first"))
			}
		}
		var meshed bool
		if err := tx.QueryRow(ctx, "SELECT mesh_index IS NOT NULL AND mesh_key <> '' FROM nodes WHERE id = $1", to).Scan(&meshed); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		switch {
		case !meshed:
			return kindError(ErrInvalid, fmt.Errorf("server %s does not exist, or is not on the private network between servers", to))
		case slices.Contains(have, to):
			return kindError(ErrInvalid, errors.New("that server has a part in it already"))
		case slices.Contains(away, to):
			return kindError(ErrConflict, fmt.Errorf("server %s is not connected", to))
		}
		if ci >= 0 {
			// Another copy, with a number of its own: what the lost server
			// has left must not pass for it if it comes back.
			if _, err := tx.Exec(ctx, "DELETE FROM failover_parts WHERE service_id = $1 AND kind = 'copy' AND n = $2", cur.ID, f.Copies[ci].N); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `WITH f AS (UPDATE failovers SET copies_made = copies_made + 1, stage = 'copying', since = $3 WHERE service_id = $1 RETURNING copies_made)
				INSERT INTO failover_parts (service_id, kind, n, node_id) SELECT $1, 'copy', copies_made, $2 FROM f`, cur.ID, to, now); err != nil {
				return err
			}
		}
		if ki >= 0 {
			if _, err := tx.Exec(ctx, `WITH f AS (UPDATE failovers SET keeper_gen = keeper_gen + 1 WHERE service_id = $1 RETURNING keeper_gen)
				UPDATE failover_parts SET node_id = $3, joins = true, gen = f.keeper_gen FROM f WHERE service_id = $1 AND kind = 'keeper' AND n = $2`,
				cur.ID, f.Keepers[ki].N, to); err != nil {
				return err
			}
		}
		was := nodeLabel(ctx, tx, lost)
		return recordConfigChange(ctx, tx, cur.ID, []string{fmt.Sprintf("second copy: %s replaced by %s", was, nodeLabel(ctx, tx, to))}, now)
	})
}

// changeFailover runs a change to a database's second copy and tells every
// server of its environment, before and after: all of them have a proxy.
func (s *PostgresStore) changeFailover(ctx context.Context, project, env, name string, fn func(tx pgx.Tx, cur Service) error) (Service, Change, error) {
	var svc Service
	var change Change
	err := s.placementTx(ctx, func(tx pgx.Tx) error {
		cur, err := s.getService(ctx, tx, project, environmentName(env), name, true)
		if err != nil {
			return err
		}
		if change.Nodes, err = environmentNodes(ctx, tx, cur.ID); err != nil {
			return err
		}
		if err := fn(tx, cur); err != nil {
			return err
		}
		after, err := environmentNodes(ctx, tx, cur.ID)
		if err != nil {
			return err
		}
		for _, id := range after {
			change.Nodes = appendNode(change.Nodes, id)
		}
		if svc, err = s.getServiceByID(ctx, tx, cur.ID); err != nil {
			return err
		}
		return bumpNodes(ctx, tx, change.Nodes)
	})
	if err != nil {
		return Service{}, Change{}, err
	}
	return svc, change, nil
}

// environmentNodes are the servers of a service's environment.
func environmentNodes(ctx context.Context, q querier, serviceID string) ([]string, error) {
	rows, err := q.Query(ctx, `SELECT DISTINCT node_id FROM environment_nodes
		WHERE environment_id = (SELECT environment_id FROM services WHERE id = $1) ORDER BY node_id`, serviceID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

const activeFailover = "EXISTS (SELECT 1 FROM failovers f WHERE f.service_id = s.id AND f.stage <> 'off')"

// Failovers returns the databases that have a second copy, or are getting or
// losing one.
func (s *PostgresStore) Failovers(ctx context.Context) ([]Service, error) {
	return s.listServices(ctx, s.pool, activeFailover)
}

// NodeFailovers returns those in an environment the server is part of: it
// runs a proxy for each.
func (s *PostgresStore) NodeFailovers(ctx context.Context, nodeID string) ([]Service, error) {
	return s.listServices(ctx, s.pool, activeFailover+" AND s.environment_id IN (SELECT environment_id FROM environment_nodes WHERE node_id = $1)", nodeID)
}

// failoverNames are the containers of databases with a second copy that other
// servers of their environment reach by name.
const failoverNames = `SELECT s.environment_id, s.name || CASE p.kind WHEN 'copy' THEN '-copy-' ELSE '-keeper-' END || p.n AS name,
	s.workload || CASE p.kind WHEN 'copy' THEN '' ELSE '-keeper' END AS workload, p.node_id
	FROM failover_parts p JOIN services s ON s.id = p.service_id JOIN failovers f ON f.service_id = s.id
	WHERE p.node_id IS NOT NULL AND f.stage <> 'off' AND (p.kind = 'keeper' OR f.stage <> 'preparing')`
