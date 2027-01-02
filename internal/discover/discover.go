// Package discover searches public GitHub repositories and Docker Hub
// images, for the dashboard's Create box. The dashboard cannot ask them
// itself: its pages may only talk to dokd. See
// docs/adr/0064-create-search.md.
package discover

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Disdemon/DokForge/internal/gitsource"
)

const (
	timeout  = 8 * time.Second
	cacheFor = 10 * time.Minute
	maxCache = 300
	// maxAnswer is far more than ten results are.
	maxAnswer = 4 << 20
	limit     = 10
	// MaxQuery is how long a search may be.
	MaxQuery = 100
)

// ErrBadQuery is a search that cannot be sent.
var ErrBadQuery = errors.New("bad search")

// Unavailable is why a site gave no results, in words for the dashboard.
type Unavailable struct{ Reason string }

func (u *Unavailable) Error() string { return u.Reason }

// Repository is a public repository on GitHub.
type Repository struct {
	FullName      string     `json:"full_name"`
	URL           string     `json:"url"`
	DefaultBranch string     `json:"default_branch"`
	Description   string     `json:"description,omitempty"`
	Language      string     `json:"language,omitempty"`
	Stars         int        `json:"stars"`
	Archived      bool       `json:"archived,omitempty"`
	PushedAt      *time.Time `json:"pushed_at,omitempty"`
}

// Image is an image on Docker Hub.
type Image struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Stars       int    `json:"stars"`
	Pulls       int64  `json:"pulls"`
	// Official images are curated by Docker.
	Official bool `json:"official,omitempty"`
}

// Finder searches both. The zero value is ready to use.
type Finder struct {
	// GitHubAPI and HubAPI replace the public addresses in tests.
	GitHubAPI, HubAPI string
	HTTP              *http.Client
	Now               func() time.Time

	mu    sync.Mutex
	cache map[string]cached
	// resting is until when a site asked not to be asked again.
	resting map[string]time.Time
}

type cached struct {
	at    time.Time
	value any
}

func (f *Finder) now() time.Time {
	if f.Now != nil {
		return f.Now()
	}
	return time.Now()
}

// Remember keeps other answers of sites that DokForge asks beside these.
func Remember[T any](f *Finder, key string, ask func() (T, error)) (T, error) {
	return remember(f, key, ask)
}

