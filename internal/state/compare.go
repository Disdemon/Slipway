package state

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Disdemon/DokForge/internal/workload"
)

// Comparing two environments of a project, and copying what differs from one
// to the other: see docs/adr/0066-copying-changes.md.

// Comparison is what one environment has that another does not. What waits
// for review in the target counts as made; in the source it does not.
type Comparison struct {
	From string `json:"from"`
	To   string `json:"to"`
	// Revision names what was compared: copying from it fails if something
	// changed since.
	Revision string       `json:"revision"`
	Services []Difference `json:"services"`
	// Same is how many services do not differ.
	Same int `json:"same"`
}

// Difference is how one service differs.
type Difference struct {
	Name   string `json:"name"`
	Shared bool   `json:"shared,omitempty"`
	// Status is changed, new for a service only From has, or extra for one
	// only To has.
	Status string `json:"status"`
	// Changes are what copying does to it: From is what the target says
	// now, To what it will say.
	Changes []HeldChange `json:"changes"`
	// Secrets are the names the target has no value for. Values are never
	// copied: it needs its own.
	Secrets []string `json:"secrets,omitempty"`
	// Along are the shared variables a new service uses and the target does
	// not have: they are copied with it. Needs are the services it uses and
	// the target does not have.
	Along []string `json:"along,omitempty"`
	Needs []string `json:"needs,omitempty"`
	// Notes say what differs and cannot be copied.
	Notes []string `json:"notes,omitempty"`
}

// CopyRequest is what to copy from one environment to another.
type CopyRequest struct {
	From string `json:"from"`
	// Revision is that of the comparison, or empty to not check it.
	Revision string `json:"revision,omitempty"`
	// Changes are of services both have, New the services to make.
	Changes []CopyPick `json:"changes,omitempty"`
	New     []string   `json:"new,omitempty"`
	// Secrets are values for the target's own secrets.
	Secrets []CopySecret `json:"secrets,omitempty"`
}

// CopyPick is one change of a comparison.
type CopyPick struct {
	Service string `json:"service,omitempty"`
	Shared  bool   `json:"shared,omitempty"`
	Change  string `json:"change"`
}

// CopySecret is a secret a comparison says is missing, with its new value.
type CopySecret struct {
	Service string `json:"service,omitempty"`
	Shared  bool   `json:"shared,omitempty"`
	Name    string `json:"name"`
	Value   string `json:"value"`
}

// CopiedChanges is what copying did.
type CopiedChanges struct {
	// Count is how many changes and secrets were copied to services both
	// have, New the services made.
	Count int
	New   []Service
	// Waiting is true when the changes wait for review in the target.
	Waiting bool
	Effects []HeldEffect
	// Build and Uploads are as in EnvironmentCopy.
	Build   []Service
	Uploads map[string]string
	Notes   []string
	Change  Change
}

// namesIn maps the literal names of an environment's services, such as
// shop-db and db.shop.internal, to those they have in another: a copy never
// talks to the source's services by accident.
func namesIn(services []Service, project, env string) map[string]string {
	names := map[string]string{}
	for _, svc := range services {
		names[svc.WorkloadName()] = environmentPrefix(project, env) + "-" + svc.Name
		names[svc.PrivateHost()] = Service{Project: project, Environment: env, Name: svc.Name}.PrivateHost()
	}
	return names
}

// comparing is the two environments of a comparison, with their services.
type comparing struct {
	from, to             envRow
	source, target       []Service
	fromShared, toShared Service
	names                map[string]string
}

