package controlplane

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Disdemon/Slipway/internal/state"
	"github.com/Disdemon/Slipway/internal/version"
	"github.com/Disdemon/Slipway/templates"
)

// Community template catalogues: see docs/adr/0038-community-templates.md.

const (
	// CatalogueInterval is how often catalogues are fetched again.
	CatalogueInterval = time.Hour
	// CatalogueTimeout bounds one fetch.
	CatalogueTimeout = 30 * time.Second
)

// EventTemplates is published when the templates change.
const EventTemplates = "templates"

// catalogueCache holds the templates each catalogue's last good index.json
// gave, so the gallery never waits on the network.
type catalogueCache struct {
	mu     sync.Mutex
	loaded bool
	byID   map[string]templates.CatalogueResult
	// fetching serializes fetches.
	fetching sync.Mutex
}

// CatalogueView is a catalogue as the API shows it: how many templates it
// gave and why others were left out.
type CatalogueView struct {
	state.TemplateCatalogue
	Templates int      `json:"templates"`
	Skipped   []string `json:"skipped,omitempty"`
}

// communityTemplates returns the templates of the enabled catalogues,
// loading the stored copies on first use.
func (cp *ControlPlane) communityTemplates(ctx context.Context) ([]templates.Template, error) {
	if err := cp.loadCatalogues(ctx, false); err != nil {
		return nil, err
	}
	cp.catalogues.mu.Lock()
	defer cp.catalogues.mu.Unlock()
	var out []templates.Template
	for _, id := range slices.Sorted(maps.Keys(cp.catalogues.byID)) {
		out = append(out, cp.catalogues.byID[id].Templates...)
	}
	return out, nil
}

// loadCatalogues reads the stored copy of every enabled catalogue into the
// cache, once unless force.
func (cp *ControlPlane) loadCatalogues(ctx context.Context, force bool) error {
	cp.catalogues.mu.Lock()
	loaded := cp.catalogues.loaded
	cp.catalogues.mu.Unlock()
	if loaded && !force {
		return nil
	}
	list, err := cp.store.TemplateCatalogues(ctx)
	if err != nil {
		return err
	}
	byID := map[string]templates.CatalogueResult{}
	for _, c := range list {
		if !c.Enabled || len(c.Body) == 0 {
			continue
		}
		res, err := templates.LoadCatalogue(c.ID, c.Body)
		if err != nil {
			cp.log.Warn("stored template catalogue does not load", "catalogue", c.ID, "err", err)
			continue
		}
		byID[c.ID] = res
	}
	cp.catalogues.mu.Lock()
	cp.catalogues.byID, cp.catalogues.loaded = byID, true
	cp.catalogues.mu.Unlock()
	return nil
}

// TemplateCatalogues lists the community catalogues.
func (cp *ControlPlane) TemplateCatalogues(ctx context.Context) ([]CatalogueView, error) {
	list, err := cp.store.TemplateCatalogues(ctx)
	if err != nil {
		return nil, err
	}
	if err := cp.loadCatalogues(ctx, false); err != nil {
		return nil, err
	}
	cp.catalogues.mu.Lock()
	defer cp.catalogues.mu.Unlock()
	out := make([]CatalogueView, 0, len(list))
	for _, c := range list {
		res := cp.catalogues.byID[c.ID]
		out = append(out, CatalogueView{TemplateCatalogue: c, Templates: len(res.Templates), Skipped: res.Skipped})
	}
	return out, nil
}

func (cp *ControlPlane) catalogueView(ctx context.Context, id string) (CatalogueView, error) {
	list, err := cp.TemplateCatalogues(ctx)
	if err != nil {
		return CatalogueView{}, err
	}
	for _, c := range list {
		if c.ID == id {
			return c, nil
		}
	}
	return CatalogueView{}, ErrNotFound
}

// AddTemplateCatalogue adds a catalogue and fetches it.
func (cp *ControlPlane) AddTemplateCatalogue(ctx context.Context, c state.TemplateCatalogue) (CatalogueView, error) {
	added, err := cp.store.AddTemplateCatalogue(ctx, c, cp.now())
	if err != nil {
		return CatalogueView{}, storeErr(err)
	}
	cp.log.Info("template catalogue added", "catalogue", added.ID, "url", added.URL)
	_ = cp.RefreshCatalogues(ctx, added.ID)
	return cp.catalogueView(ctx, added.ID)
}

