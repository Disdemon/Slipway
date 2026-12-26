package logstore

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Query chooses the lines Search returns.
type Query struct {
	// Owner is the service whose lines are searched.
	Owner string
	// Since and Until leave out lines before Since and at or after Until;
	// zero leaves that end open.
	Since, Until time.Time
	// Text keeps only lines containing it, ignoring case.
	Text string
	// Fields keeps only lines with fields that match every filter.
	Fields []Filter
	// Level keeps only lines at least that bad: LevelError or LevelWarn.
	Level string
	// Source is SourceApp, SourceHTTP or "" for both.
	Source string
	// Limit is the most lines returned, the newest.
	Limit int
}

// Result is what a search found.
type Result struct {
	// Entries are oldest first.
	Entries []Entry
	// MoreBefore is set when lines older than it were not all looked at:
	// searching again with Until set to it goes on from there.
	MoreBefore time.Time
	// Damaged counts files that could not be read through; what could be
	// read of them is in Entries.
	Damaged int
}

// Limits on one search, so it answers well within the time slipd waits.
const (
	DefaultLimit = 200
	MaxLimit     = 1000
	// MaxSteps is the most stretches of time lines are counted over.
	MaxSteps      = 200
	searchBudget  = 8 * time.Second
	maxReplyBytes = 2 << 20
)

// Filter matches one field of a line that has fields.
type Filter struct {
	// Field is a key, with dots for nested ones, such as request.method.
	Field string
	// Op is one of = != > >= < <= and ~, which is "contains". = and ~
	// ignore case; the ordering ones compare numbers.
	Op    string
	Value string
}

var filterOps = []string{">=", "<=", "!=", "=", ">", "<", "~"}

// ParseFilter reads a filter written as field=value, status>=500 and so on.
func ParseFilter(s string) (Filter, error) {
	at, op := -1, ""
	for _, o := range filterOps {
		// The earliest operator wins, and at one place the longer one.
		if i := strings.Index(s, o); i >= 0 && (at < 0 || i < at || (i == at && len(o) > len(op))) {
			at, op = i, o
		}
	}
	if at <= 0 {
		return Filter{}, fmt.Errorf("%q is not a field filter, such as level=error or status>=500", s)
	}
	f := Filter{Field: strings.TrimSpace(s[:at]), Op: op, Value: strings.TrimSpace(s[at+len(op):])}
	return f, f.Check()
}

// Check reports whether the filter can be used.
func (f Filter) Check() error {
	switch {
	case f.Field == "" || len(f.Field) > 100:
		return errors.New("a field filter needs a field name of at most 100 characters")
	case !slices.Contains(filterOps, f.Op):
		return fmt.Errorf("%q is not one of the operators %s", f.Op, strings.Join(filterOps, " "))
	case len(f.Value) > 200:
		return errors.New("a field filter's value is at most 200 characters")
	}
	if f.Op[0] == '>' || f.Op[0] == '<' {
		if _, err := strconv.ParseFloat(f.Value, 64); err != nil {
			return fmt.Errorf("%s%s%s compares numbers, and %q is not one", f.Field, f.Op, f.Value, f.Value)
		}
	}
	return nil
}

func (f Filter) String() string { return f.Field + f.Op + f.Value }

// Match reports whether the decoded object passes the filter. A field the
// object lacks matches nothing.
func (f Filter) Match(obj map[string]any) bool {
	v, ok := lookup(obj, f.Field)
	if !ok {
		return false
	}
	var s string
	switch x := v.(type) {
	case string:
		s = x
	case json.Number:
		s = x.String()
	case bool:
		s = strconv.FormatBool(x)
	case nil:
		s = "null"
	default:
		raw, _ := json.Marshal(x)
		s = string(raw)
	}
	switch f.Op {
	case "=", "!=":
		same := strings.EqualFold(s, f.Value)
		if a, err := strconv.ParseFloat(s, 64); err == nil {
			if b, err := strconv.ParseFloat(f.Value, 64); err == nil {
				same = a == b
			}
		}
		return same == (f.Op == "=")
	case "~":
		return strings.Contains(strings.ToLower(s), strings.ToLower(f.Value))
	}
	a, err1 := strconv.ParseFloat(s, 64)
	b, err2 := strconv.ParseFloat(f.Value, 64)
	if err1 != nil || err2 != nil {
		return false
	}
	switch f.Op {
	case ">":
		return a > b
	case ">=":
		return a >= b
	case "<":
		return a < b
	}
	return a <= b
}

// lookup finds a field by its own name, else by its path through nested
// objects.
func lookup(obj map[string]any, field string) (any, bool) {
	if v, ok := obj[field]; ok {
		return v, true
	}
	for i := range len(field) {
		if field[i] != '.' {
			continue
		}
		if inner, ok := obj[field[:i]].(map[string]any); ok {
			if v, ok := lookup(inner, field[i+1:]); ok {
				return v, true
			}
		}
	}
	return nil, false
}

