package tracing

import (
	"compress/gzip"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	collectorv1 "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonv1 "go.opentelemetry.io/proto/otlp/common/v1"
	tracev1 "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/logstore"
)

// How long recorded requests are kept, and how much room they get.
const (
	Retention = 3 * 24 * time.Hour
	MaxBytes  = 256 << 20
)

const (
	// FromHeader is the address of the container that sent spans, as the edge
	// proxy saw it.
	FromHeader = "X-Dokforge-From"
	// MaxBody is the most one message may have, packed and unpacked.
	MaxBody     = 4 << 20
	maxUnpacked = 32 << 20

	// An app may send so many spans a second, and this many at once.
	spanRate  = 1000
	spanBurst = 20_000

	// A span this old, or from this far ahead, has a wrong clock.
	oldest = 24 * time.Hour
	ahead  = 5 * time.Minute

	maxSearches  = 4
	searchWait   = 5 * time.Second
	defaultLimit = 50
	maxLimit     = 200
	// MaxSpans is the most one request is given back with.
	MaxSpans = 5000
	// maxReply is the size of an answer that can be sent.
	maxReply = 3 << 20
)

// Recorder keeps the spans of a node's workloads.
type Recorder struct {
	Store *logstore.Store
	// Sender names the workload with an address, or "".
	Sender func(ctx context.Context, address string) string
	// Owner is the service of a workload, or "".
	Owner func(workload string) string
	// Wanted reports whether a workload's requests are to be recorded.
	Wanted func(workload string) bool
	// Workloads are the names of those with a service, by its ID, and How
	// says what records one and why nothing does.
	Workloads func(service string) []string
	How       func(workload string) (language, problem string)
	Log       *slog.Logger
	Now       func() time.Time

	once     sync.Once
	mu       sync.Mutex
	senders  map[string]*sender // by workload
	searches chan struct{}
}

type sender struct {
	last    time.Time // when it last sent something
	room    float64
	filled  time.Time
	dropped uint64
}

func (r *Recorder) init() {
	r.once.Do(func() {
		if r.Now == nil {
			r.Now = time.Now
		}
		if r.Log == nil {
			r.Log = slog.Default()
		}
		r.senders = map[string]*sender{}
		r.searches = make(chan struct{}, maxSearches)
	})
}

// Run writes out what is kept and deletes what is too old, until ctx ends.
func (r *Recorder) Run(ctx context.Context) {
	r.init()
	r.Store.SetLimits(Retention, MaxBytes)
	defer r.Store.Close()
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	for {
		r.Store.Maintain()
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// take makes room for n spans of a workload; it returns how many fit.
func (r *Recorder) take(workload string, n int, now time.Time) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	s := r.senders[workload]
	if s == nil {
		s = &sender{room: spanBurst, filled: now}
		r.senders[workload] = s
	}
	s.room = min(spanBurst, s.room+now.Sub(s.filled).Seconds()*spanRate)
	s.filled, s.last = now, now
	fit := min(n, int(s.room))
	s.room -= float64(fit)
	s.dropped += uint64(n - fit)
	return fit
}

// ServeHTTP takes spans as OpenTelemetry sends them over HTTP.
func (r *Recorder) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	r.init()
	if req.Method != http.MethodPost || req.URL.Path != "/v1/traces" {
		http.Error(w, "only traces are taken here, at /v1/traces", http.StatusNotFound)
		return
	}
	if kind, _, _ := strings.Cut(req.Header.Get("Content-Type"), ";"); strings.TrimSpace(kind) != "application/x-protobuf" {
		http.Error(w, "send protobuf: set OTEL_EXPORTER_OTLP_PROTOCOL to http/protobuf", http.StatusUnsupportedMediaType)
		return
	}
	// By its address, not by the name it gives itself: an app can record only
	// its own.
	workload := r.Sender(req.Context(), req.Header.Get(FromHeader))
	if workload == "" || !r.Wanted(workload) {
		http.Error(w, "the requests of this app are not followed", http.StatusForbidden)
		return
	}
	owner := r.Owner(workload)
	if owner == "" { // a new service's first seconds
		w.Header().Set("Retry-After", "5")
		http.Error(w, "try again in a moment", http.StatusServiceUnavailable)
		return
	}
	body, status, err := readBody(w, req)
	if err != nil {
		http.Error(w, err.Error(), status)
		return
	}
	var msg collectorv1.ExportTraceServiceRequest
	if err := proto.Unmarshal(body, &msg); err != nil {
		http.Error(w, "this is not a message of traces", http.StatusBadRequest)
		return
	}
	now := r.Now()
	var spans []Span
	for _, rs := range msg.GetResourceSpans() {
		for _, ss := range rs.GetScopeSpans() {
			for _, sp := range ss.GetSpans() {
				if s, ok := convert(sp, now); ok {
					spans = append(spans, s)
				}
			}
		}
	}
	fit := r.take(workload, len(spans), now)
	for _, s := range spans[:fit] {
		r.keep(owner, workload, s)
	}
	reply := &collectorv1.ExportTraceServiceResponse{}
	if fit < len(spans) {
		reply.PartialSuccess = &collectorv1.ExportTracePartialSuccess{RejectedSpans: int64(len(spans) - fit), ErrorMessage: "too many at once"}
	}
	raw, _ := proto.Marshal(reply)
	w.Header().Set("Content-Type", "application/x-protobuf")
	_, _ = w.Write(raw)
}

