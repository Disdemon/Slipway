package api

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestBehindProxy(t *testing.T) {
	var got string
	h := BehindProxy(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got = clientOf(r).Address }))
	for xff, want := range map[string]string{
		"":                      "proxy",
		"203.0.113.9":           "203.0.113.9",
		"10.0.0.1, 203.0.113.9": "203.0.113.9",
		"2001:db8::1":           "2001:db8::1",
		"not-an-ip":             "proxy",
		"203.0.113.9, garbage":  "proxy",
		" 198.51.100.4 ":        "198.51.100.4",
	} {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.RemoteAddr = "@"
		if xff != "" {
			r.Header.Set("X-Forwarded-For", xff)
		}
		h.ServeHTTP(httptest.NewRecorder(), r)
		if got != want {
			t.Errorf("X-Forwarded-For %q: client %q, want %q", xff, got, want)
		}
	}
}
