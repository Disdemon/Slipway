package state

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Template catalogues: see docs/adr/0038-community-templates.md.

// DefaultCatalogue is the ID of DokForge's own community catalogue.
const DefaultCatalogue = "dokforge"

// TestedCatalogue is the ID of the templates DokForge tests, as published
// between two releases. See docs/adr/0123-templates-between-releases.md.
const TestedCatalogue = "dokforge-tested"

// TemplateCatalogue is a community catalogue dokd fetches templates from.
type TemplateCatalogue struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	URL   string `json:"url"`
	// Token is sent as a bearer token; the API never shows it.
	Token    string `json:"-"`
	TokenSet bool   `json:"token_set"`
	Enabled  bool   `json:"enabled"`
	Builtin  bool   `json:"builtin"`
	// Body is the last index.json that loaded.
	Body      []byte     `json:"-"`
	ETag      string     `json:"-"`
	FetchedAt *time.Time `json:"fetched_at,omitempty"`
	CheckedAt *time.Time `json:"checked_at,omitempty"`
	Error     string     `json:"error,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
}

var catalogueIDRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,30}[a-z0-9])?$`)

// CatalogueUpdate changes a catalogue; nil fields stay. An empty Token
// keeps the stored one; ClearToken removes it.
type CatalogueUpdate struct {
	Title      *string
	URL        *string
	Token      string
	ClearToken bool
	Enabled    *bool
}

func checkCatalogueURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || len(raw) > 2000 {
		return "", errors.New("a catalogue's URL is an https:// link to its index.json, without a user name or password in it")
	}
	return raw, nil
}

// sameHost reports whether two addresses are on one server.
func sameHost(a, b string) bool {
	x, err1 := url.Parse(a)
	y, err2 := url.Parse(b)
	return err1 == nil && err2 == nil && x.Scheme == y.Scheme && strings.EqualFold(x.Host, y.Host)
}

func checkCatalogueTitle(t string) (string, error) {
	t = strings.TrimSpace(t)
	if t == "" || len(t) > 80 || strings.ContainsAny(t, "\r\n") {
		return "", errors.New("give the catalogue a title, at most 80 characters")
	}
	return t, nil
}

const catalogueCols = `id, title, url, token, enabled, builtin, body, etag, fetched_at, checked_at, error, created_at`

func (s *PostgresStore) scanCatalogue(row pgx.Row) (TemplateCatalogue, error) {
	var c TemplateCatalogue
	err := row.Scan(&c.ID, &c.Title, &c.URL, &c.Token, &c.Enabled, &c.Builtin, &c.Body, &c.ETag, &c.FetchedAt, &c.CheckedAt, &c.Error, &c.CreatedAt)
	if err != nil {
		return c, err
	}
	if c.Token, err = s.keys.openString(settingsScope, labelCatalogueToken, c.Token); err != nil {
		return c, err
	}
	c.TokenSet = c.Token != ""
	return c, nil
}

// TemplateCatalogues implements Store: every catalogue, DokForge's own
// first.
func (s *PostgresStore) TemplateCatalogues(ctx context.Context) ([]TemplateCatalogue, error) {
	rows, err := s.pool.Query(ctx, "SELECT "+catalogueCols+" FROM template_catalogues ORDER BY builtin DESC, builtin AND id = 'dokforge-tested' DESC, id")
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (TemplateCatalogue, error) { return s.scanCatalogue(row) })
}

// Tested reports whether it is the one with the templates DokForge tests.
func (c TemplateCatalogue) Tested() bool { return c.Builtin && c.ID == TestedCatalogue }

// TemplateCatalogue implements Store.
func (s *PostgresStore) TemplateCatalogue(ctx context.Context, id string) (TemplateCatalogue, error) {
	c, err := s.scanCatalogue(s.pool.QueryRow(ctx, "SELECT "+catalogueCols+" FROM template_catalogues WHERE id = $1", id))
	if errors.Is(err, pgx.ErrNoRows) {
		return c, kindError(ErrNotFound, fmt.Errorf("no template catalogue %q", id))
	}
	return c, err
}

// AddTemplateCatalogue implements Store.
func (s *PostgresStore) AddTemplateCatalogue(ctx context.Context, c TemplateCatalogue, now time.Time) (TemplateCatalogue, error) {
	var err error
	c.ID = strings.TrimSpace(c.ID)
	if !catalogueIDRe.MatchString(c.ID) {
		return c, kindError(ErrInvalid, errors.New("a catalogue's name is lowercase letters, digits and dashes, at most 32 characters"))
	}
	if c.ID == OwnTemplates {
		return c, kindError(ErrInvalid, errors.New("own is the name for the templates you save from your projects: give the catalogue another"))
	}
	if c.Title, err = checkCatalogueTitle(c.Title); err != nil {
		return c, kindError(ErrInvalid, err)
	}
	if c.URL, err = checkCatalogueURL(c.URL); err != nil {
		return c, kindError(ErrInvalid, err)
	}
	token, err := s.keys.sealString(settingsScope, labelCatalogueToken, strings.TrimSpace(c.Token))
	if err != nil {
		return c, err
	}
	tag, err := s.pool.Exec(ctx,
		`INSERT INTO template_catalogues (id, title, url, token, enabled, created_at) VALUES ($1, $2, $3, $4, true, $5)
		 ON CONFLICT (id) DO NOTHING`, c.ID, c.Title, c.URL, token, now)
	if err != nil {
		return c, err
	}
	if tag.RowsAffected() == 0 {
		return c, kindError(ErrConflict, fmt.Errorf("there is already a catalogue %s", c.ID))
	}
	return s.TemplateCatalogue(ctx, c.ID)
}

