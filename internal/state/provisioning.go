package state

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"time"

	"github.com/jackc/pgx/v5"
)

// Cloud servers, DNS records and wildcard certificates. See
// docs/adr/0044-cloud-servers-dns-and-wildcards.md.

// The states of a cloud server.
const (
	CloudCreating   = "creating"   // asked the provider for it
	CloudBooting    = "booting"    // it exists; waiting for it to join
	CloudReady      = "ready"      // joined: it is a node
	CloudFailed     = "failed"     // it did not join; it may still cost money
	CloudDestroying = "destroying" // its node was removed; destroying it at the provider
)

// CloudToken says a provider's token is set, never what it is.
type CloudToken struct {
	Provider  string    `json:"provider"`
	UpdatedAt time.Time `json:"updated_at"`
}

// CloudServer is a server Slipway made at a provider.
type CloudServer struct {
	ID           string     `json:"id"`
	Provider     string     `json:"provider"`
	ProviderID   string     `json:"provider_id"`
	Name         string     `json:"name"`
	Region       string     `json:"region"`
	Size         string     `json:"size"`
	Image        string     `json:"image"`
	Monthly      float64    `json:"monthly"`
	Currency     string     `json:"currency"`
	IPv4         string     `json:"ipv4,omitempty"`
	IPv6         string     `json:"ipv6,omitempty"`
	Status       string     `json:"status"`
	Message      string     `json:"message,omitempty"`
	JoinTokenID  string     `json:"-"`
	NodeID       string     `json:"node_id,omitempty"`
	DestroyAfter *time.Time `json:"destroy_after,omitempty"`
	CreatedAt    time.Time  `json:"created_at"`
	UpdatedAt    time.Time  `json:"updated_at"`
}

const cloudServerCols = `id, provider, provider_id, name, region, size, image, monthly, currency, ipv4, ipv6, status, message,
	join_token_id, coalesce(node_id, ''), destroy_after, created_at, updated_at`

func scanCloudServer(row pgx.CollectableRow) (CloudServer, error) {
	var c CloudServer
	err := row.Scan(&c.ID, &c.Provider, &c.ProviderID, &c.Name, &c.Region, &c.Size, &c.Image, &c.Monthly, &c.Currency,
		&c.IPv4, &c.IPv6, &c.Status, &c.Message, &c.JoinTokenID, &c.NodeID, &c.DestroyAfter, &c.CreatedAt, &c.UpdatedAt)
	return c, err
}

// CloudTokens implements Store.
func (s *PostgresStore) CloudTokens(ctx context.Context) ([]CloudToken, error) {
	rows, err := s.pool.Query(ctx, "SELECT provider, updated_at FROM cloud_tokens ORDER BY provider")
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (CloudToken, error) {
		var t CloudToken
		return t, row.Scan(&t.Provider, &t.UpdatedAt)
	})
}

// CloudToken implements Store.
func (s *PostgresStore) CloudToken(ctx context.Context, provider string) (string, error) {
	var sealed string
	err := s.pool.QueryRow(ctx, "SELECT token FROM cloud_tokens WHERE provider = $1", provider).Scan(&sealed)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", kindError(ErrNotFound, fmt.Errorf("no %s API token is set; add one in Settings or with slip cloud token set %s", provider, provider))
	}
	if err != nil {
		return "", err
	}
	return s.keys.openString(settingsScope, labelCloudToken, sealed)
}

// SaveCloudToken implements Store.
func (s *PostgresStore) SaveCloudToken(ctx context.Context, provider, token string, now time.Time) error {
	sealed, err := s.keys.sealString(settingsScope, labelCloudToken, token)
	if err != nil {
		return err
	}
	_, err = s.pool.Exec(ctx,
		`INSERT INTO cloud_tokens (provider, token, updated_at) VALUES ($1, $2, $3)
		 ON CONFLICT (provider) DO UPDATE SET token = EXCLUDED.token, updated_at = EXCLUDED.updated_at`, provider, sealed, now)
	return err
}

