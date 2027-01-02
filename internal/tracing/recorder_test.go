package tracing

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/hex"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	collectorv1 "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonv1 "go.opentelemetry.io/proto/otlp/common/v1"
	tracev1 "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/logstore"
)

const (
	traceA = "0af7651916cd43dd8448eb211c80319c"
	rootA  = "8448eb211c80319c"
)

func recorder(t *testing.T) *Recorder {
	t.Helper()
	store, err := logstore.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	store.SetLimits(Retention, MaxBytes)
	return &Recorder{Store: store, Log: slog.New(slog.DiscardHandler),
		Sender: func(_ context.Context, a string) string {
			return map[string]string{"10.0.0.2": "web", "10.0.0.3": "api", "10.0.0.4": "other", "10.0.0.5": "new"}[a]
		},
		Owner: func(w string) string {
			return map[string]string{"web": "svc-web", "api": "svc-api", "other": "svc-other"}[w]
		},
		Wanted:    func(w string) bool { return w != "other" },
		Workloads: func(s string) []string { return []string{strings.TrimPrefix(s, "svc-")} },
		How:       func(string) (string, string) { return "node", "" }}
}

func id(s string) []byte { b, _ := hex.DecodeString(s); return b }

func text(k, v string) *commonv1.KeyValue {
	return &commonv1.KeyValue{Key: k, Value: &commonv1.AnyValue{Value: &commonv1.AnyValue_StringValue{StringValue: v}}}
}

func span(trace, self, parent, name string, start time.Time, d time.Duration, attrs ...*commonv1.KeyValue) *tracev1.Span {
	return &tracev1.Span{TraceId: id(trace), SpanId: id(self), ParentSpanId: id(parent), Name: name, Kind: tracev1.Span_SPAN_KIND_SERVER,
		StartTimeUnixNano: uint64(start.UnixNano()), EndTimeUnixNano: uint64(start.Add(d).UnixNano()), Attributes: attrs}
}

func message(spans ...*tracev1.Span) []byte {
	raw, _ := proto.Marshal(&collectorv1.ExportTraceServiceRequest{ResourceSpans: []*tracev1.ResourceSpans{{ScopeSpans: []*tracev1.ScopeSpans{{Spans: spans}}}}})
	return raw
}

func post(r *Recorder, from string, body []byte, headers ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/v1/traces", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/x-protobuf")
	req.Header.Set(FromHeader, from)
	for i := 0; i < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func search(t *testing.T, r *Recorder, q *agentv1.TraceSearchRequest) []*agentv1.TraceSpan {
	t.Helper()
	if len(q.ServiceIds) == 0 {
		q.ServiceIds = []string{"svc-web", "svc-api"}
	}
	out, err := r.Search(context.Background(), q)
	if err != nil {
		t.Fatal(err)
	}
	if out.GetDamaged() > 0 {
		t.Fatalf("damaged: %d", out.GetDamaged())
	}
	return out.GetSpans()
}

