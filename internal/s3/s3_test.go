package s3

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// The example in AWS's documentation of presigned URLs.
func TestPresignMatchesAWSExample(t *testing.T) {
	c := &Client{Endpoint: "https://s3.amazonaws.com", Region: "us-east-1", Bucket: "examplebucket",
		AccessKey: "AKIAIOSFODNN7EXAMPLE", SecretKey: "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY",
		Now: func() time.Time { return time.Date(2013, 5, 24, 0, 0, 0, 0, time.UTC) }}
	got, err := c.Presign(http.MethodGet, "test.txt", 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	want := "https://examplebucket.s3.amazonaws.com/test.txt?X-Amz-Algorithm=AWS4-HMAC-SHA256" +
		"&X-Amz-Credential=AKIAIOSFODNN7EXAMPLE%2F20130524%2Fus-east-1%2Fs3%2Faws4_request&X-Amz-Date=20130524T000000Z" +
		"&X-Amz-Expires=86400&X-Amz-SignedHeaders=host" +
		"&X-Amz-Signature=aeeed9bbccd4d02ee5c0109b86d86835f995330da4c265957d157751f604d404"
	if got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
	if _, err := c.Presign(http.MethodGet, "x", 8*24*time.Hour); err == nil {
		t.Fatal("longer than a week")
	}
}

func TestPathStyleAndEncoding(t *testing.T) {
	c := &Client{Endpoint: "http://127.0.0.1:9000", Region: "eu", Bucket: "b", AccessKey: "a", SecretKey: "s", PathStyle: true}
	got, err := c.Presign(http.MethodPut, "slipway/shop/db/1 a+b.dump.gz", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(got)
	if u.Host != "127.0.0.1:9000" || u.EscapedPath() != "/b/slipway/shop/db/1%20a%2Bb.dump.gz" || u.Query().Get("X-Amz-Expires") != "3600" {
		t.Fatalf("url %s", got)
	}
}

func TestSignedRequests(t *testing.T) {
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		if !strings.HasPrefix(auth, "AWS4-HMAC-SHA256 Credential=a/") || !strings.Contains(auth, "SignedHeaders=host;x-amz-content-sha256;x-amz-date") ||
			r.Header.Get("X-Amz-Content-Sha256") == "" || r.Header.Get("X-Amz-Date") == "" {
			w.WriteHeader(http.StatusForbidden)
			io.WriteString(w, "<Error><Code>AccessDenied</Code><Message>bad signature</Message></Error>")
			return
		}
		body, _ := io.ReadAll(r.Body)
		seen = append(seen, r.Method+" "+r.URL.Path+" "+string(body))
		if r.Method == http.MethodDelete {
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer srv.Close()
	c := &Client{Endpoint: srv.URL, Region: "us-east-1", Bucket: "b", AccessKey: "a", SecretKey: "s", PathStyle: true}
	if err := c.Check(context.Background(), "p/.slipway-check"); err != nil {
		t.Fatal(err)
	}
	if strings.Join(seen, "|") != "PUT /b/p/.slipway-check slipway\n|DELETE /b/p/.slipway-check " {
		t.Fatalf("seen %q", seen)
	}
	c.AccessKey = "x"
	err := c.Delete(context.Background(), "k")
	var se *Error
	if !errors.As(err, &se) || se.Code != "AccessDenied" || err.Error() != "storage: AccessDenied: bad signature" {
		t.Fatalf("error %v", err)
	}
}