func readBody(w http.ResponseWriter, req *http.Request) ([]byte, int, error) {
	var from io.Reader = http.MaxBytesReader(w, req.Body, MaxBody)
	switch enc := req.Header.Get("Content-Encoding"); enc {
	case "", "identity":
	case "gzip":
		z, err := gzip.NewReader(from)
		if err != nil {
			return nil, http.StatusBadRequest, errors.New("the message is not gzip, as it says")
		}
		from = z
	default:
		return nil, http.StatusUnsupportedMediaType, fmt.Errorf("messages packed with %q are not taken; use gzip", cut(enc, 40))
	}
	body, err := io.ReadAll(io.LimitReader(from, maxUnpacked+1))
	var tooLarge *http.MaxBytesError
	switch {
	case errors.As(err, &tooLarge) || len(body) > maxUnpacked:
		return nil, http.StatusRequestEntityTooLarge, errors.New("the message is too large")
	case err != nil:
		return nil, http.StatusBadRequest, errors.New("the message could not be read")
	}
	return body, 0, nil
}

func (r *Recorder) keep(owner, workload string, s Span) {
	s.trim()
	e, err := s.entry(owner, workload)
	if err != nil || len(e.Line) > logstore.MaxLine { // a cut line is no JSON
		return
	}
	r.Store.Append(e)
}

var kinds = map[tracev1.Span_SpanKind]string{
	tracev1.Span_SPAN_KIND_SERVER:   KindServer,
	tracev1.Span_SPAN_KIND_CLIENT:   KindClient,
	tracev1.Span_SPAN_KIND_PRODUCER: KindProducer,
	tracev1.Span_SPAN_KIND_CONSUMER: KindConsumer,
}

// convert reads a span as an app sent it.
func convert(sp *tracev1.Span, now time.Time) (Span, bool) {
	start := time.Unix(0, int64(sp.GetStartTimeUnixNano()))
	d := time.Duration(sp.GetEndTimeUnixNano() - sp.GetStartTimeUnixNano())
	if len(sp.GetTraceId()) != 16 || len(sp.GetSpanId()) != 8 || d < 0 || d > oldest ||
		start.Before(now.Add(-oldest)) || start.After(now.Add(ahead)) {
		return Span{}, false
	}
	s := Span{Trace: hex.EncodeToString(sp.GetTraceId()), ID: hex.EncodeToString(sp.GetSpanId()), Start: start, Duration: d,
		Name: sp.GetName(), Kind: KindInternal, Failed: sp.GetStatus().GetCode() == tracev1.Status_STATUS_CODE_ERROR,
		Message: sp.GetStatus().GetMessage(), Attributes: map[string]string{}}
	if len(sp.GetParentSpanId()) == 8 {
		s.Parent = hex.EncodeToString(sp.GetParentSpanId())
	}
	if k, ok := kinds[sp.GetKind()]; ok {
		s.Kind = k
	}
	// A query by itself, such as a pool's look at its connections, is no
	// request that anybody would look for.
	if s.Parent == "" && (s.Kind == KindClient || s.Kind == KindProducer) {
		return Span{}, false
	}
	add := func(list []*commonv1.KeyValue) {
		for _, a := range list {
			s.Attributes[a.GetKey()] = valueOf(a.GetValue())
		}
	}
	add(sp.GetAttributes())
	for _, e := range sp.GetEvents() {
		if e.GetName() == "exception" {
			add(e.GetAttributes())
			// Where in the code is for its logs, which know who may read them.
			delete(s.Attributes, "exception.stacktrace")
		}
	}
	if s.Failed && s.Message == "" {
		s.Message = s.Attributes["exception.message"]
	}
	return s, true
}