func TestRecordsARequest(t *testing.T) {
	r := recorder(t)
	now := time.Now()
	r.Proxied(Request{Owner: "svc-web", Workload: "web", Parent: "00-" + traceA + "-" + rootA + "-01", End: now, Duration: 300 * time.Millisecond,
		Method: "GET", Host: "shop.test", Path: "/orders", Status: 200})
	var zipped bytes.Buffer
	z := gzip.NewWriter(&zipped)
	_, _ = z.Write(message(span(traceA, "1111111111111111", rootA, "GET /orders", now.Add(-290*time.Millisecond), 280*time.Millisecond)))
	_ = z.Close()
	if w := post(r, "10.0.0.2", zipped.Bytes(), "Content-Encoding", "gzip"); w.Code != http.StatusOK {
		t.Fatalf("web: %d %s", w.Code, w.Body)
	}
	if w := post(r, "10.0.0.3", message(span(traceA, "2222222222222222", "1111111111111111", "SELECT", now.Add(-200*time.Millisecond), 100*time.Millisecond,
		text("db.statement", "SELECT * FROM users WHERE mail = 'a@b.test' AND id = 42"), text("db.password", "x")))); w.Code != http.StatusOK {
		t.Fatalf("api: %d %s", w.Code, w.Body)
	}
	list := search(t, r, &agentv1.TraceSearchRequest{})
	if len(list) != 1 || list[0].GetKind() != KindProxy || list[0].GetSpanId() != rootA || list[0].GetName() != "GET /orders" {
		t.Fatalf("list: %v", list)
	}
	all := search(t, r, &agentv1.TraceSearchRequest{TraceId: traceA})
	if len(all) != 3 {
		t.Fatalf("one request: %v", all)
	}
	for _, s := range all {
		if s.GetName() == "SELECT" {
			if got := s.GetAttributes()["db.statement"]; got != "SELECT * FROM users WHERE mail = ? AND id = ?" || len(s.GetAttributes()) != 1 {
				t.Errorf("attributes: %v", s.GetAttributes())
			}
		}
	}
	for name, q := range map[string]*agentv1.TraceSearchRequest{"too fast": {MinMillis: 301}, "not failed": {Failed: true}, "another name": {Query: "basket"},
		"earlier": {UntilNanos: now.Add(-time.Hour).UnixNano()}} {
		if got := search(t, r, q); len(got) != 0 {
			t.Errorf("%s: %v", name, got)
		}
	}
	if got := search(t, r, &agentv1.TraceSearchRequest{MinMillis: 299, Query: "ORDERS", Slowest: true}); len(got) != 1 {
		t.Errorf("filters that fit: %v", got)
	}
}

func TestRefuses(t *testing.T) {
	r := recorder(t)
	ok := message(span(traceA, "1111111111111111", "", "x", time.Now(), time.Second))
	for name, c := range map[string]struct {
		w    *httptest.ResponseRecorder
		want int
	}{
		"an unknown address":   {post(r, "10.9.9.9", ok), http.StatusForbidden},
		"an app not followed":  {post(r, "10.0.0.4", ok), http.StatusForbidden},
		"an app not known yet": {post(r, "10.0.0.5", ok), http.StatusServiceUnavailable},
		"JSON":                 {post(r, "10.0.0.2", []byte("{}"), "Content-Type", "application/json"), http.StatusUnsupportedMediaType},
		"junk":                 {post(r, "10.0.0.2", []byte("\xff\xff\xff")), http.StatusBadRequest},
		"not gzip":             {post(r, "10.0.0.2", ok, "Content-Encoding", "gzip"), http.StatusBadRequest},
		"too large":            {post(r, "10.0.0.2", make([]byte, MaxBody+1)), http.StatusRequestEntityTooLarge},
	} {
		if c.w.Code != c.want {
			t.Errorf("%s: %d %s, want %d", name, c.w.Code, c.w.Body, c.want)
		}
	}
	// A small message that unpacks to a huge one.
	var bomb bytes.Buffer
	z := gzip.NewWriter(&bomb)
	_, _ = z.Write(make([]byte, maxUnpacked+1))
	_ = z.Close()
	if w := post(r, "10.0.0.2", bomb.Bytes(), "Content-Encoding", "gzip"); w.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("a bomb: %d", w.Code)
	}
	if got := search(t, r, &agentv1.TraceSearchRequest{}); len(got) != 0 {
		t.Errorf("kept: %v", got)
	}
}

