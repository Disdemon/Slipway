package links

import (
	"errors"
	"maps"
	"net/netip"
	"testing"
)

type totals struct {
	now map[Pair]Count
	err error
}

func (t *totals) read() (map[Pair]Count, error) { return maps.Clone(t.now), t.err }
func (t *totals) Close() error                  { return nil }

func TestCounterTakesWhatIsNew(t *testing.T) {
	web, db := netip.MustParseAddr("10.240.0.66"), netip.MustParseAddr("10.240.0.67")
	out, back := Pair{web, db}, Pair{db, web}
	src := &totals{now: map[Pair]Count{out: {100, 1}}}
	c := &Counter{src: src, last: map[Pair]Count{}}
	take := func(want map[Pair]Count) {
		t.Helper()
		got, err := c.Take()
		if err != nil || !maps.Equal(got, want) {
			t.Errorf("took %v %v, want %v", got, err, want)
		}
	}
	take(map[Pair]Count{out: {100, 1}})
	take(map[Pair]Count{})
	src.now = map[Pair]Count{out: {150, 1}, back: {4000, 0}}
	take(map[Pair]Count{out: {50, 0}, back: {4000, 0}})
	// The kernel forgot a pair and started over.
	src.now = map[Pair]Count{out: {30, 2}, back: {4000, 0}}
	take(map[Pair]Count{out: {30, 2}})
	src.err = errors.New("no")
	if _, err := c.Take(); err == nil {
		t.Error("the error is lost")
	}
}

func TestMeshWaitsForItsRange(t *testing.T) {
	m := &Mesh{Range: func() (string, string) { return "", "" }}
	if n, _, err := m.Take(); err != nil || len(n) != 0 {
		t.Errorf("before the mesh: %v %v", n, err)
	}
}
