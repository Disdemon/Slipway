package proxy

import (
	"github.com/Disdemon/DokForge/internal/sites"
	"github.com/Disdemon/DokForge/internal/workload"
)

// Site is a website the proxy serves itself, from files the agent keeps. See
// docs/adr/0121-sites-without-a-container.md.
type Site struct {
	// Dir is the website's directory inside the proxy container, laid out as
	// package sites does.
	Dir string
	// Fallback and Assets are workload.Site's.
	Fallback, Assets string
}

const (
	// revalidate lets browsers keep a page and has them ask each time
	// whether it is still the newest.
	revalidate = "no-cache"
	forever    = "public, max-age=31536000, immutable"
)

// A file whose name has a hash of its content, such as index-BwQ3pXyZ.js,
// never changes. In the same folder there may be others, such as
// logo-background.png, whose name only looks a little like it.
const (
	hashedName   = `[-.][A-Za-z0-9_]{8,}(\.[a-z0-9]+)+$`
	ordinaryName = `[-.]([A-Z]?[a-z_]{7,}|[0-9_]{8,})(\.[a-z0-9]+)+$`
)

const herePath = "{http.request.uri.path}"

// siteHandlers answer the requests to a website from its files.
func siteHandlers(s *Site) []any {
	now, before := s.Dir+"/"+sites.Current+"/"+sites.Files, s.Dir+"/"+sites.Previous+"/"+sites.Files
	file := func(root, try string) map[string]any {
		return map[string]any{"root": root, "try_files": []string{try}}
	}
	serve := func(root string, status int) map[string]any {
		h := map[string]any{"handler": "file_server", "root": root}
		if status != 0 {
			h["status_code"] = status
		}
		return h
	}
	cache := func(value string) map[string]any {
		return map[string]any{"handler": "headers", "response": map[string]any{"set": map[string][]string{"Cache-Control": {value}}}}
	}
	rewrite := func(to string) map[string]any { return map[string]any{"handler": "rewrite", "uri": to} }
	route := func(match map[string]any, handle ...any) map[string]any {
		return map[string]any{"match": []any{match}, "handle": handle, "terminal": true}
	}
	gone := map[string]any{"handle": []any{cache(revalidate), notFound("There is nothing at this address.\n")}}

	var routes []any
	if s.Assets != "" {
		under := []string{"/" + s.Assets + "/*"}
		// Whoever has a page of the version before still gets what it loads.
		for _, root := range []string{now, before} {
			routes = append(routes,
				route(map[string]any{"path": under, "file": file(root, herePath),
					"path_regexp": map[string]any{"pattern": hashedName},
					"not":         []any{map[string]any{"path_regexp": map[string]any{"pattern": ordinaryName}}, map[string]any{"path": []string{"*/"}}},
				}, cache(forever), serve(root, 0)),
				route(map[string]any{"path": under, "file": file(root, herePath), "not": []any{map[string]any{"path": []string{"*/"}}}},
					cache(revalidate), serve(root, 0)))
		}
	}
	routes = append(routes,
		route(map[string]any{"file": file(now, herePath), "not": []any{map[string]any{"path": []string{"*/"}}}},
			cache(revalidate), serve(now, 0)),
		route(map[string]any{"file": file(now, herePath+".html")},
			cache(revalidate), rewrite("{http.matchers.file.relative}"), serve(now, 0)),
		// Without a slash at its end the address gets one, so that what the
		// page names beside itself is found.
		route(map[string]any{"file": file(now, herePath+"/index.html")},
			cache(revalidate), serve(now, 0)))
	if s.Assets != "" {
		// A page in place of a missing script would only confuse a browser.
		routes = append(routes, route(map[string]any{"path": []string{"/" + s.Assets + "/*"}}, gone["handle"].([]any)...))
	}
	own := route(map[string]any{"file": file(now, "/404.html")}, cache(revalidate), rewrite("/404.html"), serve(now, 404))
	index := route(map[string]any{"file": file(now, "/index.html")}, cache(revalidate), rewrite("/index.html"), serve(now, 0))
	switch s.Fallback {
	case workload.SiteIndex:
		routes = append(routes, index)
	case workload.SiteEither:
		routes = append(routes, own, index)
	default:
		routes = append(routes, own)
	}
	return []any{
		map[string]any{"handler": "headers", "response": map[string]any{"set": map[string][]string{"X-Content-Type-Options": {"nosniff"}}}},
		map[string]any{"handler": "encode", "encodings": map[string]any{"zstd": map[string]any{}, "gzip": map[string]any{}}, "prefer": []string{"zstd", "gzip"}},
		subroute(append(routes, gone)...),
	}
}
