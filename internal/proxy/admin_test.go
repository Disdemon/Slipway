package proxy

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
)

// Only a Reload makes Caddy start over with a configuration it runs already.
func TestReload(t *testing.T) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		got = append(got, r.URL.Path+" "+r.Header.Get("Cache-Control"))
	}))
	defer srv.Close()
	a := &Admin{http: &http.Client{Transport: &http.Transport{
		DialContext: func(context.Context, string, string) (net.Conn, error) {
			return net.Dial("tcp", srv.Listener.Addr().String())
		},
	}}}
	if err := errors.Join(a.Load(t.Context(), nil), a.Reload(t.Context(), nil)); err != nil {
		t.Fatal(err)
	}
	if want := []string{"/load ", "/load must-revalidate"}; !slices.Equal(got, want) {
		t.Errorf("asked %q, want %q", got, want)
	}
}
