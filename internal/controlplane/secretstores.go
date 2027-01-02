package controlplane

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Disdemon/DokForge/internal/secretstore"
	"github.com/Disdemon/DokForge/internal/state"
)

// Outside secret stores: see docs/adr/0108-outside-secret-stores.md.

const (
	storeTick = 20 * time.Second
	// StoreEvery is how often a store is read. After a failure it waits twice
	// as long each time, up to storeRetryMax.
	StoreEvery    = 5 * time.Minute
	storeRetryMax = time.Hour
	storeReaders  = 4
)

// SetSecretStore is a store to connect.
type SetSecretStore struct {
	// Address is Infisical's: https://app.infisical.com, https://eu.infisical.com
	// or that of a server of one's own.
	Address     string `json:"address"`
	ProjectID   string `json:"project_id"`
	Environment string `json:"environment"`
	Path        string `json:"path,omitempty"`
	ClientID    string `json:"client_id"`
	// ClientSecret may be left out to keep the one there is, for the same
	// address and client ID.
	ClientSecret string `json:"client_secret,omitempty"`
}

// storeState holds which stores are being read.
type storeState struct {
	client *secretstore.Infisical
	mu     sync.Mutex
	busy   map[string]bool
}

func (s *storeState) start(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.busy[key] {
		return false
	}
	if s.busy == nil {
		s.busy = map[string]bool{}
	}
	s.busy[key] = true
	return true
}

func (s *storeState) end(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.busy, key)
}

