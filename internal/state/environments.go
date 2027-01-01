package state

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Disdemon/Slipway/internal/workload"
)

// Environments. See docs/adr/0010-environments-and-variables.md.

// DefaultEnvironment is the environment every project has, and where a
// service goes when none is named.
const DefaultEnvironment = "production"

// Environment is one copy of a project's services.
type Environment struct {
	Name      string    `json:"name"`
	CreatedAt time.Time `json:"created_at"`
	// ReviewChanges holds changes made in the dashboard until they are
	// reviewed and deployed together.
	ReviewChanges bool `json:"review_changes"`
	// Preview is set for a pull request's preview.
	Preview *Preview `json:"preview,omitempty"`
}

// EnvironmentCopy is what making an environment did.
type EnvironmentCopy struct {
	Environment Environment
	// Services are its services; Build those to build from git.
	Services []Service
	Build    []Service
	// Uploads is the uploaded source each of Build that is not built from a
	// repository builds, by name.
	Uploads map[string]string
	// Notes say what was left out or could not resolve.
	Notes  []string
	Change Change
}

// EnvChange changes a service's variables.
type EnvChange struct {
	// Env replaces the plain variables; nil keeps them.
	Env map[string]string
	// ChangeEnv sets the plain variables named, or removes those whose
	// value is nil. Variables not named are kept.
	ChangeEnv map[string]*string
	// Secrets sets the secrets named, or removes those whose value is nil.
	// Secrets not named are kept.
	Secrets map[string]*string
	// Scopes sets which variables named the builds get; ScopeRuntime
	// takes one out. Scopes not named are kept.
	Scopes map[string]BuildScope
}