// Object decodes a line that is a JSON object.
func Object(line string) (map[string]any, bool) {
	line = strings.TrimSpace(line)
	if !strings.HasPrefix(line, "{") || !strings.HasSuffix(line, "}") {
		return nil, false
	}
	d := json.NewDecoder(strings.NewReader(line))
	d.UseNumber()
	var obj map[string]any
	if err := d.Decode(&obj); err != nil || d.InputOffset() != int64(len(line)) {
		return nil, false
	}
	return obj, true
}

// Fields are those of a line that is a JSON object or logfmt, which is pairs
// such as level=info msg="Order placed" and nothing else, two at least.
func Fields(line string) (map[string]any, bool) {
	if obj, ok := Object(line); ok {
		return obj, true
	}
	obj := map[string]any{}
	for rest := strings.TrimSpace(line); rest != ""; {
		eq := strings.IndexByte(rest, '=')
		if eq <= 0 || strings.ContainsAny(rest[:eq], " \t\"{}") {
			return nil, false
		}
		name, value := rest[:eq], ""
		if rest = rest[eq+1:]; strings.HasPrefix(rest, `"`) {
			quoted, err := strconv.QuotedPrefix(rest)
			if err != nil {
				return nil, false
			}
			value, _ = strconv.Unquote(quoted)
			if rest = rest[len(quoted):]; rest != "" && rest[0] != ' ' {
				return nil, false
			}
		} else {
			value, rest, _ = strings.Cut(rest, " ")
		}
		obj[name] = value
		rest = strings.TrimLeft(rest, " ")
	}
	return obj, len(obj) >= 2
}

// candidate is a segment a search may read.
type candidate struct {
	workload    string
	first, last int64
	path        string
	// open and size are set for an open segment: its file as it was when
	// the search began, which stays readable if it is sealed meanwhile.
	open *os.File
	size int64
}

// Search returns the newest lines that match.
func (s *Store) Search(ctx context.Context, q Query) (Result, error) {
	limit := q.Limit
	if limit <= 0 {
		limit = DefaultLimit
	}
	limit = min(limit, MaxLimit)
	for _, f := range q.Fields {
		if err := f.Check(); err != nil {
			return Result{}, err
		}
	}
	candidates, m := s.newest(q)
	defer closeAll(candidates)
	var found []Entry
	var more int64
	trimmed, damaged := false, 0
	deadline := time.Now().Add(searchBudget)
	for i, c := range candidates {
		if len(found) == limit && c.last < found[0].Time.UnixNano() {
			trimmed = true // the rest is all older than what we have
			break
		}
		if i > 0 && (time.Now().After(deadline) || ctx.Err() != nil) {
			// Lines at or before c.last may be missing from here on.
			more = c.last + 1
			found = slices.DeleteFunc(found, func(e Entry) bool { return e.Time.UnixNano() < more })
			break
		}
		matches, cut, err := m.scan(c, limit)
		trimmed = trimmed || cut
		if errors.Is(err, os.ErrNotExist) {
			continue // deleted by the size limit since the search began
		}
		if err != nil {
			damaged++ // one bad file does not hide the others
		}
		found = append(found, matches...)
		slices.SortStableFunc(found, func(a, b Entry) int { return a.Time.Compare(b.Time) })
		if len(found) > limit {
			found = slices.Clone(found[len(found)-limit:])
			trimmed = true
		}
	}
	// Keep the answer a size that can be sent.
	size := 0
	for i := len(found) - 1; i >= 0; i-- {
		if size += len(found[i].Line) + 100; size > maxReplyBytes {
			found = found[i+1:]
			trimmed = true
			break
		}
	}
	if trimmed && len(found) > 0 {
		more = max(more, found[0].Time.UnixNano())
	}
	res := Result{Entries: found, Damaged: damaged}
	if more != 0 {
		res.MoreBefore = time.Unix(0, more).UTC()
	}
	return res, nil
}

// newest lists the segments a search has to look through, newest first, and
// what picks the lines out of them. The caller closes them.
func (s *Store) newest(q Query) ([]candidate, matcher) {
	var since, until int64
	if !q.Since.IsZero() {
		since = q.Since.UnixNano()
	}
	if !q.Until.IsZero() {
		until = q.Until.UnixNano()
	}
	candidates, cutoff := s.candidates(q)
	since = max(since, cutoff)
	candidates = slices.DeleteFunc(candidates, func(c candidate) bool {
		drop := c.last < since || (until != 0 && c.first >= until)
		if drop {
			closeAll([]candidate{c})
		}
		return drop
	})
	slices.SortFunc(candidates, func(a, b candidate) int { return int64Compare(b.last, a.last) })
	return candidates, matcher{since: since, until: until, text: []byte(strings.ToLower(q.Text)), fields: q.Fields, level: q.Level}
}

