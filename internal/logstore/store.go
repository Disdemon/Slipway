// Package logstore keeps the logs of a node's workloads on its disk, so they
// outlive the containers that wrote them, and searches them. See
// docs/adr/0051-stored-logs.md.
package logstore

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Stream names where a line came from.
const (
	Stdout = "stdout"
	Stderr = "stderr"
	HTTP   = "http" // the edge proxy's request log
)

// Sources, which a search is limited to with Query.Source.
const (
	SourceApp  = "app" // Stdout and Stderr
	SourceHTTP = "http"
)

// The limits a store starts with.
const (
	DefaultRetention = 7 * 24 * time.Hour
	DefaultMaxBytes  = 1 << 30
)

const (
	// MaxLine is the longest line kept; a longer one is cut.
	MaxLine = 64 << 10

	segmentBytes = 2 << 20   // a segment is sealed when its file is this big
	segmentAge   = time.Hour // or when its oldest line is this old
	bufferBytes  = 64 << 10  // lines are written out at least this often
	activeName   = "active.log"
	sealedSuffix = ".log.gz"

	// On a disk this full the store holds itself to pressureBytes, so
	// that logs are never what keeps it full.
	pressurePercent = 95
)

var pressureBytes int64 = 100 << 20 // a variable so tests need not write that much

// Entry is one line.
type Entry struct {
	Time   time.Time
	Stream string
	// Container is the start of the writing container's ID; empty for HTTP
	// request logs.
	Container string
	// Owner is the ID of the service that wrote the line. Searches go by it:
	// two services can have had workloads of one name.
	Owner    string
	Workload string
	Line     string
}