// DeleteCloudToken implements Store.
func (s *PostgresStore) DeleteCloudToken(ctx context.Context, provider string) error {
	_, err := s.pool.Exec(ctx, "DELETE FROM cloud_tokens WHERE provider = $1", provider)
	return err
}

// AddCloudServer implements Store.
func (s *PostgresStore) AddCloudServer(ctx context.Context, c CloudServer) error {
	_, err := s.pool.Exec(ctx,
		`INSERT INTO cloud_servers (id, provider, provider_id, name, region, size, image, monthly, currency, ipv4, ipv6,
		   status, message, join_token_id, created_at, updated_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $15)`,
		c.ID, c.Provider, c.ProviderID, c.Name, c.Region, c.Size, c.Image, c.Monthly, c.Currency, c.IPv4, c.IPv6,
		c.Status, c.Message, c.JoinTokenID, c.CreatedAt)
	if isUniqueViolation(err) {
		return kindError(ErrConflict, fmt.Errorf("a server named %s already exists", c.Name))
	}
	return err
}

// UpdateCloudServer implements Store: it saves what can change.
func (s *PostgresStore) UpdateCloudServer(ctx context.Context, c CloudServer, now time.Time) error {
	tag, err := s.pool.Exec(ctx,
		`UPDATE cloud_servers SET provider_id = $2, ipv4 = $3, ipv6 = $4, status = $5, message = $6, destroy_after = $7, updated_at = $8
		 WHERE id = $1`, c.ID, c.ProviderID, c.IPv4, c.IPv6, c.Status, c.Message, c.DestroyAfter, now)
	if err == nil && tag.RowsAffected() == 0 {
		return kindError(ErrNotFound, fmt.Errorf("no cloud server %s", c.ID))
	}
	return err
}

// CloudServers implements Store.
func (s *PostgresStore) CloudServers(ctx context.Context) ([]CloudServer, error) {
	rows, err := s.pool.Query(ctx, "SELECT "+cloudServerCols+" FROM cloud_servers ORDER BY created_at, name")
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanCloudServer)
}

// CloudServer implements Store; id is the server's ID or its node's.
func (s *PostgresStore) CloudServer(ctx context.Context, id string) (CloudServer, error) {
	rows, err := s.pool.Query(ctx, "SELECT "+cloudServerCols+" FROM cloud_servers WHERE id = $1 OR node_id = $1 OR name = $1 LIMIT 1", id)
	if err != nil {
		return CloudServer{}, err
	}
	c, err := pgx.CollectExactlyOneRow(rows, scanCloudServer)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, kindError(ErrNotFound, fmt.Errorf("no cloud server %s", id))
	}
	return c, err
}

// DeleteCloudServer implements Store.
func (s *PostgresStore) DeleteCloudServer(ctx context.Context, id string) error {
	_, err := s.pool.Exec(ctx, "DELETE FROM cloud_servers WHERE id = $1", id)
	return err
}

// linkCloudServer marks the cloud server a join token was made for as
// joined, as the node enrolls.
func linkCloudServer(ctx context.Context, tx pgx.Tx, tokenID, nodeID string, now time.Time) error {
	_, err := tx.Exec(ctx,
		`UPDATE cloud_servers SET node_id = $2, status = $3, message = '', updated_at = $4
		 WHERE join_token_id = $1 AND node_id IS NULL`, tokenID, nodeID, CloudReady, now)
	return err
}

// DNSToken implements Store.
func (s *PostgresStore) DNSToken(ctx context.Context) (string, time.Time, error) {
	var sealed string
	var at time.Time
	err := s.pool.QueryRow(ctx, "SELECT token, updated_at FROM dns_settings").Scan(&sealed, &at)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", at, kindError(ErrNotFound, errors.New("no Cloudflare API token is set; add one in Settings or with slip dns token set"))
	}
	if err != nil {
		return "", at, err
	}
	tok, err := s.keys.openString(settingsScope, labelDNSToken, sealed)
	return tok, at, err
}