func (s *PostgresStore) loadComparing(ctx context.Context, q querier, project, from, to string) (comparing, error) {
	var c comparing
	if environmentName(from) == environmentName(to) {
		return c, kindError(ErrInvalid, errors.New("pick two different environments"))
	}
	for _, x := range []struct {
		env      string
		row      *envRow
		services *[]Service
		shared   *Service
	}{{from, &c.from, &c.source, &c.fromShared}, {to, &c.to, &c.target, &c.toShared}} {
		var err error
		if *x.row, err = lookupEnvironment(ctx, q, project, x.env); err != nil {
			return c, err
		}
		if x.row.preview {
			return c, kindError(ErrInvalid, fmt.Errorf("%s is a preview, which follows the environment it is of; pick a lasting one", x.env))
		}
		if *x.services, err = s.listServices(ctx, q, "s.environment_id = $1", x.row.id); err != nil {
			return c, err
		}
		if *x.shared, err = s.loadShared(ctx, q, x.row.id); err != nil {
			return c, err
		}
	}
	c.names = namesIn(c.source, project, to)
	return c, nil
}

func byName(services []Service, name string) (Service, bool) {
	i := slices.IndexFunc(services, func(s Service) bool { return s.Name == name })
	if i < 0 {
		return Service{}, false
	}
	return services[i], true
}

// uses returns the shared variables and the services that a service of the
// source refers to and the target does not have.
func (c comparing) uses(svc Service) (along, needs []string) {
	seen := map[string]bool{}
	var look func(vars map[string]string)
	look = func(vars map[string]string) {
		for _, k := range slices.Sorted(maps.Keys(vars)) {
			for _, m := range referenceRe.FindAllStringSubmatch(vars[k], -1) {
				if ref := m[1] + "." + m[2]; seen[ref] {
					continue
				} else {
					seen[ref] = true
				}
				if m[1] != SharedName {
					if _, there := byName(c.target, m[1]); !there && m[1] != svc.Name && !slices.Contains(needs, m[1]) {
						needs = append(needs, m[1])
					}
					continue
				}
				v, ok := c.fromShared.Spec.Env[m[2]]
				if ok && !hasKey(rawVars(c.toShared), m[2]) {
					along = append(along, m[2])
					look(map[string]string{m[2]: v})
				}
			}
		}
	}
	look(svc.Spec.Env)
	return along, needs
}

// like returns dst with what src has, as far as that can be copied: not its
// secrets, the ports open on its server, or an image that a build made. Of a
// database only the limits are.
func like(src, dst Service, names map[string]string) (want Service, secrets, notes []string) {
	want = dst
	if (src.Database == nil) != (dst.Database == nil) {
		return dst, nil, []string{"it is a database in one of the two, and not in the other"}
	}
	if src.Database != nil {
		want.Spec.MemoryBytes, want.Spec.CPUMillis = src.Spec.MemoryBytes, src.Spec.CPUMillis
		want.Spec.MemoryReserved, want.Spec.CPUReserved = src.Spec.MemoryReserved, src.Spec.CPUReserved
		if a, b := *src.Database, *dst.Database; a.Engine != b.Engine || a.Version != b.Version {
			notes = append(notes, fmt.Sprintf("it runs %s there and %s here; change a database's version in its own settings", a.Image(), b.Image()))
		}
		return want, nil, notes
	}
	spec := copySpec(src.Spec)
	spec.Name, spec.Ports, spec.Files = dst.Spec.Name, dst.Spec.Ports, nil
	if src.Git != nil || dst.Git != nil {
		spec.Image, spec.Digest = dst.Spec.Image, dst.Spec.Digest
		if (src.Git == nil) != (dst.Git == nil) {
			notes = append(notes, "it is built from code in one of the two, and runs an image in the other")
		}
	}
	if spec.Image == dst.Spec.Image && spec.Digest == "" {
		spec.Digest = dst.Spec.Digest
	}
	// A name that is a secret in either is each one's own.
	for k, v := range spec.Env {
		if _, secret := dst.Secrets[k]; secret {
			delete(spec.Env, k)
		} else {
			spec.Env[k] = rewriteNames(v, names)
		}
	}
	for k := range src.Secrets {
		if v, ok := dst.Spec.Env[k]; ok {
			spec.Env[k] = v
		}
	}
	for _, f := range src.Spec.Files {
		_, secret := src.Secrets[f.Variable]
		if secret && fileVariable(dst, f.Path) == "" {
			notes = append(notes, fmt.Sprintf("the config file %s is secret, so add it with its own content", f.Path))
			continue
		}
		spec.Files = append(spec.Files, f)
	}
	for _, f := range dst.Spec.Files {
		// The variable of a file is the target's own where it has one.
		if i := slices.IndexFunc(spec.Files, func(o workload.File) bool { return o.Path == f.Path }); i >= 0 && spec.Files[i].Variable != f.Variable {
			if v, ok := spec.Env[spec.Files[i].Variable]; ok {
				delete(spec.Env, spec.Files[i].Variable)
				if _, secret := dst.Secrets[f.Variable]; !secret {
					spec.Env[f.Variable] = v
				}
			}
			spec.Files[i].Variable = f.Variable
		}
	}
	for k := range src.Secrets {
		_, plain := dst.Spec.Env[k]
		_, secret := dst.Secrets[k]
		if !plain && !secret && fileOf(k, src) == "" {
			secrets = append(secrets, k)
		}
	}
	slices.Sort(secrets)
	want.Spec = spec
	if src.Git != nil && dst.Git != nil {
		has := func(k string) bool {
			_, plain := spec.Env[k]
			_, secret := dst.Secrets[k]
			return plain || secret
		}
		want.BuildVars = map[string]BuildScope{}
		for k, v := range src.BuildVars {
			if has(k) {
				want.BuildVars[k] = v
			}
		}
		for k, v := range dst.BuildVars {
			if !has(k) {
				want.BuildVars[k] = v
			}
		}
	}
	return want, secrets, notes
}

