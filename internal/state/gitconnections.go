package state

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Git hosts besides GitHub, which has its App (ADR-011). See
// docs/adr/0035-git-hosts.md.
const (
	ProviderGitLab    = "gitlab"
	ProviderGitea     = "gitea" // Gitea and Forgejo
	ProviderBitbucket = "bitbucket"
)

// BitbucketURL is Bitbucket Cloud's web address.
const BitbucketURL = "https://bitbucket.org"

// GitConnection is a saved access token for a GitLab, Gitea or Forgejo host,
// or a Bitbucket Cloud workspace.
type GitConnection struct {
	ID       string `json:"id"`
	Provider string `json:"provider"`
	// BaseURL is the host's web address, such as https://gitlab.com.
	BaseURL string `json:"base_url"`
	// Workspace is the Bitbucket workspace the token belongs to.
	Workspace string `json:"workspace,omitempty"`
	// Account is who the token acts as.
	Account string `json:"account"`
	Token   string `json:"-"`
	// WebhookSecret signs the webhooks Slipway adds through the connection.
	WebhookSecret string    `json:"-"`
	CreatedAt     time.Time `json:"created_at"`
}

// Normalized checks a connection and fills in its defaults.
func (c GitConnection) Normalized() (GitConnection, error) {
	c.Provider = strings.ToLower(strings.TrimSpace(c.Provider))
	switch c.Provider {
	case ProviderGitLab:
		c.BaseURL = cmpOr(c.BaseURL, "https://gitlab.com")
	case ProviderGitea:
		if strings.TrimSpace(c.BaseURL) == "" {
			return c, errors.New("a Gitea or Forgejo connection needs the address of the server, such as https://codeberg.org")
		}
	case ProviderBitbucket:
		c.BaseURL = cmpOr(c.BaseURL, BitbucketURL)
		c.Workspace = strings.ToLower(strings.TrimSpace(c.Workspace))
		if c.Workspace == "" || strings.ContainsAny(c.Workspace, "/ ") {
			return c, errors.New("a Bitbucket connection needs the workspace its access token belongs to")
		}
	default:
		return c, fmt.Errorf("provider %q must be gitlab, gitea or bitbucket; GitHub connects through its App", c.Provider)
	}
	if c.Provider != ProviderBitbucket {
		c.Workspace = ""
	}
	u, err := url.Parse(strings.TrimSpace(c.BaseURL))
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return c, fmt.Errorf("address %q must be an https URL such as https://gitlab.example.com", c.BaseURL)
	}
	u.Host = strings.ToLower(u.Host)
	u.Path = strings.TrimRight(u.Path, "/")
	c.BaseURL = u.String()
	if c.Provider == ProviderBitbucket && c.BaseURL != BitbucketURL {
		return c, errors.New("only Bitbucket Cloud, at https://bitbucket.org, is supported")
	}
	if strings.EqualFold(u.Host, "github.com") {
		return c, errors.New("GitHub connects through its App: Settings → GitHub")
	}
	if strings.TrimSpace(c.Token) == "" {
		return c, errors.New("an access token is needed")
	}
	c.Token = strings.TrimSpace(c.Token)
	return c, nil
}

func cmpOr(s, def string) string {
	if strings.TrimSpace(s) == "" {
		return def
	}
	return s
}

// Covers reports whether a repository URL is on the connection's host, and
// in its workspace for Bitbucket.
func (c GitConnection) Covers(repository string) bool {
	prefix := strings.ToLower(c.BaseURL) + "/"
	if c.Workspace != "" {
		prefix += c.Workspace + "/"
	}
	return strings.HasPrefix(strings.ToLower(repository), prefix)
}

// RepoPath is a repository's path on the connection's host, such as
// group/sub/project, without .git; "" if the connection does not cover it.
func (c GitConnection) RepoPath(repository string) string {
	if !strings.HasPrefix(strings.ToLower(repository), strings.ToLower(c.BaseURL)+"/") {
		return ""
	}
	return strings.TrimSuffix(strings.Trim(repository[len(c.BaseURL):], "/"), ".git")
}

// connectionCovers is true, in a query over services s, when a git
// connection covers the service's repository.
const connectionCovers = `EXISTS (SELECT 1 FROM git_connections gc
	WHERE starts_with(lower(s.git->>'repository'), lower(gc.base_url) || '/' || CASE WHEN gc.workspace = '' THEN '' ELSE gc.workspace || '/' END))`

