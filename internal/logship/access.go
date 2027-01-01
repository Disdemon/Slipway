package logship

import (
	"bytes"
	"encoding/json"
	"io"
	"math"
	"net"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/Disdemon/DokForge/internal/logstore"
	"github.com/Disdemon/DokForge/internal/tracing"
)

// The most of the request log read in one go, so a busy proxy cannot keep
// the shipper from its other work.
const accessChunk = 4 << 20

// accessTail follows the edge proxy's request log file, which Caddy rotates.
type accessTail struct {
	path    string
	file    *os.File
	offset  int64
	partial []byte
	// after is the time of the last request taken before the agent
	// restarted; those up to it are skipped.
	after int64
	// saved is the time last written down.
	saved int64
	// offSince is when HTTP logs were seen switched off.
	offSince time.Time

	mu   sync.Mutex
	last int64
}

// accessLine is a line of Caddy's JSON access log, as proxy.Config sets it
// up: no query string, headers or cookies.
type accessLine struct {
	TS json.RawMessage `json:"ts"`
	// Visitor is whom Cloudflare says the request is from, for a domain that
	// goes through its proxy: see proxy.VisitorField.
	Visitor string `json:"visitor"`
	Request struct {
		ClientIP string `json:"client_ip"`
		RemoteIP string `json:"remote_ip"`
		Proto    string `json:"proto"`
		Method   string `json:"method"`
		Host     string `json:"host"`
		URI      string `json:"uri"`
	} `json:"request"`
	Duration float64 `json:"duration"` // seconds
	// Trace is the number a recorded request was given: see proxy.TraceField.
	Trace  string `json:"trace"`
	Size   int64  `json:"size"`
	Status int    `json:"status"`
}

// httpEntry is a request as it is stored: what field filters match.
type httpEntry struct {
	Method     string  `json:"method"`
	Host       string  `json:"host"`
	Path       string  `json:"path"`
	Status     int     `json:"status"`
	DurationMS float64 `json:"duration_ms"`
	Bytes      int64   `json:"bytes"`
	IP         string  `json:"ip"`
	Proto      string  `json:"proto"`
	// Trace finds what the apps did for it, if that was recorded.
	Trace string `json:"trace,omitempty"`

	parent string // the whole of the header the app got
}

// parseAccess reads one line of the proxy's log, giving the request and what
// to store of it.
func parseAccess(line []byte) (at time.Time, e httpEntry, stored string, ok bool) {
	var a accessLine
	if json.Unmarshal(line, &a) != nil || a.Request.Method == "" {
		return time.Time{}, httpEntry{}, "", false
	}
	var stamp string
	var seconds float64
	switch {
	case json.Unmarshal(a.TS, &stamp) == nil:
		t, err := time.Parse(time.RFC3339Nano, stamp)
		if err != nil {
			return time.Time{}, httpEntry{}, "", false
		}
		at = t
	case json.Unmarshal(a.TS, &seconds) == nil:
		whole, frac := math.Modf(seconds)
		at = time.Unix(int64(whole), int64(frac*1e9))
	default:
		return time.Time{}, httpEntry{}, "", false
	}
	host := a.Request.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.ToLower(host)
	// The proxy leaves the query out; make sure of it.
	path, _, _ := strings.Cut(a.Request.URI, "?")
	ip := a.Visitor
	if ip == "" {
		ip = a.Request.ClientIP
	}
	if ip == "" {
		ip = a.Request.RemoteIP
	}
	e = httpEntry{Method: a.Request.Method, Host: host, Path: path, Status: a.Status,
		DurationMS: math.Round(a.Duration*1e5) / 100, Bytes: a.Size, IP: ip, Proto: a.Request.Proto}
	if number, _, recorded, ok := tracing.ParseParent(a.Trace); ok && recorded {
		e.Trace, e.parent = number, a.Trace
	}
	raw, err := json.Marshal(e)
	if err != nil {
		return time.Time{}, httpEntry{}, "", false
	}
	return at, e, string(raw), true
}

