// Package logship collects the lines a node's workloads and edge proxy
// write, keeps them in a logstore and posts new ones to the drains. See
// docs/adr/0051-stored-logs.md.
package logship

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/docker"
	"github.com/Disdemon/DokForge/internal/fileutil"
	"github.com/Disdemon/DokForge/internal/logstore"
	"github.com/Disdemon/DokForge/internal/tracing"
	"github.com/Disdemon/DokForge/internal/traffic"
)

// Runtime is the part of Docker the shipper reads.
type Runtime interface {
	ListContainers(ctx context.Context, labels map[string]string) ([]docker.Container, error)
	Follow(ctx context.Context, containerID string, opts docker.FollowOptions, fn func(stderr bool, at time.Time, line string)) error
}

const (
	scanEvery     = time.Second
	maintainEvery = 5 * time.Second
	statusEvery   = 30 * time.Second
	// The most searches run at once: each decompresses what it reads, on a
	// server that has apps to run.
	maxSearches = 4
	// searchWait is how long one more waits for its turn.
	searchWait = 5 * time.Second
	// A stopped container is read again this often, for one that restarted
	// and stopped between two scans.
	stoppedEvery = 10 * time.Second
	// The most lines read of a container that wrote before the shipper
	// first saw it.
	backfillLines = 10_000
	finishTimeout = 10 * time.Second
	cursorsFile   = "cursors.json"
)

// Shipper collects one node's logs.
type Shipper struct {
	Docker Runtime
	Store  *logstore.Store
	// Labels every workload container has, and WorkloadLabel names its
	// workload in.
	Labels        map[string]string
	WorkloadLabel string
	// Settings returns the desired state's log settings, nil for defaults.
	Settings func() *agentv1.LogSettings
	// Hosts returns the workload that serves each domain, by domain.
	Hosts func() map[string]string
	// Paths, if set, says who serves a path of a domain that is not the
	// domain's own workload, or "", and whether that one shows its
	// maintenance page.
	Paths func(host, path string) (workload string, maintained bool)
	// AccessLog is the edge proxy's request log file.
	AccessLog string
	// Traffic counts the requests in it, by workload.
	Traffic traffic.Meter
	// Maintained, if set, reports whether a domain shows its maintenance
	// page, whose answers are not the service's and are not counted.
	Maintained func(host string) bool
	// Trace, if set, is told of each request that is recorded, and Traced
	// reports whether any are, which are then read with request logs off too.
	Trace  func(tracing.Request)
	Traced func() bool
	// Dir holds the shipper's own state.
	Dir string
	// OnStatus, if set, is called with what the node should report.
	OnStatus func(*agentv1.LogsStatus)
	Log      *slog.Logger
	// UserAgent is sent to drains.
	UserAgent string

	initOnce  sync.Once
	drains    drains
	mu        sync.Mutex
	followers map[string]*follower // by container ID
	cursors   map[string]int64     // the time of the last line taken of each
	readAt    map[string]time.Time // when each stopped container was last read
	closing   map[string]bool      // containers Finish is reading
	// owners is the service of each workload the settings have named, the
	// removed ones too; containerOwner keeps it for each container from
	// when it was first seen.
	owners         map[string]string
	containerOwner map[string]string
	learned        *agentv1.LogSettings
	searches       chan struct{} // holds one for each search under way
	dirty          bool
	started        time.Time
	access         accessTail
	httpOff        bool // request logs are off; only used by Run
}

type follower struct {
	cancel context.CancelFunc
	done   chan struct{}
}

type savedCursors struct {
	Containers map[string]int64  `json:"containers"`
	Owners     map[string]string `json:"owners,omitempty"`
	Access     int64             `json:"access,omitempty"`
}

func (s *Shipper) init() {
	s.initOnce.Do(func() {
		if s.Log == nil {
			s.Log = slog.Default()
		}
		s.followers, s.cursors = map[string]*follower{}, map[string]int64{}
		s.readAt, s.closing = map[string]time.Time{}, map[string]bool{}
		s.owners, s.containerOwner = map[string]string{}, map[string]string{}
		s.searches = make(chan struct{}, maxSearches)
		s.started = time.Now()
		s.drains.log = s.Log
		s.drains.userAgent = s.UserAgent
		s.access.path = s.AccessLog
		raw, err := os.ReadFile(filepath.Join(s.Dir, cursorsFile))
		var saved savedCursors
		if err == nil && json.Unmarshal(raw, &saved) == nil {
			for id, t := range saved.Containers {
				s.cursors[id] = t
			}
			for id, owner := range saved.Owners {
				s.containerOwner[id] = owner
			}
			s.access.after = saved.Access
			s.access.last = saved.Access
		}
	})
}