func fileVariable(svc Service, path string) string {
	for _, f := range svc.Spec.Files {
		if f.Path == path {
			return f.Variable
		}
	}
	return ""
}

// difference is how a service of the target, with what waits for it, differs
// from the source's.
func difference(src, dst Service, names map[string]string) (d Difference, staged, want Service, err error) {
	d = Difference{Name: dst.Name, Shared: dst.shared, Status: "changed"}
	if d.Shared {
		d.Name = SharedName
	}
	if staged, err = dst.held.on(dst); err != nil {
		return d, staged, want, err
	}
	want, d.Secrets, d.Notes = like(src, staged, names)
	d.Changes = heldChanges(staged, want, nil)
	return d, staged, want, nil
}

func (d Difference) empty() bool { return len(d.Changes)+len(d.Secrets)+len(d.Notes) == 0 }

func (s *PostgresStore) comparedRevision(ctx context.Context, q querier, c comparing) (string, error) {
	from, err := s.revision(ctx, q, c.from.id)
	if err != nil {
		return "", err
	}
	to, err := s.revision(ctx, q, c.to.id)
	return from + "-" + to, err
}

// CompareEnvironments implements Store.
func (s *PostgresStore) CompareEnvironments(ctx context.Context, project, from, to string) (Comparison, error) {
	out := Comparison{From: environmentName(from), To: environmentName(to), Services: []Difference{}}
	err := pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		c, err := s.loadComparing(ctx, tx, project, from, to)
		if err != nil {
			return err
		}
		if d, _, _, err := difference(c.fromShared, c.toShared, c.names); err != nil {
			return err
		} else if !d.empty() {
			out.Services = append(out.Services, d)
		}
		for _, src := range c.source {
			dst, ok := byName(c.target, src.Name)
			if !ok {
				d := Difference{Name: src.Name, Status: "new", Changes: []HeldChange{}, Secrets: sortedKeys(ownSecrets(src))}
				d.Along, d.Needs = c.uses(src)
				d.Secrets = slices.DeleteFunc(d.Secrets, func(k string) bool { return fileOf(k, src) != "" })
				out.Services = append(out.Services, d)
				continue
			}
			d, _, _, err := difference(src, dst, c.names)
			if err != nil {
				return err
			}
			if d.empty() {
				out.Same++
			} else {
				out.Services = append(out.Services, d)
			}
		}
		for _, dst := range c.target {
			if _, ok := byName(c.source, dst.Name); !ok {
				out.Services = append(out.Services, Difference{Name: dst.Name, Status: "extra", Changes: []HeldChange{}})
			}
		}
		out.Revision, err = s.comparedRevision(ctx, tx, c)
		return err
	})
	return out, err
}

