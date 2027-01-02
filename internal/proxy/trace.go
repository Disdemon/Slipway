package proxy

import "strconv"

// Requests whose way through the apps is recorded: the proxy gives them a
// number, in the header that OpenTelemetry's packages read and pass on, and
// writes it to the request log. See docs/adr/0122-following-a-request.md.

const (
	// TraceField is the request log's field with the traceparent header the
	// app got.
	TraceField = "trace"

	traceHeader = "Traceparent"
	traceServer = "dokforge-traces"
	// traceFrom tells the agent which container sent what it recorded.
	traceFrom    = "X-Dokforge-From"
	traceMaxBody = 4 << 20
)

// recordedStart are the first digits of the numbers of the requests recorded,
// for one in so many.
var recordedStart = map[int]string{4: "[0-3].", 16: "0.", 64: "0[0-3]", 256: "00"}

// numbered gives a request a number, unless it came with one from an app that
// asked this one by its public address. The number is made of the random ID
// Caddy has for each request, and says itself whether it is recorded, which
// every app it passes through heeds.
func numbered(every int) []any {
	start, ok := recordedStart[every]
	if !ok {
		start = ".."
	}
	const rest = `(.{6})-(.{4})-(.{4})-(.{4})-(.{12})$`
	return []any{
		subroute(map[string]any{
			"match": []any{map[string]any{"not": []any{map[string]any{"header_regexp": map[string]any{
				traceHeader: map[string]any{"pattern": "^00-[0-9a-f]{32}-[0-9a-f]{16}-[0-9a-f]{2}$"},
			}}}}},
			"handle": []any{map[string]any{
				"handler": "headers",
				"request": map[string]any{
					"delete": []string{"Tracestate"},
					"set":    map[string]any{traceHeader: []string{"{http.request.uuid}"}},
					"replace": map[string]any{traceHeader: []any{
						map[string]any{"search_regexp": "^(" + start + ")" + rest, "replace": "00-$1$2$3$4$5$6-$5$6-01"},
						map[string]any{"search_regexp": "^([0-9a-f]{2})" + rest, "replace": "00-$1$2$3$4$5$6-$5$6-00"},
					}},
				},
			}},
		}),
		map[string]any{"handler": "log_append", "key": TraceField, "value": "{http.request.header." + traceHeader + "}"},
	}
}

// traceReceiver passes what apps recorded on to the agent, with the address
// it came from.
func traceReceiver(to string, port int) map[string]any {
	return map[string]any{
		"listen":          []string{":" + strconv.Itoa(port)},
		"automatic_https": map[string]any{"disable": true},
		"routes": []any{
			map[string]any{
				"match": []any{map[string]any{"method": []string{"POST"}, "path": []string{"/v1/traces"}}},
				"handle": []any{
					map[string]any{"handler": "request_body", "max_size": traceMaxBody},
					map[string]any{
						"handler":   "reverse_proxy",
						"upstreams": []any{map[string]any{"dial": to}},
						"headers":   map[string]any{"request": map[string]any{"set": map[string]any{traceFrom: []string{"{http.request.remote.host}"}}}},
					},
				},
				"terminal": true,
			},
			map[string]any{"handle": []any{notFound("Only traces are taken here, at /v1/traces.\n")}},
		},
	}
}