// SaveDNSToken implements Store.
func (s *PostgresStore) SaveDNSToken(ctx context.Context, token string, now time.Time) error {
	sealed, err := s.keys.sealString(settingsScope, labelDNSToken, token)
	if err != nil {
		return err
	}
	_, err = s.pool.Exec(ctx,
		`INSERT INTO dns_settings (token, updated_at) VALUES ($1, $2)
		 ON CONFLICT (singleton) DO UPDATE SET token = EXCLUDED.token, updated_at = EXCLUDED.updated_at`, sealed, now)
	return err
}

// DeleteDNSToken implements Store. Slipway forgets the records it made;
// they stay at Cloudflare.
func (s *PostgresStore) DeleteDNSToken(ctx context.Context) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "DELETE FROM dns_settings"); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "DELETE FROM dns_records")
		return err
	})
}

// DNSRecord is a record Slipway created.
type DNSRecord struct {
	Host      string    `json:"host"`
	Type      string    `json:"type"`
	Content   string    `json:"content"`
	ZoneID    string    `json:"zone_id"`
	RecordID  string    `json:"record_id"`
	Proxied   bool      `json:"proxied"`
	CreatedAt time.Time `json:"created_at"`
}

// DNSRecords implements Store.
func (s *PostgresStore) DNSRecords(ctx context.Context) ([]DNSRecord, error) {
	rows, err := s.pool.Query(ctx, "SELECT host, type, content, zone_id, record_id, proxied, created_at FROM dns_records ORDER BY host, type, content")
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (DNSRecord, error) {
		var r DNSRecord
		return r, row.Scan(&r.Host, &r.Type, &r.Content, &r.ZoneID, &r.RecordID, &r.Proxied, &r.CreatedAt)
	})
}

// SaveDNSRecord implements Store.
func (s *PostgresStore) SaveDNSRecord(ctx context.Context, r DNSRecord) error {
	_, err := s.pool.Exec(ctx,
		`INSERT INTO dns_records (host, type, content, zone_id, record_id, proxied, created_at) VALUES ($1, $2, $3, $4, $5, $6, $7)
		 ON CONFLICT (host, type, content) DO UPDATE SET zone_id = EXCLUDED.zone_id, record_id = EXCLUDED.record_id, proxied = EXCLUDED.proxied`,
		r.Host, r.Type, r.Content, r.ZoneID, r.RecordID, r.Proxied, r.CreatedAt)
	return err
}

// DeleteDNSRecord implements Store.
func (s *PostgresStore) DeleteDNSRecord(ctx context.Context, r DNSRecord) error {
	_, err := s.pool.Exec(ctx, "DELETE FROM dns_records WHERE host = $1 AND type = $2 AND content = $3", r.Host, r.Type, r.Content)
	return err
}

// PublicHost is a domain and the nodes that serve it.
type PublicHost struct {
	Host        string   `json:"host"`
	Proxied     bool     `json:"proxied"`
	Project     string   `json:"project"`
	Environment string   `json:"environment"`
	Service     string   `json:"service"`
	NodeIDs     []string `json:"node_ids"`
}

