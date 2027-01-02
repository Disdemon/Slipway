package state

import (
	"errors"
	"testing"
	"time"
)

func TestNodeCertificateExpiry(t *testing.T) {
	s := openStore(t)
	enroll(t, s, "n1", t0)
	expiry := func(want time.Time) {
		t.Helper()
		if got, err := s.NodeCertificateExpiry(ctx, "n1"); err != nil || !got.Equal(want) {
			t.Errorf("expiry = %s, %v, want %s", got, err, want)
		}
	}
	expiry(time.Time{}) // enrolled before DokForge kept it
	for _, c := range []struct{ used, want int }{{10, 10}, {30, 30}, {20, 30}} {
		if err := s.UseNodeCertificate(ctx, "n1", t0.AddDate(0, 0, c.used)); err != nil {
			t.Fatal(err)
		}
		expiry(t0.AddDate(0, 0, c.want))
	}
	if _, err := s.NodeCertificateExpiry(ctx, "n2"); !errors.Is(err, ErrNotFound) {
		t.Errorf("an unknown server: %v", err)
	}
}
