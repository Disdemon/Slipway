package proxy

import (
	"strings"
	"testing"
)

func TestTheRequestLogIsWrittenOnlyForServiceDomains(t *testing.T) {
	routes := []Route{
		{Domain: "shop.example.com", Upstream: "shop-web:80"},
		{Domain: "dok.example.com", Upstream: "dokd:8080", NoAccessLog: true},
	}
	raw, err := Config(routes, Options{AccessLog: "/run/dokforge/access.log"})
	if err != nil {
		t.Fatal(err)
	}
	cfg := decode(t, raw)
	logs := path(t, cfg, "apps", "http", "servers", "dokforge", "logs").(map[string]any)
	names := logs["logger_names"].(map[string]any)
	if len(names) != 1 || names["shop.example.com"] == nil || logs["skip_unmapped_hosts"] != true {
		t.Errorf("logs = %v", logs)
	}
	writer := path(t, cfg, "logging", "logs", "dokforge", "writer").(map[string]any)
	if writer["filename"] != "/run/dokforge/access.log" || writer["roll_size_mb"] != 10.0 || writer["roll_keep"] != 1.0 {
		t.Errorf("writer = %v", writer)
	}
	fields := path(t, cfg, "logging", "logs", "dokforge", "encoder", "fields").(map[string]any)
	for _, f := range []string{"request>headers", "resp_headers", "request>uri"} {
		if fields[f] == nil {
			t.Errorf("%s is not filtered: %v", f, fields)
		}
	}
	// Caddy's own log stays free of requests.
	if got := path(t, cfg, "logging", "logs", "default", "exclude", 0); got != "http.log.access.dokforge" {
		t.Errorf("default log excludes %v", got)
	}

	raw, err = Config(routes, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"logging"`) || strings.Contains(string(raw), "logger_names") {
		t.Errorf("request logs are configured when off: %s", raw)
	}
}