// picked is what is copied to one service both have.
type picked struct {
	changes []string
	secrets map[string]string
}

// pick returns the difference from staged to want with only what was picked.
func (p picked) pick(d Difference, staged, want, src Service, by heldBy) (*held, error) {
	h, err := holdBetween(staged, want, nil, by)
	if err != nil {
		return nil, err
	}
	chosen := map[string]bool{}
	for _, id := range p.changes {
		if !slices.ContainsFunc(d.Changes, func(c HeldChange) bool { return c.ID == id }) {
			return nil, kindError(ErrInvalid, fmt.Errorf("%s does not differ in %s", d.Name, id))
		}
		chosen[id] = true
	}
	for _, c := range d.Changes {
		if !chosen[c.ID] {
			if h = h.without(c.ID, staged); h == nil {
				h = &held{}
			}
		}
	}
	// What a review does not show is not copied unseen.
	maps.DeleteFunc(h.Spec, func(k string, _ json.RawMessage) bool {
		if k == "digest" {
			k = "image" // the version of it
		}
		return !chosen["setting:"+k]
	})
	for k, v := range p.secrets {
		if !slices.Contains(d.Secrets, k) {
			return nil, kindError(ErrInvalid, fmt.Errorf("%s does not miss a secret %s", d.Name, k))
		}
		if h.Secrets == nil {
			h.Secrets = map[string]*string{}
		}
		h.Secrets[k] = &v
		if scope, ok := src.BuildVars[k]; ok && staged.Git != nil {
			if h.BuildVars == nil {
				h.BuildVars = map[string]BuildScope{}
			}
			h.BuildVars[k] = scope
		}
	}
	return h, nil
}

