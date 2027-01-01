package controlplane

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Disdemon/DokForge/internal/netguard"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/version"
	"github.com/Disdemon/DokForge/templates"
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
	// tested are the templates DokForge tests: the built-in ones, and those
	// published since where they are newer.
	tested []templates.Template
	// trials are what trying a catalogue's templates gave. They are fetched
	// with the catalogues, and kept in memory only.
	trials map[string]templates.Trials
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

// testedTemplates returns the templates DokForge tests.
func (cp *ControlPlane) testedTemplates(ctx context.Context) ([]templates.Template, error) {
	if err := cp.loadCatalogues(ctx, false); err != nil {
		return nil, err
	}
	cp.catalogues.mu.Lock()
	defer cp.catalogues.mu.Unlock()
	return slices.Clone(cp.catalogues.tested), nil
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
		trials := cp.catalogues.trials[id]
		for _, t := range cp.catalogues.byID[id].Templates {
			if t.Tier != templates.TierCommunity {
				break
			}
			t.Tried = trials.Of(t)
			out = append(out, t)
		}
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
	tested, err := templates.All()
	if err != nil {
		return err
	}
	byID := map[string]templates.CatalogueResult{}
	for _, c := range list {
		if !c.Enabled || len(c.Body) == 0 {
			continue
		}
		res, err := loadCatalogue(c, c.Body)
		if err != nil {
			cp.log.Warn("stored template catalogue does not load", "catalogue", c.ID, "err", err)
			continue
		}
		byID[c.ID] = res
		if c.Tested() {
			tested = templates.Newest(tested, res.Templates)
		}
	}
	cp.catalogues.mu.Lock()
	cp.catalogues.byID, cp.catalogues.tested, cp.catalogues.loaded = byID, tested, true
	cp.catalogues.mu.Unlock()
	return nil
}

func loadCatalogue(c state.TemplateCatalogue, index []byte) (templates.CatalogueResult, error) {
	res, err := templates.LoadCatalogue(c.ID, index)
	if c.Tested() {
		res, err = templates.LoadTested(index)
	}
	return res.For(version.Version), err
}

// TemplateCatalogues lists the catalogues: the community ones, and that of the
// templates DokForge tests.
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
		f, busy := cp.fetchCatalogue(ctx, c)
		for _, wait := range catalogueWaits {
			if !busy || !sleep(ctx, wait) {
				break
			}
			f, busy = cp.fetchCatalogue(ctx, c)
		}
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
	// Not worth an error: without them the templates are only not marked.
	for _, c := range list {
		if c.Enabled && (only == "" || c.ID == only) {
			cp.fetchTrials(ctx, c)
		}
	}
	cp.events.Publish(Event{Kind: EventTemplates})
	return errors.Join(errs...)
}

// catalogueWaits is how long to wait before asking a catalogue again whose
// server is busy; tests shorten it.
var catalogueWaits = []time.Duration{time.Second, 4 * time.Second}

// sleep waits for d, and reports false when ctx ends before that.
func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// fetchCatalogue gets a catalogue's index.json and checks it loads. busy
// says that its server may answer a moment later.
func (cp *ControlPlane) fetchCatalogue(ctx context.Context, c state.TemplateCatalogue) (f state.CatalogueFetch, busy bool) {
	ctx, cancel := context.WithTimeout(ctx, CatalogueTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.URL, nil)
	if err != nil {
		return state.CatalogueFetch{Error: err.Error()}, false
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "DokForge/"+version.Version)
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	if c.ETag != "" && len(c.Body) > 0 {
		req.Header.Set("If-None-Match", c.ETag)
	}
	resp, err := cp.catalogueHTTP.Do(req)
	if err != nil {
		return state.CatalogueFetch{Error: "could not reach it: " + redactURL(err.Error(), c.URL)}, false
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNotModified && len(c.Body) > 0:
		return state.CatalogueFetch{NotModified: true}, false
	case resp.StatusCode != http.StatusOK:
		return state.CatalogueFetch{Error: "it answered " + resp.Status},
			resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, templates.MaxIndexSize+1))
	if err != nil {
		return state.CatalogueFetch{Error: "could not read it: " + err.Error()}, false
	}
	if c.Tested() {
		// It deploys without a warning, so it has to be DokForge's own.
		index, signature, err := templates.OpenPublished(body)
		if err == nil && cp.verifyTested == nil {
			err = errors.New("this DokForge cannot check who signed it")
		}
		if err == nil {
			err = cp.verifyTested(ctx, index, signature)
		}
		if err != nil {
			return state.CatalogueFetch{Error: err.Error()}, false
		}
		body = index
	}
	res, err := loadCatalogue(c, body)
	if err != nil {
		return state.CatalogueFetch{Error: err.Error()}, false
	}
	if len(res.Templates) == 0 && !c.Tested() {
		return state.CatalogueFetch{Error: fmt.Sprintf("none of its %d templates load", len(res.Skipped))}, false
	}
	return state.CatalogueFetch{Body: body, ETag: resp.Header.Get("ETag")}, false
}

// fetchTrials gets which templates of a catalogue start, if it says where that
// is written. That is on the catalogue's own server, and is not sent its
// token.
func (cp *ControlPlane) fetchTrials(ctx context.Context, c state.TemplateCatalogue) {
	cp.catalogues.mu.Lock()
	ref := cp.catalogues.byID[c.ID].Checks
	cp.catalogues.mu.Unlock()
	if ref == "" {
		return
	}
	trials, err := cp.getTrials(ctx, c.URL, ref)
	if err != nil {
		cp.log.Info("which templates of the catalogue start is not known", "catalogue", c.ID, "err", redactURL(err.Error(), c.URL))
		return
	}
	cp.catalogues.mu.Lock()
	defer cp.catalogues.mu.Unlock()
	if cp.catalogues.trials == nil {
		cp.catalogues.trials = map[string]templates.Trials{}
	}
	cp.catalogues.trials[c.ID] = trials
}

func (cp *ControlPlane) getTrials(ctx context.Context, base, ref string) (templates.Trials, error) {
	none := templates.Trials{}
	from, err := url.Parse(base)
	if err != nil {
		return none, err
	}
	at, err := from.Parse(ref)
	if err != nil {
		return none, err
	}
	if at.Scheme != "https" || at.Host != from.Host || at.User != nil {
		return none, errors.New("its checks are not on the catalogue's own server")
	}
	ctx, cancel := context.WithTimeout(ctx, CatalogueTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, at.String(), nil)
	if err != nil {
		return none, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "DokForge/"+version.Version)
	resp, err := cp.catalogueHTTP.Do(req)
	if err != nil {
		return none, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return none, fmt.Errorf("it answered %s", resp.Status)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, templates.MaxChecksSize+1))
	if err != nil {
		return none, err
	}
	if len(raw) > templates.MaxChecksSize {
		return none, errors.New("it is too large")
	}
	return templates.LoadTrials(raw)
}

// redactURL keeps a catalogue's address, which may hold a secret in its
// query, out of an error.
func redactURL(msg, address string) string {
	if address == "" {
		return msg
	}
	return strings.ReplaceAll(msg, address, "the catalogue's URL")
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

// noMetadata is how dokd reaches addresses an Admin sets.
var noMetadata = netguard.Transport(netguard.NoMetadata)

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