func TestLeavesOutWrongClocksAndFloods(t *testing.T) {
	r := recorder(t)
	now := time.Now()
	r.Now = func() time.Time { return now }
	post(r, "10.0.0.2", message(
		span(traceA, "1111111111111111", "", "old", now.Add(-48*time.Hour), time.Second),
		span(traceA, "1111111111111112", "", "ahead", now.Add(time.Hour), time.Second),
		span(traceA, "1111111111111113", "", "backwards", now, -time.Second),
		span("00", "1111111111111114", "", "no number", now, time.Second)))
	if got := search(t, r, &agentv1.TraceSearchRequest{}); len(got) != 0 {
		t.Errorf("kept: %v", got)
	}
	many := make([]*tracev1.Span, spanBurst+10)
	for i := range many {
		many[i] = span(traceA, "1111111111111111", rootA, "x", now, time.Millisecond)
	}
	w := post(r, "10.0.0.2", message(many...))
	var reply collectorv1.ExportTraceServiceResponse
	if err := proto.Unmarshal(w.Body.Bytes(), &reply); err != nil || reply.GetPartialSuccess().GetRejectedSpans() != 10 {
		t.Errorf("a flood: %d %v %v", w.Code, &reply, err)
	}
	out, err := r.Search(context.Background(), &agentv1.TraceSearchRequest{ServiceIds: []string{"svc-web"}, TraceId: traceA})
	if err != nil || len(out.GetSpans()) != MaxSpans || out.GetRecorders()[0].GetDropped() != 10 || out.GetRecorders()[0].GetLastNanos() != now.UnixNano() {
		t.Errorf("%d spans, %v, %v", len(out.GetSpans()), out.GetRecorders(), err)
	}
}

func TestProxied(t *testing.T) {
	r := recorder(t)
	q := Request{Owner: "svc-web", Workload: "web", End: time.Now(), Duration: time.Second, Method: "GET", Path: "/", Status: 500}
	for _, h := range []string{"", "00-" + traceA + "-" + rootA + "-00", "junk"} {
		q.Parent = h
		r.Proxied(q)
	}
	if got := search(t, r, &agentv1.TraceSearchRequest{}); len(got) != 0 {
		t.Fatalf("kept: %v", got)
	}
	// Another app asked this one by its public address.
	q.Parent = "00-" + traceA + "-3333333333333333-01"
	r.Proxied(q)
	got := search(t, r, &agentv1.TraceSearchRequest{})
	if len(got) != 1 || got[0].GetSpanId() != "" || got[0].GetParentId() != "3333333333333333" || !got[0].GetFailed() {
		t.Errorf("from an app: %v", got)
	}
}

func TestClean(t *testing.T) {
	for in, want := range map[string]string{
		"SELECT * FROM t2 WHERE a='it''s' AND b=-3.5 AND c IN (1,2)": "SELECT * FROM t2 WHERE a=? AND b=? AND c IN (?,?)",
		"INSERT INTO x VALUES ('cut off":                             "INSERT INTO x VALUES (?",
		"select $1::int,\n  col_9":                                   "select $1::int, col_9",
	} {
		if got := withoutValues(in, "postgresql"); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
	s := Span{Name: "GET /reset?token=abc", Attributes: map[string]string{"url.full": "https://bob:pw@api.test/v1?key=1", "url.query": "a=b", "http.request.header.cookie": "x",
		"client.address": "1.2.3.4", "my_api_key": "k", "http.route": "/reset", "shop.basket": "3"}}
	s.trim()
	if s.Name != "GET /reset" || len(s.Attributes) != 3 || s.Attributes["url.full"] != "https://api.test/v1" || s.Attributes["shop.basket"] != "3" {
		t.Errorf("%+v", s)
	}
}

func TestQueriesLoseTheirValues(t *testing.T) {
	for _, c := range []struct{ system, in, want string }{
		{"postgresql", `SELECT "name" FROM users WHERE email = 'a@b.test' AND id = 7`, `SELECT "name" FROM users WHERE email = ? AND id = ?`},
		{"mysql", `SELECT name FROM users WHERE email = "a@b.test" AND note = "it""s`, `SELECT name FROM users WHERE email = ? AND note = ?`},
		{"mongodb", `{"find":"users","filter":{"email":"a@b.test","age":41}}`, `{"find":?,"filter":{"email":?,"age":?}}`},
		{"redis", "GET sess:AbCdEfSecret", "GET sess:?"},
		{"redis", "SET token-of-somebody hello", "SET ? …"},
		{"redis", "PING", "PING"},
	} {
		for _, name := range []string{"db.statement", "db.query.text"} {
			s := Span{Attributes: map[string]string{"db.system.name": c.system, name: c.in}}
			if s.trim(); s.Attributes[name] != c.want {
				t.Errorf("%s: %q, want %q", c.system, s.Attributes[name], c.want)
			}
		}
	}
}