// CopyChanges implements Store.
func (s *PostgresStore) CopyChanges(ctx context.Context, project, to string, req CopyRequest, now time.Time) (CopiedChanges, error) {
	var out CopiedChanges
	if len(req.Changes)+len(req.New)+len(req.Secrets) == 0 {
		return out, kindError(ErrInvalid, errors.New("pick what to copy"))
	}
	err := s.placementTx(ctx, func(tx pgx.Tx) error {
		out = CopiedChanges{}
		c, err := s.loadComparing(ctx, tx, project, req.From, to)
		if err != nil {
			return err
		}
		if req.Revision != "" {
			if now, err := s.comparedRevision(ctx, tx, c); err != nil {
				return err
			} else if now != req.Revision {
				return kindError(ErrConflict, errors.New("something changed since you compared them; look again before you copy"))
			}
		}
		picks := map[string]picked{}
		at := func(service string, shared bool) (string, picked) {
			if shared {
				service = sharedKey
			}
			p, ok := picks[service]
			if !ok {
				p.secrets = map[string]string{}
			}
			return service, p
		}
		for _, x := range req.Changes {
			key, p := at(x.Service, x.Shared)
			if !slices.Contains(p.changes, x.Change) {
				p.changes = append(p.changes, x.Change)
				out.Count++
			}
			picks[key] = p
		}
		for _, x := range req.Secrets {
			key, p := at(x.Service, x.Shared)
			if x.Value == "" {
				return kindError(ErrInvalid, fmt.Errorf("give %s a value", x.Name))
			}
			p.secrets[x.Name] = x.Value
			picks[key] = p
			out.Count++
		}

		// The services to make, and the values for their secrets.
		var fresh []Service
		along := map[string]*string{}
		initial := map[string]map[string]string{}
		for _, name := range req.New {
			src, ok := byName(c.source, name)
			if !ok {
				return kindError(ErrInvalid, fmt.Errorf("%s has no service %s", scopeLabel(project, req.From), name))
			}
			if _, ok := byName(c.target, name); ok {
				return kindError(ErrConflict, fmt.Errorf("%s has a service %s already", scopeLabel(project, to), name))
			}
			if _, ok := byName(fresh, name); ok {
				continue
			}
			p := picks[name]
			if len(p.changes) > 0 {
				return kindError(ErrInvalid, fmt.Errorf("%s is new in %s: it is copied whole", name, environmentName(to)))
			}
			for k := range p.secrets {
				if _, ok := ownSecrets(src)[k]; !ok {
					return kindError(ErrInvalid, fmt.Errorf("%s has no secret %s", name, k))
				}
			}
			// They come with the service, so they are no changes of their own.
			out.Count -= len(p.secrets)
			initial[name] = p.secrets
			delete(picks, name)
			fresh = append(fresh, src)
			vars, _ := c.uses(src)
			for _, k := range vars {
				v := rewriteNames(c.fromShared.Spec.Env[k], c.names)
				along[k] = &v
			}
		}
		if p, ok := picks[sharedKey]; ok {
			had := len(p.changes)
			p.changes = slices.DeleteFunc(p.changes, func(id string) bool { return along[strings.TrimPrefix(id, "variable:")] != nil })
			out.Count -= had - len(p.changes)
			if picks[sharedKey] = p; len(p.changes)+len(p.secrets) == 0 {
				delete(picks, sharedKey)
			}
		}

		// What is picked, by service.
		by := heldBy{Name: ActorFrom(ctx).Name, At: now}
		out.Waiting = Holding(ctx, c.toShared.ReviewChanges)
		chosen := map[string]*held{}
		targets := map[string]Service{}
		for _, key := range slices.Sorted(maps.Keys(picks)) {
			src, dst := c.fromShared, c.toShared
			if key != sharedKey {
				var a, b bool
				src, a = byName(c.source, key)
				dst, b = byName(c.target, key)
				if !a || !b {
					return kindError(ErrInvalid, fmt.Errorf("%s is not a service of both environments", key))
				}
			}
			d, staged, want, err := difference(src, dst, c.names)
			if err != nil {
				return err
			}
			h, err := picks[key].pick(d, staged, want, src, by)
			if err != nil {
				return err
			}
			if out.Waiting {
				if want, err = h.on(staged); err != nil {
					return err
				}
				if h, err = holdBetween(dst, want, dst.held, by); err != nil {
					return err
				}
			}
			chosen[key], targets[key] = h, dst
		}
		save := func() error {
			for key, h := range chosen {
				var err error
				if key == sharedKey {
					err = s.saveSharedHeld(ctx, tx, c.to.id, c.to.projectID, h)
				} else {
					err = s.saveHeld(ctx, tx, targets[key], h)
				}
				if err != nil {
					return err
				}
			}
			return nil
		}
		addNew := func() error {
			if len(fresh) == 0 {
				return nil
			}
			if len(along) > 0 {
				// They do not wait: the service starts now, and nothing
				// else had them.
				_, change, err := s.changeSharedTx(ctx, tx, project, to, c.to, now, false, "shared variables changed", func(shared Service) (Service, error) {
					shared.Spec.Env = patch(shared.Spec.Env, along)
					return shared, nil
				})
				if err != nil {
					return err
				}
				out.Change.merge(change)
			}
			return s.copyNew(ctx, tx, project, to, req.From, fresh, initial, c.names, now, &out)
		}
		if out.Waiting {
			if err := addNew(); err != nil {
				return err
			}
			if err := save(); err != nil {
				return err
			}
			for _, key := range slices.Sorted(maps.Keys(chosen)) {
				if err := s.tryHeld(ctx, tx, project, to, key, now); err != nil {
					return fmt.Errorf("nothing was copied: %w", err)
				}
			}
			return nil
		}
		return s.copyAtOnce(ctx, tx, project, to, c.to, "copied from "+environmentName(req.From), now, save, addNew, &out)
	})
	return out, err
}