func valueOf(v *commonv1.AnyValue) string {
	switch x := v.GetValue().(type) {
	case *commonv1.AnyValue_StringValue:
		return x.StringValue
	case *commonv1.AnyValue_BoolValue:
		return strconv.FormatBool(x.BoolValue)
	case *commonv1.AnyValue_IntValue:
		return strconv.FormatInt(x.IntValue, 10)
	case *commonv1.AnyValue_DoubleValue:
		return strconv.FormatFloat(x.DoubleValue, 'g', -1, 64)
	case *commonv1.AnyValue_ArrayValue:
		var out []string
		for _, y := range x.ArrayValue.GetValues() {
			out = append(out, valueOf(y))
		}
		return strings.Join(out, ", ")
	}
	return ""
}

var traceparent = regexp.MustCompile(`^00-([0-9a-f]{32})-([0-9a-f]{16})-([0-9a-f]{2})$`)

// ParseParent reads a traceparent header: the request's number, the span that
// asks, and whether the request is recorded.
func ParseParent(h string) (trace, span string, recorded, ok bool) {
	m := traceparent.FindStringSubmatch(h)
	if m == nil || strings.Trim(m[1], "0") == "" || strings.Trim(m[2], "0") == "" {
		return "", "", false, false
	}
	flags, _ := strconv.ParseUint(m[3], 16, 8)
	return m[1], m[2], flags&1 == 1, true
}

// Unrecorded marks a request that DokForge itself makes of an app, to see
// that it runs, so that an app whose requests are recorded leaves it out.
func Unrecorded(req *http.Request) {
	var id [24]byte
	_, _ = rand.Read(id[:])
	req.Header.Set("Traceparent", "00-"+hex.EncodeToString(id[:16])+"-"+hex.EncodeToString(id[16:])+"-00")
}

// Request is one the edge proxy answered.
type Request struct {
	Owner, Workload    string
	Parent             string // the traceparent header the workload got
	End                time.Time
	Duration           time.Duration
	Method, Host, Path string
	Status             int
}

// Proxied keeps what the edge proxy saw of a request, if it is recorded.
func (r *Recorder) Proxied(q Request) {
	r.init()
	trace, span, recorded, ok := ParseParent(q.Parent)
	if !ok || !recorded {
		return
	}
	s := Span{Trace: trace, ID: span, Start: q.End.Add(-q.Duration), Duration: q.Duration, Kind: KindProxy,
		Name: q.Method + " " + q.Path, Failed: q.Status >= 500,
		Attributes: map[string]string{"http.request.method": q.Method, "server.address": q.Host, "url.path": q.Path,
			"http.response.status_code": strconv.Itoa(q.Status)}}
	if !strings.HasSuffix(trace, span) {
		// The number came with the request, from an app that asked this one by
		// its public address: that one's span waited for the proxy's, which has
		// no number of its own.
		s.ID, s.Parent = "", span
	}
	r.keep(q.Owner, q.Workload, s)
}

