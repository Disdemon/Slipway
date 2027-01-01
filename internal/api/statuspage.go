package api

import (
	"context"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Disdemon/DokForge/internal/controlplane"
	"github.com/Disdemon/DokForge/internal/state"
)

// Public status pages (ADR-041): served at /status/{slug} on the
// dashboard's address, and at "/" on the page's own domain, which the
// dashboard's server routes to dokd. They are plain HTML that refreshes
// itself, with no script, and a JSON copy at status.json.

// statusDomains caches the pages' domains, so the dashboard's requests do
// not look them up every time.
type statusDomains struct {
	mu      sync.Mutex
	at      time.Time
	domains []string
	// asking is closed when the look-up under way ends; nil without one.
	asking chan struct{}
}

// statusAsk is how long a look-up may take. Every request waits for it, so a
// busy database must not hold up the dashboard for longer.
var statusAsk = 2 * time.Second

func (d *statusDomains) has(ctx context.Context, cp ControlPlane, host string) bool {
	d.mu.Lock()
	asking, stale := d.asking, time.Since(d.at) > 15*time.Second
	if asking == nil && stale {
		d.asking = make(chan struct{})
	}
	d.mu.Unlock()
	// Not by the old list meanwhile: it may be a day old, and lack a page's
	// new domain.
	switch {
	case asking != nil:
		<-asking
	case stale:
		d.ask(ctx, cp)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Contains(d.domains, host)
}

// ask looks the domains up, for all who wait. Without an answer the old ones
// stay, and are not asked for again at once; the first time there are none to
// go by.
func (d *statusDomains) ask(ctx context.Context, cp ControlPlane) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), statusAsk)
	defer cancel()
	var list []string
	err := errors.New("no answer")
	defer func() {
		d.mu.Lock()
		defer d.mu.Unlock()
		if err == nil {
			d.domains = list
		}
		if err == nil || !d.at.IsZero() {
			d.at = time.Now()
		}
		close(d.asking)
		d.asking = nil
	}()
	list, err = cp.StatusDomains(ctx)
}

// statusHosts serves status pages at their own domains. Every other path
// there is not found: a status page's domain never reaches the dashboard
// or the API.
func (s *server) statusHosts(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := strings.ToLower(r.Host)
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
		if host == "" || net.ParseIP(host) != nil || !s.domains.has(r.Context(), s.cp, host) {
			next.ServeHTTP(w, r)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		switch r.URL.Path {
		case "/":
			s.renderStatusPage(w, r, "", host, false)
		case "/status.json":
			s.renderStatusPage(w, r, "", host, true)
		default:
			http.NotFound(w, r)
		}
	})
}

// StatusHosts serves status pages at their own domains in front of next,
// which never sees those domains: for handlers mounted beside the API, such
// as /mcp.
func StatusHosts(cp ControlPlane, log *slog.Logger, next http.Handler) http.Handler {
	s := &server{cp: cp, log: log}
	return s.statusHosts(next)
}

func (s *server) statusPage(w http.ResponseWriter, r *http.Request) {
	s.renderStatusPage(w, r, r.PathValue("slug"), "", strings.HasSuffix(r.URL.Path, "/status.json"))
}