// Run collects until ctx ends.
func (s *Shipper) Run(ctx context.Context) {
	s.init()
	s.drains.start(ctx)
	defer func() {
		s.mu.Lock()
		followers := make([]*follower, 0, len(s.followers))
		for _, f := range s.followers {
			followers = append(followers, f)
		}
		s.mu.Unlock()
		for _, f := range followers {
			f.cancel()
			<-f.done
		}
		s.access.close()
		s.save()
		s.Store.Close()
		s.drains.wait()
	}()
	scan := time.NewTicker(scanEvery)
	defer scan.Stop()
	var maintained, reported time.Time
	for {
		settings := s.Settings()
		s.apply(settings)
		if err := s.scan(ctx); err != nil && ctx.Err() == nil {
			s.Log.Debug("logs: look for containers", "err", err)
		}
		s.httpOff = settings.GetHttpOff()
		if !s.httpOff || s.Traced != nil && s.Traced() {
			s.access.read(s.takeAccess)
		} else {
			s.access.discard()
		}
		if now := time.Now(); now.Sub(maintained) >= maintainEvery {
			s.Store.Maintain()
			s.save()
			maintained = now
			if now.Sub(reported) >= statusEvery && s.report() {
				reported = now
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-scan.C:
		}
	}
}

// learn notes which service each workload is of.
func (s *Shipper) learn(l *agentv1.LogSettings) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if l == nil || l == s.learned {
		return
	}
	s.learned = l
	for _, src := range l.GetSources() {
		s.owners[src.GetWorkload()] = src.GetServiceId()
	}
}

// Owner returns the service of a workload, or "" if that is not known yet.
func (s *Shipper) Owner(workload string) string {
	s.init()
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.owners[workload]
}

// ownerOf returns the service a container's lines are of, or "" if that is
// not known yet; s.mu is held.
func (s *Shipper) ownerOf(c docker.Container) string {
	if owner := s.containerOwner[c.ID]; owner != "" {
		return owner
	}
	owner := s.owners[c.Labels[s.WorkloadLabel]]
	if owner != "" {
		s.containerOwner[c.ID] = owner
		s.dirty = true
	}
	return owner
}

func (s *Shipper) apply(l *agentv1.LogSettings) {
	s.learn(l)
	s.Store.SetLimits(time.Duration(l.GetRetentionDays())*24*time.Hour, int64(l.GetMaxBytes()))
	s.drains.configure(l)
}

// scan starts reading the containers that have lines to give.
func (s *Shipper) scan(ctx context.Context) error {
	containers, err := s.Docker.ListContainers(ctx, s.Labels)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	present := map[string]bool{}
	for _, c := range containers {
		workload := c.Labels[s.WorkloadLabel]
		if workload == "" {
			continue
		}
		present[c.ID] = true
		if s.followers[c.ID] != nil || s.closing[c.ID] {
			continue
		}
		// Until the settings say whose it is, its lines stay with Docker.
		owner := s.ownerOf(c)
		if owner == "" {
			continue
		}
		running := c.Running()
		if !running {
			if c.State == "created" {
				continue
			}
			if at, ok := s.readAt[c.ID]; ok && time.Since(at) < stoppedEvery {
				continue
			}
			s.readAt[c.ID] = time.Now()
		} else {
			delete(s.readAt, c.ID)
		}
		fctx, cancel := context.WithCancel(ctx)
		f := &follower{cancel: cancel, done: make(chan struct{})}
		s.followers[c.ID] = f
		opts := s.options(c.ID, c.Created, running)
		go func() {
			defer func() {
				cancel()
				s.mu.Lock()
				if s.followers[c.ID] == f {
					delete(s.followers, c.ID)
				}
				s.mu.Unlock()
				close(f.done)
			}()
			if err := s.read(fctx, c.ID, owner, workload, opts); err != nil && fctx.Err() == nil && !errors.Is(err, docker.ErrNotFound) {
				s.Log.Debug("logs: read container", "container", short(c.ID), "err", err)
			}
		}()
	}
	// Forget containers that are gone.
	gone := func(id string) bool { return !present[id] && !s.closing[id] && s.followers[id] == nil }
	for id := range s.cursors {
		if gone(id) {
			delete(s.cursors, id)
			delete(s.readAt, id)
			s.dirty = true
		}
	}
	for id := range s.containerOwner {
		if gone(id) {
			delete(s.containerOwner, id)
			s.dirty = true
		}
	}
	return nil
}