// UpdateTemplateCatalogue implements Store. DokForge's own catalogue can
// only be turned on or off.
func (s *PostgresStore) UpdateTemplateCatalogue(ctx context.Context, id string, u CatalogueUpdate) (TemplateCatalogue, error) {
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		c, err := s.scanCatalogue(tx.QueryRow(ctx, "SELECT "+catalogueCols+" FROM template_catalogues WHERE id = $1 FOR UPDATE", id))
		if errors.Is(err, pgx.ErrNoRows) {
			return kindError(ErrNotFound, fmt.Errorf("no template catalogue %q", id))
		}
		if err != nil {
			return err
		}
		if c.Builtin && (u.Title != nil || u.URL != nil || u.Token != "" || u.ClearToken) {
			return kindError(ErrInvalid, errors.New("DokForge's own catalogue can only be turned on or off"))
		}
		urlChanged, before := false, c.URL
		if u.Title != nil {
			if c.Title, err = checkCatalogueTitle(*u.Title); err != nil {
				return kindError(ErrInvalid, err)
			}
		}
		if u.URL != nil {
			next, err := checkCatalogueURL(*u.URL)
			if err != nil {
				return kindError(ErrInvalid, err)
			}
			urlChanged, c.URL = next != c.URL, next
		}
		switch {
		case u.ClearToken:
			c.Token = ""
		case u.Token == "" && urlChanged && c.Token != "" && !sameHost(before, c.URL):
			// The token goes to no server it was not given for.
			return kindError(ErrInvalid, errors.New("give the token again, or remove it: the one saved is for the catalogue's old address"))
		case u.Token != "":
			c.Token = strings.TrimSpace(u.Token)
		}
		if u.Enabled != nil {
			c.Enabled = *u.Enabled
		}
		token, err := s.keys.sealString(settingsScope, labelCatalogueToken, c.Token)
		if err != nil {
			return err
		}
		// A new address starts again: what came from the old one goes.
		_, err = tx.Exec(ctx,
			`UPDATE template_catalogues SET title = $2, url = $3, token = $4, enabled = $5,
			   body = CASE WHEN $6 THEN NULL ELSE body END, etag = CASE WHEN $6 THEN '' ELSE etag END,
			   fetched_at = CASE WHEN $6 THEN NULL ELSE fetched_at END, error = CASE WHEN $6 THEN '' ELSE error END
			 WHERE id = $1`, id, c.Title, c.URL, token, c.Enabled, urlChanged)
		return err
	})
	if err != nil {
		return TemplateCatalogue{}, err
	}
	return s.TemplateCatalogue(ctx, id)
}

// DeleteTemplateCatalogue implements Store.
func (s *PostgresStore) DeleteTemplateCatalogue(ctx context.Context, id string) error {
	c, err := s.TemplateCatalogue(ctx, id)
	if err != nil {
		return err
	}
	if c.Builtin {
		return kindError(ErrInvalid, errors.New("DokForge's own catalogue can be turned off, not removed"))
	}
	_, err = s.pool.Exec(ctx, "DELETE FROM template_catalogues WHERE id = $1", id)
	return err
}

// CatalogueFetch is what fetching a catalogue gave: a new body to keep,
// nothing new (NotModified), or an error, which keeps the last body.
type CatalogueFetch struct {
	Body        []byte
	ETag        string
	NotModified bool
	Error       string
}

// SaveCatalogueFetch implements Store.
func (s *PostgresStore) SaveCatalogueFetch(ctx context.Context, id, fetchedURL string, f CatalogueFetch, now time.Time) error {
	var err error
	// The URL guards against an address changed during the fetch.
	switch {
	case f.Error != "":
		_, err = s.pool.Exec(ctx, "UPDATE template_catalogues SET checked_at = $3, error = $4 WHERE id = $1 AND url = $2",
			id, fetchedURL, now, f.Error)
	case f.NotModified:
		_, err = s.pool.Exec(ctx, "UPDATE template_catalogues SET checked_at = $3, fetched_at = $3, error = '' WHERE id = $1 AND url = $2",
			id, fetchedURL, now)
	default:
		_, err = s.pool.Exec(ctx,
			`UPDATE template_catalogues SET body = $3, etag = $4, checked_at = $5, fetched_at = $5, error = '' WHERE id = $1 AND url = $2`,
			id, fetchedURL, f.Body, f.ETag, now)
	}
	return err
}