// pathName is what an owner or a workload may be named, as a folder.
var pathName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$`)

// Store holds lines in a directory: one folder an owner, workload and
// source, each with an open segment and gzipped sealed ones.
type Store struct {
	// Disk, if set, returns the used and total bytes of the disk the store
	// is on.
	Disk func() (used, total uint64)
	Now  func() time.Time

	dir       string
	mu        sync.Mutex
	buckets   map[bucketKey]*bucket
	retention time.Duration
	maxBytes  int64
	dropped   uint64
	lastErr   error
}

type bucketKey struct{ owner, workload, source string }

type bucket struct {
	dir string
	// The open segment: its file, the bytes written to it, and its oldest
	// and newest lines, written or still in buf.
	file        *os.File
	size        int64
	first, last int64
	buf         []byte
	buffered    int // lines in buf
	sealed      []segment
}

type segment struct {
	first, last int64
	size        int64
	path        string
}

// Open reads what dir already holds.
func Open(dir string) (*Store, error) {
	s := &Store{dir: dir, buckets: map[bucketKey]*bucket{}, retention: DefaultRetention, maxBytes: DefaultMaxBytes, Now: time.Now}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	owners, err := subfolders(dir)
	if err != nil {
		return nil, err
	}
	for _, owner := range owners {
		workloads, err := subfolders(filepath.Join(dir, owner))
		if err != nil {
			return nil, err
		}
		for _, workload := range workloads {
			for _, source := range []string{SourceApp, SourceHTTP} {
				if err := s.openBucket(bucketKey{owner, workload, source}); err != nil {
					return nil, err
				}
			}
		}
	}
	return s, nil
}

// subfolders lists the owners or workloads in a folder.
func subfolders(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() && pathName.MatchString(e.Name()) {
			out = append(out, e.Name())
		}
	}
	return out, nil
}

func (s *Store) folder(k bucketKey) string {
	return filepath.Join(s.dir, k.owner, k.workload, k.source)
}

// openBucket reads one folder of segments, if it is there.
func (s *Store) openBucket(k bucketKey) error {
	path := s.folder(k)
	files, err := os.ReadDir(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	b := &bucket{dir: path}
	for _, f := range files {
		full := filepath.Join(path, f.Name())
		switch {
		case f.Name() == activeName:
			b.load(full)
		case strings.HasSuffix(f.Name(), sealedSuffix):
			first, last, ok := parseSealed(f.Name())
			info, err := f.Info()
			switch {
			case !ok || err != nil:
			case info.Size() == 0:
				_ = os.Remove(full) // lost to a power cut
			default:
				b.sealed = append(b.sealed, segment{first: first, last: last, size: info.Size(), path: full})
			}
		default:
			_ = os.Remove(full) // a half-written segment
		}
	}
	b.sortSealed()
	s.buckets[k] = b
	return nil
}

func parseSealed(name string) (first, last int64, ok bool) {
	a, z, ok := strings.Cut(strings.TrimSuffix(name, sealedSuffix), "-")
	if !ok {
		return 0, 0, false
	}
	first, err1 := strconv.ParseInt(a, 10, 64)
	last, err2 := strconv.ParseInt(z, 10, 64)
	return first, last, err1 == nil && err2 == nil
}

// load learns the times of an open segment an earlier agent left, and cuts
// off a line it left half written.
func (b *bucket) load(path string) {
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	end := bytes.LastIndexByte(data, '\n') + 1
	if end < len(data) {
		if err := os.Truncate(path, int64(end)); err != nil {
			return
		}
	}
	b.size = int64(end)
	for line := range bytes.Lines(data[:end]) {
		if t, ok := lineTime(line); ok {
			b.note(t)
		}
	}
}

func (b *bucket) note(t int64) {
	if b.first == 0 || t < b.first {
		b.first = t
	}
	b.last = max(b.last, t)
}

func (b *bucket) sortSealed() {
	slices.SortFunc(b.sealed, func(x, y segment) int { return int64Compare(x.first, y.first) })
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

// SetLimits changes how long lines are kept and how much disk they may
// take; zero means the default.
func (s *Store) SetLimits(retention time.Duration, maxBytes int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if retention <= 0 {
		retention = DefaultRetention
	}
	if maxBytes <= 0 {
		maxBytes = DefaultMaxBytes
	}
	s.retention, s.maxBytes = retention, maxBytes
}

// Append adds a line. It never blocks on anything but the disk, and a line
// that cannot be written is counted and dropped.
func (s *Store) Append(e Entry) {
	source, tag := SourceApp, byte('o')
	switch e.Stream {
	case Stderr:
		tag = 'e'
	case HTTP:
		source, tag = SourceHTTP, 'h'
	}
	if !pathName.MatchString(e.Owner) || !pathName.MatchString(e.Workload) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	key := bucketKey{e.Owner, e.Workload, source}
	b := s.buckets[key]
	if b == nil {
		b = &bucket{dir: s.folder(key)}
		s.buckets[key] = b
	}
	t := e.Time.UnixNano()
	b.buf = appendLine(b.buf, t, tag, e.Container, e.Line)
	b.buffered++
	b.note(t)
	if len(b.buf) >= bufferBytes {
		s.flush(b)
		if b.size >= segmentBytes {
			s.seal(b)
		}
	}
}

// appendLine writes a record: "<nanos> <o|e|h> <container|-> <line>\n".
func appendLine(buf []byte, t int64, tag byte, container, line string) []byte {
	buf = strconv.AppendInt(buf, t, 10)
	buf = append(buf, ' ', tag, ' ')
	if container == "" || strings.ContainsAny(container, " \n") {
		container = "-"
	}
	buf = append(buf, container...)
	buf = append(buf, ' ')
	if len(line) > MaxLine {
		line = strings.ToValidUTF8(line[:MaxLine], "")
	}
	start := len(buf)
	buf = append(buf, line...)
	for i := start; i < len(buf); i++ {
		if buf[i] == '\n' || buf[i] == '\r' {
			buf[i] = ' '
		}
	}
	return append(buf, '\n')
}

func lineTime(line []byte) (int64, bool) {
	i := bytes.IndexByte(line, ' ')
	if i < 0 {
		return 0, false
	}
	t, err := strconv.ParseInt(string(line[:i]), 10, 64)
	return t, err == nil
}

// flush writes a bucket's buffered lines; s.mu is held.
func (s *Store) flush(b *bucket) {
	if len(b.buf) == 0 {
		return
	}
	err := b.open()
	if err == nil {
		var n int
		n, err = b.file.Write(b.buf)
		if err != nil {
			// A line half written would spoil the one after it.
			if terr := b.file.Truncate(b.size); terr != nil {
				b.size += int64(n)
			}
		} else {
			b.size += int64(n)
		}
	}
	if err != nil {
		s.dropped += uint64(b.buffered)
		s.lastErr = err
		b.close()
	} else {
		s.lastErr = nil
	}
	b.buf, b.buffered = b.buf[:0], 0
}

func (b *bucket) open() error {
	if b.file != nil {
		return nil
	}
	if err := os.MkdirAll(b.dir, 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(b.dir, activeName), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	b.file = f
	return nil
}

func (b *bucket) close() {
	if b.file != nil {
		_ = b.file.Close()
		b.file = nil
	}
}

// seal compresses a bucket's open segment; s.mu is held. On a full disk it
// fails and the segment stays open.
func (s *Store) seal(b *bucket) {
	if b.size == 0 {
		return
	}
	active := filepath.Join(b.dir, activeName)
	name := filepath.Join(b.dir, fmt.Sprintf("%d-%d%s", b.first, b.last, sealedSuffix))
	size, err := compress(active, name)
	if err != nil {
		s.lastErr = err
		return
	}
	b.close()
	if err := os.Remove(active); err != nil {
		_ = os.Remove(name)
		s.lastErr = err
		return
	}
	b.sealed = append(b.sealed, segment{first: b.first, last: b.last, size: size, path: name})
	b.sortSealed()
	b.size, b.first, b.last = 0, 0, 0
}

func compress(from, to string) (int64, error) {
	in, err := os.Open(from)
	if err != nil {
		return 0, err
	}
	defer in.Close()
	tmp := to + ".tmp"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return 0, err
	}
	z, _ := gzip.NewWriterLevel(out, gzip.BestSpeed)
	_, err = io.Copy(z, in)
	if cerr := z.Close(); err == nil {
		err = cerr
	}
	// On disk before it takes the open segment's place, or a power cut
	// leaves a sealed segment with nothing in it.
	if err == nil {
		err = out.Sync()
	}
	var size int64
	if info, serr := out.Stat(); err == nil && serr == nil {
		size = info.Size()
	} else if err == nil {
		err = serr
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, to)
	}
	if err == nil {
		syncDir(filepath.Dir(to))
	}
	if err != nil {
		_ = os.Remove(tmp)
		return 0, err
	}
	return size, nil
}

// syncDir makes a rename in dir durable, where the system can.
func syncDir(dir string) {
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
}

// Flush writes out every buffered line.
func (s *Store) Flush() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, b := range s.buckets {
		s.flush(b)
	}
}

// Maintain writes buffered lines out, seals segments that are due, and
// deletes what is past the retention or over the size limit. Call it every
// few seconds.
func (s *Store) Maintain() {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.Now()
	cutoff := now.Add(-s.retention).UnixNano()
	for _, b := range s.buckets {
		s.flush(b)
		if b.size > 0 && (b.size >= segmentBytes || now.UnixNano()-b.first >= int64(segmentAge)) {
			s.seal(b)
		}
		for len(b.sealed) > 0 && b.sealed[0].last < cutoff {
			s.dropOldest(b)
		}
		if b.size > 0 && b.last < cutoff {
			b.dropActive()
		}
	}
	s.enforceSize()
	for key, b := range s.buckets {
		if b.size == 0 && len(b.sealed) == 0 && b.buffered == 0 {
			b.close()
			_ = os.Remove(filepath.Join(b.dir, activeName))
			_ = os.Remove(b.dir)
			// These fail while something else of theirs has lines.
			_ = os.Remove(filepath.Dir(b.dir))
			_ = os.Remove(filepath.Dir(filepath.Dir(b.dir)))
			delete(s.buckets, key)
		}
	}
}

// enforceSize takes the oldest segment of the biggest bucket until the store
// fits, so a service that writes a lot shortens its own history first.
func (s *Store) enforceSize() {
	limit := s.maxBytes
	if s.Disk != nil {
		if used, total := s.Disk(); total > 0 && used*100 >= total*pressurePercent {
			limit = min(limit, pressureBytes)
		}
	}
	for {
		var total, biggestSize int64
		var biggest *bucket
		for _, b := range s.buckets {
			n := b.bytes()
			total += n
			if n > biggestSize {
				biggest, biggestSize = b, n
			}
		}
		if total <= limit || biggest == nil {
			return
		}
		if len(biggest.sealed) > 0 {
			s.dropOldest(biggest)
		} else {
			biggest.dropActive()
		}
	}
}

func (b *bucket) bytes() int64 {
	n := b.size
	for _, g := range b.sealed {
		n += g.size
	}
	return n
}

func (s *Store) dropOldest(b *bucket) {
	if err := os.Remove(b.sealed[0].path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		s.lastErr = err
	}
	b.sealed = b.sealed[1:]
}

func (b *bucket) dropActive() {
	b.close()
	_ = os.Remove(filepath.Join(b.dir, activeName))
	b.size, b.first, b.last = 0, 0, 0
}

// Stats describe what the store holds.
type Stats struct {
	Bytes   int64
	Oldest  time.Time // zero if empty
	Dropped uint64    // lines not written since Open
	Err     error     // why the last write failed, if it did
}

// Stats returns what the store holds.
func (s *Store) Stats() Stats {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := Stats{Dropped: s.dropped, Err: s.lastErr}
	var oldest int64
	for _, b := range s.buckets {
		st.Bytes += b.bytes()
		first := b.first
		if len(b.sealed) > 0 {
			first = b.sealed[0].first
		}
		if first != 0 && (oldest == 0 || first < oldest) {
			oldest = first
		}
	}
	if oldest != 0 {
		st.Oldest = time.Unix(0, oldest)
	}
	return st
}

// Close writes out what is buffered and closes the open files.
func (s *Store) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, b := range s.buckets {
		s.flush(b)
		b.close()
	}
}

// scanLines calls fn with each record of a segment.
func scanLines(r io.Reader, fn func(line []byte)) error {
	br := bufio.NewReaderSize(r, MaxLine+256)
	for {
		line, err := br.ReadSlice('\n')
		if len(line) > 0 && line[len(line)-1] == '\n' {
			fn(line[:len(line)-1])
		}
		switch {
		case errors.Is(err, bufio.ErrBufferFull):
			// Longer than any record written: skip to its end.
			for errors.Is(err, bufio.ErrBufferFull) {
				_, err = br.ReadSlice('\n')
			}
		case errors.Is(err, io.EOF):
			return nil
		}
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
	}
}
