package auth

import "time"

// Anyone can begin a sign-in, which slipd then remembers until it is
// finished. These bound how many.
const (
	maxOpen     = 10_000
	maxOpenEach = 50
)

// makeRoom makes room for one more sign-in begun by from: it drops those that
// ended, and the oldest of from's own, or of all, when there are too many. So
// nobody who begins many keeps others from beginning one.
func makeRoom[F any](open map[string]F, now time.Time, from string, of func(F) (from string, ends time.Time)) {
	var oldest, oldestOwn string
	var first, firstOwn time.Time
	own := 0
	for k, f := range open {
		who, ends := of(f)
		if !now.Before(ends) {
			delete(open, k)
			continue
		}
		if oldest == "" || ends.Before(first) {
			oldest, first = k, ends
		}
		if who == from {
			own++
			if oldestOwn == "" || ends.Before(firstOwn) {
				oldestOwn, firstOwn = k, ends
			}
		}
	}
	switch {
	case own >= maxOpenEach:
		delete(open, oldestOwn)
	case len(open) >= maxOpen:
		delete(open, oldest)
	}
}