var (
	environmentNameRe     = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,18}[a-z0-9])?$`)
	reservedEnvironmentRe = regexp.MustCompile(`^pr-[0-9]+(-[0-9]+)?$`)
)

// ValidEnvironmentName reports whether name can name an environment: a DNS
// label of at most 20 characters.
func ValidEnvironmentName(name string) bool { return environmentNameRe.MatchString(name) }

// environmentName is env, or the default environment if env is empty.
func environmentName(env string) string {
	if env == "" {
		return DefaultEnvironment
	}
	return env
}

// environmentPrefix starts the names of an environment's workloads and
// volumes: the project in production, project-environment elsewhere.
func environmentPrefix(project, env string) string {
	if environmentName(env) == DefaultEnvironment {
		return project
	}
	return project + "-" + env
}

func scopeLabel(project, env string) string { return project + "/" + environmentName(env) }

// envRow is an environment as stored.
type envRow struct {
	id, projectID string
	preview       bool
}

// lookupEnvironment finds an environment of a project.
func lookupEnvironment(ctx context.Context, q querier, project, env string) (envRow, error) {
	env = environmentName(env)
	var e envRow
	var id *string
	err := q.QueryRow(ctx,
		`SELECT e.id, p.id, EXISTS (SELECT 1 FROM previews pv WHERE pv.environment_id = e.id)
		 FROM projects p LEFT JOIN environments e ON e.project_id = p.id AND e.name = $2
		 WHERE p.name = $1`, project, env).Scan(&id, &e.projectID, &e.preview)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return e, kindError(ErrNotFound, fmt.Errorf("project %s does not exist", project))
	case err != nil:
		return e, err
	case id == nil:
		return e, kindError(ErrNotFound, fmt.Errorf("project %s has no environment %s", project, env))
	}
	e.id = *id
	return e, nil
}

// listEnvironments returns the environments of every project by project
// name, production first, with their previews.
func listEnvironments(ctx context.Context, q querier) (map[string][]Environment, error) {
	rows, err := q.Query(ctx,
		`SELECT p.name, e.name, e.created_at, e.review_changes FROM environments e JOIN projects p ON p.id = e.project_id
		 ORDER BY p.name, e.name <> 'production', e.created_at, e.name`)
	if err != nil {
		return nil, err
	}
	type row struct {
		project string
		env     Environment
	}
	all, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (row, error) {
		var x row
		err := r.Scan(&x.project, &x.env.Name, &x.env.CreatedAt, &x.env.ReviewChanges)
		return x, err
	})
	if err != nil {
		return nil, err
	}
	previews, err := listPreviews(ctx, q, "")
	if err != nil {
		return nil, err
	}
	byEnv := map[string]*Preview{}
	for i := range previews {
		byEnv[previews[i].Project+"/"+previews[i].Environment] = &previews[i]
	}
	out := map[string][]Environment{}
	for _, x := range all {
		x.env.Preview = byEnv[x.project+"/"+x.env.Name]
		x.env.ReviewChanges = x.env.ReviewChanges && x.env.Preview == nil
		out[x.project] = append(out[x.project], x.env)
	}
	return out, nil
}

// CreateEnvironment implements Store.
func (s *PostgresStore) CreateEnvironment(ctx context.Context, project, name, from string, now time.Time) (EnvironmentCopy, error) {
	var out EnvironmentCopy
	switch {
	case !ValidEnvironmentName(name):
		return out, kindError(ErrInvalid, fmt.Errorf("environment name %q must be lowercase letters, digits and dashes, at most 20 characters", name))
	case reservedEnvironmentRe.MatchString(name):
		return out, kindError(ErrInvalid, fmt.Errorf("environment name %q is kept for previews: names like pr-<number> are", name))
	}
	err := s.placementTx(ctx, func(tx pgx.Tx) error {
		out = EnvironmentCopy{}
		var source envRow
		if from != "" {
			var err error
			if source, err = lookupEnvironment(ctx, tx, project, from); err != nil {
				return err
			}
			if source.preview {
				return kindError(ErrInvalid, fmt.Errorf("%s is a preview; copy a lasting environment instead", from))
			}
		}
		projectID, err := projectIDOf(ctx, tx, project)
		if err != nil {
			return err
		}
		envID, err := insertEnvironment(ctx, tx, projectID, name, now)
		if err != nil {
			if isUniqueViolation(err) {
				return kindError(ErrConflict, fmt.Errorf("project %s already has an environment %s", project, name))
			}
			return err
		}
		out.Environment = Environment{Name: name, CreatedAt: now, ReviewChanges: true}
		if from == "" {
			return nil
		}
		base, err := s.listServices(ctx, tx, "s.environment_id = $1", source.id)
		if err != nil {
			return err
		}
		// Literal names of the source's services, such as shop-db in a
		// DATABASE_URL, move to the copy's, as in previews: a copy never
		// talks to the source's services by accident.
		names := namesIn(base, project, name)
		sharedNote, err := s.copyShared(ctx, tx, source.id, envID, names, nil)
		if err != nil {
			return err
		}
		items, uploads, unbuilt, err := copyItems(ctx, tx, base, names)
		if err != nil {
			return err
		}
		res, err := s.copyServices(ctx, tx, project, name, items, now, "", fmt.Sprintf("copied from %s", from))
		if err != nil {
			return err
		}
		out.Services, out.Build, out.Notes, out.Change = res.services, res.build, append(res.notes, unbuilt...), res.change
		out.Uploads = uploads
		if sharedNote != "" {
			out.Notes = append(out.Notes, sharedNote+"; set them in the new environment")
		}
		for _, b := range base {
			if own := ownSecrets(b); len(own) > 0 {
				out.Notes = append(out.Notes, fmt.Sprintf("%s's secrets (%s) are not copied; set them with slip env set --secret",
					b.Name, joinKeys(own)))
			}
			out.Notes = append(out.Notes, leftBehind(b)...)
		}
		return nil
	})
	return out, err
}

// copyItems prepares services to be copied to an environment where the names
// given are others: what to write, the uploaded source each is to be built
// from by service name, and which cannot be built.
func copyItems(ctx context.Context, tx pgx.Tx, services []Service, names map[string]string) (_ []copyItem, _ map[string]string, _ []string, err error) {
	var items []copyItem
	uploads := map[string]string{}
	var unbuilt []string
	for _, b := range services {
		spec := copySpec(b.Spec)
		for k, v := range spec.Env {
			spec.Env[k] = rewriteNames(v, names)
		}
		settings := serviceSettings{database: b.Database.Copied(), buildVars: maps.Clone(b.BuildVars), sleepAfter: &b.SleepAfter}
		build, upload, none, err := copySource(ctx, tx, b)
		if err != nil {
			return nil, nil, nil, err
		}
		if none {
			unbuilt = append(unbuilt, fmt.Sprintf("%s was not built: run slip up to build it with this environment's values", b.Name))
		}
		if upload != "" {
			uploads[b.Name] = upload
		}
		if b.Git != nil {
			g := *b.Git
			settings.git = &g
		}
		if build {
			spec.Image = ""
		}
		items = append(items, copyItem{from: b, spec: spec, settings: settings, build: build})
	}
	return items, uploads, unbuilt, nil
}

// ownSecrets are a service's secrets other than a database's passwords,
// which a copy makes again.
func ownSecrets(svc Service) map[string]string {
	out := map[string]string{}
	for k, v := range svc.Secrets {
		if !svc.Database.IsDatabaseSecret(k) {
			out[k] = v
		}
	}
	return out
}

func joinKeys(m map[string]string) string {
	keys := sortedKeys(m)
	out := ""
	for i, k := range keys {
		if i > 0 {
			out += ", "
		}
		out += k
	}
	return out
}

func projectIDOf(ctx context.Context, q querier, project string) (string, error) {
	var id string
	err := q.QueryRow(ctx, "SELECT id FROM projects WHERE name = $1", project).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", kindError(ErrNotFound, fmt.Errorf("project %s does not exist", project))
	}
	return id, err
}

func insertEnvironment(ctx context.Context, q querier, projectID, name string, now time.Time) (string, error) {
	id := newID("env")
	_, err := q.Exec(ctx, "INSERT INTO environments (id, project_id, name, created_at) VALUES ($1, $2, $3, $4)",
		id, projectID, name, now)
	return id, err
}

// copySpec is a service's spec for a copy: host ports dropped, the rest
// cloned.
func copySpec(src workload.Spec) workload.Spec {
	spec := src
	spec.Ports = nil
	spec.Env = maps.Clone(src.Env)
	spec.Volumes = slices.Clone(src.Volumes)
	spec.Command = slices.Clone(src.Command)
	spec.Entrypoint = slices.Clone(src.Entrypoint)
	spec.Container = src.Container.Clone()
	spec.Files = slices.Clone(src.Files)
	spec.WaitFor = slices.Clone(src.WaitFor)
	if src.Once != nil {
		o := *src.Once
		spec.Once = &o
	}
	if src.Site != nil {
		site := *src.Site
		spec.Site = &site
	}
	if src.Trace != nil {
		trace := *src.Trace
		spec.Trace = &trace
	}
	if src.Health != nil {
		h := *src.Health
		spec.Health = &h
	}
	if src.PreDeploy != nil {
		p := *src.PreDeploy
		spec.PreDeploy = &p
	}
	return spec
}

// copyItem is one service to write into a copied environment.
type copyItem struct {
	from     Service
	spec     workload.Spec
	settings serviceSettings
	// build is true when it builds from git and needs a build.
	build bool
	// noBuild keeps the source's token and webhook secret, as for a build,
	// but builds nothing: a preview service the pull request does not touch.
	noBuild bool
	// fromBase is a noBuild that runs the base's image, which holds the
	// values of the base's builds. It is cleared, and the service built,
	// when the copy's builds would get different ones.
	fromBase bool
	// keep is a preview service whose own build still stands, should it not
	// be able to run the base's image.
	keep bool
}

// reusesBuild reports whether the image built for from serves copied too:
// copied's builds get no value that from's did not. A secret that was not
// copied makes no difference, as its value is not the image's to hold.
func reusesBuild(from, copied Service) bool {
	built, _ := BuildInputs(from, nil)
	wanted, _ := BuildInputs(copied, nil)
	for _, v := range wanted {
		if !slices.ContainsFunc(built, func(b BuildVariable) bool { return b.Name == v.Name && b.Value == v.Value }) {
			return false
		}
	}
	return true
}

type copyResult struct {
	services, build []Service
	notes           []string
	change          Change
}

// copyServices writes services into an environment, resolving their
// variables together, leniently: a reference that cannot resolve becomes
// empty and a note says so. Services that build from git keep the source's
// token, and are to be built unless their last build is of commit. The
// variables may refer to the services in with too.
func (s *PostgresStore) copyServices(ctx context.Context, tx pgx.Tx, project, env string, items []copyItem, now time.Time, commit, message string, with ...Service) (copyResult, error) {
	var out copyResult
	planned := make([]Service, len(items))
	for i, it := range items {
		// A database's passwords come first, so references to them resolve:
		// those of the copy made before, or new ones.
		secrets := map[string]string{}
		if d := it.settings.database; d != nil {
			have, err := s.getService(ctx, tx, project, env, it.spec.Name, false)
			if err != nil && !errors.Is(err, ErrNotFound) {
				return out, err
			}
			if have.Database == nil {
				have.Secrets = nil
			}
			secrets = keepDatabaseSecrets(*d, have.Secrets)
		}
		maps.Copy(secrets, it.settings.initialSecrets)
		items[i].settings.secrets = secrets
		planned[i] = Service{Project: project, Environment: env, Name: it.spec.Name, Spec: it.spec,
			Domains: it.settings.domains, Git: it.settings.git, Secrets: secrets, BuildVars: it.settings.buildVars}
	}
	e, err := lookupEnvironment(ctx, tx, project, env)
	if err != nil {
		return out, err
	}
	all, err := s.withShared(ctx, tx, e.id, append(slices.Clone(planned), with...))
	if err != nil {
		return out, err
	}
	resolved, notes, err := resolveVariables(scopeLabel(project, env), all, false)
	if err != nil {
		return out, err
	}
	out.notes = notes
	for i, it := range items {
		if !it.fromBase {
			continue
		}
		copied := planned[i]
		copied.Resolved = resolved[it.spec.Name]
		if !reusesBuild(it.from, copied) {
			items[i].spec.Image, items[i].noBuild, items[i].fromBase = "", it.keep, false
		}
	}
	var nodes []string
	for _, it := range items {
		// What the copy's builds got before, to tell whether a refresh at
		// the same commit must still build.
		var before Service
		if it.build && commit != "" {
			var err error
			before, err = s.getService(ctx, tx, project, env, it.spec.Name, false)
			if err != nil && !errors.Is(err, ErrNotFound) {
				return out, err
			}
		}
		svc, change, err := s.putServiceTx(ctx, tx, project, env, it.spec, it.settings, now,
			deployMeta{message: message, resolved: resolved[it.spec.Name]})
		if err != nil {
			return out, fmt.Errorf("%s: %w", it.spec.Name, err)
		}
		nodes = append(nodes, change.Nodes...)
		if it.build {
			// Builds need the source's token for a private repository.
			if err := tx.QueryRow(ctx,
				`UPDATE services SET git_token = (SELECT git_token FROM services WHERE id = $2)
				 WHERE id = $1 RETURNING git_token IS NOT NULL`, svc.ID, it.from.ID).Scan(&svc.GitTokenSet); err != nil {
				return out, err
			}
			if err := s.setGitSecrets(ctx, tx, &svc, nil); err != nil {
				return out, err
			}
			// A preview service that keeps its image is built all the same
			// when what its builds get has changed.
			newCommit := !it.noBuild && (commit == "" || svc.Build.Commit != commit)
			if newCommit || !it.fromBase && buildInputsChanged(before, nil, svc, nil) {
				out.build = append(out.build, svc)
			}
		}
		out.services = append(out.services, svc)
	}
	slices.Sort(nodes)
	out.change.Nodes = slices.Compact(nodes)
	return out, nil
}

// DeleteEnvironment implements Store.
func (s *PostgresStore) DeleteEnvironment(ctx context.Context, project, name string) (Environment, Change, error) {
	var out Environment
	var change Change
	if environmentName(name) == DefaultEnvironment {
		return out, change, kindError(ErrInvalid, fmt.Errorf("production cannot be removed; remove the project instead"))
	}
	err := s.placementTx(ctx, func(tx pgx.Tx) error {
		e, err := lookupEnvironment(ctx, tx, project, name)
		if err != nil {
			return err
		}
		out = Environment{Name: name}
		if e.preview {
			p, err := scanPreview(tx.QueryRow(ctx, previewSelect+" WHERE pv.environment_id = $1 FOR UPDATE OF pv", e.id))
			if err != nil {
				return err
			}
			out.Preview = &p
		}
		if err := tx.QueryRow(ctx, "SELECT created_at FROM environments WHERE id = $1", e.id).Scan(&out.CreatedAt); err != nil {
			return err
		}
		moving, err := s.listServices(ctx, tx, "s.environment_id = $1 AND s.id IN (SELECT service_id FROM service_moves WHERE "+activeMoves+")", e.id)
		if err != nil {
			return err
		}
		if len(moving) > 0 {
			return steady(moving[0])
		}
		// Every replica's node, before the services go.
		rows, err := tx.Query(ctx, "SELECT node_id FROM environment_nodes WHERE environment_id = $1", e.id)
		if err != nil {
			return err
		}
		nodes, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		if err := keepSharedImages(ctx, tx, "b.service_id IN (SELECT id FROM services WHERE environment_id = $1)", e.id); err != nil {
			return err
		}
		if err := s.leaveVolumes(ctx, tx, "s.environment_id = $1", e.id); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "DELETE FROM services WHERE environment_id = $1", e.id); err != nil {
			return err
		}
		nodes = slices.DeleteFunc(nodes, func(n string) bool { return n == "" })
		slices.Sort(nodes)
		change.Nodes = slices.Compact(nodes)
		if _, err := tx.Exec(ctx, "DELETE FROM environments WHERE id = $1", e.id); err != nil {
			return err
		}
		return bumpNodes(ctx, tx, change.Nodes)
	})
	return out, change, err
}