// PublicHosts implements Store: every service domain, with the nodes its
// service and replicas run on. The replicas an automatically scaled service
// has beyond its fewest are left out: a visitor whose resolver remembers an
// address must still find somebody there after they went. The proxies of the
// others send them visitors.
func (s *PostgresStore) PublicHosts(ctx context.Context) ([]PublicHost, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT d.host, d.proxied, p.name, e.name, s.name,
		   array_remove(array_cat(ARRAY[s.node_id], coalesce((SELECT array_agg(DISTINCT r.node_id) FROM service_replicas r
		     WHERE r.service_id = s.id AND r.node_id IS NOT NULL
		       AND r.ordinal <= coalesce((s.autoscale->>'min')::integer, s.replicas)), '{}')), NULL)
		 FROM service_domains d JOIN services s ON s.id = d.service_id
		 JOIN environments e ON e.id = s.environment_id JOIN projects p ON p.id = e.project_id
		 ORDER BY d.host`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (PublicHost, error) {
		var h PublicHost
		err := row.Scan(&h.Host, &h.Proxied, &h.Project, &h.Environment, &h.Service, &h.NodeIDs)
		return h, err
	})
}

// NodeAddress is where a node can be reached from the internet.
type NodeAddress struct {
	IPv4 string
	IPv6 string
	// Host is the name other servers reach it at, when that is a name and
	// not an address: slipd's own server is known by its advertised name.
	Host string
}

// NodeAddresses implements Store: a cloud server's addresses, else the IP
// address of the node's mesh endpoint. A node behind neither has none.
func (s *PostgresStore) NodeAddresses(ctx context.Context) (map[string]NodeAddress, error) {
	out := map[string]NodeAddress{}
	rows, err := s.pool.Query(ctx,
		`SELECT n.id, coalesce(c.ipv4, ''), coalesce(c.ipv6, ''), coalesce(n.mesh_endpoint, '')
		 FROM nodes n LEFT JOIN cloud_servers c ON c.node_id = n.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, v4, v6, endpoint string
		if err := rows.Scan(&id, &v4, &v6, &endpoint); err != nil {
			return nil, err
		}
		a := NodeAddress{IPv4: v4, IPv6: v6}
		if a.IPv4 == "" && a.IPv6 == "" && endpoint != "" {
			host, _, err := net.SplitHostPort(endpoint)
			if err != nil {
				host = endpoint
			}
			if ip, err := netip.ParseAddr(host); err != nil {
				a.Host = host
			} else if ip.IsGlobalUnicast() && !ip.IsPrivate() {
				if ip.Is4() || ip.Is4In6() {
					a.IPv4 = ip.Unmap().String()
				} else {
					a.IPv6 = ip.String()
				}
			}
		}
		out[id] = a
	}
	return out, rows.Err()
}