func (cp *ControlPlane) secretStoreLoop(ctx context.Context) {
	tick := time.NewTicker(storeTick)
	defer tick.Stop()
	for {
		if err := cp.sweepSecretStores(ctx); err != nil && ctx.Err() == nil {
			cp.log.Error("read the secret stores", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// storeDue is when a store is read next.
func storeDue(t state.StoreToSync) time.Time {
	return t.TriedAt.Add(min(StoreEvery<<min(t.Failures, 10), storeRetryMax))
}

// sweepSecretStores reads the stores that are due, and returns once it has.
func (cp *ControlPlane) sweepSecretStores(ctx context.Context) error {
	stores, err := cp.store.SecretStores(ctx)
	if err != nil {
		return err
	}
	now := cp.now()
	var wg sync.WaitGroup
	slots := make(chan struct{}, storeReaders)
	for _, t := range stores {
		if now.Before(storeDue(t)) {
			continue
		}
		slots <- struct{}{}
		wg.Add(1)
		go cp.pass(func() {
			defer func() { <-slots; wg.Done() }()
			_, _ = cp.syncSecretStore(ctx, t) // recorded with the store
		})
	}
	wg.Wait()
	return nil
}

func sourceOf(s state.SecretStore, c state.StoreCredentials) secretstore.Source {
	return secretstore.Source{Address: s.Address, ProjectID: s.ProjectID, Environment: s.Environment, Path: s.Path,
		ClientID: s.ClientID, ClientSecret: c.ClientSecret}
}

// syncSecretStore reads a store and takes over what changed.
func (cp *ControlPlane) syncSecretStore(ctx context.Context, t state.StoreToSync) (state.StoreSync, error) {
	key := t.Project + "/" + t.Environment
	if !cp.stores.start(key) {
		return state.StoreSync{}, fmt.Errorf("%w: the secrets are being read already", state.ErrConflict)
	}
	defer cp.stores.end(key)
	found, err := cp.stores.client.Fetch(ctx, sourceOf(t.Store, t.Credentials))
	if ctx.Err() != nil {
		return state.StoreSync{}, ctx.Err()
	}
	var out state.StoreSync
	if err == nil {
		out, err = cp.store.SyncSecretStore(ctx, t.Project, t.Environment, t.Store, found, cp.now())
		if errors.Is(err, state.ErrConflict) || errors.Is(err, state.ErrNotFound) {
			return out, err // changed or gone since
		}
		if err != nil && !errors.Is(err, state.ErrInvalid) {
			cp.log.Error("save a secret store's secrets", "project", t.Project, "environment", t.Environment, "err", err)
			err = errors.New("DokForge could not save the secrets")
		}
	}
	if err != nil {
		err = errors.New(cleanMessage(err.Error()))
		if serr := cp.store.SecretStoreFailed(ctx, t.Project, t.Environment, err.Error(), cp.now()); serr != nil {
			cp.log.Error("record a secret store's failure", "project", t.Project, "environment", t.Environment, "err", serr)
		}
		cp.log.Warn("secret store not read", "project", t.Project, "environment", t.Environment, "reason", err)
		if t.Failures == 0 {
			cp.emit(EventProject, t.Project, t.Environment, "")
		}
		return out, &unavailableStore{err}
	}
	cp.storeSynced(ctx, t.Project, t.Environment, t.Store, out)
	if t.Failures > 0 && len(out.Names) == 0 {
		cp.emit(EventProject, t.Project, t.Environment, "")
	}
	return out, nil
}

// unavailableStore is a store that could not be read, or whose secrets
// cannot be taken over.
type unavailableStore struct{ err error }

func (e *unavailableStore) Error() string        { return e.err.Error() }
func (e *unavailableStore) Is(target error) bool { return target == ErrInvalidArgument }

// storeSynced tells the servers and the audit log about new secrets.
func (cp *ControlPlane) storeSynced(ctx context.Context, project, env string, store state.SecretStore, out state.StoreSync) {
	if len(out.Names) == 0 {
		return
	}
	cp.notify(out.Change)
	cp.emit(EventProject, project, env, "")
	names := out.Names
	if len(names) > 50 {
		names = append(slices.Clone(names[:50]), fmt.Sprintf("and %d more", len(out.Names)-50))
	}
	cp.auditSystem(ctx, "secret_store.changed", project, env, store.Kind, map[string]any{"secrets": names})
	cp.log.Info("secrets changed in the secret store", "project", project, "environment", env, "secrets", len(out.Names))
}

// SetSecretStore connects an environment to an outside secret store, once
// its secrets could be read.
func (cp *ControlPlane) SetSecretStore(ctx context.Context, project, env string, req SetSecretStore) (SharedView, error) {
	if _, err := cp.store.GetShared(ctx, project, env); err != nil {
		return SharedView{}, storeErr(err)
	}
	if strings.TrimSpace(req.ClientSecret) == "" {
		old, err := cp.store.SecretStoreOf(ctx, project, env)
		if err != nil && !errors.Is(err, state.ErrNotFound) {
			return SharedView{}, err
		}
		if err == nil {
			// The secret goes nowhere it was not given for.
			probe, err := secretstore.Clean(secretstore.Source{Address: req.Address, ProjectID: "x", Environment: "x", ClientID: "x", ClientSecret: "x"})
			if err == nil && probe.Address == old.Store.Address && strings.TrimSpace(req.ClientID) == old.Store.ClientID {
				req.ClientSecret = old.Credentials.ClientSecret
			}
		}
	}
	src, err := secretstore.Clean(secretstore.Source{Address: req.Address, ProjectID: req.ProjectID, Environment: req.Environment, Path: req.Path,
		ClientID: req.ClientID, ClientSecret: req.ClientSecret})
	if err != nil {
		return SharedView{}, fmt.Errorf("%w: %w", ErrInvalidArgument, err)
	}
	found, err := cp.stores.client.Fetch(ctx, src)
	if err != nil {
		return SharedView{}, &unavailableStore{errors.New(cleanMessage(err.Error()))}
	}
	store := state.SecretStore{Kind: "infisical", Address: src.Address, ProjectID: src.ProjectID, Environment: src.Environment, Path: src.Path, ClientID: src.ClientID}
	out, err := cp.store.SetSecretStore(ctx, project, env, store, state.StoreCredentials{ClientSecret: src.ClientSecret}, found, cp.now())
	if err != nil {
		return SharedView{}, storeErr(err)
	}
	cp.storeSynced(ctx, project, env, store, out)
	cp.emit(EventProject, project, env, "")
	return SharedView{SharedVariables: out.Shared, Notes: notRebuiltNotes(out.Change)}, nil
}

// SyncSecretStore reads an environment's secret store now.
func (cp *ControlPlane) SyncSecretStore(ctx context.Context, project, env string) (SharedView, error) {
	t, err := cp.store.SecretStoreOf(ctx, project, env)
	if err != nil {
		return SharedView{}, storeErr(err)
	}
	out, err := cp.syncSecretStore(ctx, t)
	if err != nil {
		return SharedView{}, storeErr(err)
	}
	return SharedView{SharedVariables: out.Shared, Notes: notRebuiltNotes(out.Change)}, nil
}

// RemoveSecretStore ends the connection. The secrets stay as they are.
func (cp *ControlPlane) RemoveSecretStore(ctx context.Context, project, env string) (SharedView, error) {
	v, err := cp.store.RemoveSecretStore(ctx, project, env)
	if err != nil {
		return SharedView{}, storeErr(err)
	}
	cp.emit(EventProject, project, env, "")
	return SharedView{SharedVariables: v}, nil
}

// secretStoreConditions adds an alert for each store that could not be read
// for longer than the rule allows.
func (cp *ControlPlane) secretStoreConditions(ctx context.Context, now time.Time, book ruleBook, add func(state.Alert)) error {
	stores, err := cp.store.SecretStores(ctx)
	if err != nil {
		return err
	}
	for _, t := range stores {
		if t.Failures == 0 || now.Sub(t.SyncedAt) < book.rule(RuleSecretsStale, t.Project).wait() {
			continue
		}
		where := t.Project + "/" + t.Environment
		add(state.Alert{Rule: RuleSecretsStale, Key: where, Subject: where, Project: t.Project, Environment: t.Environment,
			Message: fmt.Sprintf("The secrets of %s have not been read from Infisical since %s. Its services keep the last ones. %s.",
				where, t.SyncedAt.UTC().Format("15:04 UTC on 2 January"), strings.TrimSuffix(t.Error, "."))})
	}
	return nil
}
