package state

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Disdemon/Slipway/internal/fileutil"
	"github.com/Disdemon/Slipway/internal/jointoken"
	"github.com/Disdemon/Slipway/internal/workload"
)

var (
	// ErrNotFound is returned when a record does not exist.
	ErrNotFound = errors.New("not found")
	// ErrTokenRejected is returned for a join token that does not exist, has
	// expired, has no uses left, or whose secret does not match. The causes
	// are not told apart, so a caller learns nothing about which tokens exist.
	ErrTokenRejected = errors.New("join token rejected")
	// ErrInvalidWorkload wraps the reasons a workload change was refused.
	ErrInvalidWorkload = errors.New("invalid workload")
)

// Node is a server that has enrolled with the control plane.
type Node struct {
	ID           string    `json:"id"`
	Hostname     string    `json:"hostname"`
	OS           string    `json:"os"`
	Arch         string    `json:"arch"`
	AgentVersion string    `json:"agent_version"`
	EnrolledAt   time.Time `json:"enrolled_at"`
	// Generation is the version of the node's desired state. It only grows.
	Generation uint64 `json:"generation"`
	// Workloads are the containers the node should run, sorted by name.
	Workloads []workload.Spec `json:"workloads,omitempty"`
}

// NodeInfo is what an agent reports about its machine.
type NodeInfo struct {
	Hostname     string
	OS           string
	Arch         string
	AgentVersion string
}

// JoinToken is a stored join token. Only the hash of its secret is kept.
type JoinToken struct {
	ID         string    `json:"id"`
	SecretHash string    `json:"secret_hash"`
	CreatedAt  time.Time `json:"created_at"`
	ExpiresAt  time.Time `json:"expires_at"`
	UsesLeft   int       `json:"uses_left"`
}

// Store holds the control plane's state. FileStore implements it for now;
// a Postgres implementation replaces it in a later slice.
type Store interface {
	AddJoinToken(ctx context.Context, t JoinToken) error
	// EnrollNode consumes one use of the join token and creates the node, as
	// one step. It returns ErrTokenRejected if the token is not usable.
	EnrollNode(ctx context.Context, tokenID, secret string, now time.Time, n Node) error
	GetNode(ctx context.Context, id string) (Node, error)
	ListNodes(ctx context.Context) ([]Node, error)
	UpdateNodeInfo(ctx context.Context, id string, info NodeInfo) error
	// BumpGeneration raises a node's desired-state generation by one and
	// returns the new value.
	BumpGeneration(ctx context.Context, id string) (uint64, error)
	DeleteNode(ctx context.Context, id string) error
	// PutWorkload adds or replaces a workload on a node and raises its
	// generation. It returns ErrInvalidWorkload if the node's workloads would
	// not be valid together.
	PutWorkload(ctx context.Context, nodeID string, spec workload.Spec) (uint64, error)
	// DeleteWorkload removes a workload from a node and raises its generation.
	DeleteWorkload(ctx context.Context, nodeID, name string) (uint64, error)
}

// FileStore is a Store kept in one JSON file, rewritten atomically on every
// change. It suits a single slipd process and small clusters.
type FileStore struct {
	path string

	mu   sync.Mutex
	data fileData
}

type fileData struct {
	Nodes      map[string]Node      `json:"nodes"`
	JoinTokens map[string]JoinToken `json:"join_tokens"`
}

// OpenFileStore loads the store at path, or starts an empty one if the file
// does not exist yet.
func OpenFileStore(path string) (*FileStore, error) {
	s := &FileStore{path: path, data: fileData{
		Nodes:      map[string]Node{},
		JoinTokens: map[string]JoinToken{},
	}}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, &s.data); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	if s.data.Nodes == nil {
		s.data.Nodes = map[string]Node{}
	}
	if s.data.JoinTokens == nil {
		s.data.JoinTokens = map[string]JoinToken{}
	}
	return s, nil
}

// save writes the store to disk. The caller holds s.mu.
func (s *FileStore) save() error {
	raw, err := json.MarshalIndent(s.data, "", "  ")
	if err != nil {
		return err
	}
	return fileutil.WriteAtomic(s.path, raw, 0o600)
}

// update applies fn to a copy of the data and keeps the result only if it
// was saved, so a failed write leaves memory and disk in agreement.
func (s *FileStore) update(fn func(d *fileData) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	next := fileData{
		Nodes:      cloneMap(s.data.Nodes),
		JoinTokens: cloneMap(s.data.JoinTokens),
	}
	if err := fn(&next); err != nil {
		return err
	}
	prev := s.data
	s.data = next
	if err := s.save(); err != nil {
		s.data = prev
		return err
	}
	return nil
}