// WildcardCert is a wildcard certificate slipd issues.
type WildcardCert struct {
	Name     string     `json:"name"`
	Auto     bool       `json:"auto"`
	CertPEM  string     `json:"-"`
	KeyPEM   string     `json:"-"`
	NotAfter *time.Time `json:"not_after,omitempty"`
	IssuedAt *time.Time `json:"issued_at,omitempty"`
	// Status is pending, issued or failed.
	Status    string     `json:"status"`
	Message   string     `json:"message,omitempty"`
	NextTry   *time.Time `json:"next_try,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
}

// WildcardCerts implements Store, with their keys.
func (s *PostgresStore) WildcardCerts(ctx context.Context) ([]WildcardCert, error) {
	rows, err := s.pool.Query(ctx,
		"SELECT name, auto, cert_pem, key_pem, not_after, issued_at, status, message, next_try, created_at FROM wildcard_certs ORDER BY name")
	if err != nil {
		return nil, err
	}
	list, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (WildcardCert, error) {
		var c WildcardCert
		err := row.Scan(&c.Name, &c.Auto, &c.CertPEM, &c.KeyPEM, &c.NotAfter, &c.IssuedAt, &c.Status, &c.Message, &c.NextTry, &c.CreatedAt)
		return c, err
	})
	if err != nil {
		return nil, err
	}
	for i := range list {
		if list[i].KeyPEM, err = s.keys.openString(settingsScope, labelCertKey, list[i].KeyPEM); err != nil {
			return nil, err
		}
	}
	return list, nil
}

// AddWildcardCert implements Store. Adding one that exists by hand makes it
// no longer automatic.
func (s *PostgresStore) AddWildcardCert(ctx context.Context, name string, auto bool, now time.Time) error {
	_, err := s.pool.Exec(ctx,
		`INSERT INTO wildcard_certs (name, auto, created_at) VALUES ($1, $2, $3)
		 ON CONFLICT (name) DO UPDATE SET auto = wildcard_certs.auto AND EXCLUDED.auto`, name, auto, now)
	return err
}

// DeleteWildcardCert implements Store.
func (s *PostgresStore) DeleteWildcardCert(ctx context.Context, name string) error {
	tag, err := s.pool.Exec(ctx, "DELETE FROM wildcard_certs WHERE name = $1", name)
	if err == nil && tag.RowsAffected() == 0 {
		return kindError(ErrNotFound, fmt.Errorf("no wildcard certificate %s", name))
	}
	return err
}

// SaveWildcardCert implements Store: an issued certificate.
func (s *PostgresStore) SaveWildcardCert(ctx context.Context, name, certPEM, keyPEM string, notAfter, now time.Time) error {
	sealed, err := s.keys.sealString(settingsScope, labelCertKey, keyPEM)
	if err != nil {
		return err
	}
	_, err = s.pool.Exec(ctx,
		`UPDATE wildcard_certs SET cert_pem = $2, key_pem = $3, not_after = $4, issued_at = $5, status = 'issued',
		   message = '', next_try = NULL WHERE name = $1`, name, certPEM, sealed, notAfter, now)
	return err
}

// FailWildcardCert implements Store: issuing failed; try again at next.
// A certificate issued before keeps being used.
func (s *PostgresStore) FailWildcardCert(ctx context.Context, name, message string, next time.Time) error {
	_, err := s.pool.Exec(ctx,
		`UPDATE wildcard_certs SET status = CASE WHEN cert_pem = '' THEN 'failed' ELSE status END, message = $2, next_try = $3
		 WHERE name = $1`, name, message, next)
	return err
}

// RetryWildcardCert implements Store: try again now.
func (s *PostgresStore) RetryWildcardCert(ctx context.Context, name string) error {
	tag, err := s.pool.Exec(ctx, "UPDATE wildcard_certs SET next_try = NULL, not_after = CASE WHEN cert_pem = '' THEN NULL ELSE not_after END, message = '' WHERE name = $1", name)
	if err == nil && tag.RowsAffected() == 0 {
		return kindError(ErrNotFound, fmt.Errorf("no wildcard certificate %s", name))
	}
	return err
}

// PreviewDomains implements Store: the projects' preview domains.
func (s *PostgresStore) PreviewDomains(ctx context.Context) ([]string, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT DISTINCT lower(preview_settings->>'domain') FROM projects
		 WHERE coalesce(preview_settings->>'domain', '') <> '' ORDER BY 1`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// ACMEAccountKey implements Store: the ACME account's key, made with
// newKey the first time.
func (s *PostgresStore) ACMEAccountKey(ctx context.Context, newKey func() ([]byte, error), now time.Time) (string, error) {
	var sealed string
	err := s.pool.QueryRow(ctx, "SELECT key_pem FROM acme_account").Scan(&sealed)
	if err == nil {
		return s.keys.openString(settingsScope, labelACMEKey, sealed)
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return "", err
	}
	raw, err := newKey()
	if err != nil {
		return "", err
	}
	if sealed, err = s.keys.sealString(settingsScope, labelACMEKey, string(raw)); err != nil {
		return "", err
	}
	if _, err := s.pool.Exec(ctx, "INSERT INTO acme_account (key_pem, created_at) VALUES ($1, $2) ON CONFLICT DO NOTHING", sealed, now); err != nil {
		return "", err
	}
	// Another slipd may have won the race; read what is stored.
	if err := s.pool.QueryRow(ctx, "SELECT key_pem FROM acme_account").Scan(&sealed); err != nil {
		return "", err
	}
	return s.keys.openString(settingsScope, labelACMEKey, sealed)
}

// SetDomainProxied implements Store: whether a domain of a service in
// project goes through Cloudflare's proxy. It changes no deploy: only the
// DNS records depend on it.
func (s *PostgresStore) SetDomainProxied(ctx context.Context, project, host string, proxied bool) error {
	tag, err := s.pool.Exec(ctx,
		`UPDATE service_domains d SET proxied = $3
		 FROM services sv JOIN environments e ON e.id = sv.environment_id JOIN projects p ON p.id = e.project_id
		 WHERE d.service_id = sv.id AND p.name = $1 AND d.host = lower($2)`, project, host, proxied)
	if err == nil && tag.RowsAffected() == 0 {
		return kindError(ErrNotFound, fmt.Errorf("no domain %s in project %s", host, project))
	}
	return err
}
