package controlplane

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/uptime"
)

// Uptime checks from outside, and public status pages: see
// docs/adr/0041-uptime.md.

const (
	// UptimeInterval is how often dokd decides each check's status.
	UptimeInterval = 30 * time.Second
	// UptimeSyncEvery is how often domain checks are matched to domains.
	UptimeSyncEvery = 5 * time.Minute
	// CertWarning is how close a certificate's expiry alerts.
	CertWarning = 14 * 24 * time.Hour
	// StatusPageDays is how many days a status page's bars show.
	StatusPageDays = 90
	// IncidentHistory is how far back a status page lists incidents.
	IncidentHistory = 14 * 24 * time.Hour
)

// EventUptime is a change to checks, status pages or incidents.
const EventUptime = "uptime"

// Alert rules for uptime.
const (
	RuleUptimeDown   = "uptime_down"
	RuleCertExpiring = "cert_expiring"
)

// uptimeState is what dokd keeps in memory about uptime.
type uptimeState struct {
	mu sync.Mutex
	// assignment is cached briefly, since every node asks every 15 s.
	at       time.Time
	checks   []state.UptimeCheck
	servedBy map[int64][]string
	nodes    []string
	// prompted are the domain checks a password prompt answers: a 401 is up.
	prompted map[int64]bool
	lastEval time.Time
	lastSync time.Time
}

// UptimeCheckView is a check with where it ran from.
type UptimeCheckView struct {
	state.UptimeCheck
	Locations []UptimeLocation `json:"locations"`
	// Uptime is the share of time it was up, over 1, 7, 30 and 90 days;
	// -1 without data.
	Uptime map[string]float64 `json:"uptime"`
	Days   []state.UptimeDay  `json:"days,omitempty"`
	// PasswordProtected marks a domain check that a password prompt answers:
	// its 401 counts as up, and says nothing of the app behind it.
	PasswordProtected bool `json:"password_protected,omitempty"`
}

// UptimeLocation is the latest result of a check from one place.
type UptimeLocation struct {
	Location string    `json:"location"`
	Name     string    `json:"name"`
	At       time.Time `json:"at"`
	OK       bool      `json:"ok"`
	Failing  bool      `json:"failing"`
	Status   int       `json:"status_code,omitempty"`
	Latency  int       `json:"latency_ms"`
	Error    string    `json:"error,omitempty"`
	// SameServer marks a server checking a domain it serves itself, which
	// cannot see that server go down.
	SameServer bool `json:"same_server,omitempty"`
}

var slugRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,48}[a-z0-9])?$`)

// checkCheck validates a check's kind, target and settings.
func checkCheck(c *state.UptimeCheck) error {
	c.Name = strings.TrimSpace(c.Name)
	c.Target = strings.TrimSpace(c.Target)
	if c.Interval == 0 {
		c.Interval = 60
	}
	if c.Timeout == 0 {
		c.Timeout = 10
	}
	switch {
	case c.Interval < 30 || c.Interval > 3600:
		return errors.New("interval_seconds is from 30 to 3600")
	case c.Timeout < 1 || c.Timeout > 60 || c.Timeout >= c.Interval:
		return errors.New("timeout_seconds is from 1 to 60, and less than the interval")
	case c.ExpectedStatus != 0 && (c.ExpectedStatus < 100 || c.ExpectedStatus > 599):
		return errors.New("expected_status is an HTTP status, or 0 for any below 400")
	case len(c.Keyword) > 200:
		return errors.New("the keyword is at most 200 characters")
	}
	switch c.Kind {
	case uptime.KindHTTP, uptime.KindKeyword:
		u, err := url.Parse(c.Target)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || len(c.Target) > 2000 {
			return errors.New("the target is an http:// or https:// URL")
		}
		if c.Kind == uptime.KindKeyword && c.Keyword == "" {
			return errors.New("a keyword check needs a keyword")
		}
		if err := publicHost(u.Hostname()); err != nil {
			return err
		}
	case uptime.KindTCP:
		host, port, err := net.SplitHostPort(c.Target)
		if n, perr := strconv.Atoi(port); err != nil || perr != nil || n < 1 || n > 65535 || host == "" {
			return errors.New("the target of a tcp check is host:port")
		}
		if err := publicHost(host); err != nil {
			return err
		}
		c.ExpectedStatus, c.Keyword = 0, ""
	default:
		return errors.New("kind is http, keyword or tcp")
	}
	if c.Kind == uptime.KindHTTP {
		c.Keyword = ""
	}
	if c.Name == "" {
		c.Name = c.Target
	}
	if len(c.Name) > 200 {
		return errors.New("the name is at most 200 characters")
	}
	return nil
}

// publicHost refuses targets that are plainly not on the public internet.
// Where they resolve is checked again when a check runs.
func publicHost(host string) error {
	h := strings.ToLower(strings.TrimSuffix(host, "."))
	if h == "localhost" || strings.HasSuffix(h, ".localhost") || strings.HasSuffix(h, ".internal") || strings.HasSuffix(h, ".local") {
		return errors.New("checks run from outside: the target must be a public address")
	}
	if ip := net.ParseIP(h); ip != nil {
		if addr, ok := netipFrom(ip); ok && !uptime.Public(addr) {
			return errors.New("checks run from outside: the target must be a public address")
		}
	}
	return nil
}

// ListUptimeChecks returns every check with its uptime.
func (cp *ControlPlane) ListUptimeChecks(ctx context.Context) ([]UptimeCheckView, error) {
	checks, err := cp.store.ListUptimeChecks(ctx)
	if err != nil {
		return nil, err
	}
	ids := make([]int64, len(checks))
	for i, c := range checks {
		ids[i] = c.ID
	}
	now := cp.now()
	days, err := cp.store.UptimeDays(ctx, ids, now.AddDate(0, 0, -StatusPageDays+1))
	if err != nil {
		return nil, err
	}
	byCheck := map[int64][]state.UptimeDay{}
	for _, d := range days {
		byCheck[d.CheckID] = append(byCheck[d.CheckID], d)
	}
	prompted := cp.promptedChecks(ctx)
	out := make([]UptimeCheckView, len(checks))
	for i, c := range checks {
		out[i] = UptimeCheckView{UptimeCheck: c, Uptime: uptimeShares(byCheck[c.ID], now), Locations: []UptimeLocation{}, Days: byCheck[c.ID],
			PasswordProtected: prompted[c.ID]}
	}
	return out, nil
}

// GetUptimeCheck returns a check of a project, with its latest result
// from each place and its days.
func (cp *ControlPlane) GetUptimeCheck(ctx context.Context, project string, id int64) (UptimeCheckView, error) {
	c, err := cp.projectCheck(ctx, project, id)
	if err != nil {
		return UptimeCheckView{}, err
	}
	now := cp.now()
	days, err := cp.store.UptimeDays(ctx, []int64{id}, now.AddDate(0, 0, -StatusPageDays+1))
	if err != nil {
		return UptimeCheckView{}, err
	}
	results, err := cp.store.UptimeResultsSince(ctx, id, now.Add(-max(3*time.Duration(c.Interval)*time.Second, 10*time.Minute)))
	if err != nil {
		return UptimeCheckView{}, err
	}
	names := cp.locationNames(ctx)
	served := cp.uptimeAssignment(ctx).servedBy[id]
	v := UptimeCheckView{UptimeCheck: c, Days: days, Uptime: uptimeShares(days, now), Locations: []UptimeLocation{},
		PasswordProtected: cp.promptedChecks(ctx)[id]}
	for loc, rs := range byLocation(results) {
		last := rs[len(rs)-1]
		v.Locations = append(v.Locations, UptimeLocation{Location: loc, Name: cmp.Or(names[loc], loc), At: last.At, OK: last.OK,
			Failing: failing(rs), Status: last.StatusCode, Latency: last.LatencyMS, Error: last.Error,
			SameServer: slices.Contains(served, strings.TrimPrefix(loc, "node:"))})
	}
	slices.SortFunc(v.Locations, func(a, b UptimeLocation) int { return strings.Compare(a.Name, b.Name) })
	return v, nil
}

func (cp *ControlPlane) projectCheck(ctx context.Context, project string, id int64) (state.UptimeCheck, error) {
	c, err := cp.store.GetUptimeCheck(ctx, id)
	if err != nil {
		return c, err
	}
	if c.Project != project {
		return c, fmt.Errorf("%w: no uptime check #%d in %s", ErrNotFound, id, project)
	}
	return c, nil
}

// CreateUptimeCheck adds a check to a project.
func (cp *ControlPlane) CreateUptimeCheck(ctx context.Context, project string, c state.UptimeCheck) (state.UptimeCheck, error) {
	c.Project, c.Enabled = project, true
	if err := checkCheck(&c); err != nil {
		return c, &invalidArgError{err}
	}
	saved, err := cp.store.CreateUptimeCheck(ctx, c, cp.now())
	if err != nil {
		return saved, storeErr(err)
	}
	cp.uptimeChanged(project)
	return saved, nil
}

// UpdateUptimeCheck changes a check. A domain's check keeps its domain:
// only its path, expected status, interval, timeout and whether it runs
// change.
func (cp *ControlPlane) UpdateUptimeCheck(ctx context.Context, project string, id int64, u state.UptimeCheckUpdate) (state.UptimeCheck, error) {
	c, err := cp.projectCheck(ctx, project, id)
	if err != nil {
		return c, err
	}
	next := c
	if u.Name != nil {
		next.Name = *u.Name
	}
	if u.Target != nil {
		next.Target = *u.Target
	}
	if u.Kind != nil {
		next.Kind = *u.Kind
	}
	if u.ExpectedStatus != nil {
		next.ExpectedStatus = *u.ExpectedStatus
	}
	if u.Keyword != nil {
		next.Keyword = *u.Keyword
	}
	if u.Interval != nil {
		next.Interval = *u.Interval
	}
	if u.Timeout != nil {
		next.Timeout = *u.Timeout
	}
	if c.Auto {
		if nu, err := url.Parse(next.Target); err != nil || !strings.EqualFold(nu.Hostname(), c.Domain) || nu.Scheme != "https" {
			return c, &invalidArgError{fmt.Errorf("a domain's check stays on https://%s; change its path only", c.Domain)}
		}
		if next.Kind == uptime.KindTCP {
			return c, &invalidArgError{errors.New("a domain's check is an http or keyword check")}
		}
	}
	if err := checkCheck(&next); err != nil {
		return c, &invalidArgError{err}
	}
	// Send the cleaned values.
	u.Name, u.Target, u.Kind, u.Keyword = &next.Name, &next.Target, &next.Kind, &next.Keyword
	u.ExpectedStatus, u.Interval, u.Timeout = &next.ExpectedStatus, &next.Interval, &next.Timeout
	if next.Name == c.Name {
		u.Name = nil
	}
	if next.Target == c.Target {
		u.Target = nil
	}
	if next.Kind == c.Kind {
		u.Kind = nil
	}
	if next.Keyword == c.Keyword {
		u.Keyword = nil
	}
	if next.ExpectedStatus == c.ExpectedStatus {
		u.ExpectedStatus = nil
	}
	if u.Enabled != nil && *u.Enabled == c.Enabled {
		u.Enabled = nil
	}
	saved, err := cp.store.UpdateUptimeCheck(ctx, id, u)
	if err != nil {
		return saved, storeErr(err)
	}
	if !saved.Enabled {
		cp.resolveAutoIncident(ctx, saved, "The check was turned off.")
	}
	cp.uptimeChanged(project)
	return saved, nil
}

// DeleteUptimeCheck removes a check people added.
func (cp *ControlPlane) DeleteUptimeCheck(ctx context.Context, project string, id int64) error {
	if _, err := cp.projectCheck(ctx, project, id); err != nil {
		return err
	}
	if err := cp.store.DeleteUptimeCheck(ctx, id); err != nil {
		return storeErr(err)
	}
	cp.uptimeChanged(project)
	return nil
}

func (cp *ControlPlane) uptimeChanged(project string) {
	cp.uptime.mu.Lock()
	cp.uptime.at = time.Time{}
	cp.uptime.mu.Unlock()
	cp.events.Publish(Event{Kind: EventUptime, Project: project})
}

// uptimeAssignment returns the enabled checks and which nodes serve each
// domain check's domain, cached for a few seconds.
func (cp *ControlPlane) uptimeAssignment(ctx context.Context) *uptimeState {
	u := &cp.uptime
	u.mu.Lock()
	defer u.mu.Unlock()
	if !u.at.IsZero() && cp.now().Sub(u.at) < 10*time.Second {
		return u
	}
	checks, err := cp.store.ListUptimeChecks(ctx)
	if err != nil {
		cp.log.Warn("uptime: list checks", "err", err)
		return u
	}
	services, err := cp.store.ListServices(ctx, "", "")
	if err != nil {
		cp.log.Warn("uptime: list services", "err", err)
		return u
	}
	nodes, err := cp.store.ListNodes(ctx)
	if err != nil {
		cp.log.Warn("uptime: list nodes", "err", err)
		return u
	}
	placed := map[string][]string{}
	for _, svc := range services {
		for _, p := range svc.Placements() {
			if p.NodeID != "" {
				placed[svc.Project+"/"+svc.Environment+"/"+svc.Name] = append(placed[svc.Project+"/"+svc.Environment+"/"+svc.Name], p.NodeID)
			}
		}
	}
	u.checks, u.servedBy, u.nodes = nil, map[int64][]string{}, nil
	for _, n := range nodes {
		u.nodes = append(u.nodes, n.ID)
	}
	maintained := maintainedHosts(services)
	rules := domainRules(services)
	u.prompted = map[int64]bool{}
	for _, c := range checks {
		if promptsForPassword(rules, c) {
			u.prompted[c.ID] = true
		}
		// A check of a service in maintenance mode is not run.
		if !c.Enabled || maintenanceOf(maintained, c).Enabled {
			continue
		}
		u.checks = append(u.checks, c)
		if c.Auto {
			u.servedBy[c.ID] = placed[c.Project+"/"+c.Environment+"/"+c.Service]
		}
	}
	u.at = cp.now()
	return u
}

// checksFor returns the checks a node runs: every check but those of
// domains it serves itself, unless every node serves them. Probes run
// every check.
func (cp *ControlPlane) checksFor(ctx context.Context, nodeID string) []state.UptimeCheck {
	u := cp.uptimeAssignment(ctx)
	u.mu.Lock()
	defer u.mu.Unlock()
	var out []state.UptimeCheck
	for _, c := range u.checks {
		if nodeID != "" && c.Auto {
			served := u.servedBy[c.ID]
			if slices.Contains(served, nodeID) && !everyNode(u.nodes, served) {
				continue
			}
		}
		out = append(out, c)
	}
	return out
}

func everyNode(nodes, served []string) bool {
	for _, n := range nodes {
		if !slices.Contains(served, n) {
			return false
		}
	}
	return true
}

// promptedChecks returns the checks whose 401 counts as up. The map is not
// changed once returned.
func (cp *ControlPlane) promptedChecks(ctx context.Context) map[int64]bool {
	u := cp.uptimeAssignment(ctx)
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.prompted
}

// domainRules are the rules of every domain that has some.
func domainRules(services []state.Service) map[string]*state.EdgeRules {
	out := map[string]*state.EdgeRules{}
	for _, svc := range services {
		for _, d := range svc.Domains {
			if d.Rules != nil {
				out[strings.ToLower(d.Host)] = d.Rules
			}
		}
	}
	return out
}

// promptsForPassword reports whether a domain's check meets a password
// prompt: its domain asks for one, or redirects the checked path to a domain
// that does. A check the user gave a status to expect goes by that.
func promptsForPassword(rules map[string]*state.EdgeRules, c state.UptimeCheck) bool {
	if !c.Auto || c.ExpectedStatus != 0 {
		return false
	}
	asks := func(host string) bool {
		r := rules[strings.ToLower(host)]
		return r != nil && len(r.BasicAuth) > 0
	}
	if asks(c.Domain) {
		return true
	}
	r := rules[strings.ToLower(c.Domain)]
	u, err := url.Parse(c.Target)
	if r == nil || err != nil {
		return false
	}
	path := cmp.Or(u.Path, "/")
	for _, rd := range r.Redirects {
		prefix, wild := strings.CutSuffix(rd.From, "/*")
		if rd.From != path && !(wild && (prefix == "" || path == prefix || strings.HasPrefix(path, prefix+"/"))) {
			continue
		}
		to, err := url.Parse(strings.TrimSuffix(rd.To, "/*"))
		return err == nil && to.Host != "" && asks(to.Hostname())
	}
	return false
}

func toRunnable(c state.UptimeCheck) uptime.Check {
	return uptime.Check{ID: c.ID, Kind: c.Kind, Target: c.Target, ExpectedStatus: c.ExpectedStatus, Keyword: c.Keyword,
		Interval: c.Interval, Timeout: c.Timeout}
}

// Uptime records a node's results and returns its checks.
func (s *agentService) Uptime(ctx context.Context, req *agentv1.UptimeRequest) (*agentv1.UptimeResponse, error) {
	if len(req.GetResults()) > uptime.MaxPending {
		return nil, status.Error(codes.InvalidArgument, "too many results")
	}
	nodeID := nodeIDFrom(ctx)
	ahead := s.cp.troubles.clockAhead(nodeID, s.cp.now())
	var results []uptime.Result
	for _, r := range req.GetResults() {
		res := uptime.Result{CheckID: r.GetCheckId(), At: time.Unix(r.GetTime(), 0).Add(-ahead).UTC(), OK: r.GetOk(),
			StatusCode: int(min(r.GetStatusCode(), 999)), LatencyMS: int(min(r.GetLatencyMs(), 600000)), Error: r.GetError()}
		if e := r.GetCertExpires(); e > 0 {
			res.CertExpires = time.Unix(e, 0).UTC()
		}
		results = append(results, res)
	}
	checks, err := s.cp.exchangeUptime(ctx, "node:"+nodeID, nodeID, results)
	if err != nil {
		s.cp.log.Error("uptime results", "node_id", nodeID, "err", err)
		return nil, status.Error(codes.Internal, "record uptime results")
	}
	resp := &agentv1.UptimeResponse{}
	for _, c := range checks {
		resp.Checks = append(resp.Checks, &agentv1.UptimeCheck{Id: c.ID, Kind: c.Kind, Target: c.Target, ExpectedStatus: uint32(c.ExpectedStatus),
			Keyword: c.Keyword, IntervalSeconds: uint32(c.Interval), TimeoutSeconds: uint32(c.Timeout)})
	}
	return resp, nil
}

// exchangeUptime stores results from a place and returns the checks it
// runs. A place may only report checks it was given, and only recent runs.
func (cp *ControlPlane) exchangeUptime(ctx context.Context, location, nodeID string, results []uptime.Result) ([]uptime.Check, error) {
	assigned := cp.checksFor(ctx, nodeID)
	mine := map[int64]bool{}
	for _, c := range assigned {
		mine[c.ID] = true
	}
	now := cp.now()
	prompted := cp.promptedChecks(ctx)
	var keep []state.UptimeResult
	for _, r := range results {
		if !mine[r.CheckID] || r.At.Before(now.Add(-time.Hour)) || r.At.After(now.Add(time.Minute)) {
			continue
		}
		res := state.UptimeResult{CheckID: r.CheckID, Location: location, At: r.At, OK: r.OK,
			StatusCode: r.StatusCode, LatencyMS: r.LatencyMS, Error: r.Error, CertExpires: r.CertExpires}
		// The password prompt is the domain answering.
		if !res.OK && res.StatusCode == http.StatusUnauthorized && prompted[r.CheckID] {
			res.OK, res.Error = true, ""
		}
		keep = append(keep, res)
	}
	if err := cp.store.RecordUptimeResults(ctx, keep); err != nil {
		return nil, err
	}
	out := make([]uptime.Check, len(assigned))
	for i, c := range assigned {
		out[i] = toRunnable(c)
	}
	return out, nil
}

// Probes.

// NewProbe is a probe with its token, shown once.
type NewProbe struct {
	state.Probe
	Token string `json:"token"`
}

// ProbeTokenPrefix starts every probe token.
const ProbeTokenPrefix = "dokp_"

// CreateProbe makes a probe and its token.
func (cp *ControlPlane) CreateProbe(ctx context.Context, name string) (NewProbe, error) {
	name = strings.TrimSpace(name)
	if !slugRe.MatchString(name) {
		return NewProbe{}, &invalidArgError{errors.New("a probe's name is lowercase letters, digits and dashes, such as fra-1")}
	}
	raw := make([]byte, 24)
	if _, err := rand.Read(raw); err != nil {
		return NewProbe{}, err
	}
	token := ProbeTokenPrefix + hex.EncodeToString(raw)
	sum := sha256.Sum256([]byte(token))
	idRaw := make([]byte, 8)
	_, _ = rand.Read(idRaw)
	p, err := cp.store.CreateProbe(ctx, state.Probe{ID: "probe_" + hex.EncodeToString(idRaw), Name: name, Prefix: token[:10],
		Hash: sum[:], CreatedAt: cp.now()})
	if err != nil {
		return NewProbe{}, storeErr(err)
	}
	cp.events.Publish(Event{Kind: EventUptime})
	return NewProbe{Probe: p, Token: token}, nil
}

// ListProbes lists the probes.
func (cp *ControlPlane) ListProbes(ctx context.Context) ([]state.Probe, error) {
	return cp.store.ListProbes(ctx)
}

// DeleteProbe removes a probe; its token stops working.
func (cp *ControlPlane) DeleteProbe(ctx context.Context, id string) error {
	if err := cp.store.DeleteProbe(ctx, id); err != nil {
		return err
	}
	cp.events.Publish(Event{Kind: EventUptime})
	return nil
}

// ProbeByToken returns the probe a token is of, or ErrUnauthenticated.
func (cp *ControlPlane) ProbeByToken(ctx context.Context, token string) (state.Probe, error) {
	if !strings.HasPrefix(token, ProbeTokenPrefix) {
		return state.Probe{}, ErrUnauthenticated
	}
	sum := sha256.Sum256([]byte(token))
	p, err := cp.store.ProbeByHash(ctx, sum[:])
	if errors.Is(err, state.ErrNotFound) {
		return p, ErrUnauthenticated
	}
	return p, err
}

// ProbeExchange records a probe's results and returns its checks. address is
// where it called from.
func (cp *ControlPlane) ProbeExchange(ctx context.Context, p state.Probe, address string, results []uptime.Result) ([]uptime.Check, error) {
	if err := cp.store.TouchProbe(ctx, p.ID, address, cp.now()); err != nil {
		return nil, err
	}
	return cp.exchangeUptime(ctx, "probe:"+p.ID, "", results)
}

// ErrUnauthenticated means the caller's token is not valid.
var ErrUnauthenticated = errors.New("unauthenticated")

// locationNames names each place: a server's host name or a probe's name.
func (cp *ControlPlane) locationNames(ctx context.Context) map[string]string {
	names := map[string]string{}
	if nodes, err := cp.store.ListNodes(ctx); err == nil {
		for _, n := range nodes {
			names["node:"+n.ID] = "server " + cmp.Or(n.Hostname, n.ID)
		}
	}
	if probes, err := cp.store.ListProbes(ctx); err == nil {
		for _, p := range probes {
			names["probe:"+p.ID] = "probe " + p.Name
		}
	}
	return names
}

// Verdicts.

func byLocation(results []state.UptimeResult) map[string][]state.UptimeResult {
	out := map[string][]state.UptimeResult{}
	for _, r := range results {
		out[r.Location] = append(out[r.Location], r)
	}
	for _, rs := range out {
		slices.SortStableFunc(rs, func(a, b state.UptimeResult) int { return a.At.Compare(b.At) })
	}
	return out
}

// failing reports whether a place's last two runs both failed.
func failing(rs []state.UptimeResult) bool {
	n := len(rs)
	return n >= 2 && !rs[n-1].OK && !rs[n-2].OK
}

// verdict decides a check's status from its recent results: down when most
// places that ran it lately failed twice in a row, up when they did not,
// unknown when none ran it lately.
func verdict(c state.UptimeCheck, results []state.UptimeResult, now time.Time) state.UptimeVerdict {
	fresh := now.Add(-3 * time.Duration(max(c.Interval, 30)) * time.Second)
	var places, down int
	var latest, latestFail *state.UptimeResult
	for _, rs := range byLocation(results) {
		last := rs[len(rs)-1]
		if last.At.Before(fresh) {
			continue
		}
		places++
		if latest == nil || last.At.After(latest.At) {
			latest = &last
		}
		if failing(rs) {
			down++
			if latestFail == nil || last.At.After(latestFail.At) {
				latestFail = &last
			}
		}
	}
	v := state.UptimeVerdict{Status: state.UptimeUnknown}
	if places == 0 {
		return v
	}
	v.At, v.LatencyMS, v.Error = latest.At, latest.LatencyMS, latest.Error
	if 2*down > places {
		v.Status = state.UptimeDown
		v.Error = fmt.Sprintf("Failed from %d of %d places: %s", down, places, latestFail.Error)
	} else {
		v.Status = state.UptimeUp
	}
	return v
}

// maintenanceResolved ends the incident of a check whose service went into
// maintenance mode.
const maintenanceResolved = "Maintenance mode was turned on, so DokForge closed the incident."

// afterMaintenance is how long after maintenance mode is turned off a
// check's results are still ignored: the proxies take a moment to follow.
const afterMaintenance = 10 * time.Second

// maintainedHosts maps every domain of a service that has been in
// maintenance mode to that mode.
func maintainedHosts(services []state.Service) map[string]state.Maintenance {
	out := map[string]state.Maintenance{}
	for _, svc := range services {
		m := svc.Downtime()
		if !m.Enabled && m.EndedAt == nil {
			continue
		}
		for _, d := range svc.Domains {
			out[strings.ToLower(d.Host)] = m
		}
	}
	return out
}

// maintenanceOf is the maintenance mode of the service behind a check: the
// one whose domain it asks for.
func maintenanceOf(hosts map[string]state.Maintenance, c state.UptimeCheck) state.Maintenance {
	host := c.Domain
	if host == "" {
		if u, err := url.Parse(c.Target); err == nil && u.Host != "" {
			host = u.Hostname()
		} else if h, _, err := net.SplitHostPort(c.Target); err == nil && c.Kind == uptime.KindTCP {
			// A port of its own, published past the proxy, still works.
			if _, port, _ := net.SplitHostPort(c.Target); port == "80" || port == "443" {
				host = h
			}
		}
	}
	return hosts[strings.ToLower(host)]
}

// sinceMaintenance drops the results from before maintenance mode was last
// turned off: they are of the maintenance page.
func sinceMaintenance(results []state.UptimeResult, m state.Maintenance) []state.UptimeResult {
	if m.EndedAt == nil {
		return results
	}
	from := m.EndedAt.Add(afterMaintenance)
	return slices.DeleteFunc(slices.Clone(results), func(r state.UptimeResult) bool { return r.At.Before(from) })
}

// EvaluateUptime decides every check's status, records how long each was
// up or down, and opens or resolves incidents.
func (cp *ControlPlane) EvaluateUptime(ctx context.Context) error {
	now := cp.now()
	cp.uptime.mu.Lock()
	syncDomains := cp.uptime.lastSync.IsZero() || now.Sub(cp.uptime.lastSync) >= UptimeSyncEvery
	elapsed := time.Duration(0)
	if !cp.uptime.lastEval.IsZero() {
		elapsed = min(now.Sub(cp.uptime.lastEval), 2*UptimeInterval)
	}
	cp.uptime.lastEval = now
	cp.uptime.mu.Unlock()
	if syncDomains {
		if err := cp.SyncDomainChecks(ctx); err != nil {
			return err
		}
	}
	checks, err := cp.store.ListUptimeChecks(ctx)
	if err != nil {
		return err
	}
	longest := 60
	for _, c := range checks {
		longest = max(longest, c.Interval)
	}
	results, err := cp.store.UptimeResultsSince(ctx, 0, now.Add(-3*time.Duration(longest)*time.Second))
	if err != nil {
		return err
	}
	byCheck := map[int64][]state.UptimeResult{}
	for _, r := range results {
		byCheck[r.CheckID] = append(byCheck[r.CheckID], r)
	}
	services, err := cp.store.ListServices(ctx, "", "")
	if err != nil {
		return err
	}
	maintained := maintainedHosts(services)
	verdicts := map[int64]state.UptimeVerdict{}
	changed := false
	for _, c := range checks {
		v := state.UptimeVerdict{Status: state.UptimeUnknown}
		switch m := maintenanceOf(maintained, c); {
		case c.Enabled && m.Enabled:
			v = state.UptimeVerdict{Status: state.UptimeMaintenance}
		case c.Enabled:
			v = verdict(c, sinceMaintenance(byCheck[c.ID], m), now)
		}
		verdicts[c.ID] = v
		if v.Status == c.Status {
			continue
		}
		changed = true
		switch {
		case v.Status == state.UptimeDown:
			cp.openAutoIncident(ctx, c, v, now)
		case v.Status == state.UptimeMaintenance:
			// Planned: it is not down, and not yet known to work.
			cp.resolveAutoIncident(ctx, c, maintenanceResolved)
		// An edit sets a check's status to unknown, so an incident may be
		// open while it is unknown.
		case c.Status == state.UptimeDown || v.Status == state.UptimeUp:
			msg := "DokForge's checks pass again."
			if c.Status == state.UptimeDown && c.StatusSince != nil {
				msg = fmt.Sprintf("Recovered after %s. DokForge's checks pass again.", durationText(now.Sub(*c.StatusSince)))
			}
			if v.Status == state.UptimeUnknown {
				msg = "No place has run the check lately, so DokForge closed the incident."
			}
			cp.resolveAutoIncident(ctx, c, msg)
		}
	}
	if err := cp.store.SetUptimeVerdicts(ctx, verdicts, elapsed, now); err != nil {
		return err
	}
	if changed {
		cp.events.Publish(Event{Kind: EventUptime})
		select {
		case cp.alertNow <- struct{}{}:
		default:
		}
	}
	return nil
}

// SyncDomainChecks gives every domain its check and removes the checks of
// domains that are gone.
func (cp *ControlPlane) SyncDomainChecks(ctx context.Context) error {
	added, removed, err := cp.store.SyncDomainChecks(ctx, cp.now())
	if err != nil {
		return err
	}
	cp.uptime.mu.Lock()
	cp.uptime.lastSync = cp.now()
	cp.uptime.mu.Unlock()
	if added+removed > 0 {
		cp.uptimeChanged("")
	}
	return nil
}

func (cp *ControlPlane) openAutoIncident(ctx context.Context, c state.UptimeCheck, v state.UptimeVerdict, now time.Time) {
	_, _, err := cp.store.OpenIncident(ctx, state.Incident{CheckID: c.ID, Title: c.Name + " is down", Status: state.IncidentInvestigating,
		Impact: state.ImpactMajor, Auto: true, StartedAt: now},
		state.IncidentUpdate{Message: "DokForge's uptime checks found it down. " + v.Error, By: "DokForge"})
	if err != nil {
		cp.log.Error("open incident", "check", c.ID, "err", err)
	}
}

func (cp *ControlPlane) resolveAutoIncident(ctx context.Context, c state.UptimeCheck, msg string) {
	in, err := cp.store.OpenAutoIncident(ctx, c.ID)
	if err != nil {
		return
	}
	if _, err := cp.store.UpdateIncident(ctx, in.ID, state.IncidentUpdate{Status: state.IncidentResolved, Message: msg, By: "DokForge", CreatedAt: cp.now()}); err != nil {
		cp.log.Error("resolve incident", "incident", in.ID, "err", err)
	}
}

func durationText(d time.Duration) string {
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%d seconds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%d minutes", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%.1f hours", d.Hours())
	}
	return fmt.Sprintf("%d days", int(d.Hours()/24))
}

// uptimeShares is the share of time up over 1, 7, 30 and 90 days.
func uptimeShares(days []state.UptimeDay, now time.Time) map[string]float64 {
	out := map[string]float64{}
	today := now.UTC().Truncate(24 * time.Hour)
	for _, span := range []int{1, 7, 30, 90} {
		since := today.AddDate(0, 0, -span+1)
		var up, total int
		for _, d := range days {
			if !d.Day.Before(since) {
				up += d.UpSeconds
				total += d.UpSeconds + d.DownSeconds
			}
		}
		share := -1.0
		if total > 0 {
			share = float64(up) / float64(total)
		}
		out[strconv.Itoa(span)+"d"] = share
	}
	return out
}

// uptimeConditions adds the uptime rules' alerts.
func (cp *ControlPlane) uptimeConditions(ctx context.Context, now time.Time, book ruleBook,
	lasted func(rule, key string, d time.Duration) bool, add func(state.Alert)) error {
	checks, err := cp.store.ListUptimeChecks(ctx)
	if err != nil {
		return err
	}
	services, err := cp.store.ListServices(ctx, "", "")
	if err != nil {
		return err
	}
	maintained := maintainedHosts(services)
	for _, c := range checks {
		if !c.Enabled {
			continue
		}
		// The verdict may not have caught up with the switch yet.
		if maintenanceOf(maintained, c).Enabled {
			c.Status = state.UptimeMaintenance
		}
		a := state.Alert{Key: "check|" + strconv.FormatInt(c.ID, 10), Subject: c.Name, Project: c.Project,
			Environment: c.Environment, Service: c.Service}
		if c.Status == state.UptimeDown && lasted(RuleUptimeDown, a.Key, book.rule(RuleUptimeDown, c.Project).wait()) {
			a.Rule = RuleUptimeDown
			a.Message = fmt.Sprintf("%s is down. %s", c.Target, c.LastError)
			add(a)
		}
		warn := time.Duration(book.rule(RuleCertExpiring, c.Project).number()) * 24 * time.Hour
		if e := c.CertExpiresAt; e != nil && c.Kind != uptime.KindTCP && e.Sub(now) < warn {
			a.Rule = RuleCertExpiring
			a.Message = fmt.Sprintf("The TLS certificate of %s expires %s.", c.Target, e.UTC().Format("2 January 2006 15:04 MST"))
			if e.Before(now) {
				a.Message = fmt.Sprintf("The TLS certificate of %s expired %s.", c.Target, e.UTC().Format("2 January 2006 15:04 MST"))
			}
			add(a)
		}
	}
	return nil
}
