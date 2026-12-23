package proxy

import (
	"cmp"
	"html"
	"io"
	"net/http"
	"strconv"
	"strings"
)

// What a maintenance page says when its service's owner sets nothing, and
// when browsers and crawlers are told to come back.
const (
	defaultTitle      = "Down for maintenance"
	defaultMessage    = "We're making some changes and will be back shortly."
	defaultRetryAfter = 600
)

// maintenancePage is the response of a domain in maintenance mode. The page
// is part of the proxy's configuration, so it is served while the service's
// containers are down, and needs nothing else to be up.
func maintenancePage(m *Maintenance) map[string]any {
	body := page(cmp.Or(m.Title, defaultTitle), cmp.Or(m.Message, defaultMessage), "")
	return map[string]any{
		"handler":     "static_response",
		"status_code": 503,
		"headers": map[string]any{
			"Content-Type":  []string{"text/html; charset=utf-8"},
			"Cache-Control": []string{"no-store"},
			"Retry-After":   []string{strconv.Itoa(cmp.Or(m.RetryAfter, defaultRetryAfter))},
		},
		"body": literal(body),
	}
}

// page fills in maintenanceHTML; head is added to its head as it is.
func page(title, message, head string) string {
	return strings.NewReplacer("{{title}}", html.EscapeString(title), "{{message}}", html.EscapeString(message),
		"{{head}}", head).Replace(maintenanceHTML)
}

// WriteWakingPage answers a browser whose app takes a while to wake. The page
// loads itself again, and then waits for the app once more.
func WriteWakingPage(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Retry-After", "2")
	w.WriteHeader(http.StatusServiceUnavailable)
	_, _ = io.WriteString(w, page("Waking up", "Nobody was here for a while, so this app went to sleep. It is starting now, and this page opens by itself when it is ready.",
		`<meta http-equiv="refresh" content="1">`+"\n"))
}

// maintenanceHTML has Slipway's look (docs/adr/0047-look.md): harbour teal on
// teal-tinted neutrals, light or dark as the reader's system is. It loads
// nothing.
const maintenanceHTML = `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="robots" content="noindex">
<meta name="color-scheme" content="light dark">
<title>{{title}}</title>
{{head}}<style>
:root{--bg:#fafafa;--card:#fff;--line:#e4e4e7;--text:#18181b;--muted:#5d5d66;--accent:#0f766e}
@media (prefers-color-scheme:dark){:root{--bg:#0a0a0b;--card:#131315;--line:#27272b;--text:#ededef;--muted:#a1a1aa;--accent:#14b8a6}}
*{box-sizing:border-box}
body{margin:0;min-height:100vh;display:flex;align-items:center;justify-content:center;padding:24px;background:var(--bg);color:var(--text);font:16px/1.6 system-ui,-apple-system,"Segoe UI",sans-serif}
main{width:100%;max-width:30rem;background:var(--card);border:1px solid var(--line);border-top:3px solid var(--accent);border-radius:14px;padding:36px 32px;text-align:center}
svg{width:44px;height:44px;margin-bottom:16px;color:var(--accent)}
h1{margin:0 0 8px;font-size:1.35rem;line-height:1.3;overflow-wrap:anywhere}
p{margin:0;color:var(--muted);white-space:pre-line;overflow-wrap:anywhere}
</style>
</head>
<body>
<main>
<svg viewBox="0 0 64 64" fill="none" aria-hidden="true"><path d="M10 44C27 45 42 36 53 12c3 25-10 38-33 39z" fill="currentColor"/><path d="M10 53.5h20M16 58.5h12" stroke="currentColor" stroke-width="3" stroke-linecap="round" opacity=".6"/></svg>
<h1>{{title}}</h1>
<p>{{message}}</p>
</main>
</body>
</html>
`