// copyAtOnce deploys what save holds, without what waited before, which goes
// on waiting. The new services come in between: they may need a shared
// variable that is copied, and a change may need them.
func (s *PostgresStore) copyAtOnce(ctx context.Context, tx pgx.Tx, project, env string, e envRow, message string, now time.Time,
	save, addNew func() error, out *CopiedChanges) error {
	var shared []byte
	if err := tx.QueryRow(ctx, "SELECT shared_held FROM environments WHERE id = $1", e.id).Scan(&shared); err != nil {
		return err
	}
	waited := map[string][]byte{}
	rows, err := tx.Query(ctx, "SELECT id, held FROM services WHERE environment_id = $1 AND held IS NOT NULL", e.id)
	if err != nil {
		return err
	}
	for rows.Next() {
		var id string
		var raw []byte
		if err := rows.Scan(&id, &raw); err != nil {
			return err
		}
		waited[id] = raw
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, "UPDATE services SET held = NULL WHERE environment_id = $1", e.id); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, "UPDATE environments SET shared_held = NULL WHERE id = $1", e.id); err != nil {
		return err
	}
	if err := save(); err != nil {
		return err
	}
	apply := func() (heldPlan, error) {
		plan, err := s.applyHeld(ctx, tx, project, env, e, message, now)
		if err != nil {
			return plan, err
		}
		out.Change.merge(plan.change)
		for _, eff := range plan.effects {
			out.Effects = slices.DeleteFunc(out.Effects, func(o HeldEffect) bool { return o.Name == eff.Name })
			out.Effects = append(out.Effects, eff)
		}
		return plan, nil
	}
	plan, err := apply()
	if err != nil {
		return err
	}
	if err := addNew(); err != nil {
		return err
	}
	if len(plan.failed) > 0 {
		if plan, err = apply(); err != nil {
			return err
		}
	}
	for _, key := range slices.Sorted(maps.Keys(plan.failed)) {
		return fmt.Errorf("nothing was copied: %w", plan.failed[key])
	}
	for id, raw := range waited {
		if _, err := tx.Exec(ctx, "UPDATE services SET held = $2 WHERE id = $1", id, raw); err != nil {
			return err
		}
	}
	_, err = tx.Exec(ctx, "UPDATE environments SET shared_held = $2 WHERE id = $1", e.id, shared)
	return err
}

// copyNew makes services of another environment in env, with the values
// given for their secrets.
func (s *PostgresStore) copyNew(ctx context.Context, tx pgx.Tx, project, env, from string, services []Service, secrets map[string]map[string]string,
	names map[string]string, now time.Time, out *CopiedChanges) error {
	e, err := lookupEnvironment(ctx, tx, project, env)
	if err != nil {
		return err
	}
	there, err := s.listServices(ctx, tx, "s.environment_id = $1", e.id)
	if err != nil {
		return err
	}
	items, uploads, notes, err := copyItems(ctx, tx, services, names)
	if err != nil {
		return err
	}
	for i, it := range items {
		items[i].settings.initialSecrets = secrets[it.from.Name]
	}
	res, err := s.copyServices(ctx, tx, project, environmentName(env), items, now, "", "copied from "+environmentName(from), there...)
	if err != nil {
		return err
	}
	out.New, out.Build, out.Uploads = res.services, res.build, uploads
	out.Change.merge(res.change)
	out.Notes = append(slices.DeleteFunc(res.notes, func(n string) bool {
		return !slices.ContainsFunc(services, func(b Service) bool { return strings.HasPrefix(n, b.Name+"'s ") })
	}), notes...)
	for _, b := range services {
		missing := ownSecrets(b)
		maps.DeleteFunc(missing, func(k, _ string) bool { _, ok := secrets[b.Name][k]; return ok })
		if len(missing) > 0 {
			out.Notes = append(out.Notes, fmt.Sprintf("%s still needs a value for %s", b.Name, joinKeys(missing)))
		}
		out.Notes = append(out.Notes, leftBehind(b)...)
	}
	return nil
}

// leftBehind says what a copy of a service in another environment does not
// have.
func leftBehind(b Service) []string {
	var out []string
	if b.Database != nil {
		out = append(out, fmt.Sprintf("%s is a new, empty %s with its own passwords", b.Name, b.Database.Noun()))
	}
	if len(b.Domains) > 0 {
		out = append(out, fmt.Sprintf("%s's domains are not copied; a domain belongs to one service", b.Name))
	}
	return out
}
