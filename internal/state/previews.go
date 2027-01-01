package state

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Preview environments: a temporary environment per pull request, branch or
// image, copied from a base environment. See
// docs/adr/0009-preview-environments.md and
// docs/adr/0105-branch-and-image-previews.md.

// PreviewKind is what a preview is of.
type PreviewKind string

// What a preview is of.
const (
	PreviewPullRequest PreviewKind = "pull_request"
	PreviewBranch      PreviewKind = "branch"
	PreviewImage       PreviewKind = "image"
)

// ErrPreviewLimit is returned, wrapped in ErrConflict, when a project already
// has as many previews as its settings allow.
var ErrPreviewLimit = errors.New("preview limit reached")

// Preview limits and defaults.
const (
	DefaultPreviewTTL = 72 * time.Hour
	MinPreviewTTL     = time.Hour
	MaxPreviewTTL     = 30 * 24 * time.Hour
	DefaultPreviewMax = 5
	MaxPreviewMax     = 50
	// maxPreviewDomain leaves room for <service>-<project>. in front.
	maxPreviewDomain = 253 - 64
)

// PreviewSettings turn previews on for a project.
type PreviewSettings struct {
	// Domain is the base of preview hosts, such as preview.example.com.
	Domain string `json:"domain"`
	// TTLSeconds is how long a preview lives after its last update.
	TTLSeconds int64 `json:"ttl_seconds"`
	// Max caps how many previews the project has at once.
	Max int `json:"max"`
	// Base is the environment previews copy.
	Base string `json:"base"`
	// Env overrides the copied environment variables of every service in
	// every preview.
	Env map[string]string `json:"env,omitempty"`
	// SleepAfter is after how many minutes without a visitor the services
	// of previews sleep; 0 is as the service they copy.
	SleepAfter int `json:"sleep_after_minutes,omitempty"`
}

// TTL is how long a preview lives after its last update.
func (s PreviewSettings) TTL() time.Duration { return time.Duration(s.TTLSeconds) * time.Second }

// Normalized checks settings and fills in their defaults.
func (s PreviewSettings) Normalized() (PreviewSettings, error) {
	s.Domain = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(s.Domain), "."))
	if err := validateDomain(s.Domain); err != nil {
		return s, fmt.Errorf("preview %w", err)
	}
	if len(s.Domain) > maxPreviewDomain {
		return s, fmt.Errorf("preview domain %q is longer than %d characters", s.Domain, maxPreviewDomain)
	}
	if s.TTLSeconds == 0 {
		s.TTLSeconds = int64(DefaultPreviewTTL / time.Second)
	}
	if ttl := s.TTL(); ttl < MinPreviewTTL || ttl > MaxPreviewTTL {
		return s, fmt.Errorf("preview time to live %s must be between 1h and 720h (30 days)", ttl)
	}
	if s.Max == 0 {
		s.Max = DefaultPreviewMax
	}
	if s.Max < 1 || s.Max > MaxPreviewMax {
		return s, fmt.Errorf("previews at once must be between 1 and %d, not %d", MaxPreviewMax, s.Max)
	}
	if s.Base == "" {
		s.Base = DefaultEnvironment
	}
	if !ValidEnvironmentName(s.Base) {
		return s, fmt.Errorf("base environment %q is not a valid name", s.Base)
	}
	if err := CheckSleepAfter(s.SleepAfter); err != nil {
		return s, err
	}
	if len(s.Env) == 0 {
		s.Env = nil
	}
	for k, v := range s.Env {
		if k == "" || strings.ContainsAny(k, "=\x00") || strings.ContainsRune(v, 0) {
			return s, fmt.Errorf("environment variable %q is not valid", k)
		}
	}
	return s, nil
}