// Search answers dokd's question for requests, or for all there is of one.
func (r *Recorder) Search(ctx context.Context, req *agentv1.TraceSearchRequest) (*agentv1.TraceSearchReply, error) {
	r.init()
	if len(req.GetServiceIds()) > 100 || len(req.GetQuery()) > 200 {
		return nil, errors.New("ask about at most 100 services, with at most 200 characters")
	}
	wait := time.NewTimer(searchWait)
	defer wait.Stop()
	select {
	case r.searches <- struct{}{}:
		defer func() { <-r.searches }()
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-wait.C:
		return nil, errors.New("the server is busy with other searches; try again in a moment")
	}
	if ms := req.GetBudgetMillis(); ms > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(ms)*time.Millisecond)
		defer cancel()
	}
	out := &agentv1.TraceSearchReply{}
	limit := int(req.GetLimit())
	if limit <= 0 {
		limit = defaultLimit
	}
	limit = min(limit, maxLimit)
	q := logstore.Query{Source: logstore.SourceHTTP}
	if req.GetTraceId() != "" {
		q.Source, q.Text, limit = "", strings.ToLower(req.GetTraceId()), MaxSpans
	}
	if n := req.GetSinceNanos(); n > 0 {
		q.Since = time.Unix(0, n)
	}
	if n := req.GetUntilNanos(); n > 0 {
		q.Until = time.Unix(0, n)
	}
	better := func(a, b *agentv1.TraceSpan) int { return int64Compare(b.GetStartNanos(), a.GetStartNanos()) }
	// Of a request with more than an answer holds, the longest.
	if req.GetSlowest() || req.GetTraceId() != "" {
		better = func(a, b *agentv1.TraceSpan) int { return int64Compare(b.GetDurationNanos(), a.GetDurationNanos()) }
	}
	var more int64
	for _, id := range req.GetServiceIds() {
		q.Owner = id
		before, damaged := r.Store.Each(ctx, q, func(e logstore.Entry) {
			s, ok := fromEntry(e)
			if !ok || !matches(s, req) {
				return
			}
			out.Spans = append(out.Spans, s.toProto(id, e.Workload))
			if len(out.Spans) >= 4*limit {
				slices.SortStableFunc(out.Spans, better)
				out.Spans = slices.Clone(out.Spans[:limit])
			}
		})
		out.Damaged += uint32(damaged)
		if !before.IsZero() {
			more = max(more, before.UnixNano())
		}
		out.Recorders = append(out.Recorders, r.recorders(id)...)
	}
	slices.SortStableFunc(out.Spans, better)
	if len(out.Spans) > limit {
		out.Spans = out.Spans[:limit]
	}
	size := 0
	for i, s := range out.Spans {
		if size += proto.Size(s) + 8; size > maxReply {
			out.Spans = out.Spans[:i]
			break
		}
	}
	out.MoreBeforeNanos = more
	return out, nil
}

func matches(s Span, req *agentv1.TraceSearchRequest) bool {
	if id := req.GetTraceId(); id != "" {
		return s.Trace == id
	}
	return s.Duration >= time.Duration(req.GetMinMillis())*time.Millisecond && (s.Failed || !req.GetFailed()) &&
		strings.Contains(strings.ToLower(s.Name), strings.ToLower(req.GetQuery()))
}

func (r *Recorder) recorders(service string) []*agentv1.TraceRecorder {
	var out []*agentv1.TraceRecorder
	for _, name := range r.Workloads(service) {
		if !r.Wanted(name) {
			continue
		}
		rec := &agentv1.TraceRecorder{ServiceId: service}
		rec.Language, rec.Problem = r.How(name)
		r.mu.Lock()
		if s := r.senders[name]; s != nil {
			rec.LastNanos, rec.Dropped = s.last.UnixNano(), s.dropped
		}
		r.mu.Unlock()
		out = append(out, rec)
	}
	return out
}

func (s Span) toProto(service, workload string) *agentv1.TraceSpan {
	return &agentv1.TraceSpan{ServiceId: service, Workload: workload, TraceId: s.Trace, SpanId: s.ID, ParentId: s.Parent,
		StartNanos: s.Start.UnixNano(), DurationNanos: int64(s.Duration), Name: s.Name, Kind: s.Kind, Failed: s.Failed,
		Message: s.Message, Attributes: s.Attributes}
}

func int64Compare(a, b int64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// Serve takes spans on l until ctx ends.
func (r *Recorder) Serve(ctx context.Context, l net.Listener) error {
	r.init()
	srv := &http.Server{Handler: r, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second, IdleTimeout: 2 * time.Minute,
		ErrorLog: slog.NewLogLogger(r.Log.Handler(), slog.LevelDebug)}
	stop := context.AfterFunc(ctx, func() { _ = srv.Close() })
	defer stop()
	if err := srv.Serve(l); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
