package controlplane

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/Disdemon/Slipway/internal/state"
)

// Status pages and incidents: see docs/adr/0041-uptime.md.

var accentRe = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)

func netipFrom(ip net.IP) (netip.Addr, bool) { return netip.AddrFromSlice(ip) }

// checkPage validates a status page.
func (cp *ControlPlane) checkPage(ctx context.Context, p *state.StatusPage) error {
	p.Slug = strings.ToLower(strings.TrimSpace(p.Slug))
	p.Title = strings.TrimSpace(p.Title)
	p.Domain = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(p.Domain), "."))
	p.LogoURL = strings.TrimSpace(p.LogoURL)
	switch {
	case !slugRe.MatchString(p.Slug):
		return errors.New("the page's address is lowercase letters, digits and dashes, such as acme")
	case p.Title == "" || len(p.Title) > 100:
		return errors.New("a status page has a title of at most 100 characters")
	case len(p.Description) > 1000:
		return errors.New("the description is at most 1000 characters")
	case p.Accent != "" && !accentRe.MatchString(p.Accent):
		return errors.New("the accent is a colour such as #0d9488")
	}
	if p.LogoURL != "" {
		u, err := url.Parse(p.LogoURL)
		if err != nil || u.Scheme != "https" || u.Host == "" || len(p.LogoURL) > 1000 {
			return errors.New("the logo is an https:// URL")
		}
	}
	if p.Domain != "" {
		if err := state.ValidateDomain(p.Domain); err != nil {
			return err
		}
		if host := cp.dashboardHost(); host != "" && strings.EqualFold(host, p.Domain) {
			return fmt.Errorf("%s is the dashboard's own domain", p.Domain)
		}
	}
	if len(p.Groups) > 20 {
		return errors.New("a page has at most 20 groups")
	}
	checks, err := cp.store.ListUptimeChecks(ctx)
	if err != nil {
		return err
	}
	exists := map[int64]state.UptimeCheck{}
	for _, c := range checks {
		exists[c.ID] = c
	}
	seen := map[int64]bool{}
	for gi := range p.Groups {
		g := &p.Groups[gi]
		g.Name = strings.TrimSpace(g.Name)
		if len(g.Name) > 100 || len(g.Components) > 50 {
			return errors.New("a group has a name of at most 100 characters and at most 50 components")
		}
		for ci := range g.Components {
			c := &g.Components[ci]
			chk, ok := exists[c.CheckID]
			if !ok {
				return fmt.Errorf("there is no uptime check #%d", c.CheckID)
			}
			if seen[c.CheckID] {
				return fmt.Errorf("check #%d is on the page twice", c.CheckID)
			}
			seen[c.CheckID] = true
			c.Name = strings.TrimSpace(c.Name)
			if c.Name == "" {
				c.Name = chk.Name
			}
			if len(c.Name) > 100 {
				return errors.New("a component's name is at most 100 characters")
			}
		}
	}
	if p.Groups == nil {
		p.Groups = []state.StatusGroup{}
	}
	return nil
}

// ListStatusPages lists the status pages.
func (cp *ControlPlane) ListStatusPages(ctx context.Context) ([]state.StatusPage, error) {
	return cp.store.ListStatusPages(ctx)
}

// SaveStatusPage creates (ID 0) or replaces a status page. A new or
// changed domain is routed by the dashboard's server, which gets a
// certificate for it.
func (cp *ControlPlane) SaveStatusPage(ctx context.Context, p state.StatusPage) (state.StatusPage, error) {
	if err := cp.checkPage(ctx, &p); err != nil {
		return p, &invalidArgError{err}
	}
	var before string
	if p.ID != 0 {
		old, err := cp.store.GetStatusPage(ctx, p.ID, "", "")
		if err != nil {
			return p, err
		}
		before = old.Domain
	}
	saved, err := cp.store.SaveStatusPage(ctx, p, cp.now())
	if err != nil {
		return saved, storeErr(err)
	}
	if saved.Domain != before {
		cp.routeStatusDomains(ctx)
	}
	cp.events.Publish(Event{Kind: EventUptime})
	return saved, nil
}

// DeleteStatusPage removes a status page.
func (cp *ControlPlane) DeleteStatusPage(ctx context.Context, id int64) error {
	p, err := cp.store.GetStatusPage(ctx, id, "", "")
	if err != nil {
		return err
	}
	if err := cp.store.DeleteStatusPage(ctx, id); err != nil {
		return err
	}
	if p.Domain != "" {
		cp.routeStatusDomains(ctx)
	}
	cp.events.Publish(Event{Kind: EventUptime})
	return nil
}

// routeStatusDomains tells every node the status pages' domains changed.
func (cp *ControlPlane) routeStatusDomains(ctx context.Context) {
	ids, err := cp.store.BumpAllGenerations(ctx)
	if err != nil {
		cp.log.Error("route status page domains", "err", err)
		return
	}
	cp.notify(state.Change{Nodes: ids})
}