// remember returns the answer to key from the last ten minutes, or asks.
func remember[T any](f *Finder, key string, ask func() (T, error)) (T, error) {
	now := f.now()
	f.mu.Lock()
	c, ok := f.cache[key]
	f.mu.Unlock()
	if ok && now.Sub(c.at) < cacheFor {
		return c.value.(T), nil
	}
	v, err := ask()
	if err != nil {
		return v, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.cache == nil || len(f.cache) >= maxCache {
		f.cache = map[string]cached{}
	}
	f.cache[key] = cached{at: now, value: v}
	return v, nil
}

func clean(q string) (string, error) {
	q = strings.Join(strings.Fields(q), " ")
	if q == "" || len(q) > MaxQuery {
		return "", fmt.Errorf("%w: a search has 1 to %d characters", ErrBadQuery, MaxQuery)
	}
	return q, nil
}

var fullNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]*/[A-Za-z0-9._-]+$`)

type githubRepo struct {
	FullName      string     `json:"full_name"`
	CloneURL      string     `json:"clone_url"`
	DefaultBranch string     `json:"default_branch"`
	Description   string     `json:"description"`
	Language      string     `json:"language"`
	Stars         int        `json:"stargazers_count"`
	Archived      bool       `json:"archived"`
	Private       bool       `json:"private"`
	PushedAt      *time.Time `json:"pushed_at"`
}

// Repositories searches GitHub's public repositories, best match first.
// With a token GitHub allows more searches a minute; token may be empty.
func (f *Finder) Repositories(ctx context.Context, q, token string) ([]Repository, error) {
	q, err := clean(q)
	if err != nil {
		return nil, err
	}
	return remember(f, "repos "+strings.ToLower(q), func() ([]Repository, error) {
		var found []githubRepo
		// owner/name is one repository, which a search may rank low or miss.
		if fullNameRe.MatchString(q) {
			var one githubRepo
			err := f.github(ctx, "/repos/"+q, token, &one)
			switch {
			case err == nil:
				found = append(found, one)
			case !errors.Is(err, errNotFound):
				return nil, err
			}
		}
		if len(found) == 0 {
			var out struct {
				Items []githubRepo `json:"items"`
			}
			// Only public ones, whatever the token can see.
			v := url.Values{"q": {q + " is:public"}, "per_page": {strconv.Itoa(limit)}}
			if err := f.github(ctx, "/search/repositories?"+v.Encode(), token, &out); err != nil {
				return nil, err
			}
			found = out.Items
		}
		out := []Repository{}
		for _, r := range found {
			if r.Private || r.FullName == "" || !strings.HasPrefix(r.CloneURL, "https://") {
				continue
			}
			out = append(out, Repository{FullName: r.FullName, URL: r.CloneURL, DefaultBranch: r.DefaultBranch, Description: short(r.Description),
				Language: r.Language, Stars: r.Stars, Archived: r.Archived, PushedAt: r.PushedAt})
		}
		return out, nil
	})
}

func (f *Finder) github(ctx context.Context, path, token string, out any) error {
	return f.get(ctx, "GitHub", cmp.Or(f.GitHubAPI, "https://api.github.com")+path, token, out)
}

// Images searches Docker Hub: official images first, then the most pulled.
func (f *Finder) Images(ctx context.Context, q string) ([]Image, error) {
	q, err := clean(q)
	if err != nil {
		return nil, err
	}
	return remember(f, "images "+strings.ToLower(q), func() ([]Image, error) {
		var res struct {
			Results []struct {
				Name        string `json:"repo_name"`
				Description string `json:"short_description"`
				Stars       int    `json:"star_count"`
				Pulls       int64  `json:"pull_count"`
				Official    bool   `json:"is_official"`
			} `json:"results"`
		}
		v := url.Values{"query": {q}, "page_size": {"25"}}
		if err := f.hub(ctx, "/v2/search/repositories/?"+v.Encode(), &res); err != nil {
			return nil, err
		}
		out := []Image{}
		for _, r := range res.Results {
			if imageRe.MatchString(r.Name) {
				out = append(out, Image{Name: r.Name, Description: short(r.Description), Stars: r.Stars, Pulls: r.Pulls, Official: r.Official})
			}
		}
		slices.SortStableFunc(out, func(a, b Image) int {
			if a.Official != b.Official {
				if a.Official {
					return -1
				}
				return 1
			}
			return cmp.Compare(b.Pulls, a.Pulls)
		})
		return out[:min(len(out), limit)], nil
	})
}

var (
	imageRe   = regexp.MustCompile(`^[a-z0-9]+(?:[._-]+[a-z0-9]+)*(?:/[a-z0-9]+(?:[._-]+[a-z0-9]+)*)?$`)
	versionRe = regexp.MustCompile(`^v?\d+(\.\d+){0,3}$`)
)

// Tags returns the versions of an image on Docker Hub worth picking, newest
// first; or if none of its tags are versions, the tags pushed last.
func (f *Finder) Tags(ctx context.Context, image string) ([]string, error) {
	if len(image) > MaxQuery || !imageRe.MatchString(image) {
		return nil, fmt.Errorf("%w: %q is not an image on Docker Hub", ErrBadQuery, image)
	}
	if !strings.Contains(image, "/") {
		image = "library/" + image
	}
	return remember(f, "tags "+image, func() ([]string, error) {
		var res struct {
			Results []struct {
				Name string `json:"name"`
			} `json:"results"`
		}
		if err := f.hub(ctx, "/v2/repositories/"+image+"/tags?page_size=100&ordering=last_updated", &res); err != nil {
			if errors.Is(err, errNotFound) {
				return []string{}, nil
			}
			return nil, err
		}
		versions, other := []string{}, []string{}
		for _, r := range res.Results {
			if versionRe.MatchString(r.Name) {
				versions = append(versions, r.Name)
			} else {
				other = append(other, r.Name)
			}
		}
		slices.SortStableFunc(versions, func(a, b string) int { return compareVersions(b, a) })
		// Of 8.2.1, 8.2.2 and 8.2.3 only the newest is worth picking.
		seen := map[string]bool{}
		versions = slices.DeleteFunc(versions, func(v string) bool {
			if strings.Count(v, ".") < 2 {
				return false
			}
			line := v[:strings.LastIndexByte(v, '.')]
			old := seen[line]
			seen[line] = true
			return old
		})
		if len(versions) == 0 {
			versions = other
		}
		return versions[:min(len(versions), 8)], nil
	})
}

// compareVersions orders 8.2 after 8.1.9, and 8.2.1 after 8.2.
func compareVersions(a, b string) int {
	as, bs := strings.Split(strings.TrimPrefix(a, "v"), "."), strings.Split(strings.TrimPrefix(b, "v"), ".")
	for i := range min(len(as), len(bs)) {
		// Digits only: a longer number, without leading zeros, is larger.
		x, y := strings.TrimLeft(as[i], "0"), strings.TrimLeft(bs[i], "0")
		if c := cmp.Or(cmp.Compare(len(x), len(y)), cmp.Compare(x, y)); c != 0 {
			return c
		}
	}
	return cmp.Compare(len(as), len(bs))
}

func (f *Finder) hub(ctx context.Context, path string, out any) error {
	return f.get(ctx, "Docker Hub", cmp.Or(f.HubAPI, "https://hub.docker.com")+path, "", out)
}

var errNotFound = errors.New("not found")

func (f *Finder) get(ctx context.Context, site, address, token string, out any) error {
	f.mu.Lock()
	until := f.resting[site]
	f.mu.Unlock()
	if wait := until.Sub(f.now()); wait > 0 {
		return busy(site, wait)
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return err
	}
	// Nothing says whose server asks.
	req.Header.Set("User-Agent", "dokforge")
	req.Header.Set("Accept", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	hc := f.HTTP
	if hc == nil {
		hc = gitsource.DefaultClient
	}
	resp, err := hc.Do(req)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return err
		}
		return &Unavailable{site + " does not answer. The server may have no way out to the internet."}
	}
	defer func() { _ = resp.Body.Close() }()
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return errNotFound // the caller knows what that means
	case resp.StatusCode == http.StatusTooManyRequests, resp.StatusCode == http.StatusForbidden:
		wait := f.restFor(resp.Header)
		f.mu.Lock()
		if f.resting == nil {
			f.resting = map[string]time.Time{}
		}
		f.resting[site] = f.now().Add(wait)
		f.mu.Unlock()
		return busy(site, wait)
	case resp.StatusCode == http.StatusUnprocessableEntity, resp.StatusCode == http.StatusBadRequest:
		return &Unavailable{site + " does not understand this search."}
	case resp.StatusCode >= 300:
		return &Unavailable{fmt.Sprintf("%s has a problem right now (%d).", site, resp.StatusCode)}
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxAnswer)).Decode(out); err != nil {
		return &Unavailable{site + " gave an answer DokForge cannot read."}
	}
	return nil
}

func busy(site string, wait time.Duration) error {
	return &Unavailable{fmt.Sprintf("%s allows only so many searches. Try again in %d seconds.", site, int(wait.Seconds())+1)}
}

// restFor is how long a site asks to be left alone, within reason.
func (f *Finder) restFor(h http.Header) time.Duration {
	wait := time.Minute
	if s, err := strconv.Atoi(h.Get("Retry-After")); err == nil {
		wait = time.Duration(s) * time.Second
	} else if at, err := strconv.ParseInt(h.Get("X-RateLimit-Reset"), 10, 64); err == nil {
		wait = time.Unix(at, 0).Sub(f.now())
	}
	return min(max(wait, 5*time.Second), 5*time.Minute)
}

func short(s string) string {
	r := []rune(strings.Join(strings.Fields(s), " "))
	if len(r) <= 200 {
		return string(r)
	}
	return string(r[:199]) + "…"
}
