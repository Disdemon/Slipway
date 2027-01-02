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
)

// Outside secret stores: see docs/adr/0108-outside-secret-stores.md. What a
// store has is part of the environment's shared secrets, under the same
// names. One set by hand wins over the store's.

const (
	labelStoreCredentials = "secret_stores.credentials"
	labelStoreSecrets     = "secret_stores.secrets"
)

// SecretStore says where an environment's outside secrets are.
type SecretStore struct {
	// Kind is infisical.
	Kind string `json:"kind"`
	// Address is where it answers, such as https://app.infisical.com.
	Address string `json:"address"`
	// ProjectID, Environment and Path say which of its secrets.
	ProjectID   string `json:"project_id"`
	Environment string `json:"environment"`
	Path        string `json:"path"`
	// ClientID is that of the machine identity DokForge signs in as.
	ClientID string `json:"client_id"`
}

// StoreCredentials are what DokForge signs in with. They never leave dokd.
type StoreCredentials struct {
	ClientSecret string `json:"client_secret"`
}

// Why a secret of a store is not used, or is one the store no longer has.
const (
	// LeftOutName: it cannot be the name of a variable.
	LeftOutName = "name"
	// LeftOutValue: it is not text.
	LeftOutValue = "value"
	// LeftOutHere: a shared variable of that name was set by hand.
	LeftOutHere = "set_here"
	// LeftOutGone: the store no longer has it, but it is in use, so its last
	// value stays.
	LeftOutGone = "gone"
)

// LeftOut is a secret that is not as the store has it.
type LeftOut struct {
	Name string `json:"name"`
	// Why is name, value, set_here, or gone: the store no longer has it, and
	// its last value stays as something uses it.
	Why string `json:"why"`
}

// SecretStoreView is an environment's store, without credentials or values.
type SecretStoreView struct {
	SecretStore
	// Names are the shared secrets that come from it.
	Names   []string  `json:"names"`
	LeftOut []LeftOut `json:"left_out,omitempty"`
	// ChangedAt is when it last had something new, and SyncedAt when it was
	// last read. Error says why the newest try failed, if it did.
	ChangedAt time.Time `json:"changed_at"`
	SyncedAt  time.Time `json:"synced_at"`
	TriedAt   time.Time `json:"tried_at"`
	Error     string    `json:"error,omitempty"`
}

// StoreToSync is a store with what it takes to read it.
type StoreToSync struct {
	Project, Environment string
	Store                SecretStore
	Credentials          StoreCredentials
	// Failures counts those in a row, and Error is the newest.
	Failures          int
	Error             string
	SyncedAt, TriedAt time.Time
}

// StoreSync is what reading a store changed.
type StoreSync struct {
	Shared SharedVariables
	Change Change
	// Names are the secrets that are new, others or gone.
	Names []string
}

type storeRow struct {
	view        SecretStoreView
	failures    int
	credentials StoreCredentials
	secrets     map[string]string
}

const storeColumns = `config, credentials, secrets, left_out, changed_at, synced_at, tried_at, failures, error`

func (s *PostgresStore) scanStore(row pgx.Row, projectID string) (*storeRow, error) {
	var r storeRow
	var config, credentials, secrets, leftOut []byte
	err := row.Scan(&config, &credentials, &secrets, &leftOut, &r.view.ChangedAt, &r.view.SyncedAt, &r.view.TriedAt, &r.failures, &r.view.Error)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	scope := projectScope(projectID)
	return &r, errors.Join(json.Unmarshal(config, &r.view.SecretStore), json.Unmarshal(leftOut, &r.view.LeftOut),
		s.keys.openJSON(scope, labelStoreCredentials, credentials, &r.credentials),
		s.keys.openJSON(scope, labelStoreSecrets, secrets, &r.secrets))
}

func (s *PostgresStore) loadStore(ctx context.Context, q querier, envID, projectID string) (*storeRow, error) {
	return s.scanStore(q.QueryRow(ctx, "SELECT "+storeColumns+" FROM secret_stores WHERE environment_id = $1", envID), projectID)
}

// addStore adds a store's secrets to those set by hand.
func (s *Service) addStore(r *storeRow) {
	if r == nil {
		return
	}
	s.store, s.setHere = r, map[string]bool{}
	merged := maps.Clone(nonNil(s.Secrets))
	for k := range s.Secrets {
		s.setHere[k] = true
	}
	for k, v := range r.secrets {
		_, plain := s.Spec.Env[k]
		if !s.setHere[k] && !plain {
			merged[k] = v
		}
	}
	s.Secrets = merged
}

// fromStore reports whether a shared secret is the store's.
func (s Service) fromStore(k string) bool {
	if s.store == nil || s.setHere[k] {
		return false
	}
	v, has := s.store.secrets[k]
	now, set := s.Secrets[k]
	return has && set && v == now
}

// ownShared are the shared secrets set by hand.
func (s Service) ownShared() map[string]string {
	out := map[string]string{}
	for k, v := range s.Secrets {
		if !s.fromStore(k) {
			out[k] = v
		}
	}
	return out
}

