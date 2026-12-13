package logstore

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

var ctx = context.Background()

var t0 = time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)

func open(t *testing.T, dir string, now *time.Time) *Store {
	t.Helper()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	s.Now = func() time.Time { return *now }
	t.Cleanup(s.Close)
	return s
}

func line(at time.Time, workload, text string) Entry {
	return Entry{Time: at, Stream: Stdout, Container: "c1", Owner: "svc_" + workload, Workload: workload, Line: text}
}

func search(t *testing.T, s *Store, q Query) Result {
	t.Helper()
	if q.Owner == "" {
		q.Owner = "svc_web"
	}
	r, err := s.Search(ctx, q)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func lines(r Result) []string {
	var out []string
	for _, e := range r.Entries {
		out = append(out, e.Line)
	}
	return out
}

func TestSearchByTextTimeSourceAndFields(t *testing.T) {
	now := t0.Add(time.Minute)
	s := open(t, t.TempDir(), &now)
	s.Append(line(t0, "web", "Listening on :8080"))
	s.Append(Entry{Time: t0.Add(time.Second), Stream: Stderr, Owner: "svc_web", Workload: "web",
		Line: `{"level":"ERROR","status":502,"user":{"id":42},"msg":"upstream gone"}`})
	s.Append(line(t0.Add(2*time.Second), "web", `{"level":"info","status":200}`))
	s.Append(Entry{Time: t0.Add(3 * time.Second), Stream: HTTP, Owner: "svc_web", Workload: "web", Line: `{"method":"GET","status":500}`})
	s.Append(line(t0.Add(4*time.Second), "other", "Listening on :9090"))
	s.Append(line(t0.Add(5*time.Second), "web", "Über alles\ttab"))

	cases := []struct {
		name string
		q    Query
		want int
	}{
		{"everything of one workload", Query{}, 5},
		{"text, ignoring case", Query{Text: "LISTENING"}, 1},
		{"text beyond ASCII", Query{Text: "über"}, 1},
		{"since and until", Query{Since: t0.Add(time.Second), Until: t0.Add(3 * time.Second)}, 2},
		{"requests only", Query{Source: SourceHTTP}, 1},
		{"output only", Query{Source: SourceApp}, 4},
		{"a level, ignoring case", Query{Fields: []Filter{{"level", "=", "error"}}}, 1},
		{"numbers compare", Query{Fields: []Filter{{"status", ">=", "500"}}}, 2},
		{"nested", Query{Fields: []Filter{{"user.id", "=", "42"}}}, 1},
		{"contains", Query{Fields: []Filter{{"msg", "~", "GONE"}}}, 1},
		{"not equal needs the field", Query{Fields: []Filter{{"level", "!=", "info"}}}, 1},
		{"all filters", Query{Fields: []Filter{{"level", "=", "info"}, {"status", ">", "300"}}}, 0},
		{"another service's", Query{Owner: "svc_other", Text: "listening"}, 1},
		{"a name that is no service's", Query{Owner: "../etc"}, 0},
	}
	for _, c := range cases {
		if got := search(t, s, c.q); len(got.Entries) != c.want {
			t.Errorf("%s: %d lines, want %d: %q", c.name, len(got.Entries), c.want, lines(got))
		}
	}
	first := search(t, s, Query{Source: SourceApp}).Entries[1]
	if first.Stream != Stderr || first.Container != "" || first.Workload != "web" || !first.Time.Equal(t0.Add(time.Second)) {
		t.Errorf("entry = %+v", first)
	}
}

func TestLinesSurviveSealingAndReopening(t *testing.T) {
	dir := t.TempDir()
	now := t0
	s := open(t, dir, &now)
	s.Append(line(t0, "web", "before"))
	now = t0.Add(2 * time.Hour)
	s.Maintain() // seals what is an hour old
	sealed, _ := filepath.Glob(filepath.Join(dir, "svc_web", "web", "app", "*"+sealedSuffix))
	if len(sealed) != 1 {
		t.Fatalf("sealed = %v", sealed)
	}
	s.Append(line(now, "web", "after"))
	s.Close()
	// A line an agent was killed in the middle of writing is cut off.
	f, err := os.OpenFile(filepath.Join(dir, "svc_web", "web", "app", activeName), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString("123 o c1 half a li")
	_ = f.Close()

	s = open(t, dir, &now)
	s.Append(line(now.Add(time.Second), "web", "again"))
	got := lines(search(t, s, Query{}))
	if want := []string{"before", "after", "again"}; !slices.Equal(got, want) {
		t.Errorf("lines = %q, want %q", got, want)
	}
}

func TestOldLinesAreDeleted(t *testing.T) {
	now := t0
	s := open(t, t.TempDir(), &now)
	s.SetLimits(24*time.Hour, 0)
	s.Append(line(t0, "web", "old"))
	s.Maintain()
	now = t0.Add(2 * time.Hour)
	s.Maintain()
	now = t0.Add(26 * time.Hour)
	// Not yet deleted, but already past the retention.
	if got := search(t, s, Query{}); len(got.Entries) != 0 {
		t.Errorf("an old line was found: %q", lines(got))
	}
	s.Maintain()
	if st := s.Stats(); st.Bytes != 0 || !st.Oldest.IsZero() {
		t.Errorf("stats = %+v", st)
	}
}

// fill appends n different lines of about 1 KB, which hardly compress.
func fill(s *Store, workload string, start time.Time, n int) {
	seed := uint64(len(workload) + 1)
	for i := range n {
		var b strings.Builder
		fmt.Fprintf(&b, "%d ", i)
		for b.Len() < 1000 {
			seed = seed*6364136223846793005 + 1442695040888963407
			fmt.Fprintf(&b, "%016x", seed)
		}
		s.Append(line(start.Add(time.Duration(i)*time.Millisecond), workload, b.String()))
	}
}

func TestTheSizeLimitTrimsTheBiggestFirst(t *testing.T) {
	now := t0.Add(time.Hour / 2)
	s := open(t, t.TempDir(), &now)
	s.Append(line(t0, "quiet", "kept"))
	fill(s, "web", t0, 8000) // some 8 MB
	s.SetLimits(0, 3<<20)
	s.Maintain()
	if st := s.Stats(); st.Bytes > 3<<20 {
		t.Errorf("the store holds %d bytes", st.Bytes)
	}
	if got := search(t, s, Query{Owner: "svc_quiet"}); len(got.Entries) != 1 {
		t.Error("the quiet workload lost its line")
	}
	got := search(t, s, Query{Limit: 1})
	if len(got.Entries) != 1 || !strings.HasPrefix(got.Entries[0].Line, "7999 ") {
		t.Errorf("the newest line is gone: %.40q", lines(got))
	}
}

func TestANearlyFullDiskShrinksTheStore(t *testing.T) {
	old := pressureBytes
	pressureBytes = 1 << 20
	t.Cleanup(func() { pressureBytes = old })
	now := t0.Add(time.Hour / 2)
	s := open(t, t.TempDir(), &now)
	used := uint64(94)
	s.Disk = func() (uint64, uint64) { return used, 100 }
	fill(s, "web", t0, 8000) // some 8 MB
	s.Maintain()
	if st := s.Stats(); st.Bytes < 2<<20 {
		t.Fatalf("trimmed with room on the disk: %d bytes", st.Bytes)
	}
	used = 95
	s.Maintain()
	if st := s.Stats(); st.Bytes > 1<<20 {
		t.Errorf("the store holds %d bytes on a full disk", st.Bytes)
	}
}

func TestSearchGoesBackInPages(t *testing.T) {
	now := t0.Add(time.Hour / 2)
	s := open(t, t.TempDir(), &now)
	fill(s, "web", t0, 5000) // several segments
	var seen []string
	q := Query{Limit: 700}
	for page := 0; ; page++ {
		r := search(t, s, q)
		var got []string
		for _, e := range r.Entries {
			got = append(got, strings.Fields(e.Line)[0])
		}
		seen = append(got, seen...)
		if r.MoreBefore.IsZero() {
			break
		}
		if page > 20 {
			t.Fatal("no end")
		}
		q.Until = r.MoreBefore
	}
	if len(seen) != 5000 || seen[0] != "0" || seen[4999] != "4999" {
		t.Errorf("%d lines, from %s to %s", len(seen), seen[0], seen[len(seen)-1])
	}
}

func TestLinesThatCannotBeWrittenAreCounted(t *testing.T) {
	now := t0
	dir := t.TempDir()
	s := open(t, dir, &now)
	// A file where the service's folder goes stands for a disk that takes
	// no more.
	if err := os.WriteFile(filepath.Join(dir, "svc_web"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	s.Append(line(t0, "web", "lost"))
	s.Flush()
	if st := s.Stats(); st.Dropped != 1 || st.Err == nil {
		t.Errorf("stats = %+v", st)
	}
	if err := os.Remove(filepath.Join(dir, "svc_web")); err != nil {
		t.Fatal(err)
	}
	s.Append(line(t0, "web", "kept"))
	if got := lines(search(t, s, Query{})); !slices.Equal(got, []string{"kept"}) || s.Stats().Err != nil {
		t.Errorf("lines = %q, stats = %+v", got, s.Stats())
	}
}

func TestParseFilter(t *testing.T) {
	for in, want := range map[string]Filter{
		"level=error":   {"level", "=", "error"},
		"status>=500":   {"status", ">=", "500"},
		"a.b != x":      {"a.b", "!=", "x"},
		"msg~a=b":       {"msg", "~", "a=b"},
		"query=a>b":     {"query", "=", "a>b"},
		"duration_ms<3": {"duration_ms", "<", "3"},
	} {
		if got, err := ParseFilter(in); err != nil || got != want {
			t.Errorf("%q: %+v %v", in, got, err)
		}
	}
	for _, bad := range []string{"level", "=error", "status>high", ""} {
		if _, err := ParseFilter(bad); err == nil {
			t.Errorf("%q was taken", bad)
		}
	}
}

func TestSearchRefusesABadFilter(t *testing.T) {
	now := t0
	s := open(t, t.TempDir(), &now)
	_, err := s.Search(ctx, Query{Fields: []Filter{{"a", "=~", "x"}}})
	if err == nil || errors.Is(err, context.Canceled) {
		t.Error(err)
	}
}

func TestServicesWithOneWorkloadNameStayApart(t *testing.T) {
	now := t0.Add(time.Minute)
	s := open(t, t.TempDir(), &now)
	// Project a's service b-web-r2 and project a-b's web, on its second
	// server, both run as a-b-web-r2.
	s.Append(Entry{Time: t0, Stream: Stdout, Owner: "svc_theirs", Workload: "a-b-web-r2", Line: "theirs"})
	s.Append(Entry{Time: t0, Stream: Stdout, Owner: "svc_ours", Workload: "a-b-web-r2", Line: "ours"})
	s.Append(Entry{Time: t0.Add(time.Second), Stream: Stdout, Owner: "svc_ours", Workload: "a-b-web", Line: "ours too"})
	got := search(t, s, Query{Owner: "svc_ours"})
	if want := []string{"ours", "ours too"}; !slices.Equal(lines(got), want) {
		t.Errorf("lines = %q", lines(got))
	}
	if got.Entries[0].Workload != "a-b-web-r2" || got.Entries[1].Workload != "a-b-web" {
		t.Errorf("entries = %+v", got.Entries)
	}
}

func TestADamagedSegmentIsSkipped(t *testing.T) {
	dir := t.TempDir()
	now := t0
	s := open(t, dir, &now)
	s.Append(line(t0, "web", "first"))
	now = t0.Add(2 * time.Hour)
	s.Maintain()
	s.Append(line(now, "web", "second"))
	now = t0.Add(4 * time.Hour)
	s.Maintain()
	s.Append(line(now, "web", "third"))
	sealed, _ := filepath.Glob(filepath.Join(dir, "svc_web", "web", "app", "*"+sealedSuffix))
	if len(sealed) != 2 {
		t.Fatalf("sealed = %v", sealed)
	}
	slices.Sort(sealed)
	// Cut short, as by a power cut.
	data, err := os.ReadFile(sealed[0])
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sealed[0], data[:len(data)/2], 0o600); err != nil {
		t.Fatal(err)
	}
	got := search(t, s, Query{})
	if got.Damaged != 1 || !slices.Equal(lines(got), []string{"second", "third"}) {
		t.Errorf("damaged %d, lines %q", got.Damaged, lines(got))
	}
	// One with nothing left in it is dropped when the agent starts.
	s.Close()
	if err := os.WriteFile(sealed[0], nil, 0o600); err != nil {
		t.Fatal(err)
	}
	s = open(t, dir, &now)
	if got := search(t, s, Query{}); got.Damaged != 0 || !slices.Equal(lines(got), []string{"second", "third"}) {
		t.Errorf("after reopening: damaged %d, lines %q", got.Damaged, lines(got))
	}
	if _, err := os.Stat(sealed[0]); !os.IsNotExist(err) {
		t.Errorf("the empty segment is still there: %v", err)
	}
}
