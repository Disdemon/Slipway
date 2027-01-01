package state

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Disdemon/DokForge/internal/workload"
)

// Shared variables: see docs/adr/0063-shared-variables.md. They belong to an
// environment. For references they are a service that does not run, named
// SharedName, so that ${{shared.NAME}} resolves, redeploys and masks as any
// other reference does.

// SharedName is what references to shared variables start with.
const SharedName = "shared"

const labelSharedSecrets = "environments.shared_secrets"

// maxShared is how many shared variables an environment may have.
const maxShared = 512

var sharedNameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// SharedVariables are the shared variables of an environment, without the
// values of the secrets.
type SharedVariables struct {
	Env        map[string]string `json:"env"`
	SecretKeys []string          `json:"secret_keys"`
	// UsedBy names the services that refer to each variable.
	UsedBy map[string][]string `json:"used_by"`
	// Store is the outside secret store some of the secrets come from.
	Store *SecretStoreView `json:"store,omitempty"`
	// ReviewChanges and Held are as a Service's.
	ReviewChanges bool      `json:"review_changes,omitempty"`
	Held          *HeldView `json:"held,omitempty"`
}

// hasVariables reports whether there are any.
func (s Service) hasVariables() bool { return len(s.Spec.Env)+len(s.Secrets) > 0 }

// loadShared returns an environment's shared variables, as a service.
func (s *PostgresStore) loadShared(ctx context.Context, q querier, envID string) (Service, error) {
	out := Service{Name: SharedName, shared: true}
	var env, secrets, waiting []byte
	err := q.QueryRow(ctx, `SELECT project_id, shared_env, shared_secrets, shared_held,
		review_changes AND NOT EXISTS (SELECT 1 FROM previews pv WHERE pv.environment_id = e.id) FROM environments e WHERE id = $1`, envID).
		Scan(&out.projectID, &env, &secrets, &waiting, &out.ReviewChanges)
	if err != nil {
		return out, err
	}
	if err := json.Unmarshal(env, &out.Spec.Env); err != nil {
		return out, err
	}
	if secrets != nil {
		if err := s.keys.openJSON(projectScope(out.projectID), labelSharedSecrets, secrets, &out.Secrets); err != nil {
			return out, err
		}
	}
	store, err := s.loadStore(ctx, q, envID, out.projectID)
	if err != nil {
		return out, err
	}
	out.addStore(store)
	out.SecretKeys = sortedKeys(out.Secrets)
	if waiting != nil {
		out.held = &held{}
		if err := s.keys.openJSON(projectScope(out.projectID), labelSharedHeld, waiting, out.held); err != nil {
			return out, err
		}
	}
	return out, viewHeld(&out)
}

// withShared adds an environment's shared variables to its services, if it
// has any.
func (s *PostgresStore) withShared(ctx context.Context, q querier, envID string, services []Service) ([]Service, error) {
	shared, err := s.loadShared(ctx, q, envID)
	if err != nil || !shared.hasVariables() {
		return services, err
	}
	return append(slices.Clone(services), shared), nil
}

func (s *PostgresStore) saveShared(ctx context.Context, tx pgx.Tx, envID string, shared Service) error {
	env, err := json.Marshal(nonNil(shared.Spec.Env))
	if err != nil {
		return err
	}
	var secrets []byte
	if own := shared.ownShared(); len(own) > 0 {
		if secrets, err = s.keys.sealJSON(projectScope(shared.projectID), labelSharedSecrets, own); err != nil {
			return err
		}
	}
	_, err = tx.Exec(ctx, "UPDATE environments SET shared_env = $2, shared_secrets = $3 WHERE id = $1", envID, env, secrets)
	return err
}

