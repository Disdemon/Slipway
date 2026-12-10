package state

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Preview environments: a project of its own per pull request, copied from
// its parent project. See docs/adr/0009-preview-environments.md.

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
	// Env overrides the copied environment variables of every service in
	// every preview.
	Env map[string]string `json:"env,omitempty"`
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

// Preview is a project made for a pull request.
type Preview struct {
	// Project is the preview's own project.
	Project string `json:"project"`
	// Parent is the project it previews.
	Parent string `json:"parent"`
	// Repository is owner/name, and PR the pull request's number there.
	Repository string `json:"repository"`
	PR         int    `json:"pr"`
	// Branch and Commit are the pull request's head as of the last update.
	Branch    string    `json:"branch"`
	Commit    string    `json:"commit"`
	Title     string    `json:"title,omitempty"`
	URL       string    `json:"url,omitempty"`
	Author    string    `json:"author,omitempty"`
	CommentID int64     `json:"-"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	ExpiresAt time.Time `json:"expires_at"`
}

// PreviewRequest asks for a pull request's preview to be made or updated.
type PreviewRequest struct {
	// Parent is the project to preview.
	Parent string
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
}

// PreviewSync is what making or updating a preview did.
type PreviewSync struct {
	Preview Preview
	// Created is true when the preview is new.
	Created bool
	// Services are the preview's services.
	Services []Service
	// Build are the services to build at the pull request's head commit.
	Build []Service
	// Skipped says why services of the parent were left out.
	Skipped []string
	Change  Change
}

// reservedProjectName matches the names kept for previews.
var reservedProjectName = regexp.MustCompile(`-pr[0-9]+(-[0-9]+)?$`)

// previewProjectNames are the names a pull request's preview tries, in
// order: shop-pr12, then shop-pr12-2 and so on, the parent's name cut short
// so each fits in 30 characters.
func previewProjectNames(parent string, pr int) []string {
	var names []string
	for i := 1; i <= 9; i++ {
		suffix := "-pr" + strconv.Itoa(pr)
		if i > 1 {
			suffix += "-" + strconv.Itoa(i)
		}
		base := parent
		if len(base)+len(suffix) > 30 {
			base = strings.TrimRight(base[:30-len(suffix)], "-")
		}
		names = append(names, base+suffix)
	}
	return names
}

// previewHost is a preview service's domain.
func previewHost(service, project, domain string) string {
	return service + "-" + project + "." + domain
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

// previewEnv is a preview service's environment: the parent's, with the
// project's names and domains moved to the preview's, then the overrides,
// then Slipway's own variables.
func previewEnv(parent, names, overrides, own map[string]string) map[string]string {
	env := make(map[string]string, len(parent)+len(overrides)+len(own))
	for k, v := range parent {
		env[k] = rewriteNames(v, names)
	}
	maps.Copy(env, overrides)
	maps.Copy(env, own)
	return env
}

const previewSelect = `SELECT pp.name, parent.name, pv.repository, pv.pr, pv.branch, pv.commit, pv.title, pv.url,
	pv.author, coalesce(pv.comment_id, 0), pv.created_at, pv.updated_at, pv.expires_at
	FROM previews pv JOIN projects pp ON pp.id = pv.project_id JOIN projects parent ON parent.id = pv.parent_id`

func scanPreview(row pgx.Row) (Preview, error) {
	var p Preview
	err := row.Scan(&p.Project, &p.Parent, &p.Repository, &p.PR, &p.Branch, &p.Commit, &p.Title, &p.URL,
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
	rows, err := q.Query(ctx, sql+" ORDER BY parent.name, pv.repository, pv.pr", args...)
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

// ListPreviews returns the previews of a project, or all of them if parent
// is empty.
func (s *PostgresStore) ListPreviews(ctx context.Context, parent string) ([]Preview, error) {
	if parent == "" {
		return listPreviews(ctx, s.pool, "")
	}
	return listPreviews(ctx, s.pool, "parent.name = $1", parent)
}

// GetPreview returns the preview whose project is named project.
func (s *PostgresStore) GetPreview(ctx context.Context, project string) (Preview, error) {
	p, err := scanPreview(s.pool.QueryRow(ctx, previewSelect+" WHERE pp.name = $1", project))
	if errors.Is(err, ErrNotFound) {
		return p, kindError(ErrNotFound, fmt.Errorf("%s is not a preview", project))
	}
	return p, err
}

// PreviewByPR returns the preview of a pull request.
func (s *PostgresStore) PreviewByPR(ctx context.Context, parent, repository string, pr int) (Preview, error) {
	return scanPreview(s.pool.QueryRow(ctx, previewSelect+" WHERE parent.name = $1 AND pv.repository = $2 AND pv.pr = $3",
		parent, repository, pr))
}

// ExpiredPreviews returns the previews that expired by now.
func (s *PostgresStore) ExpiredPreviews(ctx context.Context, now time.Time) ([]Preview, error) {
	return listPreviews(ctx, s.pool, "pv.expires_at <= $1", now)
}

// SetPreviewComment records the pull request comment a preview keeps up to
// date.
func (s *PostgresStore) SetPreviewComment(ctx context.Context, project string, id int64) error {
	tag, err := s.pool.Exec(ctx,
		"UPDATE previews SET comment_id = $2 FROM projects p WHERE p.id = previews.project_id AND p.name = $1", project, id)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

// SetPreviewSettings turns previews on for a project with settings, or off
// if settings is nil. Turning them off fails with ErrConflict while the
// project still has previews.
func (s *PostgresStore) SetPreviewSettings(ctx context.Context, project string, settings *PreviewSettings) (Project, error) {
	var raw []byte
	if settings != nil {
		norm, err := settings.Normalized()
		if err != nil {
			return Project{}, kindError(ErrInvalid, err)
		}
		if raw, err = json.Marshal(norm); err != nil {
			return Project{}, err
		}
	}
	var out Project
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var id string
		var isPreview bool
		var previews int
		err := tx.QueryRow(ctx,
			`SELECT p.id, EXISTS (SELECT 1 FROM previews WHERE project_id = p.id),
			        (SELECT count(*) FROM previews WHERE parent_id = p.id)
			 FROM projects p WHERE p.name = $1 FOR UPDATE`, project).Scan(&id, &isPreview, &previews)
		if errors.Is(err, pgx.ErrNoRows) {
			return kindError(ErrNotFound, fmt.Errorf("project %s does not exist", project))
		}
		if err != nil {
			return err
		}
		if isPreview {
			return kindError(ErrInvalid, fmt.Errorf("%s is a preview, and a preview cannot have previews", project))
		}
		if raw == nil && previews > 0 {
			return kindError(ErrConflict, fmt.Errorf("project %s still has %d preview(s)", project, previews))
		}
		if _, err := tx.Exec(ctx, "UPDATE projects SET preview_settings = $2 WHERE id = $1", id, raw); err != nil {
			return err
		}
		out, err = getProject(ctx, tx, project)
		return err
	})
	return out, err
}

// SyncPreview makes a pull request's preview, or brings it up to date with
// the pull request's head and the parent's services, as one step.
func (s *PostgresStore) SyncPreview(ctx context.Context, req PreviewRequest, now time.Time) (PreviewSync, error) {
	var out PreviewSync
	switch {
	case req.PR < 1:
		return out, kindError(ErrInvalid, fmt.Errorf("pull request number %d is not valid", req.PR))
	case !ValidCommit(req.Commit):
		return out, kindError(ErrInvalid, fmt.Errorf("commit %q must be a full SHA", req.Commit))
	case req.Repository == "" || len(req.Repository) > 200:
		return out, kindError(ErrInvalid, errors.New("the pull request's repository is missing"))
	}
	source, err := GitSource{Repository: req.RepoURL, Branch: req.Branch}.Normalized()
	if err != nil {
		return out, kindError(ErrInvalid, err)
	}
	req.RepoURL, req.Branch = source.Repository, source.Branch
	req.Title, req.URL, req.Author = clip(req.Title, 200), clip(req.URL, 500), clip(req.Author, 100)

	err = s.placementTx(ctx, func(tx pgx.Tx) error {
		out = PreviewSync{}
		var parentID string
		var raw []byte
		var isPreview bool
		err := tx.QueryRow(ctx,
			`SELECT p.id, p.preview_settings, EXISTS (SELECT 1 FROM previews WHERE project_id = p.id)
			 FROM projects p WHERE p.name = $1 FOR UPDATE`, req.Parent).Scan(&parentID, &raw, &isPreview)
		if errors.Is(err, pgx.ErrNoRows) {
			return kindError(ErrNotFound, fmt.Errorf("project %s does not exist", req.Parent))
		}
		if err != nil {
			return err
		}
		if isPreview {
			return kindError(ErrInvalid, fmt.Errorf("%s is a preview, and a preview cannot have previews", req.Parent))
		}
		if raw == nil {
			return kindError(ErrInvalid, fmt.Errorf("previews are off for project %s", req.Parent))
		}
		var settings PreviewSettings
		if err := json.Unmarshal(raw, &settings); err != nil {
			return fmt.Errorf("project %s preview settings: %w", req.Parent, err)
		}
		expires := now.Add(settings.TTL())

		var projectID, name string
		err = tx.QueryRow(ctx,
			`SELECT pv.project_id, p.name FROM previews pv JOIN projects p ON p.id = pv.project_id
			 WHERE pv.parent_id = $1 AND pv.repository = $2 AND pv.pr = $3`,
			parentID, req.Repository, req.PR).Scan(&projectID, &name)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			var count int
			if err := tx.QueryRow(ctx, "SELECT count(*) FROM previews WHERE parent_id = $1", parentID).Scan(&count); err != nil {
				return err
			}
			if count >= settings.Max {
				return kindError(ErrConflict, fmt.Errorf("%w: project %s already has %d preview(s), its limit", ErrPreviewLimit, req.Parent, count))
			}
			for _, candidate := range previewProjectNames(req.Parent, req.PR) {
				id := newID("prj")
				tag, err := tx.Exec(ctx, "INSERT INTO projects (id, name, created_at) VALUES ($1, $2, $3) ON CONFLICT (name) DO NOTHING",
					id, candidate, now)
				if err != nil {
					return err
				}
				if tag.RowsAffected() == 1 {
					projectID, name = id, candidate
					break
				}
			}
			if projectID == "" {
				return kindError(ErrConflict, fmt.Errorf("no free project name for the preview of pull request #%d", req.PR))
			}
			if _, err := tx.Exec(ctx,
				`INSERT INTO previews (project_id, parent_id, repository, pr, branch, commit, title, url, author, created_at, updated_at, expires_at)
				 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $10, $11)`,
				projectID, parentID, req.Repository, req.PR, req.Branch, req.Commit, req.Title, req.URL, req.Author, now, expires); err != nil {
				return err
			}
			out.Created = true
		case err != nil:
			return err
		default:
			if _, err := tx.Exec(ctx,
				`UPDATE previews SET branch = $2, commit = $3, title = $4, url = $5, author = $6, updated_at = $7, expires_at = $8
				 WHERE project_id = $1`,
				projectID, req.Branch, req.Commit, req.Title, req.URL, req.Author, now, expires); err != nil {
				return err
			}
		}
		if out.Preview, err = scanPreview(tx.QueryRow(ctx, previewSelect+" WHERE pv.project_id = $1", projectID)); err != nil {
			return err
		}

		parents, err := listServices(ctx, tx, "s.project_id = $1", parentID)
		if err != nil {
			return err
		}
		current, err := listServices(ctx, tx, "s.project_id = $1", projectID)
		if err != nil {
			return err
		}
		stale := map[string]Service{}
		for _, svc := range current {
			stale[svc.Name] = svc
		}

		// The names services reach each other by, and the project's domains,
		// move to the preview's.
		names := map[string]string{}
		for _, p := range parents {
			names[p.WorkloadName()] = name + "-" + p.Name
			for _, d := range p.Domains {
				names[d.Host] = previewHost(p.Name, name, settings.Domain)
			}
		}

		var nodes []string
		for _, p := range parents {
			spec := p.Spec
			spec.Ports = nil
			spec.Volumes = slices.Clone(p.Spec.Volumes)
			spec.Command = slices.Clone(p.Spec.Command)
			if p.Spec.Health != nil {
				h := *p.Spec.Health
				spec.Health = &h
			}
			var opts serviceSettings
			own := map[string]string{"SLIPWAY_PREVIEW": "true", "SLIPWAY_PREVIEW_PR": strconv.Itoa(req.PR)}
			if len(p.Domains) > 0 {
				host := previewHost(p.Name, name, settings.Domain)
				domains, err := normalizeDomains([]Domain{{Host: host, Port: p.Domains[0].Port}})
				if err != nil {
					return kindError(ErrInvalid, fmt.Errorf("%s: %w", p.Name, err))
				}
				opts.domains = domains
				own["SLIPWAY_PREVIEW_URL"] = "https://" + host
			}
			build := false
			switch {
			case p.Git != nil && p.Git.Repository == req.RepoURL:
				g := *p.Git
				g.Branch = req.Branch
				opts.git = &g
				spec.Image = ""
				build = true
			case p.Git != nil && p.Spec.Image == "":
				out.Skipped = append(out.Skipped, fmt.Sprintf("%s: it is built from %s and has no image yet", p.Name, p.Git.Repository))
				continue
			}
			spec.Env = previewEnv(p.Spec.Env, names, settings.Env, own)

			svc, change, err := putServiceTx(ctx, tx, name, spec, opts, now, deployMeta{message: fmt.Sprintf("preview of pull request #%d", req.PR)})
			if err != nil {
				return fmt.Errorf("%s: %w", p.Name, err)
			}
			nodes = append(nodes, change.Nodes...)
			svc.Preview = true
			if build {
				// Builds need the parent's token for a private repository.
				if err := tx.QueryRow(ctx,
					`UPDATE services SET git_token = (SELECT git_token FROM services WHERE id = $2)
					 WHERE id = $1 RETURNING git_token IS NOT NULL`, svc.ID, p.ID).Scan(&svc.GitTokenSet); err != nil {
					return err
				}
				if svc.Build.Commit != req.Commit {
					out.Build = append(out.Build, svc)
				}
			}
			delete(stale, p.Name)
			out.Services = append(out.Services, svc)
		}

		// Services the parent no longer has go.
		for _, svc := range stale {
			if _, err := tx.Exec(ctx, "DELETE FROM services WHERE id = $1", svc.ID); err != nil {
				return err
			}
			if svc.NodeID != "" {
				nodes = append(nodes, svc.NodeID)
			}
		}
		slices.Sort(nodes)
		out.Change.Nodes = slices.Compact(nodes)
		return bumpNodes(ctx, tx, out.Change.Nodes)
	})
	return out, err
}

// DeletePreview removes a preview: its services, its record and its
// project, as one step.
func (s *PostgresStore) DeletePreview(ctx context.Context, project string) (Preview, Change, error) {
	var p Preview
	var change Change
	err := s.placementTx(ctx, func(tx pgx.Tx) error {
		var err error
		p, err = scanPreview(tx.QueryRow(ctx, previewSelect+" WHERE pp.name = $1 FOR UPDATE OF pv", project))
		if errors.Is(err, ErrNotFound) {
			return kindError(ErrNotFound, fmt.Errorf("preview %s does not exist", project))
		}
		if err != nil {
			return err
		}
		rows, err := tx.Query(ctx,
			`DELETE FROM services s USING projects p WHERE s.project_id = p.id AND p.name = $1
			 RETURNING coalesce(s.node_id, '')`, project)
		if err != nil {
			return err
		}
		nodes, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		change.Nodes = slices.Compact(slices.Sorted(slices.Values(slices.DeleteFunc(nodes, func(n string) bool { return n == "" }))))
		if _, err := tx.Exec(ctx, "DELETE FROM projects WHERE name = $1", project); err != nil {
			return err
		}
		return bumpNodes(ctx, tx, change.Nodes)
	})
	return p, change, err
}

// getProject returns one project with its preview settings and, for a
// preview, its pull request.
func getProject(ctx context.Context, q querier, name string) (Project, error) {
	projects, err := listProjects(ctx, q, "p.name = $1", name)
	if err != nil {
		return Project{}, err
	}
	if len(projects) == 0 {
		return Project{}, kindError(ErrNotFound, fmt.Errorf("project %s does not exist", name))
	}
	return projects[0], nil
}

func listProjects(ctx context.Context, q querier, where string, args ...any) ([]Project, error) {
	sql := "SELECT p.id, p.name, p.created_at, p.preview_settings FROM projects p"
	if where != "" {
		sql += " WHERE " + where
	}
	rows, err := q.Query(ctx, sql+" ORDER BY p.name", args...)
	if err != nil {
		return nil, err
	}
	projects, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Project, error) {
		var p Project
		var raw []byte
		if err := row.Scan(&p.ID, &p.Name, &p.CreatedAt, &raw); err != nil {
			return p, err
		}
		if raw != nil {
			p.Previews = &PreviewSettings{}
			if err := json.Unmarshal(raw, p.Previews); err != nil {
				return p, fmt.Errorf("project %s preview settings: %w", p.Name, err)
			}
		}
		return p, nil
	})
	if err != nil || len(projects) == 0 {
		return projects, err
	}
	previews, err := listPreviews(ctx, q, "")
	if err != nil {
		return nil, err
	}
	byName := map[string]*Preview{}
	for i := range previews {
		byName[previews[i].Project] = &previews[i]
	}
	for i := range projects {
		projects[i].Preview = byName[projects[i].Name]
	}
	return projects, nil
}

// clip cuts s to at most n runes.
func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}