// options reads on from the last line taken of a container; s.mu is held.
func (s *Shipper) options(id string, created int64, follow bool) docker.FollowOptions {
	opts := docker.FollowOptions{Follow: follow}
	if t := s.cursors[id]; t != 0 {
		opts.Since = time.Unix(0, t+1)
		return opts
	}
	// A container that ran before the shipper did may hold a long history.
	if time.Unix(created, 0).Before(s.started) {
		opts.Tail = backfillLines
	}
	return opts
}

func (s *Shipper) read(ctx context.Context, id, owner, workload string, opts docker.FollowOptions) error {
	return s.Docker.Follow(ctx, id, opts, func(stderr bool, at time.Time, line string) {
		stream := logstore.Stdout
		if stderr {
			stream = logstore.Stderr
		}
		s.take(logstore.Entry{Time: at, Stream: stream, Owner: owner, Workload: workload, Container: short(id), Line: line})
		s.mu.Lock()
		if t := at.UnixNano(); t > s.cursors[id] {
			s.cursors[id] = t
			s.dirty = true
		}
		s.mu.Unlock()
	})
}

// take keeps a line and offers it to the drains. A drain gets it even when
// the disk is too full to store it.
func (s *Shipper) take(e logstore.Entry) {
	// Apps write what they like, but lines travel as protobuf strings and
	// JSON, which must be UTF-8.
	e.Line = validUTF8(e.Line)
	if len(e.Line) > logstore.MaxLine {
		e.Line = strings.ToValidUTF8(e.Line[:logstore.MaxLine], "")
	}
	s.Store.Append(e)
	s.drains.offer(e)
}

// Finish reads the rest of a stopped container's output, before it is
// removed. It gives up after a while: keeping logs never holds up a deploy
// for long.
func (s *Shipper) Finish(ctx context.Context, c docker.Container) {
	s.init()
	workload := c.Labels[s.WorkloadLabel]
	if workload == "" {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, finishTimeout)
	defer cancel()
	if s.Settings != nil {
		s.learn(s.Settings()) // a new service's first deploy may be this one
	}
	s.mu.Lock()
	owner := s.ownerOf(c)
	if owner == "" {
		s.mu.Unlock()
		return
	}
	f := s.followers[c.ID]
	s.closing[c.ID] = true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.closing, c.ID)
		s.mu.Unlock()
	}()
	if f != nil {
		f.cancel()
		select {
		case <-f.done:
		case <-ctx.Done():
			return
		}
	}
	s.mu.Lock()
	opts := s.options(c.ID, c.Created, false)
	s.mu.Unlock()
	if err := s.read(ctx, c.ID, owner, workload, opts); err != nil && !errors.Is(err, docker.ErrNotFound) {
		s.Log.Warn("logs: keep the last lines of a container", "container", short(c.ID), "err", err)
	}
	s.Store.Flush()
}

// save writes down how far each container was read, after the lines
// themselves are written out.
func (s *Shipper) save() {
	s.Store.Flush()
	s.mu.Lock()
	saved := savedCursors{Containers: map[string]int64{}, Owners: maps.Clone(s.containerOwner), Access: s.access.lastSeen()}
	for id, t := range s.cursors {
		saved.Containers[id] = t
	}
	dirty := s.dirty || saved.Access != s.access.saved
	s.dirty = false
	s.mu.Unlock()
	if !dirty {
		return
	}
	raw, err := json.Marshal(saved)
	if err == nil {
		err = fileutil.WriteAtomic(filepath.Join(s.Dir, cursorsFile), raw, 0o600)
	}
	if err != nil {
		s.Log.Debug("logs: save how far they were read", "err", err)
		s.mu.Lock()
		s.dirty = true
		s.mu.Unlock()
		return
	}
	s.access.saved = saved.Access
}

// report tells OnStatus what changed; it reports whether it did.
func (s *Shipper) report() bool {
	if s.OnStatus == nil {
		return false
	}
	st := s.Store.Stats()
	out := &agentv1.LogsStatus{Bytes: uint64(st.Bytes), Dropped: st.Dropped, Drains: s.drains.status()}
	if !st.Oldest.IsZero() {
		out.Oldest = st.Oldest.Unix()
	}
	if st.Err != nil {
		out.Error = st.Err.Error()
	}
	s.OnStatus(out)
	return true
}

// validUTF8 replaces what is not UTF-8, such as Latin-1 text or half of a
// character a long line was cut through.
func validUTF8(s string) string { return strings.ToValidUTF8(s, "\uFFFD") }

func short(id string) string {
	if len(id) > 12 {
		return id[:12]
	}
	return id
}