func validateShared(shared Service) error {
	if len(shared.Spec.Env)+len(shared.Secrets) > maxShared {
		return fmt.Errorf("more than %d shared variables", maxShared)
	}
	names := append(sortedKeys(shared.Spec.Env), sortedKeys(shared.Secrets)...)
	for _, k := range names {
		if !sharedNameRe.MatchString(k) {
			return fmt.Errorf("%q cannot be a shared variable: its name is letters, digits and underscores, and does not start with a digit", k)
		}
		if strings.HasPrefix(k, "DOKFORGE_") {
			return fmt.Errorf("%s: names starting with DOKFORGE_ are DokForge's", k)
		}
		if strings.ContainsRune(shared.Spec.Env[k], 0) {
			return fmt.Errorf("the value of %s is not text", k)
		}
	}
	return validateSecrets(shared.Secrets, shared.Spec.Env)
}

// usedBy names the services that refer to each shared variable themselves.
func usedBy(services []Service) map[string][]string {
	out := map[string][]string{}
	for _, svc := range services {
		if svc.shared {
			continue
		}
		for _, v := range rawVars(svc) {
			for _, m := range referenceRe.FindAllStringSubmatch(v, -1) {
				if m[1] == SharedName && !slices.Contains(out[m[2]], svc.Name) {
					out[m[2]] = append(out[m[2]], svc.Name)
				}
			}
		}
	}
	for _, names := range out {
		slices.Sort(names)
	}
	return out
}

func sharedView(shared Service, services []Service) SharedVariables {
	out := SharedVariables{Env: nonNil(shared.Spec.Env), SecretKeys: sortedKeys(shared.Secrets), UsedBy: map[string][]string{}, Store: shared.storeView(),
		ReviewChanges: shared.ReviewChanges, Held: shared.Held}
	if out.SecretKeys == nil {
		out.SecretKeys = []string{}
	}
	// A service of that name is what the references mean.
	if !slices.ContainsFunc(services, func(o Service) bool { return o.Name == SharedName && !o.shared }) {
		// As they will be, once the changes that wait are deployed.
		staged := slices.Clone(services)
		for i := range staged {
			if want, err := staged[i].held.on(staged[i]); err == nil {
				staged[i] = want
			}
		}
		out.UsedBy = usedBy(staged)
	}
	return out
}

// SharedService implements Store.
func (s *PostgresStore) SharedService(ctx context.Context, project, env string) (Service, error) {
	e, err := lookupEnvironment(ctx, s.pool, project, env)
	if err != nil {
		return Service{}, err
	}
	return s.loadShared(ctx, s.pool, e.id)
}

// GetShared implements Store.
func (s *PostgresStore) GetShared(ctx context.Context, project, env string) (SharedVariables, error) {
	e, err := lookupEnvironment(ctx, s.pool, project, env)
	if err != nil {
		return SharedVariables{}, err
	}
	shared, err := s.loadShared(ctx, s.pool, e.id)
	if err != nil {
		return SharedVariables{}, err
	}
	services, err := s.listServices(ctx, s.pool, "s.environment_id = $1", e.id)
	if err != nil {
		return SharedVariables{}, err
	}
	return sharedView(shared, services), nil
}

// SetShared implements Store.
func (s *PostgresStore) SetShared(ctx context.Context, project, env string, ch EnvChange, now time.Time) (SharedVariables, Change, error) {
	var out SharedVariables
	var change Change
	err := s.placementTx(ctx, func(tx pgx.Tx) error {
		e, err := lookupEnvironment(ctx, tx, project, env)
		if err != nil {
			return err
		}
		out, change, err = s.changeSharedTx(ctx, tx, project, env, e, now, true, "shared variables changed", func(shared Service) (Service, error) {
			if ch.Env != nil {
				shared.Spec.Env = maps.Clone(ch.Env)
			}
			if len(ch.ChangeEnv) > 0 {
				shared.Spec.Env = patch(shared.Spec.Env, ch.ChangeEnv)
			}
			shared.Secrets = patch(shared.Secrets, ch.Secrets)
			return shared, nil
		})
		return err
	})
	return out, change, err
}

