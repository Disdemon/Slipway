// Package tracing records what a node's apps do for each request: it takes
// the spans they send with OpenTelemetry's protocol, adds the edge proxy's
// own, and keeps them on the node's disk to be searched. See
// docs/adr/0122-following-a-request.md.
package tracing

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Disdemon/DokForge/internal/logstore"
)

// Kinds of a span.
const (
	KindProxy    = "proxy" // the edge proxy's: how long the visitor waited
	KindServer   = "server"
	KindClient   = "client"
	KindProducer = "producer"
	KindConsumer = "consumer"
	KindInternal = "internal"
)

// Span is what one app did for a while, for one request.
type Span struct {
	Trace      string            `json:"t"`
	ID         string            `json:"s"`
	Parent     string            `json:"p,omitempty"`
	Duration   time.Duration     `json:"d"`
	Name       string            `json:"n"`
	Kind       string            `json:"k,omitempty"`
	Failed     bool              `json:"f,omitempty"`
	Message    string            `json:"m,omitempty"`
	Attributes map[string]string `json:"a,omitempty"`

	Start time.Time `json:"-"`
}

const (
	maxName       = 300
	maxMessage    = 1000
	maxAttributes = 32
	maxValue      = 2000
)

// first reports whether a span is what a request began with, which a list
// of requests shows.
func (s Span) first() bool { return s.Kind == KindProxy || s.Parent == "" }

// entry is a span as the store keeps it. The first of each request are kept
// apart, so that listing requests does not read everything they did.
func (s Span) entry(owner, workload string) (logstore.Entry, error) {
	raw, err := json.Marshal(s)
	if err != nil {
		return logstore.Entry{}, err
	}
	e := logstore.Entry{Time: s.Start, Stream: logstore.Stdout, Owner: owner, Workload: workload, Line: string(raw)}
	if s.first() {
		e.Stream = logstore.HTTP
	}
	return e, nil
}

func fromEntry(e logstore.Entry) (Span, bool) {
	var s Span
	if json.Unmarshal([]byte(e.Line), &s) != nil || s.Trace == "" {
		return Span{}, false
	}
	s.Start = e.Time
	return s, true
}

// trim keeps what is worth keeping of a span and takes out what nobody
// should find there.
func (s *Span) trim() {
	s.Name = cut(withoutQuery(s.Name), maxName)
	s.Message = cut(s.Message, maxMessage)
	names := make([]string, 0, len(s.Attributes))
	for k := range s.Attributes {
		names = append(names, k)
	}
	// Known ones first, so that an app with a great many keeps those.
	slices.SortFunc(names, func(a, b string) int {
		if x, y := wanted(a), wanted(b); x != y {
			if x {
				return -1
			}
			return 1
		}
		return strings.Compare(a, b)
	})
	system := strings.ToLower(s.Attributes["db.system"] + s.Attributes["db.system.name"])
	kept := map[string]string{}
	for _, k := range names {
		if len(kept) == maxAttributes {
			break
		}
		if v, ok := cleanAttribute(k, s.Attributes[k], system); ok {
			kept[cut(k, 100)] = v
		}
	}
	s.Attributes = kept
}

// wantedNames start the attributes the dashboard makes something of.
var wantedNames = []string{"http.", "url.", "server.", "db.", "rpc.", "messaging.", "exception.", "error.", "net.peer.", "code."}

func wanted(name string) bool {
	return slices.ContainsFunc(wantedNames, func(p string) bool { return strings.HasPrefix(name, p) })
}

// unwantedNames start attributes that say who a visitor is, or how the app's
// language works inside.
var unwantedNames = []string{"http.request.header.", "http.response.header.", "client.", "net.sock.", "net.host.", "network.", "enduser.", "user.",
	"user_agent.", "http.user_agent", "http.client_ip", "thread.", "telemetry.", "process.", "http.flavor", "http.scheme", "db.user", "db.connection_string", "db.query.parameter."}

var secretName = regexp.MustCompile(`(?i)passw|secret|token|authorization|cookie|api[_-]?key|credential`)

func cleanAttribute(name, value, system string) (string, bool) {
	if value == "" || secretName.MatchString(name) || slices.ContainsFunc(unwantedNames, func(p string) bool { return strings.HasPrefix(name, p) }) {
		return "", false
	}
	switch name {
	case "url.query":
		return "", false // may hold tokens, as request logs know
	case "url.full", "http.url", "http.target", "url.path", "http.route":
		value = withoutUser(withoutQuery(value))
	case "db.statement", "db.query.text":
		value = withoutValues(value, system)
	}
	return cut(value, maxValue), true
}

func withoutQuery(s string) string {
	// A name may be of another kind and have a question mark, as a query has.
	if i := strings.IndexAny(s, "?#"); i > 0 && strings.Contains(s[:i], "/") && !strings.ContainsAny(s[i:], " \n") {
		return s[:i]
	}
	return s
}

// withoutUser takes a name and password out of a URL.
func withoutUser(s string) string {
	scheme, rest, ok := strings.Cut(s, "://")
	if !ok {
		return s
	}
	host, path, slash := strings.Cut(rest, "/")
	if i := strings.LastIndex(host, "@"); i >= 0 {
		host = host[i+1:]
	}
	if s = scheme + "://" + host; slash {
		s += "/" + path
	}
	return s
}

var (
	quotedValue = regexp.MustCompile(`'(?:[^'\\]|\\.|'')*'`)
	// The last quote may be missing where the app cut the text off.
	openValue = regexp.MustCompile(`'[^']*$`)
	// MySQL takes text in double quotes too, where others have names in them.
	doubleQuoted = regexp.MustCompile(`"(?:[^"\\]|\\.|"")*(?:"|$)`)
	jsonText     = regexp.MustCompile(`(:\s*)(?:"(?:[^"\\]|\\.)*(?:"|$)|-?\d[\d.]*)`)
	keyWord      = regexp.MustCompile(`^[A-Za-z_.-]{1,24}$`)
	numberValue  = regexp.MustCompile(`(^|[\s(,=<>+*/-])-?\d+(?:\.\d+)?\b`)
)

// withoutValues leaves the values out of a query, which may be anybody's:
// what is asked is worth knowing, not about whom. Queries that differ in
// their values alone also become one.
func withoutValues(q, system string) string {
	switch {
	case strings.Contains(system, "redis"), strings.Contains(system, "valkey"), strings.Contains(system, "memcache"):
		return withoutKey(q)
	case strings.Contains(system, "mysql"), strings.Contains(system, "maria"):
		q = doubleQuoted.ReplaceAllString(q, "?")
	case strings.Contains(system, "mongo"):
		q = jsonText.ReplaceAllString(q, "$1?")
	}
	q = quotedValue.ReplaceAllString(q, "?")
	q = openValue.ReplaceAllString(q, "?")
	q = numberValue.ReplaceAllString(q, "${1}?")
	return strings.Join(strings.Fields(q), " ")
}

// withoutKey leaves of a command what kind of key it is about: the rest of a
// key is often a visitor's session.
func withoutKey(q string) string {
	words := strings.Fields(q)
	if len(words) < 2 {
		return strings.Join(words, " ")
	}
	key := "?"
	if kind, _, ok := strings.Cut(words[1], ":"); ok && keyWord.MatchString(kind) {
		key = kind + ":?"
	}
	if len(words) > 2 {
		key += " …"
	}
	return words[0] + " " + key
}

func cut(s string, n int) string {
	s = strings.ToValidUTF8(s, "\uFFFD")
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "…"
}