// UpdateTemplateCatalogue changes a catalogue, and fetches it again if it
// is on.
func (cp *ControlPlane) UpdateTemplateCatalogue(ctx context.Context, id string, u state.CatalogueUpdate) (CatalogueView, error) {
	c, err := cp.store.UpdateTemplateCatalogue(ctx, id, u)
	if err != nil {
		return CatalogueView{}, storeErr(err)
	}
	if c.Enabled {
		_ = cp.RefreshCatalogues(ctx, id)
	} else if err := cp.loadCatalogues(ctx, true); err != nil {
		return CatalogueView{}, err
	}
	cp.events.Publish(Event{Kind: EventTemplates})
	return cp.catalogueView(ctx, id)
}

// DeleteTemplateCatalogue removes a catalogue; its templates leave the
// gallery. Stacks deployed from them stay.
func (cp *ControlPlane) DeleteTemplateCatalogue(ctx context.Context, id string) error {
	if err := cp.store.DeleteTemplateCatalogue(ctx, id); err != nil {
		return storeErr(err)
	}
	cp.events.Publish(Event{Kind: EventTemplates})
	return cp.loadCatalogues(ctx, true)
}

// RefreshCatalogues fetches every enabled catalogue, or only the one named,
// keeping the last good copy of any that fails. It returns the errors
// joined.
func (cp *ControlPlane) RefreshCatalogues(ctx context.Context, only string) error {
	cp.catalogues.fetching.Lock()
	defer cp.catalogues.fetching.Unlock()
	list, err := cp.store.TemplateCatalogues(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, c := range list {
		if !c.Enabled || (only != "" && c.ID != only) {
			continue
		}
		f := cp.fetchCatalogue(ctx, c)
		if f.Error != "" {
			errs = append(errs, fmt.Errorf("%s: %s", c.ID, f.Error))
			cp.log.Warn("template catalogue not fetched", "catalogue", c.ID, "err", f.Error)
		}
		if err := cp.store.SaveCatalogueFetch(ctx, c.ID, c.URL, f, cp.now()); err != nil {
			errs = append(errs, err)
		}
	}
	if err := cp.loadCatalogues(ctx, true); err != nil {
		errs = append(errs, err)
	}
	cp.events.Publish(Event{Kind: EventTemplates})
	return errors.Join(errs...)
}

// fetchCatalogue gets a catalogue's index.json and checks it loads.
func (cp *ControlPlane) fetchCatalogue(ctx context.Context, c state.TemplateCatalogue) state.CatalogueFetch {
	ctx, cancel := context.WithTimeout(ctx, CatalogueTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.URL, nil)
	if err != nil {
		return state.CatalogueFetch{Error: err.Error()}
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "Slipway/"+version.Version)
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	if c.ETag != "" && len(c.Body) > 0 {
		req.Header.Set("If-None-Match", c.ETag)
	}
	resp, err := cp.catalogueHTTP.Do(req)
	if err != nil {
		return state.CatalogueFetch{Error: "could not reach it: " + redactURL(err.Error(), c.URL)}
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNotModified && len(c.Body) > 0:
		return state.CatalogueFetch{NotModified: true}
	case resp.StatusCode != http.StatusOK:
		return state.CatalogueFetch{Error: "it answered " + resp.Status}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, templates.MaxIndexSize+1))
	if err != nil {
		return state.CatalogueFetch{Error: "could not read it: " + err.Error()}
	}
	res, err := templates.LoadCatalogue(c.ID, body)
	if err != nil {
		return state.CatalogueFetch{Error: err.Error()}
	}
	if len(res.Templates) == 0 {
		return state.CatalogueFetch{Error: fmt.Sprintf("none of its %d templates load", len(res.Skipped))}
	}
	return state.CatalogueFetch{Body: body, ETag: resp.Header.Get("ETag")}
}

// redactURL keeps a catalogue's address, which may hold a secret in its
// query, out of an error.
func redactURL(msg, url string) string {
	if url == "" {
		return msg
	}
	return strings.ReplaceAll(msg, url, "the catalogue's URL")
}

// fetchCataloguesLoop fetches the catalogues now and every hour.
func (cp *ControlPlane) fetchCataloguesLoop(ctx context.Context) {
	t := time.NewTicker(CatalogueInterval)
	defer t.Stop()
	for {
		if err := cp.RefreshCatalogues(ctx, ""); err != nil && ctx.Err() == nil {
			cp.log.Warn("fetch template catalogues", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// httpsRedirectsOnly follows a catalogue's redirects only to https, and
// not too many.
func httpsRedirectsOnly(req *http.Request, via []*http.Request) error {
	if req.URL.Scheme != "https" {
		return errors.New("it redirects to an address that is not https")
	}
	if len(via) >= 5 {
		return errors.New("it redirects too many times")
	}
	return nil
}