func cloneMap[V any](m map[string]V) map[string]V {
	out := make(map[string]V, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// AddJoinToken stores a new join token.
func (s *FileStore) AddJoinToken(_ context.Context, t JoinToken) error {
	return s.update(func(d *fileData) error {
		if _, ok := d.JoinTokens[t.ID]; ok {
			return fmt.Errorf("join token %s already exists", t.ID)
		}
		d.JoinTokens[t.ID] = t
		return nil
	})
}

// EnrollNode implements Store.
func (s *FileStore) EnrollNode(_ context.Context, tokenID, secret string, now time.Time, n Node) error {
	return s.update(func(d *fileData) error {
		dropExpired(d, now)
		t, ok := d.JoinTokens[tokenID]
		if !ok || t.UsesLeft <= 0 || !jointoken.SecretMatches(t.SecretHash, secret) {
			return ErrTokenRejected
		}
		if _, exists := d.Nodes[n.ID]; exists {
			return fmt.Errorf("node %s already exists", n.ID)
		}
		t.UsesLeft--
		if t.UsesLeft == 0 {
			delete(d.JoinTokens, tokenID)
		} else {
			d.JoinTokens[tokenID] = t
		}
		d.Nodes[n.ID] = n
		return nil
	})
}

func dropExpired(d *fileData, now time.Time) {
	for id, t := range d.JoinTokens {
		if !now.Before(t.ExpiresAt) {
			delete(d.JoinTokens, id)
		}
	}
}

// GetNode returns the node with the given ID.
func (s *FileStore) GetNode(_ context.Context, id string) (Node, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n, ok := s.data.Nodes[id]
	if !ok {
		return Node{}, ErrNotFound
	}
	return n, nil
}

// ListNodes returns all nodes, oldest enrollment first.
func (s *FileStore) ListNodes(_ context.Context) ([]Node, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	nodes := make([]Node, 0, len(s.data.Nodes))
	for _, n := range s.data.Nodes {
		nodes = append(nodes, n)
	}
	slices.SortFunc(nodes, func(a, b Node) int {
		if c := a.EnrolledAt.Compare(b.EnrolledAt); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	return nodes, nil
}

// UpdateNodeInfo records what an agent reported about its machine. It skips
// the write when nothing changed.
func (s *FileStore) UpdateNodeInfo(_ context.Context, id string, info NodeInfo) error {
	s.mu.Lock()
	n, ok := s.data.Nodes[id]
	s.mu.Unlock()
	if !ok {
		return ErrNotFound
	}
	if n.Hostname == info.Hostname && n.OS == info.OS && n.Arch == info.Arch && n.AgentVersion == info.AgentVersion {
		return nil
	}
	return s.update(func(d *fileData) error {
		n, ok := d.Nodes[id]
		if !ok {
			return ErrNotFound
		}
		n.Hostname, n.OS, n.Arch, n.AgentVersion = info.Hostname, info.OS, info.Arch, info.AgentVersion
		d.Nodes[id] = n
		return nil
	})
}

// BumpGeneration implements Store.
func (s *FileStore) BumpGeneration(_ context.Context, id string) (uint64, error) {
	var gen uint64
	err := s.update(func(d *fileData) error {
		n, ok := d.Nodes[id]
		if !ok {
			return ErrNotFound
		}
		n.Generation++
		gen = n.Generation
		d.Nodes[id] = n
		return nil
	})
	return gen, err
}

// PutWorkload implements Store.
func (s *FileStore) PutWorkload(_ context.Context, nodeID string, spec workload.Spec) (uint64, error) {
	var gen uint64
	err := s.update(func(d *fileData) error {
		n, ok := d.Nodes[nodeID]
		if !ok {
			return ErrNotFound
		}
		next := slices.DeleteFunc(slices.Clone(n.Workloads), func(w workload.Spec) bool { return w.Name == spec.Name })
		next = append(next, spec)
		slices.SortFunc(next, func(a, b workload.Spec) int { return strings.Compare(a.Name, b.Name) })
		if err := workload.ValidateSet(next); err != nil {
			return fmt.Errorf("%w: %w", ErrInvalidWorkload, err)
		}
		n.Workloads = next
		n.Generation++
		gen = n.Generation
		d.Nodes[nodeID] = n
		return nil
	})
	return gen, err
}

// DeleteWorkload implements Store.
func (s *FileStore) DeleteWorkload(_ context.Context, nodeID, name string) (uint64, error) {
	var gen uint64
	err := s.update(func(d *fileData) error {
		n, ok := d.Nodes[nodeID]
		if !ok {
			return ErrNotFound
		}
		before := len(n.Workloads)
		n.Workloads = slices.DeleteFunc(slices.Clone(n.Workloads), func(w workload.Spec) bool { return w.Name == name })
		if len(n.Workloads) == before {
			return ErrNotFound
		}
		n.Generation++
		gen = n.Generation
		d.Nodes[nodeID] = n
		return nil
	})
	return gen, err
}

// DeleteNode removes a node. Its certificate stops working at its next call.
func (s *FileStore) DeleteNode(_ context.Context, id string) error {
	return s.update(func(d *fileData) error {
		if _, ok := d.Nodes[id]; !ok {
			return ErrNotFound
		}
		delete(d.Nodes, id)
		return nil
	})
}
