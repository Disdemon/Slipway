package state

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"golang.org/x/crypto/bcrypt"
)

// Domain rules and maintenance mode: what the edge proxy does for a domain
// beyond routing it. See docs/adr/0053-domain-rules-and-maintenance.md.

// EdgeRules are a domain's redirects, basic auth and response headers, and
// the paths of it that lead to other services.
type EdgeRules struct {
	Paths     []PathRoute     `json:"paths,omitempty"`
	Redirects []Redirect      `json:"redirects,omitempty"`
	BasicAuth []BasicAuthUser `json:"basic_auth,omitempty"`
	Headers   []HeaderRule    `json:"headers,omitempty"`
}

// Redirect sends requests for some of a domain's paths elsewhere.
type Redirect struct {
	// From is the path: exact such as /old, everything under one such as
	// /blog/*, or /* (the default) for every path. It matches without
	// regard to case.
	From string `json:"from,omitempty"`
	// To is a path on the same domain or an http or https URL. When it ends
	// in /*, as From then must, the rest of the path is carried over.
	To string `json:"to"`
	// Status is 301 (the default), 302, 307 or 308.
	Status int `json:"status,omitempty"`
}

// BasicAuthUser may sign in to a domain with a password.
type BasicAuthUser struct {
	Username string `json:"username"`
	// Password, given by a caller, becomes the user's. It is hashed before
	// it is stored and is never returned.
	Password string `json:"password,omitempty"`
	// PasswordSet is true when the user has a password. One without cannot
	// sign in: dokforge.toml names users, and their passwords are set apart.
	PasswordSet bool `json:"password_set,omitempty"`
	// Hash is the password's bcrypt hash. It never leaves dokd but for the
	// proxies.
	Hash string `json:"-"`
}

// The things a HeaderRule does to a response header.
const (
	HeaderSet    = "set"
	HeaderAdd    = "add"
	HeaderRemove = "remove"
)

// HeaderRule changes a header of a domain's responses.
type HeaderRule struct {
	Action string `json:"action"`
	Name   string `json:"name"`
	Value  string `json:"value,omitempty"`
}

// Empty reports whether the rules do nothing.
func (r *EdgeRules) Empty() bool {
	return r == nil || len(r.Paths)+len(r.Redirects)+len(r.BasicAuth)+len(r.Headers) == 0
}

// Clone copies the rules; nil stays nil.
func (r *EdgeRules) Clone() *EdgeRules {
	if r == nil {
		return nil
	}
	return &EdgeRules{Paths: slices.Clone(r.Paths), Redirects: slices.Clone(r.Redirects), BasicAuth: slices.Clone(r.BasicAuth), Headers: slices.Clone(r.Headers)}
}

// Limits on a domain's rules.
const (
	MaxPaths          = 30
	MaxRedirects      = 50
	MaxBasicAuthUsers = 20
	MaxHeaderRules    = 30
	maxRuleValue      = 4096
	MinPassword       = 8
	// maxPassword is the most bcrypt reads.
	maxPassword = 72
)

var headerNameRe = regexp.MustCompile("^[A-Za-z0-9!#$%&'+.^_`|~-]{1,128}$")

// reservedHeaders belong to the proxy: changing them would break responses.
var reservedHeaders = []string{"connection", "content-encoding", "content-length", "keep-alive", "proxy-authenticate",
	"proxy-authorization", "te", "trailer", "transfer-encoding", "upgrade"}