// settleStore puts shared variables right after a change by hand: a store's
// secret cannot be removed here, one set by hand hides it, and comes back
// when that is removed, unless the change is held and not yet made.
func settleStore(before, after Service, hold bool) (Service, error) {
	if after.store == nil {
		return after, nil
	}
	after.Secrets, after.setHere = maps.Clone(after.Secrets), maps.Clone(after.setHere)
	for _, k := range sortedKeys(after.store.secrets) {
		_, plain := after.Spec.Env[k]
		_, secret := after.Secrets[k]
		switch {
		case plain && secret && after.fromStore(k):
			delete(after.Secrets, k)
		case !plain && !secret && before.fromStore(k):
			return after, kindError(ErrInvalid, fmt.Errorf("%s comes from %s: remove it there", k, storeTitle(after.store.view.Kind)))
		case !plain && !secret && !hold:
			delete(after.setHere, k)
			after.Secrets[k] = after.store.secrets[k]
		}
	}
	return after, nil
}

func storeTitle(kind string) string {
	if kind == "infisical" {
		return "Infisical"
	}
	return "the secret store"
}

// storeView is the store of an environment's shared variables.
func (s Service) storeView() *SecretStoreView {
	if s.store == nil {
		return nil
	}
	v := s.store.view
	v.Names, v.LeftOut = []string{}, slices.Clone(v.LeftOut)
	for _, k := range sortedKeys(s.store.secrets) {
		if s.fromStore(k) {
			v.Names = append(v.Names, k)
			continue
		}
		v.LeftOut = slices.DeleteFunc(v.LeftOut, func(l LeftOut) bool { return l.Name == k })
		v.LeftOut = append(v.LeftOut, LeftOut{k, LeftOutHere})
	}
	slices.SortFunc(v.LeftOut, func(a, b LeftOut) int { return strings.Compare(a.Name, b.Name) })
	return &v
}

// takeStore is what of a store's secrets can be shared secrets. Those that
// were there before, are gone and still used stay.
func takeStore(found, had map[string]string, used func(string) bool) (map[string]string, []LeftOut) {
	take, left := map[string]string{}, []LeftOut{}
	for _, k := range sortedKeys(found) {
		switch {
		case !sharedNameRe.MatchString(k) || strings.HasPrefix(k, "DOKFORGE_"):
			left = append(left, LeftOut{k, LeftOutName})
		case strings.ContainsRune(found[k], 0):
			left = append(left, LeftOut{k, LeftOutValue})
		default:
			take[k] = found[k]
		}
	}
	for _, k := range sortedKeys(had) {
		if _, still := found[k]; !still && used(k) {
			take[k] = had[k]
			left = append(left, LeftOut{k, LeftOutGone})
		}
	}
	return take, left
}

// SetSecretStore implements Store.
func (s *PostgresStore) SetSecretStore(ctx context.Context, project, env string, store SecretStore, c StoreCredentials, found map[string]string, now time.Time) (StoreSync, error) {
	return s.syncStore(ctx, project, env, &store, nil, c, found, now)
}

// SyncSecretStore implements Store.
func (s *PostgresStore) SyncSecretStore(ctx context.Context, project, env string, store SecretStore, found map[string]string, now time.Time) (StoreSync, error) {
	return s.syncStore(ctx, project, env, nil, &store, StoreCredentials{}, found, now)
}

