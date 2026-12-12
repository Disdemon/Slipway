package agent

import (
	"testing"
	"time"
)

func TestNextBackoff(t *testing.T) {
	for _, c := range []struct {
		backoff, sinceLost, want time.Duration
	}{
		{time.Second, 0, 2 * time.Second},
		// Just after losing slipd, as when it restarts on an upgrade, the
		// agent keeps trying every few seconds.
		{4 * time.Second, 10 * time.Second, fastBackoff},
		{fastBackoff, time.Minute, fastBackoff},
		// Later it backs off further, up to maxBackoff.
		{fastBackoff, fastRetryFor, 2 * fastBackoff},
		{40 * time.Second, time.Hour, maxBackoff},
		// Never connected: the plain doubling.
		{16 * time.Second, time.Since(time.Time{}), 32 * time.Second},
	} {
		if got := nextBackoff(c.backoff, c.sinceLost); got != c.want {
			t.Errorf("nextBackoff(%s, %s) = %s, want %s", c.backoff, c.sinceLost, got, c.want)
		}
	}
}