func (s *Shipper) takeAccess(line []byte) {
	at, req, stored, ok := parseAccess(line)
	if !ok || at.UnixNano() <= s.access.after {
		return
	}
	var workload string
	if s.Hosts != nil {
		workload = s.Hosts()[req.Host]
	}
	maintained := s.Maintained != nil && s.Maintained(req.Host)
	var other string
	var otherDown bool
	if s.Paths != nil {
		other, otherDown = s.Paths(req.Host, req.Path)
	}
	s.mu.Lock()
	owner := s.owners[workload]
	// The requests of a path are those of the service it leads to, where
	// that one's logs are kept; or else they stay with the domain.
	if o := s.owners[other]; o != "" {
		owner, workload = o, other
		maintained = maintained || otherDown
	}
	s.mu.Unlock()
	if owner == "" {
		return
	}
	if s.Trace != nil && req.Trace != "" {
		s.Trace(tracing.Request{Owner: owner, Workload: workload, Parent: req.parent, End: at,
			Duration: time.Duration(req.DurationMS * float64(time.Millisecond)), Method: req.Method, Host: req.Host, Path: req.Path, Status: req.Status})
	}
	if s.httpOff {
		return
	}
	if !maintained {
		s.Traffic.Count(workload, at, req.Status, req.DurationMS, req.Bytes)
	}
	s.take(logstore.Entry{Time: at, Stream: logstore.HTTP, Owner: owner, Workload: workload, Line: stored})
	s.access.mu.Lock()
	s.access.last = max(s.access.last, at.UnixNano())
	s.access.mu.Unlock()
}

func (t *accessTail) lastSeen() int64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.last
}

// read calls fn with each new whole line.
func (t *accessTail) read(fn func(line []byte)) {
	t.offSince = time.Time{}
	if t.path == "" {
		return
	}
	if t.file == nil {
		f, err := os.Open(t.path)
		if err != nil {
			return
		}
		t.file, t.offset, t.partial = f, 0, nil
	}
	buf := make([]byte, 64<<10)
	read := 0
	for read < accessChunk {
		n, err := t.file.Read(buf)
		if n > 0 {
			read += n
			t.offset += int64(n)
			t.feed(buf[:n], fn)
		}
		if err != nil {
			if err != io.EOF {
				t.close()
				return
			}
			break
		}
	}
	if read >= accessChunk {
		return // more to read next time
	}
	// At the end: has Caddy moved on to another file?
	open, err1 := t.file.Stat()
	now, err2 := os.Stat(t.path)
	if err1 != nil || (err2 == nil && (!os.SameFile(open, now) || now.Size() < t.offset)) {
		t.close()
	}
}

func (t *accessTail) feed(data []byte, fn func(line []byte)) {
	for {
		i := bytes.IndexByte(data, '\n')
		if i < 0 {
			// A line longer than any Caddy writes is dropped.
			if len(t.partial)+len(data) <= logstore.MaxLine {
				t.partial = append(t.partial, data...)
			}
			return
		}
		line := data[:i]
		if len(t.partial) > 0 {
			line = append(t.partial, line...)
		}
		fn(line)
		t.partial = t.partial[:0]
		data = data[i+1:]
	}
}

func (t *accessTail) close() {
	if t.file != nil {
		_ = t.file.Close()
		t.file = nil
	}
}

// The request log is removed once HTTP logs have been off this long. Not at
// once: the proxy keeps writing to it until it loads its new configuration.
const accessRemoveAfter = 5 * time.Minute

// discard stops reading the request log once HTTP logs are switched off.
func (t *accessTail) discard() {
	t.close()
	if t.path == "" {
		return
	}
	switch {
	case t.offSince.IsZero():
		t.offSince = time.Now()
	case time.Since(t.offSince) >= accessRemoveAfter:
		_ = os.Remove(t.path)
	}
}