// syncStore takes over what a store has. set is a store to connect in place
// of what was there; else read is the one found was read from, which must
// still be connected.
func (s *PostgresStore) syncStore(ctx context.Context, project, env string, set, read *SecretStore, c StoreCredentials, found map[string]string, now time.Time) (StoreSync, error) {
	var out StoreSync
	err := s.placementTx(ctx, func(tx pgx.Tx) error {
		e, err := lookupEnvironment(ctx, tx, project, env)
		if err != nil {
			return err
		}
		services, err := s.listServices(ctx, tx, "s.environment_id = $1", e.id)
		if err != nil {
			return err
		}
		live, err := s.loadShared(ctx, tx, e.id)
		if err != nil {
			return err
		}
		old := live.store
		if set == nil && (old == nil || old.view.SecretStore != *read) {
			return kindError(ErrConflict, errors.New("the secret store was changed meanwhile"))
		}
		had := map[string]string{}
		if old != nil {
			had = old.secrets
		}
		take, left := takeStore(found, had, func(k string) bool { return live.fromStore(k) && storeUses(services, live, k) })
		for k, v := range take {
			if o, ok := had[k]; !ok || o != v {
				out.Names = append(out.Names, k)
			}
		}
		for k := range had {
			if _, ok := take[k]; !ok {
				out.Names = append(out.Names, k)
			}
		}
		slices.Sort(out.Names)
		changed := now
		if old != nil && len(out.Names) == 0 {
			changed = old.view.ChangedAt
		}
		store := old
		if set != nil {
			store = &storeRow{view: SecretStoreView{SecretStore: *set}, credentials: c}
		}
		scope := projectScope(e.projectID)
		config, err := json.Marshal(store.view.SecretStore)
		if err != nil {
			return err
		}
		leftOut, err := json.Marshal(left)
		if err != nil {
			return err
		}
		credentials, err := s.keys.sealJSON(scope, labelStoreCredentials, store.credentials)
		if err != nil {
			return err
		}
		secrets, err := s.keys.sealJSON(scope, labelStoreSecrets, take)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO secret_stores (environment_id, config, credentials, secrets, left_out, changed_at, synced_at, tried_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $7)
			ON CONFLICT (environment_id) DO UPDATE SET config = excluded.config, credentials = excluded.credentials, secrets = excluded.secrets,
				left_out = excluded.left_out, changed_at = excluded.changed_at, synced_at = excluded.synced_at, tried_at = excluded.tried_at, failures = 0, error = ''`,
			e.id, config, credentials, secrets, leftOut, changed, now); err != nil {
			return err
		}
		if set == nil && len(out.Names) == 0 {
			if live, err = s.loadShared(ctx, tx, e.id); err != nil {
				return err
			}
			out.Shared = sharedView(live, services)
			return nil
		}
		out.Shared, out.Change, err = s.changeSharedTx(ctx, tx, project, env, e, now, false, "secrets changed in "+storeTitle(store.view.Kind),
			func(shared Service) (Service, error) { return shared, nil })
		return err
	})
	return out, err
}

// storeUses reports whether a service, or another shared variable, refers to
// a shared secret, now or once the changes that wait are deployed.
func storeUses(services []Service, shared Service, name string) bool {
	all := append(slices.Clone(services), shared)
	for _, svc := range services {
		if want, err := svc.held.on(svc); err == nil {
			all = append(all, want)
		}
	}
	for _, svc := range all {
		for _, v := range rawVars(svc) {
			for _, m := range referenceRe.FindAllStringSubmatch(v, -1) {
				if m[1] == SharedName && m[2] == name {
					return true
				}
			}
		}
	}
	return false
}

// SecretStoreOf implements Store.
func (s *PostgresStore) SecretStoreOf(ctx context.Context, project, env string) (StoreToSync, error) {
	e, err := lookupEnvironment(ctx, s.pool, project, env)
	if err != nil {
		return StoreToSync{}, err
	}
	r, err := s.loadStore(ctx, s.pool, e.id, e.projectID)
	if err != nil {
		return StoreToSync{}, err
	}
	if r == nil {
		return StoreToSync{}, kindError(ErrNotFound, fmt.Errorf("%s has no secret store", scopeLabel(project, env)))
	}
	return StoreToSync{Project: project, Environment: environmentName(env), Store: r.view.SecretStore, Credentials: r.credentials, Failures: r.failures, Error: r.view.Error,
		SyncedAt: r.view.SyncedAt, TriedAt: r.view.TriedAt}, nil
}

// SecretStores implements Store.
func (s *PostgresStore) SecretStores(ctx context.Context) ([]StoreToSync, error) {
	rows, err := s.pool.Query(ctx, `SELECT p.name, e.name, e.project_id, st.config, st.credentials, st.failures, st.error, st.synced_at, st.tried_at
		FROM secret_stores st JOIN environments e ON e.id = st.environment_id JOIN projects p ON p.id = e.project_id ORDER BY st.tried_at`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (StoreToSync, error) {
		var t StoreToSync
		var projectID string
		var config, credentials []byte
		if err := row.Scan(&t.Project, &t.Environment, &projectID, &config, &credentials, &t.Failures, &t.Error, &t.SyncedAt, &t.TriedAt); err != nil {
			return t, err
		}
		return t, errors.Join(json.Unmarshal(config, &t.Store), s.keys.openJSON(projectScope(projectID), labelStoreCredentials, credentials, &t.Credentials))
	})
}

// SecretStoreFailed implements Store.
func (s *PostgresStore) SecretStoreFailed(ctx context.Context, project, env, why string, now time.Time) error {
	e, err := lookupEnvironment(ctx, s.pool, project, env)
	if err != nil {
		return err
	}
	_, err = s.pool.Exec(ctx, "UPDATE secret_stores SET failures = failures + 1, tried_at = $2, error = $3 WHERE environment_id = $1", e.id, now, why)
	return err
}

// RemoveSecretStore implements Store.
func (s *PostgresStore) RemoveSecretStore(ctx context.Context, project, env string) (SharedVariables, error) {
	var out SharedVariables
	err := s.placementTx(ctx, func(tx pgx.Tx) error {
		e, err := lookupEnvironment(ctx, tx, project, env)
		if err != nil {
			return err
		}
		shared, err := s.loadShared(ctx, tx, e.id)
		if err != nil {
			return err
		}
		if shared.store == nil {
			return kindError(ErrNotFound, fmt.Errorf("%s has no secret store", scopeLabel(project, env)))
		}
		if _, err := tx.Exec(ctx, "DELETE FROM secret_stores WHERE environment_id = $1", e.id); err != nil {
			return err
		}
		shared.store, shared.setHere = nil, nil
		if err := s.saveShared(ctx, tx, e.id, shared); err != nil {
			return err
		}
		services, err := s.listServices(ctx, tx, "s.environment_id = $1", e.id)
		out = sharedView(shared, services)
		return err
	})
	return out, err
}
