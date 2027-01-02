package state

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Disdemon/DokForge/internal/workload"
)

// Updates of apps deployed from a template: see docs/adr/0083-app-updates.md.

// StackTemplate is the template a stack was deployed from.
type StackTemplate struct {
	Name  string `json:"name"`
	Title string `json:"title"`
	// Catalogue is empty for a template built into DokForge.
	Catalogue string `json:"catalogue,omitempty"`
	// Inputs are what the person who deployed it gave.
	Inputs map[string]string `json:"inputs"`
}

// SpecUpdate is what a newer version of a template changes in a service.
type SpecUpdate struct {
	// From is the service as the template had it, To as it has it now.
	From, To workload.Spec
	// Secrets are made for the secrets the template asks for now. One the
	// service has already keeps its value.
	Secrets map[string]string
}

// UpdateChanges is what an update does to a service.
type UpdateChanges struct {
	Changes []HeldChange `json:"changes"`
	// Kept are the changes the template makes to what somebody has set
	// otherwise since, which are not made.
	Kept []HeldChange `json:"kept"`
}

// merge returns the service with the update made: what the template changed
// is changed, unless the service no longer has what the template gave it.
// forced is the same with those changes made too.
func (u SpecUpdate) merge(cur Service) (want, forced Service, err error) {
	want, forced = cur, cur
	from, err := specFields(u.From)
	if err != nil {
		return cur, cur, err
	}
	to, err := specFields(u.To)
	if err != nil {
		return cur, cur, err
	}
	live, err := specFields(cur.Spec)
	if err != nil {
		return cur, cur, err
	}
	all := maps.Clone(live)
	keys := slices.Collect(maps.Keys(from))
	for k := range to {
		if _, ok := from[k]; !ok {
			keys = append(keys, k)
		}
	}
	for _, k := range keys {
		// Which version of a tag runs is looked up, not the template's.
		if k == "digest" || bytes.Equal(from[k], to[k]) {
			continue
		}
		set(all, k, to[k])
		if bytes.Equal(live[k], from[k]) {
			set(live, k, to[k])
		}
	}
	if want.Spec, err = specOf(live, cur.Spec); err != nil {
		return cur, cur, err
	}
	if forced.Spec, err = specOf(all, cur.Spec); err != nil {
		return cur, cur, err
	}

	want.Spec.Env, forced.Spec.Env = nonNil(maps.Clone(cur.Spec.Env)), nonNil(maps.Clone(cur.Spec.Env))
	want.Secrets, forced.Secrets = nonNil(maps.Clone(cur.Secrets)), nonNil(maps.Clone(cur.Secrets))
	for k, v := range patchOf(u.From.Env, u.To.Env) {
		if _, secret := cur.Secrets[k]; secret {
			continue // somebody made it a secret, or has one of that name
		}
		if _, now := u.Secrets[k]; now {
			// A secret from now on: the value in use stays, as one.
			if value := cur.Spec.Env[k]; value != "" {
				for _, s := range []Service{want, forced} {
					delete(s.Spec.Env, k)
					s.Secrets[k] = value
				}
			}
			continue
		}
		had, has := cur.Spec.Env[k]
		was, given := u.From.Env[k]
		same := has == given && had == was
		if v == nil {
			delete(forced.Spec.Env, k)
			if same {
				delete(want.Spec.Env, k)
			}
			continue
		}
		forced.Spec.Env[k] = *v
		if same {
			want.Spec.Env[k] = *v
		}
	}
	for k, v := range u.Secrets {
		_, plain := cur.Spec.Env[k]
		if _, secret := cur.Secrets[k]; !plain && !secret {
			want.Secrets[k], forced.Secrets[k] = v, v
		}
	}

	files := func(s workload.Spec) map[string]string {
		out := map[string]string{}
		for _, f := range s.Files {
			out[f.Path] = f.Variable
		}
		return out
	}
	mine, was := files(cur.Spec), files(u.From)
	some := map[string]*string{}
	every := patchOf(was, files(u.To))
	for path, variable := range every {
		had, has := mine[path]
		old, given := was[path]
		if has == given && had == old {
			some[path] = variable
		}
	}
	want.Spec.Files, forced.Spec.Files = patchFiles(cur.Spec.Files, some), patchFiles(cur.Spec.Files, every)
	want.SecretKeys, forced.SecretKeys = sortedKeys(want.Secrets), sortedKeys(forced.Secrets)
	return want, forced, nil
}

// changes says what merge does, for people.
func (u SpecUpdate) changes(cur, want, forced Service) UpdateChanges {
	return UpdateChanges{Changes: heldChanges(cur, want, nil), Kept: heldChanges(want, forced, nil)}
}

func set(fields map[string]json.RawMessage, k string, v json.RawMessage) {
	if v == nil {
		delete(fields, k)
		return
	}
	fields[k] = v
}

// specOf is the spec with the fields specFields gave, and the rest from
// another.
func specOf(fields map[string]json.RawMessage, rest workload.Spec) (workload.Spec, error) {
	raw, err := json.Marshal(fields)
	if err != nil {
		return rest, err
	}
	var out workload.Spec
	if err := json.Unmarshal(raw, &out); err != nil {
		return rest, err
	}
	out.Name, out.Env, out.Files = rest.Name, rest.Env, rest.Files
	return out, nil
}

// PreviewUpdate implements Store.
func (s *PostgresStore) PreviewUpdate(ctx context.Context, project, env, name string, u SpecUpdate) (UpdateChanges, error) {
	var out UpdateChanges
	err := pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		cur, err := s.getService(ctx, tx, project, env, name, false)
		if err != nil {
			return err
		}
		want, forced, err := u.merge(cur)
		if err != nil {
			return err
		}
		out = u.changes(cur, want, forced)
		return nil
	})
	return out, err
}

// UpdateFromTemplate implements Store.
func (s *PostgresStore) UpdateFromTemplate(ctx context.Context, project, env, name, message string, u SpecUpdate, now time.Time) (Service, Change, error) {
	return s.changeService(ctx, project, env, name, now, deployMeta{message: message}, func(cur Service, spec *workload.Spec, settings *serviceSettings) error {
		want, _, err := u.merge(cur)
		if err != nil {
			return err
		}
		*spec, settings.secrets = want.Spec, want.Secrets
		return nil
	})
}