// changeSharedTx changes an environment's shared variables and deploys the
// services that get others now, or holds the change if it may and the
// context says so.
func (s *PostgresStore) changeSharedTx(ctx context.Context, tx pgx.Tx, project, env string, e envRow, now time.Time, mayHold bool,
	message string, edit func(Service) (Service, error)) (out SharedVariables, change Change, err error) {
	services, err := s.listServices(ctx, tx, "s.environment_id = $1", e.id)
	if err != nil {
		return out, change, err
	}
	if slices.ContainsFunc(services, func(o Service) bool { return o.Name == SharedName }) {
		return out, change, kindError(ErrConflict, fmt.Errorf("%s has a service named %s, which ${{%s.NAME}} means already; shared variables need that name",
			scopeLabel(project, env), SharedName, SharedName))
	}
	live, err := s.loadShared(ctx, tx, e.id)
	if err != nil {
		return out, change, err
	}
	before, hold := live, mayHold && Holding(ctx, live.ReviewChanges)
	if hold {
		if before, err = live.held.on(live); err != nil {
			return out, change, err
		}
	}
	shared, err := edit(before)
	if err != nil {
		return out, change, err
	}
	if shared, err = settleStore(before, shared, hold); err != nil {
		return out, change, err
	}
	if err := validateShared(shared); err != nil {
		return out, change, kindError(ErrInvalid, err)
	}
	if hold {
		if live.held, err = holdBetween(live, shared, live.held, heldBy{Name: ActorFrom(ctx).Name, At: now}); err != nil {
			return out, change, err
		}
		if err := s.saveSharedHeld(ctx, tx, e.id, e.projectID, live.held); err != nil {
			return out, change, err
		}
		if err := s.tryHeld(ctx, tx, project, env, sharedKey, now); err != nil {
			return out, change, err
		}
		if err := viewHeld(&live); err != nil {
			return out, change, err
		}
		return sharedView(live, services), change, nil
	}
	all, _, err := resolveStrictFor(scopeLabel(project, env), append(slices.Clone(services), shared), SharedName)
	if err != nil {
		return out, change, err
	}
	if err := s.saveShared(ctx, tx, e.id, shared); err != nil {
		return out, change, err
	}
	if err := viewHeld(&shared); err != nil {
		return out, change, err
	}
	out = sharedView(shared, services)
	if err := s.redeployChanged(ctx, tx, services, all, message, now, &change); err != nil {
		return out, change, err
	}
	return out, change, bumpNodes(ctx, tx, change.Nodes)
}

// redeployChanged deploys the services whose variables resolve to something
// else now.
func (s *PostgresStore) redeployChanged(ctx context.Context, tx pgx.Tx, services []Service, all map[string]map[string]string, message string, now time.Time, change *Change) error {
	for _, svc := range services {
		if svc.shared || svc.Resolved == nil || maps.Equal(svc.Resolved, all[svc.Name]) {
			continue
		}
		if err := s.redeployResolved(ctx, tx, svc, all[svc.Name], message, now, change); err != nil {
			return err
		}
	}
	return nil
}

// checkNotShared refuses a new service that takes the name shared variables
// are referred to by.
func (s *PostgresStore) checkNotShared(ctx context.Context, tx pgx.Tx, envID, name string) error {
	if name != SharedName {
		return nil
	}
	shared, err := s.loadShared(ctx, tx, envID)
	if err != nil || !shared.hasVariables() {
		return err
	}
	return kindError(ErrConflict, fmt.Errorf("${{%s.NAME}} means this environment's shared variables; pick another name for the service", SharedName))
}