// statusDomainTaken reports whether a service may not take host because a
// status page has it.
func (cp *ControlPlane) statusDomainTaken(ctx context.Context, host string) bool {
	domains, err := cp.store.StatusDomains(ctx)
	return err == nil && slices.ContainsFunc(domains, func(d string) bool { return strings.EqualFold(d, host) })
}

// StatusView is what a public status page shows.
type StatusView struct {
	Page state.StatusPage `json:"page"`
	// Overall is operational, degraded, outage or maintenance.
	Overall   string            `json:"overall"`
	Groups    []StatusGroupView `json:"groups"`
	Active    []state.Incident  `json:"active_incidents"`
	Past      []state.Incident  `json:"past_incidents"`
	UpdatedAt time.Time         `json:"updated_at"`
}

// StatusGroupView is a group as the page shows it.
type StatusGroupView struct {
	Name       string                `json:"name"`
	Components []StatusComponentView `json:"components"`
}

// StatusComponentView is a component with its status and days.
type StatusComponentView struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	// Uptime over the days shown; -1 without data.
	Uptime float64     `json:"uptime"`
	Days   []StatusDay `json:"days"`
}

// StatusDay is one bar: the share of the day up, or -1 without data.
type StatusDay struct {
	Day         string  `json:"day"`
	Uptime      float64 `json:"uptime"`
	DownMinutes int     `json:"down_minutes"`
}

// PublicStatusPage finds a page by slug or domain.
func (cp *ControlPlane) PublicStatusPage(ctx context.Context, slug, domain string) (state.StatusPage, error) {
	if slug == "" && domain == "" {
		return state.StatusPage{}, ErrNotFound
	}
	p, err := cp.store.GetStatusPage(ctx, 0, slug, strings.ToLower(domain))
	if errors.Is(err, state.ErrNotFound) {
		return p, ErrNotFound
	}
	return p, err
}

// StatusPageView builds what a page shows. Check names, targets and errors
// never appear: only the names the page gives its components.
func (cp *ControlPlane) StatusPageView(ctx context.Context, p state.StatusPage) (StatusView, error) {
	now := cp.now()
	v := StatusView{Page: p, Overall: "operational", Groups: []StatusGroupView{}, Active: []state.Incident{}, Past: []state.Incident{}, UpdatedAt: now}
	ids := p.CheckIDs()
	checks, err := cp.store.ListUptimeChecks(ctx)
	if err != nil {
		return v, err
	}
	byID := map[int64]state.UptimeCheck{}
	for _, c := range checks {
		byID[c.ID] = c
	}
	today := now.UTC().Truncate(24 * time.Hour)
	first := today.AddDate(0, 0, -StatusPageDays+1)
	days, err := cp.store.UptimeDays(ctx, ids, first)
	if err != nil {
		return v, err
	}
	dayOf := map[int64]map[string]state.UptimeDay{}
	for _, d := range days {
		if dayOf[d.CheckID] == nil {
			dayOf[d.CheckID] = map[string]state.UptimeDay{}
		}
		dayOf[d.CheckID][d.Day.UTC().Format(time.DateOnly)] = d
	}
	names := map[int64]string{}
	var up, down, planned int
	for _, g := range p.Groups {
		gv := StatusGroupView{Name: g.Name, Components: []StatusComponentView{}}
		for _, comp := range g.Components {
			names[comp.CheckID] = comp.Name
			c := byID[comp.CheckID]
			st := c.Status
			if !c.Enabled {
				st = state.UptimeUnknown
			}
			switch st {
			case state.UptimeUp:
				up++
			case state.UptimeDown:
				down++
			case state.UptimeMaintenance:
				planned++
			}
			cv := StatusComponentView{Name: comp.Name, Status: st, Uptime: -1, Days: make([]StatusDay, 0, StatusPageDays)}
			var upSecs, total int
			for i := range StatusPageDays {
				day := first.AddDate(0, 0, i).Format(time.DateOnly)
				d, ok := dayOf[comp.CheckID][day]
				sd := StatusDay{Day: day, Uptime: -1}
				if ok && d.UpSeconds+d.DownSeconds > 0 {
					sd.Uptime = float64(d.UpSeconds) / float64(d.UpSeconds+d.DownSeconds)
					sd.DownMinutes = d.DownSeconds / 60
					upSecs += d.UpSeconds
					total += d.UpSeconds + d.DownSeconds
				}
				cv.Days = append(cv.Days, sd)
			}
			if total > 0 {
				cv.Uptime = float64(upSecs) / float64(total)
			}
			gv.Components = append(gv.Components, cv)
		}
		v.Groups = append(v.Groups, gv)
	}
	incidents, err := cp.store.ListIncidents(ctx, state.IncidentFilter{CheckIDs: ids, PageID: p.ID, Since: now.Add(-IncidentHistory), Limit: 50})
	if err != nil {
		return v, err
	}
	maintenance := false
	for _, in := range incidents {
		if in.Auto {
			// Name it as the page does, not as the check is named.
			in.Title = names[in.CheckID] + " is down"
			for i := range in.Updates {
				if in.Updates[i].By == "Slipway" {
					in.Updates[i].Message = publicAutoMessage(in.Updates[i])
				}
			}
		}
		if in.ResolvedAt == nil {
			v.Active = append(v.Active, in)
			maintenance = maintenance || in.Impact == state.ImpactMaintenance
		} else {
			v.Past = append(v.Past, in)
		}
	}
	switch {
	case down > 0 && up == 0:
		v.Overall = "outage"
	case down > 0:
		v.Overall = "degraded"
	case maintenance || planned > 0:
		v.Overall = "maintenance"
	case len(v.Active) > 0:
		v.Overall = "degraded"
	}
	return v, nil
}