// Normalized checks a domain's rules, fills in defaults and hashes new
// passwords. It returns nil for rules that do nothing.
func (r *EdgeRules) Normalized(host string) (*EdgeRules, error) {
	if r.Empty() {
		return nil, nil
	}
	out := r.Clone()
	switch {
	case len(out.Paths) > MaxPaths:
		return nil, fmt.Errorf("a domain takes up to %d paths", MaxPaths)
	case len(out.Redirects) > MaxRedirects:
		return nil, fmt.Errorf("a domain takes up to %d redirects", MaxRedirects)
	case len(out.BasicAuth) > MaxBasicAuthUsers:
		return nil, fmt.Errorf("a domain takes up to %d basic auth users", MaxBasicAuthUsers)
	case len(out.Headers) > MaxHeaderRules:
		return nil, fmt.Errorf("a domain takes up to %d header rules", MaxHeaderRules)
	}
	if err := normalizePaths(out.Paths); err != nil {
		return nil, err
	}
	for i := range out.Redirects {
		if err := out.Redirects[i].normalize(host); err != nil {
			return nil, err
		}
	}
	users := map[string]bool{}
	for i := range out.BasicAuth {
		u := &out.BasicAuth[i]
		if err := validUsername(u.Username); err != nil {
			return nil, err
		}
		if users[u.Username] {
			return nil, fmt.Errorf("basic auth user %q is listed twice", u.Username)
		}
		users[u.Username] = true
		if u.Password != "" {
			hash, err := hashBasicAuth(u.Password)
			if err != nil {
				return nil, fmt.Errorf("basic auth user %s: %w", u.Username, err)
			}
			u.Hash, u.Password = hash, ""
		}
		u.PasswordSet = u.Hash != ""
	}
	// One rule a name, as dokforge.toml's tables hold them.
	seen := map[string]bool{}
	for i := range out.Headers {
		h := &out.Headers[i]
		if err := h.validate(); err != nil {
			return nil, err
		}
		if name := strings.ToLower(h.Name); seen[name] {
			return nil, fmt.Errorf("header %s is listed twice", h.Name)
		} else {
			seen[name] = true
		}
	}
	return out, nil
}

func validUsername(name string) error {
	if name == "" || utf8.RuneCountInString(name) > 64 || strings.TrimSpace(name) != name ||
		strings.ContainsAny(name, ":{}") || strings.ContainsFunc(name, unicode.IsControl) || !utf8.ValidString(name) {
		return fmt.Errorf("basic auth username %q must be 1 to 64 characters, without : { } or spaces at the ends", name)
	}
	return nil
}

func hashBasicAuth(password string) (string, error) {
	if len(password) < MinPassword || len(password) > maxPassword {
		return "", fmt.Errorf("a password is %d to %d characters", MinPassword, maxPassword)
	}
	h, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	return string(h), err
}