// copyShared gives a copied environment the plain shared variables of the
// one it is copied from. Those overrides names win, and secrets are not
// copied: note says which. A secret set in the copy stays.
func (s *PostgresStore) copyShared(ctx context.Context, tx pgx.Tx, fromID, toID string, names, overrides map[string]string) (note string, err error) {
	from, err := s.loadShared(ctx, tx, fromID)
	if err != nil {
		return "", err
	}
	to, err := s.loadShared(ctx, tx, toID)
	if err != nil {
		return "", err
	}
	if !from.hasVariables() && !to.hasVariables() {
		return "", nil
	}
	to.Spec.Env = map[string]string{}
	for k, v := range from.Spec.Env {
		if _, secret := to.Secrets[k]; secret {
			continue
		}
		if o, ok := overrides[k]; ok {
			v = o
		}
		to.Spec.Env[k] = rewriteNames(v, names)
	}
	var missing []string
	for _, k := range sortedKeys(from.Secrets) {
		_, set := to.Secrets[k]
		o, given := overrides[k]
		switch {
		case set:
		case given:
			to.Spec.Env[k] = o
		default:
			missing = append(missing, k)
		}
	}
	if len(missing) > 0 {
		note = fmt.Sprintf("the shared secrets (%s) are not copied", strings.Join(missing, ", "))
	}
	return note, s.saveShared(ctx, tx, toID, to)
}

// switchShared makes the shared variables refer to one service in place of
// another, and reports whether any did.
func (s *PostgresStore) switchShared(ctx context.Context, tx pgx.Tx, envID, old, repl string) (bool, error) {
	shared, err := s.loadShared(ctx, tx, envID)
	if err != nil {
		return false, err
	}
	touched := false
	for _, vars := range []map[string]string{shared.Spec.Env, shared.Secrets} {
		for k, v := range vars {
			if strings.Contains(v, old) {
				vars[k] = strings.ReplaceAll(v, old, repl)
				touched = true
			}
		}
	}
	if !touched {
		return false, nil
	}
	return true, s.saveShared(ctx, tx, envID, shared)
}

// ServiceCopy is a new service made from another one.
type ServiceCopy struct {
	Service Service
	// Build is true when it is to be built: from Upload, or its branch.
	Build  bool
	Upload string
	Notes  []string
	Change Change
}

// copySource says how a copy of a service gets its image. Uploaded source is
// not fetched again: the copy runs the image it was built into. One with
// build variables builds that source itself, as the image holds the values
// of the one copied. unbuilt says there is nothing to build from.
func copySource(ctx context.Context, tx pgx.Tx, b Service) (build bool, upload string, unbuilt bool, err error) {
	if b.Git == nil {
		return false, "", false, nil
	}
	if !b.Git.Uploaded() {
		return true, "", false, nil
	}
	if len(b.BuildVars) == 0 {
		return false, "", false, nil
	}
	if upload, err = imageCommit(ctx, tx, b); err != nil {
		return false, "", false, err
	}
	if upload == "" {
		upload = b.Build.Commit
	}
	return upload != "", upload, upload == "", nil
}