func closeAll(list []candidate) {
	for _, c := range list {
		if c.open != nil {
			_ = c.open.Close()
		}
	}
}

// Each calls fn with every line that matches, in no particular order; Limit
// is not used. When it runs out of time it returns the time before which it
// did not see every line.
func (s *Store) Each(ctx context.Context, q Query, fn func(Entry)) (moreBefore time.Time, damaged int) {
	candidates, m := s.newest(q)
	defer closeAll(candidates)
	deadline := time.Now().Add(searchBudget)
	for i, c := range candidates {
		if i > 0 && (time.Now().After(deadline) || ctx.Err() != nil) {
			return time.Unix(0, c.last+1).UTC(), damaged
		}
		if err := m.each(c, fn); err != nil && !errors.Is(err, os.ErrNotExist) {
			damaged++
		}
	}
	return time.Time{}, damaged
}

// candidates lists the segments of the owner asked for, and the time before
// which lines are past the retention.
func (s *Store) candidates(q Query) ([]candidate, int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []candidate
	for k, b := range s.buckets {
		if k.owner != q.Owner || (q.Source != "" && q.Source != k.source) {
			continue
		}
		s.flush(b)
		for _, g := range b.sealed {
			out = append(out, candidate{workload: k.workload, first: g.first, last: g.last, path: g.path})
		}
		if b.size > 0 {
			f, err := os.Open(filepath.Join(b.dir, activeName))
			if err == nil {
				out = append(out, candidate{workload: k.workload, first: b.first, last: b.last, open: f, size: b.size})
			}
		}
	}
	return out, s.Now().Add(-s.retention).UnixNano()
}

type matcher struct {
	since, until int64
	text         []byte // lowercase
	fields       []Filter
	level        string
	lower        []byte
}

// scan returns a segment's matches, its last limit of them, and whether it
// had more.
func (m *matcher) scan(c candidate, limit int) (out []Entry, cut bool, err error) {
	err = m.each(c, func(e Entry) {
		if out = append(out, e); len(out) >= 2*limit {
			out = append(out[:0], out[len(out)-limit:]...)
			cut = true
		}
	})
	if len(out) > limit {
		out, cut = out[len(out)-limit:], true
	}
	return out, cut, err
}

// each calls fn with a segment's matches, oldest first.
func (m *matcher) each(c candidate, fn func(Entry)) error {
	var r io.Reader
	if c.open != nil {
		r = io.LimitReader(c.open, c.size)
	} else {
		f, err := os.Open(c.path)
		if err != nil {
			return err
		}
		defer f.Close()
		z, err := gzip.NewReader(f)
		if err != nil {
			return fmt.Errorf("read %s: %w", c.path, err)
		}
		r = z
	}
	return scanLines(r, func(record []byte) {
		if e, ok := m.match(record); ok {
			e.Workload = c.workload
			fn(e)
		}
	})
}

func (m *matcher) match(record []byte) (Entry, bool) {
	t, ok := lineTime(record)
	if !ok || t < m.since || (m.until != 0 && t >= m.until) {
		return Entry{}, false
	}
	_, rest, _ := bytes.Cut(record, []byte(" "))
	tag, rest, ok := bytes.Cut(rest, []byte(" "))
	if !ok || len(tag) != 1 {
		return Entry{}, false
	}
	container, line, ok := bytes.Cut(rest, []byte(" "))
	if !ok {
		return Entry{}, false
	}
	if len(m.text) > 0 {
		m.lower = lowerInto(m.lower[:0], line)
		if !bytes.Contains(m.lower, m.text) {
			return Entry{}, false
		}
	}
	e := Entry{Time: time.Unix(0, t).UTC(), Stream: Stdout, Line: string(line)}
	switch tag[0] {
	case 'e':
		e.Stream = Stderr
	case 'h':
		e.Stream = HTTP
	}
	if c := string(container); c != "-" {
		e.Container = c
	}
	if len(m.fields) > 0 {
		obj, ok := Fields(e.Line)
		if !ok {
			return Entry{}, false
		}
		for _, f := range m.fields {
			if !f.Match(obj) {
				return Entry{}, false
			}
		}
	}
	if m.level != "" && !e.AtLeast(m.level) {
		return Entry{}, false
	}
	return e, true
}

// lowerInto appends line in lower case to buf, without allocating for the
// ASCII most lines are.
func lowerInto(buf, line []byte) []byte {
	for _, c := range line {
		if c >= 0x80 {
			return append(buf[:0], bytes.ToLower(line)...)
		}
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		buf = append(buf, c)
	}
	return buf
}
