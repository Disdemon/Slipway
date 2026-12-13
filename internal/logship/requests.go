package logship

import (
	"context"
	"errors"
	"time"

	agentv1 "github.com/Disdemon/Slipway/gen/go/slipway/agent/v1"
	"github.com/Disdemon/Slipway/internal/logstore"
)

// Search answers slipd's search of the node's stored lines.
func (s *Shipper) Search(ctx context.Context, req *agentv1.LogSearchRequest) (*agentv1.LogSearchReply, error) {
	s.init()
	if len(req.GetQuery()) > 200 {
		return nil, errors.New("search for at most 200 characters")
	}
	select {
	case s.searches <- struct{}{}:
		defer func() { <-s.searches }()
	default:
		return nil, errors.New("the server is busy with other searches; try again in a moment")
	}
	// The caller stops waiting after its budget: so does the search, which
	// otherwise runs until the agent stops.
	if ms := req.GetBudgetMillis(); ms > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(ms)*time.Millisecond)
		defer cancel()
	}
	q := logstore.Query{Owner: req.GetServiceId(), Text: req.GetQuery(), Source: req.GetSource(), Limit: int(req.GetLimit())}
	if n := req.GetSinceNanos(); n > 0 {
		q.Since = time.Unix(0, n)
	}
	if n := req.GetUntilNanos(); n > 0 {
		q.Until = time.Unix(0, n)
	}
	for _, f := range req.GetFields() {
		q.Fields = append(q.Fields, logstore.Filter{Field: f.GetField(), Op: f.GetOp(), Value: f.GetValue()})
	}
	res, err := s.Store.Search(ctx, q)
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

// TestDrain posts one line to a drain, to check it from this node.
func (s *Shipper) TestDrain(ctx context.Context, d *agentv1.LogDrain) error {
	s.init()
	server := s.Settings().GetServerName()
	ctx, cancel := context.WithTimeout(ctx, drainTimeout)
	defer cancel()
	return Post(ctx, s.drains.client, s.UserAgent, d, []Record{{Time: time.Now().UTC(), Stream: logstore.Stdout,
		Message: "A test line from Slipway.", Server: server}})
}