func (h *HeaderRule) validate() error {
	h.Action = strings.ToLower(h.Action)
	switch {
	case h.Action != HeaderSet && h.Action != HeaderAdd && h.Action != HeaderRemove:
		return fmt.Errorf("header %s: the action is set, add or remove", h.Name)
	case !headerNameRe.MatchString(h.Name):
		return fmt.Errorf("%q is not a header name", h.Name)
	case slices.Contains(reservedHeaders, strings.ToLower(h.Name)):
		return fmt.Errorf("header %s belongs to the proxy and cannot be changed", h.Name)
	case h.Action == HeaderRemove && h.Value != "":
		return fmt.Errorf("header %s: a removed header has no value", h.Name)
	case h.Action != HeaderRemove && h.Value == "":
		return fmt.Errorf("header %s: give it a value", h.Name)
	case len(h.Value) > maxRuleValue:
		return fmt.Errorf("header %s: the value is longer than %d characters", h.Name, maxRuleValue)
	case strings.ContainsFunc(h.Value, func(r rune) bool { return r != '\t' && unicode.IsControl(r) }):
		return fmt.Errorf("header %s: the value has a line break or control character", h.Name)
	case strings.Contains(h.Value, "{$") || strings.HasSuffix(h.Value, `\`):
		// dok eject's Caddyfile would read them as something else.
		return fmt.Errorf("header %s: the value cannot contain {$ or end in a backslash", h.Name)
	}
	return nil
}

func plainURLText(s string) bool {
	return s != "" && len(s) <= maxRuleValue && !strings.ContainsAny(s, "{}\\ ") &&
		!strings.ContainsFunc(s, unicode.IsControl)
}

func (r *Redirect) normalize(host string) error {
	if r.From == "" {
		r.From = "/*"
	}
	if r.Status == 0 {
		r.Status = 301
	}
	bad := func(why string) error { return fmt.Errorf("redirect from %s: %s", r.From, why) }
	if r.Status != 301 && r.Status != 302 && r.Status != 307 && r.Status != 308 {
		return bad("the status is 301, 302, 307 or 308")
	}
	prefix, wild := strings.CutSuffix(r.From, "/*")
	if !strings.HasPrefix(r.From, "/") || !plainURLText(r.From) || strings.ContainsAny(prefix, "*?#%[") {
		return bad("from is a path such as /old, /blog/* or /*, without a query, escapes or other wildcards")
	}
	base, carry := strings.CutSuffix(r.To, "/*")
	switch {
	case !plainURLText(r.To):
		return bad("give where to go: a path or a URL, without spaces or braces")
	case strings.Contains(base, "*"):
		return bad("to takes a * only as its end, /*")
	case carry && !wild:
		return bad("to ends in /*, so from must too")
	case carry && strings.ContainsAny(base, "?#"):
		return bad("to cannot have a query or fragment before /*")
	}
	// The path To leads to on this domain, or "" when it leads elsewhere.
	var here string
	if strings.HasPrefix(r.To, "/") {
		if strings.HasPrefix(r.To, "//") {
			return bad("to is a path or a full URL, not //host")
		}
		here = r.To
	} else {
		u, err := url.Parse(base)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
			return bad("to is a path starting with / or an http or https URL")
		}
		if strings.EqualFold(u.Hostname(), host) {
			here = strings.TrimPrefix(r.To, u.Scheme+"://"+u.Host)
		}
	}
	if here != "" || strings.EqualFold(strings.TrimSuffix(base, "/"), "https://"+host) {
		path := here
		if i := strings.IndexAny(path, "?#"); i >= 0 {
			path = path[:i]
		}
		if carry {
			// A request under From goes to the same place under To.
			path = strings.TrimSuffix(path, "/*") + "/x"
		}
		if path == "" {
			path = "/"
		}
		match := strings.EqualFold(path, prefix)
		if wild {
			match = r.From == "/*" || match || strings.HasPrefix(strings.ToLower(path), strings.ToLower(prefix)+"/")
		} else {
			match = strings.EqualFold(path, r.From)
		}
		if match {
			return bad("it leads back to itself")
		}
	}
	return nil
}

// rulesDiffer reports whether two domains' rules are different.
func rulesDiffer(a, b *EdgeRules) bool { return rulesKey(a) != rulesKey(b) }

func rulesKey(r *EdgeRules) string {
	if r.Empty() {
		return ""
	}
	users := make([][2]string, len(r.BasicAuth))
	for i, u := range r.BasicAuth {
		users[i] = [2]string{u.Username, u.Hash}
	}
	b, _ := json.Marshal(struct {
		P []PathRoute
		R []Redirect
		U [][2]string
		H []HeaderRule
	}{r.Paths, r.Redirects, users, r.Headers})
	return string(b)
}

// carryRules gives the new domains the rules they keep: those of the
// service's domain of the same name when a caller says nothing of rules,
// and the password of a user a caller names without one.
func carryRules(old, domains []Domain) []Domain {
	out := slices.Clone(domains)
	for i := range out {
		j := slices.IndexFunc(old, func(d Domain) bool { return d.Host == out[i].Host })
		var had *EdgeRules
		if j >= 0 {
			had = old[j].Rules
		}
		switch {
		case out[i].Rules == nil:
			out[i].Rules = had.Clone()
			continue
		case had != nil:
			rules := out[i].Rules.Clone()
			for k, u := range rules.BasicAuth {
				if u.Hash != "" {
					continue
				}
				if n := slices.IndexFunc(had.BasicAuth, func(o BasicAuthUser) bool { return o.Username == u.Username }); n >= 0 {
					rules.BasicAuth[k].Hash = had.BasicAuth[n].Hash
					rules.BasicAuth[k].PasswordSet = rules.BasicAuth[k].Hash != ""
				}
			}
			out[i].Rules = rules
		}
		if out[i].Rules.Empty() {
			out[i].Rules = nil
		}
	}
	return out
}

func domainsEqual(a, b []Domain) bool {
	return slices.EqualFunc(a, b, func(x, y Domain) bool {
		return x.Host == y.Host && x.Port == y.Port && x.Proxied == y.Proxied && x.NoCache == y.NoCache && !rulesDiffer(x.Rules, y.Rules)
	})
}

// describeRules names what a domain's rules changed, without any value.
func describeRules(host string, old, now *EdgeRules) []string {
	if !rulesDiffer(old, now) {
		return nil
	}
	o, n := old, now
	if o == nil {
		o = &EdgeRules{}
	}
	if n == nil {
		n = &EdgeRules{}
	}
	out := describePaths(host, o.Paths, n.Paths)
	if !slices.Equal(o.Redirects, n.Redirects) {
		out = append(out, host+": redirects changed")
	}
	names := func(us []BasicAuthUser) []string {
		s := make([]string, len(us))
		for i, u := range us {
			s[i] = u.Username
		}
		return s
	}
	switch added, gone := diffNames(names(o.BasicAuth), names(n.BasicAuth)); {
	case len(o.BasicAuth) == 0 && len(n.BasicAuth) > 0:
		out = append(out, host+": basic auth on for "+strings.Join(trimList(added), ", "))
	case len(n.BasicAuth) == 0 && len(o.BasicAuth) > 0:
		out = append(out, host+": basic auth off")
	default:
		out = append(out, setRemoved("basic auth user on "+host, added, gone)...)
		for _, u := range n.BasicAuth {
			if i := slices.IndexFunc(o.BasicAuth, func(p BasicAuthUser) bool { return p.Username == u.Username }); i >= 0 && o.BasicAuth[i].Hash != u.Hash {
				out = append(out, host+": new password for "+u.Username)
			}
		}
	}
	if !slices.Equal(o.Headers, n.Headers) {
		var changed []string
		for _, h := range slices.Concat(n.Headers, o.Headers) {
			if (!slices.Contains(o.Headers, h) || !slices.Contains(n.Headers, h)) && !slices.Contains(changed, h.Name) {
				changed = append(changed, h.Name)
			}
		}
		if len(changed) == 0 {
			out = append(out, host+": header rules reordered")
		} else {
			out = append(out, host+": header "+strings.Join(trimList(changed), ", ")+" changed")
		}
	}
	return out
}

// storedRules are a domain's rules as the rules and auth columns keep them:
// the hashes apart from what the API shows.
func storedRules(r *EdgeRules) (rules, auth []byte, err error) {
	if r.Empty() {
		return nil, nil, nil
	}
	shown := r.Clone()
	hashes := map[string]string{}
	for i, u := range shown.BasicAuth {
		if u.Hash != "" {
			hashes[u.Username] = u.Hash
		}
		shown.BasicAuth[i] = BasicAuthUser{Username: u.Username}
	}
	if rules, err = json.Marshal(shown); err != nil {
		return nil, nil, err
	}
	if len(hashes) > 0 {
		auth, err = json.Marshal(hashes)
	}
	return rules, auth, err
}

// scanDomains reads a service's domains as serviceSelect gathers them.
func scanDomains(raw []byte) ([]Domain, error) {
	var stored []struct {
		Domain
		Auth map[string]string `json:"auth"`
	}
	if err := json.Unmarshal(raw, &stored); err != nil {
		return nil, err
	}
	out := make([]Domain, len(stored))
	for i, d := range stored {
		if d.Rules != nil {
			for k, u := range d.Rules.BasicAuth {
				d.Rules.BasicAuth[k].Hash = d.Auth[u.Username]
				d.Rules.BasicAuth[k].PasswordSet = d.Auth[u.Username] != ""
			}
		}
		out[i] = d.Domain
	}
	return out, nil
}

// previewRules are the rules a preview of a service takes: the users, the
// headers and the paths of all its domains, so it is as closed as they are
// and leads to the preview's own services, and none of their redirects. Of a
// user, a header or a path that two domains both have, the first domain's
// counts.
func previewRules(domains []Domain) *EdgeRules {
	out := &EdgeRules{}
	users, headers := map[string]bool{}, map[string]bool{}
	for _, d := range domains {
		if d.Rules == nil {
			continue
		}
		for _, p := range d.Rules.Paths {
			if len(out.Paths) < MaxPaths && !slices.ContainsFunc(out.Paths, func(o PathRoute) bool { return strings.EqualFold(o.Path, p.Path) }) {
				out.Paths = append(out.Paths, p)
			}
		}
		for _, u := range d.Rules.BasicAuth {
			if !users[u.Username] && len(out.BasicAuth) < MaxBasicAuthUsers {
				users[u.Username] = true
				out.BasicAuth = append(out.BasicAuth, u)
			}
		}
		// The rules of one header come from one domain, together.
		var taken []string
		for _, h := range d.Rules.Headers {
			if name := strings.ToLower(h.Name); !headers[name] && len(out.Headers) < MaxHeaderRules {
				taken = append(taken, name)
				out.Headers = append(out.Headers, h)
			}
		}
		for _, name := range taken {
			headers[name] = true
		}
	}
	return out
}

// syncPreviewRules gives the open previews of a service the rules they take
// from it, when its domains' rules changed from before to after and it is of
// the environment previews copy. It returns the nodes whose proxies change.
// A service left without domains leaves them as they are: that is no reason
// to open them up.
func (s *PostgresStore) syncPreviewRules(ctx context.Context, tx pgx.Tx, serviceID string, before, after []Domain, now time.Time) ([]string, error) {
	rules := previewRules(after)
	if len(after) == 0 || !rulesDiffer(previewRules(before), rules) {
		return nil, nil
	}
	rows, err := tx.Query(ctx,
		`SELECT ps.id FROM services b
		 JOIN environments be ON be.id = b.environment_id
		 JOIN projects pr ON pr.id = b.project_id
		 JOIN previews pv ON pv.project_id = b.project_id
		 JOIN services ps ON ps.environment_id = pv.environment_id AND ps.name = b.name
		 WHERE b.id = $1 AND pr.preview_settings IS NOT NULL
		   AND be.name = coalesce(nullif(pr.preview_settings->>'base', ''), $2)
		 ORDER BY ps.id`, serviceID, DefaultEnvironment)
	if err != nil {
		return nil, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	if rules.Empty() {
		rules = nil
	}
	var nodes []string
	for _, id := range ids {
		preview, err := s.scanService(tx.QueryRow(ctx, serviceSelect+" WHERE s.id = $1", id))
		if err != nil {
			return nil, err
		}
		var changes []string
		for _, d := range preview.Domains {
			lines := describeRules(d.Host, d.Rules, rules)
			if len(lines) == 0 {
				continue
			}
			stored, auth, err := storedRules(rules)
			if err != nil {
				return nil, err
			}
			if _, err := tx.Exec(ctx, "UPDATE service_domains SET rules = $2, auth = $3 WHERE host = $1", d.Host, stored, auth); err != nil {
				return nil, err
			}
			changes = append(changes, lines...)
		}
		if len(changes) == 0 {
			continue
		}
		if err := recordConfigChange(ctx, tx, id, changes, now); err != nil {
			return nil, err
		}
		for _, n := range nodesOf(preview.Placements()) {
			nodes = appendNode(nodes, n)
		}
	}
	return nodes, nil
}

// SetDomainRules implements Store: it replaces the rules of a domain of a
// service in project. A user given without a password keeps theirs; a new
// one needs one. It deploys nothing: only the proxies change.
func (s *PostgresStore) SetDomainRules(ctx context.Context, project, host string, rules EdgeRules, now time.Time) (Service, Change, error) {
	host = strings.ToLower(host)
	normal, err := rules.Normalized(host)
	if err != nil {
		return Service{}, Change{}, kindError(ErrInvalid, err)
	}
	var svc Service
	var change Change
	err = s.placementTx(ctx, func(tx pgx.Tx) error {
		var env, name string
		err := tx.QueryRow(ctx,
			`SELECT e.name, sv.name FROM service_domains d JOIN services sv ON sv.id = d.service_id
			 JOIN environments e ON e.id = sv.environment_id JOIN projects p ON p.id = e.project_id
			 WHERE p.name = $1 AND d.host = $2`, project, host).Scan(&env, &name)
		if errors.Is(err, pgx.ErrNoRows) {
			return kindError(ErrNotFound, fmt.Errorf("no domain %s in project %s", host, project))
		} else if err != nil {
			return err
		}
		if svc, err = s.getService(ctx, tx, project, env, name, true); err != nil {
			return err
		}
		i := slices.IndexFunc(svc.Domains, func(d Domain) bool { return d.Host == host })
		if i < 0 {
			return kindError(ErrNotFound, fmt.Errorf("no domain %s in project %s", host, project))
		}
		// An empty set of rules clears them, unlike nil in a service put.
		next := normal
		if next == nil {
			next = &EdgeRules{}
		}
		old, before := svc.Domains[i], slices.Clone(svc.Domains)
		d := old
		d.Rules = next
		d = carryRules(svc.Domains, []Domain{d})[0]
		if d.Rules != nil {
			for _, u := range d.Rules.BasicAuth {
				if u.Hash == "" {
					return kindError(ErrInvalid, fmt.Errorf("give basic auth user %s a password", u.Username))
				}
			}
		}
		changes := describeRules(host, old.Rules, d.Rules)
		if len(changes) == 0 {
			return nil
		}
		if d.Rules != nil {
			if err := s.checkPaths(ctx, tx, project, svc, d.Rules.Paths); err != nil {
				return err
			}
		}
		stored, auth, err := storedRules(d.Rules)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "UPDATE service_domains SET rules = $2, auth = $3 WHERE host = $1", host, stored, auth); err != nil {
			return err
		}
		svc.Domains[i] = d
		if err := recordConfigChange(ctx, tx, svc.ID, changes, now); err != nil {
			return err
		}
		change.Nodes = nodesOf(svc.Placements())
		previews, err := s.syncPreviewRules(ctx, tx, svc.ID, before, svc.Domains, now)
		if err != nil {
			return err
		}
		for _, n := range previews {
			change.Nodes = appendNode(change.Nodes, n)
		}
		return bumpNodes(ctx, tx, change.Nodes)
	})
	return svc, change, err
}

// ---- Maintenance mode ----

// Maintenance is a service's maintenance mode: its domains answer with a
// page saying so instead of reaching the service.
type Maintenance struct {
	Enabled bool `json:"enabled"`
	// Title and Message are on the page; empty uses DokForge's.
	Title   string `json:"title,omitempty"`
	Message string `json:"message,omitempty"`
	// RetryAfter is what the Retry-After header says, in seconds; 0 is
	// DefaultRetryAfter.
	RetryAfter int `json:"retry_after_seconds,omitempty"`
	// Allow are the addresses and CIDR ranges that still reach the service.
	Allow []string `json:"allow,omitempty"`
	// Since is when it was last turned on, EndedAt when it was last turned
	// off.
	Since   *time.Time `json:"since,omitempty"`
	EndedAt *time.Time `json:"ended_at,omitempty"`
}

// MaintenanceChange turns maintenance mode on or off. A nil field keeps
// what the service has.
type MaintenanceChange struct {
	Enabled    bool
	Title      *string
	Message    *string
	RetryAfter *int
	Allow      *[]string
}

// Defaults and limits of maintenance mode.
const (
	DefaultMaintenanceTitle   = "Down for maintenance"
	DefaultMaintenanceMessage = "We're making some changes and will be back shortly."
	DefaultRetryAfter         = 600
	maxRetryAfter             = 7 * 24 * 3600
	maxMaintenanceTitle       = 120
	maxMaintenanceMessage     = 2000
	maxMaintenanceAllow       = 64
)

// Maintaining reports whether the service is in maintenance mode.
func (s Service) Maintaining() bool { return s.Downtime().Enabled }

// Downtime is the maintenance mode the service is in, or was last in: the
// one its owner turned on, or one of its own while it is moved to another
// server.
func (s Service) Downtime() Maintenance {
	var out Maintenance
	if s.Maintenance != nil {
		out = *s.Maintenance
	}
	if out.Enabled {
		return out
	}
	for _, m := range s.Moves {
		switch {
		case m.StoppedAt == nil:
		case m.Status.Active():
			return Maintenance{Enabled: true, Since: m.StoppedAt}
		case m.FinishedAt != nil && (out.EndedAt == nil || out.EndedAt.Before(*m.FinishedAt)):
			out = Maintenance{Since: m.StoppedAt, EndedAt: m.FinishedAt}
		}
	}
	return out
}

// apply returns m changed by c, checked.
func (m Maintenance) apply(c MaintenanceChange, now time.Time) (Maintenance, error) {
	if c.Title != nil {
		m.Title = strings.TrimSpace(*c.Title)
	}
	if c.Message != nil {
		m.Message = strings.TrimSpace(strings.ReplaceAll(*c.Message, "\r\n", "\n"))
	}
	if c.RetryAfter != nil {
		m.RetryAfter = *c.RetryAfter
	}
	if c.Allow != nil {
		m.Allow = nil
		for _, a := range *c.Allow {
			p, err := allowedRange(a)
			if err != nil {
				return m, err
			}
			if !slices.Contains(m.Allow, p) {
				m.Allow = append(m.Allow, p)
			}
		}
	}
	text := func(s string, max int, lines bool) bool {
		return utf8.ValidString(s) && utf8.RuneCountInString(s) <= max &&
			!strings.ContainsFunc(s, func(r rune) bool { return unicode.IsControl(r) && !(lines && (r == '\n' || r == '\t')) })
	}
	switch {
	case !text(m.Title, maxMaintenanceTitle, false):
		return m, fmt.Errorf("the title is one line of up to %d characters", maxMaintenanceTitle)
	case !text(m.Message, maxMaintenanceMessage, true):
		return m, fmt.Errorf("the message is up to %d characters", maxMaintenanceMessage)
	case m.RetryAfter < 0 || m.RetryAfter > maxRetryAfter:
		return m, errors.New("retry after is from 1 second to 7 days")
	case len(m.Allow) > maxMaintenanceAllow:
		return m, fmt.Errorf("allow up to %d addresses", maxMaintenanceAllow)
	}
	switch {
	case c.Enabled && !m.Enabled:
		m.Since = &now
	case !c.Enabled && m.Enabled:
		m.EndedAt = &now
	}
	m.Enabled = c.Enabled
	return m, nil
}

// allowedRange reads an address or CIDR range and writes it in its usual
// form.
func allowedRange(s string) (string, error) {
	s = strings.TrimSpace(s)
	if a, err := netip.ParseAddr(s); err == nil && a.Zone() == "" {
		return a.Unmap().String(), nil
	}
	if p, err := netip.ParsePrefix(s); err == nil && p.Addr().Zone() == "" && !p.Addr().Is4In6() {
		return p.Masked().String(), nil
	}
	return "", fmt.Errorf("%q is not an IP address or a range such as 203.0.113.0/24", s)
}

func maintenanceChanges(old, now Maintenance) []string {
	var out []string
	switch {
	case now.Enabled && !old.Enabled:
		out = append(out, "maintenance mode on")
	case !now.Enabled && old.Enabled:
		out = append(out, "maintenance mode off")
	}
	if old.Title != now.Title || old.Message != now.Message || old.RetryAfter != now.RetryAfter {
		out = append(out, "maintenance page changed")
	}
	if !slices.Equal(old.Allow, now.Allow) {
		out = append(out, "maintenance allowlist changed")
	}
	return out
}

// SetMaintenance implements Store: it turns a service's maintenance mode on
// or off. It deploys nothing: only the proxies change.
func (s *PostgresStore) SetMaintenance(ctx context.Context, project, env, name string, c MaintenanceChange, now time.Time) (Service, Change, error) {
	var svc Service
	var change Change
	err := s.placementTx(ctx, func(tx pgx.Tx) error {
		var err error
		if svc, err = s.getService(ctx, tx, project, env, name, true); err != nil {
			return err
		}
		var old Maintenance
		if svc.Maintenance != nil {
			old = *svc.Maintenance
		}
		next, err := old.apply(c, now)
		if err != nil {
			return kindError(ErrInvalid, err)
		}
		if next.Enabled && len(svc.Domains)+len(svc.PathOf) == 0 {
			return kindError(ErrInvalid, fmt.Errorf("%s has no domain, so there are no visitors to show a maintenance page", svc.Label()))
		}
		changes := maintenanceChanges(old, next)
		if len(changes) == 0 {
			return nil
		}
		raw, err := json.Marshal(next)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "UPDATE services SET maintenance = $2 WHERE id = $1", svc.ID, raw); err != nil {
			return err
		}
		svc.Maintenance = &next
		if err := recordConfigChange(ctx, tx, svc.ID, changes, now); err != nil {
			return err
		}
		change.Nodes = nodesOf(svc.Placements())
		return bumpNodes(ctx, tx, change.Nodes)
	})
	return svc, change, err
}