// Preview is an environment made to try a pull request, a branch or an
// image.
type Preview struct {
	// Project and Environment name the preview.
	Project     string      `json:"project"`
	Environment string      `json:"environment"`
	Kind        PreviewKind `json:"kind"`
	// Repository is owner/name of a pull request, and PR its number there; of
	// a branch, it is the repository's URL.
	Repository string `json:"repository,omitempty"`
	PR         int    `json:"pr,omitempty"`
	// Branch and Commit are the head as of the last update.
	Branch string `json:"branch,omitempty"`
	Commit string `json:"commit,omitempty"`
	// Service is the one that runs Image, in an image's preview.
	Service   string    `json:"service,omitempty"`
	Image     string    `json:"image,omitempty"`
	Title     string    `json:"title,omitempty"`
	URL       string    `json:"url,omitempty"`
	Author    string    `json:"author,omitempty"`
	CommentID int64     `json:"-"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	ExpiresAt time.Time `json:"expires_at"`
}

// Label names the preview for people: project/environment.
func (p Preview) Label() string { return p.Project + "/" + p.Environment }

// Of names what it is a preview of.
func (p Preview) Of() string { return previewOf(p.Kind, p.PR, p.Branch, p.Service, p.Image) }

func previewOf(kind PreviewKind, pr int, branch, service, image string) string {
	switch kind {
	case PreviewBranch:
		return "branch " + branch
	case PreviewImage:
		return service + " with " + image
	}
	return fmt.Sprintf("pull request #%d", pr)
}

// PreviewRequest asks for a preview to be made or updated.
type PreviewRequest struct {
	// Project is the project to preview.
	Project string
	// Kind is what it is of; empty is a pull request.
	Kind PreviewKind
	// Service runs Image at Digest, in an image's preview.
	Service string
	Image   string
	Digest  string
	// RepoURL is the repository as its services name it, normalized; its
	// services build the pull request.
	RepoURL string
	// Repository is owner/name, and PR the pull request's number there.
	Repository string
	PR         int
	// Branch and Commit are the pull request's head.
	Branch string
	Commit string
	Title  string
	URL    string
	Author string
	// FromBase names services of the repository that the pull request does
	// not touch: the preview runs the image the base environment runs,
	// instead of building them. One whose builds would get values the
	// base's did not is built all the same. See
	// docs/adr/0050-watch-paths.md.
	FromBase []string
	// Keep names preview services the newest commits do not touch: they
	// keep the image their last build made, unless what their builds get
	// has changed.
	Keep []string
}

// PreviewSync is what making or updating a preview did.
type PreviewSync struct {
	Preview Preview
	// Created is true when the preview is new.
	Created bool
	// Base is the environment it copies.
	Base string
	// Services are the preview's services.
	Services []Service
	// Build are the services to build at the pull request's head commit.
	Build []Service
	// Skipped says what was left out of the copy, or did not resolve.
	Skipped []string
	Change  Change
}

// previewEnvironmentNames are the names a preview tries, in order: pr-12,
// then pr-12-2 and so on. A branch's has the last part of its name, and an
// image's the service and the tag.
func previewEnvironmentNames(req PreviewRequest) []string {
	name := "pr-" + strconv.Itoa(req.PR)
	switch req.Kind {
	case PreviewBranch:
		name = environmentNameOf(req.Branch[strings.LastIndexByte(req.Branch, '/')+1:], "branch")
	case PreviewImage:
		name = environmentNameOf(req.Service+"-"+imageVersion(req.Image), "image")
	}
	var names []string
	for i := 1; i <= 9; i++ {
		next := name
		if i > 1 {
			next = strings.TrimRight(name[:min(len(name), maxEnvironmentName-2)], "-") + "-" + strconv.Itoa(i)
		}
		names = append(names, next)
	}
	return names
}

const maxEnvironmentName = 20

// environmentNameOf makes the name of an environment out of any text. Names
// like pr-12 stay for pull requests.
func environmentNameOf(text, fallback string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(text) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
		} else if b.Len() > 0 && !strings.HasSuffix(b.String(), "-") {
			b.WriteByte('-')
		}
	}
	name := b.String()
	name = strings.Trim(name[:min(len(name), maxEnvironmentName)], "-")
	if name == "" || name == DefaultEnvironment || reservedEnvironmentRe.MatchString(name) {
		return fallback
	}
	return name
}

// imageVersion is an image's tag, or the start of its digest.
func imageVersion(image string) string {
	image, digest, _ := strings.Cut(image, "@")
	if i := strings.LastIndexByte(image, ':'); i > strings.LastIndexByte(image, '/') {
		return image[i+1:]
	}
	if _, hash, ok := strings.Cut(digest, ":"); ok {
		return hash[:min(len(hash), 8)]
	}
	return "latest"
}

// previewHost is a preview service's domain:
// <service>-<project>-<environment>.<domain>, the project cut short if the
// label would pass 63 characters.
func previewHost(service, project, env, domain string) string {
	if room := 63 - len(service) - len(env) - 2; len(project) > room {
		project = strings.TrimRight(project[:max(room, 0)], "-")
	}
	label := service + "-" + project + "-" + env
	if project == "" {
		label = service + "-" + env
	}
	return label + "." + domain
}

// rewriteNames replaces whole mentions of the keys of names in s by their
// values: a mention is not next to a letter, digit, dot or dash. Longer keys
// win, and replaced text is not looked at again.
func rewriteNames(s string, names map[string]string) string {
	if len(names) == 0 || s == "" {
		return s
	}
	keys := slices.Collect(maps.Keys(names))
	sort.Slice(keys, func(i, j int) bool {
		if len(keys[i]) != len(keys[j]) {
			return len(keys[i]) > len(keys[j])
		}
		return keys[i] < keys[j]
	})
	part := func(c byte) bool {
		return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '-'
	}
	var b strings.Builder
	for i := 0; i < len(s); {
		replaced := false
		if i == 0 || !part(s[i-1]) {
			for _, k := range keys {
				end := i + len(k)
				if strings.HasPrefix(s[i:], k) && (end == len(s) || !part(s[end])) {
					b.WriteString(names[k])
					i = end
					replaced = true
					break
				}
			}
		}
		if !replaced {
			b.WriteByte(s[i])
			i++
		}
	}
	return b.String()
}

// previewEnv is a preview service's environment: the base's, with literal
// names and domains of the base moved to the preview's, then the overrides,
// then the preview's own variables.
func previewEnv(base, names, overrides, own map[string]string) map[string]string {
	env := make(map[string]string, len(base)+len(overrides)+len(own))
	for k, v := range base {
		env[k] = rewriteNames(v, names)
	}
	maps.Copy(env, overrides)
	maps.Copy(env, own)
	return env
}

const previewSelect = `SELECT p.name, e.name, pv.kind, pv.service, pv.image, pv.repository, pv.pr, pv.branch, pv.commit, pv.title, pv.url,
	pv.author, coalesce(pv.comment_id, 0), pv.created_at, pv.updated_at, pv.expires_at
	FROM previews pv JOIN environments e ON e.id = pv.environment_id JOIN projects p ON p.id = pv.project_id`

func scanPreview(row pgx.Row) (Preview, error) {
	var p Preview
	err := row.Scan(&p.Project, &p.Environment, &p.Kind, &p.Service, &p.Image, &p.Repository, &p.PR, &p.Branch, &p.Commit, &p.Title, &p.URL,
		&p.Author, &p.CommentID, &p.CreatedAt, &p.UpdatedAt, &p.ExpiresAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, ErrNotFound
	}
	return p, err
}

func listPreviews(ctx context.Context, q querier, where string, args ...any) ([]Preview, error) {
	sql := previewSelect
	if where != "" {
		sql += " WHERE " + where
	}
	rows, err := q.Query(ctx, sql+" ORDER BY p.name, pv.kind DESC, pv.repository, pv.pr, pv.created_at", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Preview{}
	for rows.Next() {
		p, err := scanPreview(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// ListPreviews implements Store.
func (s *PostgresStore) ListPreviews(ctx context.Context, project string) ([]Preview, error) {
	if project == "" {
		return listPreviews(ctx, s.pool, "")
	}
	return listPreviews(ctx, s.pool, "p.name = $1", project)
}

// GetPreview implements Store.
func (s *PostgresStore) GetPreview(ctx context.Context, project, env string) (Preview, error) {
	p, err := scanPreview(s.pool.QueryRow(ctx, previewSelect+" WHERE p.name = $1 AND e.name = $2", project, env))
	if errors.Is(err, ErrNotFound) {
		return p, kindError(ErrNotFound, fmt.Errorf("%s/%s is not a preview", project, env))
	}
	return p, err
}

// PreviewByPR implements Store.
func (s *PostgresStore) PreviewByPR(ctx context.Context, project, repository string, pr int) (Preview, error) {
	return scanPreview(s.pool.QueryRow(ctx, previewSelect+" WHERE p.name = $1 AND pv.repository = $2 AND pv.pr = $3 AND pv.kind = 'pull_request'",
		project, repository, pr))
}

// PreviewsOfBranch implements Store.
func (s *PostgresStore) PreviewsOfBranch(ctx context.Context, project, repository, branch string) ([]Preview, error) {
	return listPreviews(ctx, s.pool, "pv.kind = 'branch' AND pv.repository = $1 AND pv.branch = $2 AND ($3 = '' OR p.name = $3)", repository, branch, project)
}

// ExpiredPreviews implements Store.
func (s *PostgresStore) ExpiredPreviews(ctx context.Context, now time.Time) ([]Preview, error) {
	return listPreviews(ctx, s.pool, "pv.expires_at <= $1", now)
}

// SetPreviewComment implements Store.
func (s *PostgresStore) SetPreviewComment(ctx context.Context, project, env string, id int64) error {
	tag, err := s.pool.Exec(ctx,
		`UPDATE previews SET comment_id = $3 FROM environments e, projects p
		 WHERE e.id = previews.environment_id AND p.id = previews.project_id AND p.name = $1 AND e.name = $2`, project, env, id)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

// SetPreviewSettings implements Store.
func (s *PostgresStore) SetPreviewSettings(ctx context.Context, project string, settings *PreviewSettings) (Project, error) {
	var raw []byte
	var norm PreviewSettings
	if settings != nil {
		var err error
		if norm, err = settings.Normalized(); err != nil {
			return Project{}, kindError(ErrInvalid, err)
		}
		if raw, err = json.Marshal(norm); err != nil {
			return Project{}, err
		}
	}
	var out Project
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var id string
		var previews int
		err := tx.QueryRow(ctx,
			`SELECT p.id, (SELECT count(*) FROM previews WHERE project_id = p.id)
			 FROM projects p WHERE p.name = $1 FOR UPDATE`, project).Scan(&id, &previews)
		if errors.Is(err, pgx.ErrNoRows) {
			return kindError(ErrNotFound, fmt.Errorf("project %s does not exist", project))
		}
		if err != nil {
			return err
		}
		if raw == nil && previews > 0 {
			return kindError(ErrConflict, fmt.Errorf("project %s still has %d preview(s)", project, previews))
		}
		if raw != nil {
			base, err := lookupEnvironment(ctx, tx, project, norm.Base)
			if errors.Is(err, ErrNotFound) {
				return kindError(ErrInvalid, err)
			}
			if err != nil {
				return err
			}
			if base.preview {
				return kindError(ErrInvalid, fmt.Errorf("%s is a preview; previews copy a lasting environment", norm.Base))
			}
		}
		if _, err := tx.Exec(ctx, "UPDATE projects SET preview_settings = $2 WHERE id = $1", id, raw); err != nil {
			return err
		}
		out, err = getProject(ctx, tx, project)
		return err
	})
	return out, err
}

// SyncPreview makes a preview, or brings it up to date with the head of its
// branch and the base environment's services, as one step.
func (s *PostgresStore) SyncPreview(ctx context.Context, req PreviewRequest, now time.Time) (PreviewSync, error) {
	var out PreviewSync
	if req.Kind == "" {
		req.Kind = PreviewPullRequest
	}
	if req.Kind == PreviewImage {
		if req.Service == "" || req.Image == "" {
			return out, kindError(ErrInvalid, errors.New("name the service and the image to try"))
		}
	} else {
		source, err := GitSource{Repository: req.RepoURL, Branch: req.Branch}.Normalized()
		if err != nil {
			return out, kindError(ErrInvalid, err)
		}
		req.RepoURL, req.Branch, req.Service, req.Image = source.Repository, source.Branch, "", ""
		if req.Kind == PreviewBranch {
			req.Repository = req.RepoURL
		}
		switch {
		case req.Kind == PreviewPullRequest && req.PR < 1:
			return out, kindError(ErrInvalid, fmt.Errorf("pull request number %d is not valid", req.PR))
		case !ValidCommit(req.Commit):
			return out, kindError(ErrInvalid, fmt.Errorf("commit %q must be a full SHA", req.Commit))
		case req.Repository == "" || len(req.Repository) > 200 && req.Kind == PreviewPullRequest:
			return out, kindError(ErrInvalid, errors.New("the pull request's repository is missing"))
		}
	}
	what := previewOf(req.Kind, req.PR, req.Branch, req.Service, req.Image)
	req.Title, req.URL, req.Author = clip(req.Title, 200), clip(req.URL, 500), clip(req.Author, 100)

	err := s.placementTx(ctx, func(tx pgx.Tx) error {
		out = PreviewSync{}
		var projectID string
		var raw []byte
		err := tx.QueryRow(ctx, "SELECT id, preview_settings FROM projects WHERE name = $1 FOR UPDATE", req.Project).Scan(&projectID, &raw)
		if errors.Is(err, pgx.ErrNoRows) {
			return kindError(ErrNotFound, fmt.Errorf("project %s does not exist", req.Project))
		}
		if err != nil {
			return err
		}
		if raw == nil {
			return kindError(ErrInvalid, fmt.Errorf("previews are off for project %s", req.Project))
		}
		var settings PreviewSettings
		if err := json.Unmarshal(raw, &settings); err != nil {
			return fmt.Errorf("project %s preview settings: %w", req.Project, err)
		}
		if settings.Base == "" {
			settings.Base = DefaultEnvironment
		}
		base, err := lookupEnvironment(ctx, tx, req.Project, settings.Base)
		if err != nil {
			return kindError(ErrInvalid, fmt.Errorf("previews of %s copy environment %s: %w", req.Project, settings.Base, err))
		}
		expires := now.Add(settings.TTL())
		out.Base = settings.Base

		var envID, name string
		err = tx.QueryRow(ctx,
			`SELECT pv.environment_id, e.name FROM previews pv JOIN environments e ON e.id = pv.environment_id
			 WHERE pv.project_id = $1 AND pv.kind = $2 AND pv.repository = $3 AND pv.pr = $4
			 AND ($2 <> 'branch' OR pv.branch = $5) AND pv.service = $6 AND pv.image = $7`,
			projectID, req.Kind, req.Repository, req.PR, req.Branch, req.Service, req.Image).Scan(&envID, &name)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			var count int
			if err := tx.QueryRow(ctx, "SELECT count(*) FROM previews WHERE project_id = $1", projectID).Scan(&count); err != nil {
				return err
			}
			if count >= settings.Max {
				return kindError(ErrConflict, fmt.Errorf("%w: project %s already has %d preview(s), its limit", ErrPreviewLimit, req.Project, count))
			}
			for _, candidate := range previewEnvironmentNames(req) {
				id := newID("env")
				tag, err := tx.Exec(ctx,
					`INSERT INTO environments (id, project_id, name, created_at) VALUES ($1, $2, $3, $4)
					 ON CONFLICT (project_id, name) DO NOTHING`, id, projectID, candidate, now)
				if err != nil {
					return err
				}
				if tag.RowsAffected() == 1 {
					envID, name = id, candidate
					break
				}
			}
			if envID == "" {
				return kindError(ErrConflict, fmt.Errorf("no free environment name for the preview of %s", what))
			}
			if _, err := tx.Exec(ctx,
				`INSERT INTO previews (environment_id, project_id, repository, pr, branch, commit, title, url, author, created_at, updated_at, expires_at, kind, service, image)
				 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $10, $11, $12, $13, $14)`,
				envID, projectID, req.Repository, req.PR, req.Branch, req.Commit, req.Title, req.URL, req.Author, now, expires, req.Kind, req.Service, req.Image); err != nil {
				return err
			}
			out.Created = true
		case err != nil:
			return err
		default:
			// Who asks for the same commit again does not say its title.
			if _, err := tx.Exec(ctx,
				`UPDATE previews SET branch = $2, commit = $3, title = CASE WHEN $4 = '' AND commit = $3 THEN title ELSE $4 END, url = $5, author = $6, updated_at = $7, expires_at = $8
				 WHERE environment_id = $1`,
				envID, req.Branch, req.Commit, req.Title, req.URL, req.Author, now, expires); err != nil {
				return err
			}
		}
		if out.Preview, err = scanPreview(tx.QueryRow(ctx, previewSelect+" WHERE pv.environment_id = $1", envID)); err != nil {
			return err
		}

		bases, err := s.listServices(ctx, tx, "s.environment_id = $1", base.id)
		if err != nil {
			return err
		}
		current, err := s.listServices(ctx, tx, "s.environment_id = $1", envID)
		if err != nil {
			return err
		}
		if req.Kind == PreviewImage {
			i := slices.IndexFunc(bases, func(b Service) bool { return b.Name == req.Service })
			switch {
			case i < 0:
				return kindError(ErrInvalid, fmt.Errorf("%s has no service %s to try an image with", scopeLabel(req.Project, settings.Base), req.Service))
			case bases[i].Database != nil:
				return kindError(ErrInvalid, fmt.Errorf("%s is a database: a preview has one of its own, of the same version", req.Service))
			}
		}
		stale := map[string]Service{}
		for _, svc := range current {
			stale[svc.Name] = svc
		}

		// Literal names and domains of the base move to the preview's.
		names := namesIn(bases, req.Project, name)
		for _, b := range bases {
			for _, d := range b.Domains {
				names[d.Host] = previewHost(b.Name, req.Project, name, settings.Domain)
			}
		}

		sharedNote, err := s.copyShared(ctx, tx, base.id, envID, names, settings.Env)
		if err != nil {
			return err
		}
		if sharedNote != "" {
			out.Skipped = append(out.Skipped, sharedNote)
		}
		var items []copyItem
		for _, b := range bases {
			spec := copySpec(b.Spec)
			// What is kept for the app is not kept again for each of its
			// pull requests.
			spec.MemoryReserved, spec.CPUReserved = 0, 0
			settingsOut := serviceSettings{database: b.Database.Copied(), buildVars: maps.Clone(b.BuildVars), sleepAfter: &b.SleepAfter}
			if settings.SleepAfter != 0 && b.Database == nil {
				settingsOut.sleepAfter = &settings.SleepAfter
			}
			own := map[string]string{"DOKFORGE_PREVIEW": "true"}
			if req.Kind == PreviewPullRequest {
				own["DOKFORGE_PREVIEW_PR"] = strconv.Itoa(req.PR)
			}
			if len(b.Domains) > 0 {
				domains, err := normalizeDomains([]Domain{{Host: previewHost(b.Name, req.Project, name, settings.Domain), Port: b.Domains[0].Port, Rules: previewRules(b.Domains)}})
				if err != nil {
					return kindError(ErrInvalid, fmt.Errorf("%s: %w", b.Name, err))
				}
				settingsOut.domains = domains
			}
			build, noBuild, fromBase := false, false, false
			keep := slices.Contains(req.Keep, b.Name) && stale[b.Name].Spec.Image != ""
			switch {
			case b.Name == req.Service:
				spec.Image, spec.Digest = req.Image, req.Digest
			case b.Git != nil && b.Git.Repository == req.RepoURL:
				g := *b.Git
				g.Branch = req.Branch
				settingsOut.git = &g
				spec.Image = ""
				build = true
				switch {
				case slices.Contains(req.FromBase, b.Name) && b.Spec.Image != "":
					spec.Image, noBuild, fromBase = b.Spec.Image, true, true
				case keep:
					noBuild = true // an empty image keeps the one it has
				}
			case b.Git != nil && b.Spec.Image == "":
				out.Skipped = append(out.Skipped, fmt.Sprintf("%s: it is built from %s and has no image yet", b.Name, b.Git.Repository))
				continue
			}
			spec.Env = previewEnv(spec.Env, names, settings.Env, own)
			if own := ownSecrets(b); len(own) > 0 {
				out.Skipped = append(out.Skipped, fmt.Sprintf("%s's secrets (%s) are not copied", b.Name, joinKeys(own)))
			}
			items = append(items, copyItem{from: b, spec: spec, settings: settingsOut, build: build,
				noBuild: noBuild, fromBase: fromBase, keep: keep})
			delete(stale, b.Name)
		}
		// Services the base no longer has go first, so names stay free.
		var nodes []string
		for _, svc := range stale {
			if _, err := tx.Exec(ctx, "DELETE FROM services WHERE id = $1", svc.ID); err != nil {
				return err
			}
			if svc.NodeID != "" {
				nodes = append(nodes, svc.NodeID)
			}
		}
		res, err := s.copyServices(ctx, tx, req.Project, name, items, now, req.Commit,
			"preview of "+what)
		if err != nil {
			return err
		}
		for i := range res.services {
			res.services[i].Preview = true
		}
		for i := range res.build {
			res.build[i].Preview = true
		}
		out.Services, out.Build = res.services, res.build
		// A build under way of a service that now runs the base's image
		// would replace it when it finished.
		for _, svc := range res.services {
			if !slices.ContainsFunc(items, func(it copyItem) bool { return it.fromBase && it.spec.Name == svc.Name }) {
				continue
			}
			out.Skipped = append(out.Skipped, fmt.Sprintf(
				"%s: the pull request changes none of its watch paths, so it runs the image of %s", svc.Name, settings.Base))
			if err := cancelBuilds(ctx, tx, svc, active, 0, "the pull request no longer changes its watch paths", now, &out.Change); err != nil {
				return err
			}
		}
		out.Skipped = append(out.Skipped, res.notes...)
		nodes = append(append(nodes, out.Change.Nodes...), res.change.Nodes...)
		slices.Sort(nodes)
		out.Change.Nodes = slices.Compact(nodes)
		return bumpNodes(ctx, tx, out.Change.Nodes)
	})
	return out, err
}

// clip cuts s to at most n runes.
func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}
