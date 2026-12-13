package api

import (
	"testing"
	"time"
)

func TestSearchLimiter(t *testing.T) {
	var l searchLimiter
	now := time.Unix(1000, 0)
	first, _, ok1 := l.start("ana", now)
	_, _, ok2 := l.start("ana", now)
	if !ok1 || !ok2 {
		t.Fatal("two searches at once are allowed")
	}
	if _, _, ok := l.start("ana", now); ok {
		t.Error("a third at once is allowed")
	}
	if _, _, ok := l.start("ben", now); !ok {
		t.Error("one member's searches hold up another's")
	}
	first()
	done, _, ok := l.start("ana", now)
	if !ok {
		t.Fatal("no search after one ended")
	}
	done()
	// The burst runs out, whether or not the searches have ended.
	for i := 3; i < searchBurst; i++ {
		done, _, ok := l.start("ana", now)
		if !ok {
			t.Fatalf("search %d of the burst refused", i+1)
		}
		done()
	}
	_, wait, ok := l.start("ana", now)
	if ok || wait <= 0 || wait > searchEvery {
		t.Errorf("after the burst: allowed %v, wait %v", ok, wait)
	}
	if _, _, ok := l.start("ana", now.Add(wait)); !ok {
		t.Error("still refused after the wait")
	}
}