// AddGitConnection implements Store.
func (s *PostgresStore) AddGitConnection(ctx context.Context, c GitConnection) (GitConnection, error) {
	c, err := c.Normalized()
	if err != nil {
		return c, kindError(ErrInvalid, err)
	}
	c.ID = newID("git")
	token, secret := c.Token, c.WebhookSecret
	if err := s.keys.sealStrings(settingsScope, labelConnectionToken, &token, labelConnectionSecret, &secret); err != nil {
		return c, err
	}
	_, err = s.pool.Exec(ctx, `INSERT INTO git_connections (id, provider, base_url, workspace, account, token, webhook_secret, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`, c.ID, c.Provider, c.BaseURL, c.Workspace, c.Account, token, secret, c.CreatedAt)
	if isUniqueViolation(err) {
		what := c.BaseURL
		if c.Workspace != "" {
			what = "the Bitbucket workspace " + c.Workspace
		}
		return c, kindError(ErrConflict, fmt.Errorf("%s is already connected; remove that connection first", what))
	}
	return c, err
}

// GitConnections implements Store.
func (s *PostgresStore) GitConnections(ctx context.Context) ([]GitConnection, error) {
	rows, err := s.pool.Query(ctx, `SELECT id, provider, base_url, workspace, account, token, webhook_secret, created_at
		FROM git_connections ORDER BY base_url, workspace`)
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (GitConnection, error) {
		var c GitConnection
		err := r.Scan(&c.ID, &c.Provider, &c.BaseURL, &c.Workspace, &c.Account, &c.Token, &c.WebhookSecret, &c.CreatedAt)
		return c, err
	})
	if err != nil {
		return nil, err
	}
	for i := range out {
		if err := s.openConnection(&out[i]); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (s *PostgresStore) openConnection(c *GitConnection) error {
	var err error
	if c.Token, err = s.keys.openString(settingsScope, labelConnectionToken, c.Token); err != nil {
		return err
	}
	c.WebhookSecret, err = s.keys.openString(settingsScope, labelConnectionSecret, c.WebhookSecret)
	return err
}

// GitConnection implements Store.
func (s *PostgresStore) GitConnection(ctx context.Context, id string) (GitConnection, error) {
	all, err := s.GitConnections(ctx)
	if err != nil {
		return GitConnection{}, err
	}
	for _, c := range all {
		if c.ID == id {
			return c, nil
		}
	}
	return GitConnection{}, kindError(ErrNotFound, fmt.Errorf("no git connection %s", id))
}

// GitConnectionFor implements Store: the connection with the longest
// address that covers the repository.
func (s *PostgresStore) GitConnectionFor(ctx context.Context, repository string) (GitConnection, error) {
	all, err := s.GitConnections(ctx)
	if err != nil {
		return GitConnection{}, err
	}
	var best GitConnection
	for _, c := range all {
		if c.Covers(repository) && len(c.BaseURL)+len(c.Workspace) > len(best.BaseURL)+len(best.Workspace) {
			best = c
		}
	}
	if best.ID == "" {
		return best, ErrNotFound
	}
	return best, nil
}

// DeleteGitConnection implements Store.
func (s *PostgresStore) DeleteGitConnection(ctx context.Context, id string) ([]ConnectionHook, error) {
	var hooks []ConnectionHook
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, "SELECT connection_id, repository, hook_id FROM git_connection_hooks WHERE connection_id = $1", id)
		if err != nil {
			return err
		}
		if hooks, err = pgx.CollectRows(rows, pgx.RowToStructByPos[ConnectionHook]); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, "DELETE FROM git_connections WHERE id = $1", id)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return kindError(ErrNotFound, fmt.Errorf("no git connection %s", id))
		}
		return nil
	})
	return hooks, err
}

// GitRepositories implements Store.
func (s *PostgresStore) GitRepositories(ctx context.Context) ([]string, error) {
	rows, err := s.pool.Query(ctx, `SELECT DISTINCT ON (lower(r)) r FROM (
		SELECT git->>'repository' AS r FROM services WHERE git IS NOT NULL
		UNION SELECT git->>'repository' FROM stacks WHERE git IS NOT NULL) x WHERE r <> $1 ORDER BY lower(r), r`, UploadRepository)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// ConnectionHook is a webhook Slipway added to a repository.
type ConnectionHook struct {
	ConnectionID string
	Repository   string
	HookID       string
}

// ConnectionHook implements Store; ErrNotFound if Slipway added none.
func (s *PostgresStore) ConnectionHook(ctx context.Context, connectionID, repository string) (ConnectionHook, error) {
	h := ConnectionHook{ConnectionID: connectionID, Repository: repository}
	err := s.pool.QueryRow(ctx, "SELECT hook_id FROM git_connection_hooks WHERE connection_id = $1 AND repository = lower($2)",
		connectionID, repository).Scan(&h.HookID)
	if errors.Is(err, pgx.ErrNoRows) {
		return h, ErrNotFound
	}
	return h, err
}

// SaveConnectionHook implements Store.
func (s *PostgresStore) SaveConnectionHook(ctx context.Context, h ConnectionHook) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO git_connection_hooks (connection_id, repository, hook_id) VALUES ($1, $2, $3)
		ON CONFLICT (connection_id, repository) DO UPDATE SET hook_id = excluded.hook_id`, h.ConnectionID, strings.ToLower(h.Repository), h.HookID)
	return err
}