func (s *server) renderStatusPage(w http.ResponseWriter, r *http.Request, slug, domain string, asJSON bool) {
	page, err := s.cp.PublicStatusPage(r.Context(), slug, domain)
	if errors.Is(err, controlplane.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.log.Error("status page", "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	view, err := s.cp.StatusPageView(r.Context(), page)
	if err != nil {
		s.log.Error("status page", "page", page.ID, "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Cache-Control", "public, max-age=30")
	if asJSON {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		writeJSON(w, http.StatusOK, view)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; img-src https: data:; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
	jsonPath := "/status.json"
	if slug != "" {
		jsonPath = "/status/" + page.Slug + "/status.json"
	}
	if err := statusTemplate.Execute(w, statusData{StatusView: view, Accent: cmpOr(page.Accent, "#71717a"), JSONPath: jsonPath}); err != nil {
		s.log.Warn("status page", "err", err)
	}
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

type statusData struct {
	controlplane.StatusView
	Accent   string
	JSONPath string
}

var overallText = map[string]string{
	"operational": "All systems operational",
	"degraded":    "Some systems are having problems",
	"outage":      "Major outage",
	"maintenance": "Maintenance in progress",
}

var statusTemplate = template.Must(template.New("status").Funcs(template.FuncMap{
	"overall": func(s string) string { return overallText[s] },
	"pct": func(f float64) string {
		if f < 0 {
			return "no data"
		}
		return fmt.Sprintf("%.2f%%", 100*f)
	},
	"bar": func(d controlplane.StatusDay) string {
		switch {
		case d.Uptime < 0:
			return "none"
		case d.Uptime >= 0.999:
			return "up"
		case d.Uptime >= 0.95:
			return "partial"
		}
		return "down"
	},
	"daytip": func(d controlplane.StatusDay) string {
		day, _ := time.Parse(time.DateOnly, d.Day)
		label := day.Format("2 Jan 2006")
		switch {
		case d.Uptime < 0:
			return label + ": no data"
		case d.DownMinutes > 0:
			return fmt.Sprintf("%s: %.2f%% up, down %d min", label, 100*d.Uptime, d.DownMinutes)
		}
		return fmt.Sprintf("%s: %.2f%% up", label, 100*d.Uptime)
	},
	"state": func(s string) string {
		switch s {
		case state.UptimeUp:
			return "Operational"
		case state.UptimeDown:
			return "Down"
		case state.UptimeMaintenance:
			return "Under maintenance"
		}
		return "No data"
	},
	"when":  func(t time.Time) string { return t.UTC().Format("2 Jan 2006, 15:04 UTC") },
	"title": func(s string) string { return strings.ToUpper(s[:1]) + s[1:] },
	"ago": func(t *time.Time, from time.Time) string {
		if t == nil {
			return ""
		}
		d := t.Sub(from)
		if d < time.Hour {
			return fmt.Sprintf("%d min", max(1, int(d.Minutes())))
		}
		return fmt.Sprintf("%.1f h", d.Hours())
	},
}).Parse(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta http-equiv="refresh" content="60">
<title>{{.Page.Title}} status</title>
{{if .Page.Description}}<meta name="description" content="{{.Page.Description}}">{{end}}
<style>
:root{--accent:{{.Accent}};--bg:#fafafa;--card:#fff;--line:#e4e4e7;--text:#18181b;--muted:#5d5d66;--up:#16a34a;--partial:#f59e0b;--down:#dc2626;--none:#d4d4d8}
@media (prefers-color-scheme:dark){:root{--bg:#0a0a0b;--card:#131315;--line:#27272b;--text:#ededef;--muted:#a1a1aa;--none:#3a3a40}}
*{box-sizing:border-box}body{margin:0;background:var(--bg);color:var(--text);font:15px/1.5 system-ui,-apple-system,"Segoe UI",sans-serif}
main{max-width:820px;margin:0 auto;padding:40px 20px 64px}
header{display:flex;align-items:center;gap:12px;margin-bottom:28px}header img{height:36px;max-width:160px;object-fit:contain}
h1{font-size:22px;margin:0;font-weight:650;letter-spacing:-.01em}.desc{color:var(--muted);margin:-16px 0 24px}
.banner{border-radius:12px;padding:16px 20px;font-weight:600;color:#fff;margin-bottom:28px;background:var(--up)}
.banner.degraded{background:var(--partial)}.banner.outage{background:var(--down)}.banner.maintenance{background:var(--accent)}
.card{background:var(--card);border:1px solid var(--line);border-radius:12px;margin-bottom:20px;overflow:hidden}
.card h2{font-size:13px;text-transform:uppercase;letter-spacing:.06em;color:var(--muted);margin:0;padding:14px 20px;border-bottom:1px solid var(--line)}
.comp{padding:16px 20px;border-bottom:1px solid var(--line)}.comp:last-child{border-bottom:0}
.row{display:flex;justify-content:space-between;gap:12px;align-items:baseline}.name{font-weight:550}
.st{font-size:13px;font-weight:600}.st.up{color:var(--up)}.st.down{color:var(--down)}.st.unknown{color:var(--muted)}.st.maintenance{color:var(--accent)}
.bars{display:flex;gap:2px;height:30px;margin:10px 0 6px}.bars span{flex:1;border-radius:2px;background:var(--none)}
.bars .up{background:var(--up)}.bars .partial{background:var(--partial)}.bars .down{background:var(--down)}
.scale{display:flex;justify-content:space-between;font-size:12px;color:var(--muted)}
.inc{padding:16px 20px;border-bottom:1px solid var(--line)}.inc:last-child{border-bottom:0}.inc h3{margin:0 0 6px;font-size:15px}
.upd{margin:8px 0 0;font-size:14px}.upd b{font-weight:600}.upd time,.meta{color:var(--muted);font-size:12px}
.empty{padding:16px 20px;color:var(--muted)}footer{color:var(--muted);font-size:12px;text-align:center;margin-top:32px}
@media (max-width:560px){.bars span:nth-child(-n+60){display:none}.scale .far{display:none}}
</style>
</head>
<body><main>
<header>{{if .Page.LogoURL}}<img src="{{.Page.LogoURL}}" alt="">{{end}}<h1>{{.Page.Title}}</h1></header>
{{if .Page.Description}}<p class="desc">{{.Page.Description}}</p>{{end}}
<div class="banner {{.Overall}}" role="status">{{overall .Overall}}</div>
{{range .Active}}<section class="card"><h2>{{if eq .Impact "maintenance"}}Maintenance{{else}}Ongoing incident{{end}}</h2><div class="inc">
<h3>{{.Title}}</h3>{{range .Updates}}<p class="upd"><b>{{title .Status}}</b> — {{.Message}} <time>{{when .CreatedAt}}</time></p>{{end}}
</div></section>{{end}}
{{range .Groups}}<section class="card">{{if .Name}}<h2>{{.Name}}</h2>{{end}}
{{range .Components}}<div class="comp"><div class="row"><span class="name">{{.Name}}</span><span class="st {{.Status}}">{{state .Status}}</span></div>
<div class="bars" aria-hidden="true">{{range .Days}}<span class="{{bar .}}" title="{{daytip .}}"></span>{{end}}</div>
<div class="scale"><span><span class="far">90 days ago</span></span><span>{{pct .Uptime}} uptime</span><span>Today</span></div></div>
{{else}}<p class="empty">Nothing here yet.</p>{{end}}</section>{{end}}
<section class="card"><h2>Past incidents (14 days)</h2>
{{range .Past}}<div class="inc"><h3>{{.Title}}</h3><p class="meta">{{when .StartedAt}}{{with .ResolvedAt}} · resolved{{end}} {{if .ResolvedAt}}after {{ago .ResolvedAt .StartedAt}}{{end}}</p>
{{range .Updates}}<p class="upd"><b>{{title .Status}}</b> — {{.Message}} <time>{{when .CreatedAt}}</time></p>{{end}}</div>
{{else}}<p class="empty">No incidents in the last 14 days.</p>{{end}}</section>
<footer>Updated {{when .UpdatedAt}} · refreshes every minute · <a href="{{.JSONPath}}" style="color:inherit">JSON</a></footer>
</main></body></html>
`))
