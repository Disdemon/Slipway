package controlplane

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
)

// RequestTimeout is how long dokd waits for a node to answer a request.
const RequestTimeout = 20 * time.Second

// ErrNodeOffline is returned when a request is for a node that is not
// connected.
var ErrNodeOffline = errors.New("the node is not connected")

// requests sends requests to connected nodes over WatchRequests and matches
// their replies. See docs/adr/0013-ai-diagnosis.md.
type requests struct {
	mu sync.Mutex
	// nodes holds each connected node's stream; a newer stream replaces an
	// older one.
	nodes   map[string]*requestStream
	pending map[string]pendingRequest
}

type requestStream struct {
	out chan *agentv1.WatchRequestsResponse
}

type pendingRequest struct {
	node  string
	reply chan *agentv1.ReplyRequest
}

func (r *requests) attach(node string) *requestStream {
	s := &requestStream{out: make(chan *agentv1.WatchRequestsResponse, 8)}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.nodes == nil {
		r.nodes = map[string]*requestStream{}
	}
	r.nodes[node] = s
	return s
}

func (r *requests) detach(node string, s *requestStream) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.nodes[node] == s {
		delete(r.nodes, node)
	}
}

// connected reports whether a node takes requests now.
func (r *requests) connected(node string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.nodes[node] != nil
}

// ask sends a request to a node and waits RequestTimeout for its reply.
func (r *requests) ask(ctx context.Context, node string, req *agentv1.WatchRequestsResponse) (*agentv1.ReplyRequest, error) {
	return r.askWithin(ctx, node, req, RequestTimeout)
}

// askWithin sends a request to a node and waits up to timeout for its
// reply.
func (r *requests) askWithin(ctx context.Context, node string, req *agentv1.WatchRequestsResponse, timeout time.Duration) (*agentv1.ReplyRequest, error) {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		return nil, err
	}
	req.Id = hex.EncodeToString(b[:])
	reply := make(chan *agentv1.ReplyRequest, 1)

	r.mu.Lock()
	s := r.nodes[node]
	if s == nil {
		r.mu.Unlock()
		return nil, ErrNodeOffline
	}
	if r.pending == nil {
		r.pending = map[string]pendingRequest{}
	}
	r.pending[req.Id] = pendingRequest{node: node, reply: reply}
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		delete(r.pending, req.Id)
		r.mu.Unlock()
	}()

	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	select {
	case s.out <- req:
	case <-ctx.Done():
		return nil, errors.New("the node did not take the request")
	}
	select {
	case rep := <-reply:
		return rep, nil
	case <-ctx.Done():
		return nil, errors.New("the node did not answer in time")
	}
}

// answer delivers a node's reply. It reports false for a reply to a request
// that is not pending, or that was sent to another node.
func (r *requests) answer(node string, rep *agentv1.ReplyRequest) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	p, ok := r.pending[rep.GetId()]
	if !ok || p.node != node {
		return false
	}
	delete(r.pending, rep.GetId())
	p.reply <- rep
	return true
}

func (s *agentService) WatchRequests(req *agentv1.WatchRequestsRequest, stream grpc.ServerStreamingServer[agentv1.WatchRequestsResponse]) error {
	ctx := stream.Context()
	nodeID := nodeIDFrom(ctx)
	rs := s.cp.requests.attach(nodeID)
	defer s.cp.requests.detach(nodeID, rs)
	for {
		select {
		case <-ctx.Done():
			return nil
		case msg := <-rs.out:
			if err := stream.Send(msg); err != nil {
				return err
			}
		}
	}
}

func (s *agentService) Reply(ctx context.Context, req *agentv1.ReplyRequest) (*agentv1.ReplyResponse, error) {
	if !s.cp.requests.answer(nodeIDFrom(ctx), req) {
		return nil, status.Error(codes.NotFound, "no such request")
	}
	return &agentv1.ReplyResponse{}, nil
}

// MaxLogLines caps the lines a logs request asks for.
const MaxLogLines = 1000

// WorkloadLogs is the end of a service's output, from its node.
type WorkloadLogs struct {
	// Logs is the output of the service's newest container, if it has one.
	Logs           string `json:"logs"`
	ContainerState string `json:"container_state,omitempty"`
	// FailedDeploy and FailedLogs are set when the last rollout failed:
	// the output of its container, kept after it was removed.
	FailedDeploy int    `json:"failed_deploy,omitempty"`
	FailedLogs   string `json:"failed_logs,omitempty"`
}

// LogQuery chooses the output ServiceLogs returns.
type LogQuery struct {
	// Lines from the end; with Search, the most matches. 0 means 200.
	Lines int
	// Since, if set, leaves out lines up to and including that time, to
	// follow the output.
	Since time.Time
	// Search, if set, keeps only lines containing it, ignoring case, from
	// the last SearchLines lines (0: the node's default).
	Search      string
	SearchLines int
}

// MaxSearchLines caps how far back a search reads.
const MaxSearchLines = 20_000

// ServiceLogs asks a service's node for the end of its output.
func (cp *ControlPlane) ServiceLogs(ctx context.Context, project, env, name string, q LogQuery) (WorkloadLogs, error) {
	svc, err := cp.store.GetService(ctx, project, env, name)
	if err != nil {
		return WorkloadLogs{}, err
	}
	if svc.NodeID == "" {
		return WorkloadLogs{}, &invalidArgError{errors.New("the service is not placed on a node yet")}
	}
	lines := min(max(q.Lines, 0), MaxLogLines)
	if lines == 0 {
		lines = 200
	}
	if len(q.Search) > 200 {
		return WorkloadLogs{}, &invalidArgError{errors.New("search for at most 200 characters")}
	}
	req := &agentv1.LogsRequest{
		Workload:    svc.WorkloadName(),
		Lines:       uint32(lines),
		Query:       q.Search,
		SearchLines: uint32(min(max(q.SearchLines, 0), MaxSearchLines)),
	}
	if !q.Since.IsZero() {
		req.Since = q.Since.UTC().Format(time.RFC3339Nano)
	}
	rep, err := cp.requests.ask(ctx, svc.NodeID, &agentv1.WatchRequestsResponse{
		Request: &agentv1.WatchRequestsResponse_Logs{Logs: req},
	})
	if errors.Is(err, ErrNodeOffline) {
		return WorkloadLogs{}, unavailableError{"the service's node is not connected"}
	}
	if err != nil {
		return WorkloadLogs{}, unavailableError{err.Error()}
	}
	if rep.GetError() != "" {
		return WorkloadLogs{}, unavailableError{"the node could not read the logs: " + rep.GetError()}
	}
	l := rep.GetLogs()
	return WorkloadLogs{
		Logs:           l.GetLogs(),
		ContainerState: l.GetContainerState(),
		FailedDeploy:   int(l.GetFailedDeploy()),
		FailedLogs:     l.GetFailedLogs(),
	}, nil
}