// DuplicateService implements Store.
func (s *PostgresStore) DuplicateService(ctx context.Context, project, env, from, name string, now time.Time) (ServiceCopy, error) {
	var out ServiceCopy
	err := s.placementTx(ctx, func(tx pgx.Tx) error {
		out = ServiceCopy{}
		e, err := lookupEnvironment(ctx, tx, project, env)
		if err != nil {
			return err
		}
		if e.preview {
			return kindError(ErrInvalid, fmt.Errorf("%s is a preview, which DokForge makes again from the environment it is of; duplicate the service there", env))
		}
		src, err := s.getService(ctx, tx, project, env, from, false)
		if err != nil {
			return err
		}
		if _, err := s.getService(ctx, tx, project, env, name, false); err == nil {
			return kindError(ErrConflict, fmt.Errorf("%s already has a service named %s", scopeLabel(project, env), name))
		} else if !errors.Is(err, ErrNotFound) {
			return err
		}
		spec := copySpec(src.Spec)
		spec.Name = name
		if err := (workload.Spec{Name: name, Image: "x"}).Validate(); err != nil {
			return kindError(ErrInvalid, err)
		}
		// What refers to the service itself means the copy in the copy.
		own := map[string]string{src.WorkloadName(): environmentPrefix(project, env) + "-" + name, src.PrivateHost(): Service{Project: project, Environment: env, Name: name}.PrivateHost()}
		self := func(v string) string {
			v = referenceRe.ReplaceAllStringFunc(v, func(ref string) string {
				if m := referenceRe.FindStringSubmatch(ref); m[1] == from {
					return "${{" + name + "." + m[2] + "}}"
				}
				return ref
			})
			return rewriteNames(v, own)
		}
		for k, v := range spec.Env {
			spec.Env[k] = self(v)
		}
		secrets := ownSecrets(src)
		for k, v := range secrets {
			secrets[k] = self(v)
		}
		// Volumes of one name in an environment are one volume: the copy
		// gets its own, empty.
		if src.Database != nil {
			// The one with the data is made with the database.
			spec.Volumes = slices.DeleteFunc(spec.Volumes, func(v workload.Volume) bool {
				return v.Name == DatabaseVolume || v.Name == DatabaseVolumeName(from) || v.Name == DatabaseVolumeName(name)
			})
		}
		for i := range spec.Volumes {
			spec.Volumes[i].Name = name + "-" + strings.TrimPrefix(spec.Volumes[i].Name, from+"-")
		}
		var unbuilt bool
		if out.Build, out.Upload, unbuilt, err = copySource(ctx, tx, src); err != nil {
			return err
		}
		settings := serviceSettings{pinnedNode: src.PinnedNode, database: src.Database.Copied(), buildVars: maps.Clone(src.BuildVars), initialSecrets: secrets, sleepAfter: &src.SleepAfter}
		if src.Git != nil {
			g := *src.Git
			settings.git = &g
		}
		if out.Build || unbuilt {
			spec.Image = ""
		}
		if out.Service, out.Change, err = s.putServiceTx(ctx, tx, project, env, spec, settings, now,
			deployMeta{message: "copied from " + from, buildFollows: out.Build}); err != nil {
			return err
		}
		if src.Git != nil {
			// Builds need the source's token for a private repository.
			if err := tx.QueryRow(ctx,
				`UPDATE services SET git_token = (SELECT git_token FROM services WHERE id = $2)
				 WHERE id = $1 RETURNING git_token IS NOT NULL`, out.Service.ID, src.ID).Scan(&out.Service.GitTokenSet); err != nil {
				return err
			}
			if err := s.setGitSecrets(ctx, tx, &out.Service, nil); err != nil {
				return err
			}
		}
		if unbuilt {
			out.Notes = append(out.Notes, name+" has no code yet: run dok up to upload it")
		}
		if src.Database != nil {
			out.Notes = append(out.Notes, fmt.Sprintf("%s is a new, empty %s with its own passwords", name, src.Database.Noun()))
		} else if len(spec.Volumes) > 0 {
			out.Notes = append(out.Notes, name+" starts with empty volumes")
		}
		if len(src.Domains) > 0 {
			out.Notes = append(out.Notes, "the domains stay with "+from)
		}
		if len(src.Spec.Ports) > 0 {
			out.Notes = append(out.Notes, "the ports open on the server stay with "+from)
		}
		if src.Autoscale != nil {
			out.Notes = append(out.Notes, name+" starts with one replica, and does not scale automatically")
		} else if src.Replicas > 1 {
			out.Notes = append(out.Notes, name+" starts with one replica")
		}
		var crons int
		if err := tx.QueryRow(ctx, "SELECT count(*) FROM cron_jobs WHERE service_id = $1", src.ID).Scan(&crons); err != nil {
			return err
		}
		if crons > 0 {
			out.Notes = append(out.Notes, "the cron jobs are not copied, so that nothing runs twice")
		}
		return nil
	})
	return out, err
}
