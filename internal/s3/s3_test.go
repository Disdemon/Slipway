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
	got, err := c.Presign(http.MethodPut, "dokforge/shop/db/1 a+b.dump.gz", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(got)
	if u.Host != "127.0.0.1:9000" || u.EscapedPath() != "/b/dokforge/shop/db/1%20a%2Bb.dump.gz" || u.Query().Get("X-Amz-Expires") != "3600" {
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
	if err := c.Check(context.Background(), "p/.dokforge-check"); err != nil {
		t.Fatal(err)
	}
	if strings.Join(seen, "|") != "PUT /b/p/.dokforge-check dokforge\n|DELETE /b/p/.dokforge-check " {
		t.Fatalf("seen %q", seen)
	}
	c.AccessKey = "x"
	err := c.Delete(context.Background(), "k")
	var se *Error
	if !errors.As(err, &se) || se.Code != "AccessDenied" || err.Error() != "storage: AccessDenied: bad signature" {
		t.Fatalf("error %v", err)
	}
}

// The parameters of a part are signed with the rest: another part, or another
// upload, needs another URL.
func TestPresignParts(t *testing.T) {
	c := &Client{Endpoint: "https://s3.example.com", Region: "eu", Bucket: "b", AccessKey: "a", SecretKey: "s", PathStyle: true}
	seen := map[string]bool{}
	for _, id := range []string{"u/1+2=", "other"} {
		for n := 1; n <= 2; n++ {
			got, err := c.PresignPart("k", id, n, time.Hour)
			if err != nil {
				t.Fatal(err)
			}
			q := mustQuery(t, got)
			if q.Get("uploadId") != id || q.Get("partNumber") != []string{"", "1", "2"}[n] || seen[q.Get("X-Amz-Signature")] {
				t.Errorf("part %d of %s: %s", n, id, got)
			}
			seen[q.Get("X-Amz-Signature")] = true
		}
		complete, abort, err := c.PresignFinish("k", id, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		for _, got := range []string{complete, abort} {
			q := mustQuery(t, got)
			if q.Get("uploadId") != id || seen[q.Get("X-Amz-Signature")] {
				t.Errorf("finish %s: %s", id, got)
			}
			seen[q.Get("X-Amz-Signature")] = true
		}
	}
}

func mustQuery(t *testing.T, s string) url.Values {
	t.Helper()
	u, err := url.Parse(s)
	if err != nil {
		t.Fatal(err)
	}
	return u.Query()
}

func TestMultipartRequests(t *testing.T) {
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Method+" "+r.URL.Path+"?"+r.URL.RawQuery)
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/none"):
			io.WriteString(w, "<InitiateMultipartUploadResult></InitiateMultipartUploadResult>")
		case r.Method == http.MethodPost:
			io.WriteString(w, `<InitiateMultipartUploadResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><UploadId>u1</UploadId></InitiateMultipartUploadResult>`)
		case r.Method == http.MethodGet:
			io.WriteString(w, `<ListMultipartUploadsResult><Upload><Key>p/a</Key><UploadId>u0</UploadId><Initiated>2026-12-30T01:02:03.000Z</Initiated></Upload></ListMultipartUploadsResult>`)
		case r.URL.Query().Get("uploadId") == "gone":
			w.WriteHeader(http.StatusNotFound)
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer srv.Close()
	c := &Client{Endpoint: srv.URL, Region: "us-east-1", Bucket: "b", AccessKey: "a", SecretKey: "s", PathStyle: true}
	ctx := context.Background()
	if id, err := c.StartUpload(ctx, "p/a"); err != nil || id != "u1" {
		t.Fatalf("start: %q %v", id, err)
	}
	if _, err := c.StartUpload(ctx, "p/none"); err == nil {
		t.Error("an upload without an ID")
	}
	left, err := c.Uploads(ctx, "p/")
	if err != nil || len(left) != 1 || left[0].Key != "p/a" || left[0].ID != "u0" || left[0].Started.Day() != 30 {
		t.Fatalf("list: %+v %v", left, err)
	}
	for _, id := range []string{"u0", "gone"} {
		if err := c.AbortUpload(ctx, "p/a", id); err != nil {
			t.Errorf("abort %s: %v", id, err)
		}
	}
	if want := "POST /b/p/a?uploads=|POST /b/p/none?uploads=|GET /b/?prefix=p%2F&uploads=|DELETE /b/p/a?uploadId=u0|DELETE /b/p/a?uploadId=gone"; strings.Join(seen, "|") != want {
		t.Errorf("seen %s", strings.Join(seen, "|"))
	}
}