// publicAutoMessage leaves out what the check found (addresses, errors),
// which is for the team, not the public.
func publicAutoMessage(u state.IncidentUpdate) string {
	if u.Status == state.IncidentResolved {
		if u.Message == maintenanceResolved {
			return "Closed for planned maintenance."
		}
		if i := strings.Index(u.Message, "."); strings.HasPrefix(u.Message, "Recovered after") && i > 0 {
			return u.Message[:i+1] + " It is working again."
		}
		return "It is working again."
	}
	return "Our monitoring found it unavailable. We are looking into it."
}

// Incidents.

// IncidentRequest opens an incident on a page, or posts an update.
type IncidentRequest struct {
	Title   string `json:"title,omitempty"`
	Status  string `json:"status"`
	Impact  string `json:"impact,omitempty"`
	Message string `json:"message"`
	By      string `json:"-"`
}

func checkIncident(r *IncidentRequest, opening bool) error {
	r.Title, r.Message = strings.TrimSpace(r.Title), strings.TrimSpace(r.Message)
	if r.Status == "" {
		r.Status = state.IncidentInvestigating
	}
	if !slices.Contains([]string{state.IncidentInvestigating, state.IncidentIdentified, state.IncidentMonitoring, state.IncidentResolved}, r.Status) {
		return errors.New("status is investigating, identified, monitoring or resolved")
	}
	if r.Message == "" || len(r.Message) > 4000 {
		return errors.New("an update has a message of at most 4000 characters")
	}
	if !opening {
		return nil
	}
	if r.Impact == "" {
		r.Impact = state.ImpactMajor
	}
	switch {
	case r.Title == "" || len(r.Title) > 200:
		return errors.New("an incident has a title of at most 200 characters")
	case !slices.Contains([]string{state.ImpactMinor, state.ImpactMajor, state.ImpactMaintenance}, r.Impact):
		return errors.New("impact is minor, major or maintenance")
	case r.Status == state.IncidentResolved:
		return errors.New("an incident opens unresolved")
	}
	return nil
}

// OpenIncident writes an incident on a status page.
func (cp *ControlPlane) OpenIncident(ctx context.Context, pageID int64, r IncidentRequest) (state.Incident, error) {
	if err := checkIncident(&r, true); err != nil {
		return state.Incident{}, &invalidArgError{err}
	}
	if _, err := cp.store.GetStatusPage(ctx, pageID, "", ""); err != nil {
		return state.Incident{}, err
	}
	in, _, err := cp.store.OpenIncident(ctx, state.Incident{PageID: pageID, Title: r.Title, Status: r.Status, Impact: r.Impact, StartedAt: cp.now()},
		state.IncidentUpdate{Message: r.Message, By: r.By})
	if err != nil {
		return in, storeErr(err)
	}
	cp.events.Publish(Event{Kind: EventUptime})
	return in, nil
}

// UpdateIncident posts an update to an incident; status resolved closes
// it.
func (cp *ControlPlane) UpdateIncident(ctx context.Context, id int64, r IncidentRequest) (state.Incident, error) {
	if err := checkIncident(&r, false); err != nil {
		return state.Incident{}, &invalidArgError{err}
	}
	in, err := cp.store.UpdateIncident(ctx, id, state.IncidentUpdate{Status: r.Status, Message: r.Message, By: r.By, CreatedAt: cp.now()})
	if err != nil {
		return in, storeErr(err)
	}
	cp.events.Publish(Event{Kind: EventUptime})
	return in, nil
}

// ListIncidents lists open incidents and those of the last 90 days.
func (cp *ControlPlane) ListIncidents(ctx context.Context) ([]state.Incident, error) {
	return cp.store.ListIncidents(ctx, state.IncidentFilter{All: true, Since: cp.now().Add(-state.UptimeDaysRetention), Limit: 200})
}

// StatusDomains lists the status pages' domains.
func (cp *ControlPlane) StatusDomains(ctx context.Context) ([]string, error) {
	return cp.store.StatusDomains(ctx)
}
