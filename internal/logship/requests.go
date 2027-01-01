package logship

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/logstore"
	"github.com/Disdemon/DokForge/internal/traffic"
)

// Search answers dokd's search of the node's stored lines.
func (s *Shipper) Search(ctx context.Context, req *agentv1.LogSearchRequest) (*agentv1.LogSearchReply, error) {
	if len(req.GetQuery()) > 200 {
		return nil, errors.New("search for at most 200 characters")
	}
	ctx, done, err := s.beginSearch(ctx, req.GetBudgetMillis())
	if err != nil {
		return nil, err
	}
	defer done()
	res, err := s.Store.Search(ctx, queryOf(req))
	if err != nil {
		return nil, err
	}
	if res.Damaged > 0 {
		s.Log.Warn("logs: files of stored lines could not be read", "files", res.Damaged, "service_id", req.GetServiceId())
	}
	out := &agentv1.LogSearchReply{Damaged: uint32(res.Damaged)}
	for _, e := range res.Entries {
		out.Entries = append(out.Entries, &agentv1.LogEntry{TimeNanos: e.Time.UnixNano(), Stream: e.Stream,
			Workload: e.Workload, Container: e.Container, Line: validUTF8(e.Line)})
	}
	if !res.MoreBefore.IsZero() {
		out.MoreBeforeNanos = res.MoreBefore.UnixNano()
	}
	return out, nil
}

func queryOf(req *agentv1.LogSearchRequest) logstore.Query {
	q := logstore.Query{Owner: req.GetServiceId(), Text: req.GetQuery(), Source: req.GetSource(), Limit: int(req.GetLimit()), Level: req.GetLevel()}
	if n := req.GetSinceNanos(); n > 0 {
		q.Since = time.Unix(0, n)
	}
	if n := req.GetUntilNanos(); n > 0 {
		q.Until = time.Unix(0, n)
	}
	for _, f := range req.GetFields() {
		q.Fields = append(q.Fields, logstore.Filter{Field: f.GetField(), Op: f.GetOp(), Value: f.GetValue()})
	}
	return q
}

// Counts answers dokd's question how many lines a search has over time.
func (s *Shipper) Counts(ctx context.Context, req *agentv1.LogCountsRequest) (*agentv1.LogCountsReply, error) {
	from, step := req.GetSearch().GetSinceNanos(), req.GetStepNanos()
	span := req.GetSearch().GetUntilNanos() - from
	if from <= 0 || span <= 0 || step <= 0 || (span-1)/step >= logstore.MaxSteps {
		return nil, errors.New("count over at most 200 stretches of time")
	}
	ctx, done, err := s.beginSearch(ctx, req.GetSearch().GetBudgetMillis())
	if err != nil {
		return nil, err
	}
	defer done()
	n := (span-1)/step + 1
	out := &agentv1.LogCountsReply{Lines: make([]uint32, n), Warnings: make([]uint32, n), Errors: make([]uint32, n)}
	q := queryOf(req.GetSearch())
	for _, f := range q.Fields {
		if err := f.Check(); err != nil {
			return nil, err
		}
	}
	more, damaged := s.Store.Each(ctx, q, func(e logstore.Entry) {
		i := (e.Time.UnixNano() - from) / step
		out.Lines[i]++
		switch logstore.LevelOf(e) {
		case logstore.LevelError:
			out.Errors[i]++
		case logstore.LevelWarn:
			out.Warnings[i]++
		}
	})
	if damaged > 0 {
		s.Log.Warn("logs: files of stored lines could not be read", "files", damaged, "service_id", q.Owner)
	}
	if !more.IsZero() {
		out.MoreBeforeNanos = more.UnixNano()
	}
	return out, nil
}

// beginSearch takes one of the few places there are for reading the stored
// lines, until done is called, and waits a little for one. The caller stops
// waiting after its budget, and so does the search, which otherwise runs
// until the agent stops.
func (s *Shipper) beginSearch(ctx context.Context, budgetMillis uint32) (_ context.Context, done func(), err error) {
	s.init()
	wait := time.NewTimer(searchWait)
	defer wait.Stop()
	select {
	case s.searches <- struct{}{}:
	case <-ctx.Done():
		return nil, nil, ctx.Err()
	case <-wait.C:
		return nil, nil, errors.New("the server is busy with other searches; try again in a moment")
	}
	cancel := func() {}
	if budgetMillis > 0 {
		ctx, cancel = context.WithTimeout(ctx, time.Duration(budgetMillis)*time.Millisecond)
	}
	return ctx, func() { cancel(); <-s.searches }, nil
}

const (
	// maxPages is the most pages one answer has: the ones most asked for.
	maxPages = 500
	// maxCountedPages bounds what a scanner asking for made-up addresses
	// makes the agent remember; past it, pages not seen yet count together.
	maxCountedPages = 5000
)

// TrafficPages counts a service's stored requests by page.
func (s *Shipper) TrafficPages(ctx context.Context, req *agentv1.TrafficPagesRequest) (*agentv1.TrafficPagesReply, error) {
	ctx, done, err := s.beginSearch(ctx, req.GetBudgetMillis())
	if err != nil {
		return nil, err
	}
	defer done()
	type page struct{ method, path string }
	pages := map[page]*traffic.Counts{}
	var others traffic.Counts
	q := logstore.Query{Owner: req.GetServiceId(), Source: logstore.SourceHTTP, Since: time.Unix(0, req.GetSinceNanos())}
	more, damaged := s.Store.Each(ctx, q, func(e logstore.Entry) {
		var r httpEntry
		if json.Unmarshal([]byte(e.Line), &r) != nil {
			return
		}
		k := page{r.Method, traffic.Page(r.Path)}
		c := pages[k]
		if c == nil {
			c = &others
			if len(pages) < maxCountedPages {
				c = &traffic.Counts{}
				pages[k] = c
			}
		}
		c.Add(r.Status, r.DurationMS, r.Bytes)
	})
	if damaged > 0 {
		s.Log.Warn("logs: files of stored lines could not be read", "files", damaged, "service_id", req.GetServiceId())
	}
	keys := make([]page, 0, len(pages))
	for k := range pages {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b page) int {
		return cmp.Or(cmp.Compare(pages[b].Requests(), pages[a].Requests()), cmp.Compare(a.path, b.path), cmp.Compare(a.method, b.method))
	})
	out := &agentv1.TrafficPagesReply{}
	for i, k := range keys {
		if i >= maxPages {
			others.Merge(*pages[k])
			continue
		}
		out.Pages = append(out.Pages, &agentv1.TrafficPage{Method: validUTF8(k.method), Path: validUTF8(k.path), Counts: pages[k].Proto()})
	}
	out.Others = others.Proto()
	if !more.IsZero() {
		out.MoreBeforeNanos = more.UnixNano()
	}
	return out, nil
}

// TestDrain posts one line to a drain, to check it from this node.
func (s *Shipper) TestDrain(ctx context.Context, d *agentv1.LogDrain) error {
	s.init()
	server := s.Settings().GetServerName()
	ctx, cancel := context.WithTimeout(ctx, drainTimeout)
	defer cancel()
	return Post(ctx, s.drains.client, s.UserAgent, d, []Record{{Time: time.Now().UTC(), Stream: logstore.Stdout,
		Message: "A test line from DokForge.", Server: server}})
}
