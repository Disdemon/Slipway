package backup

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
)

// partStore is a bucket that takes one object in parts.
type partStore struct {
	mu      sync.Mutex
	parts   map[string][]byte
	object  []byte
	aborted bool
	// answer, if it returns true, has answered in the bucket's place.
	answer func(w http.ResponseWriter, r *http.Request) bool
	seen   []string
}

func (s *partStore) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	part := r.URL.Query().Get("partNumber")
	s.seen = append(s.seen, r.Method+part)
	body, _ := io.ReadAll(r.Body)
	if s.answer != nil && s.answer(w, r) {
		return
	}
	switch r.Method {
	case http.MethodPut:
		s.parts[part] = body
		w.Header().Set("ETag", `"tag-`+part+`"`)
	case http.MethodPost:
		var list completed
		if err := xml.Unmarshal(body, &list); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		s.object = nil
		for _, p := range list.Parts {
			if p.ETag != fmt.Sprintf(`"tag-%d"`, p.Number) {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			s.object = append(s.object, s.parts[fmt.Sprint(p.Number)]...)
		}
		io.WriteString(w, `<?xml version="1.0"?><CompleteMultipartUploadResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><ETag>"all"</ETag></CompleteMultipartUploadResult>`)
	case http.MethodDelete:
		s.aborted = true
		w.WriteHeader(http.StatusNoContent)
	}
}

const partOf = 1000

func inParts(t *testing.T, s *partStore, size int64) (*Runner, func(ctx context.Context, body []byte) error) {
	t.Helper()
	s.parts = map[string][]byte{}
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	r := &Runner{Retry: []time.Duration{0, 0},
		Upload: func(_ context.Context, workload string, number uint64, n int64) (*agentv1.GetBackupURLResponse, error) {
			if workload != "shop-db" || number != 7 || n != size {
				t.Errorf("asked for %s %d with %d bytes", workload, number, n)
			}
			m := &agentv1.MultipartUpload{PartSize: partOf, CompleteUrl: srv.URL + "/o?uploadId=u&X-Amz-Signature=x", AbortUrl: srv.URL + "/o?uploadId=u&X-Amz-Signature=x"}
			for i := int64(0); i*partOf < size; i++ {
				m.PartUrls = append(m.PartUrls, fmt.Sprintf("%s/o?partNumber=%d&uploadId=u&X-Amz-Signature=x", srv.URL, i+1))
			}
			return &agentv1.GetBackupURLResponse{Multipart: m}, nil
		}}
	r.defaults()
	return r, func(ctx context.Context, body []byte) error {
		return r.upload(ctx, &agentv1.Backup{Workload: "shop-db", Number: 7}, bytes.NewReader(body), size)
	}
}

func numbered(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i / 7)
	}
	return b
}

func TestUploadInParts(t *testing.T) {
	for _, size := range []int{1, partOf, partOf + 1, 3 * partOf, 3*partOf + 500} {
		s := &partStore{}
		_, upload := inParts(t, s, int64(size))
		want := numbered(size)
		if err := upload(context.Background(), want); err != nil {
			t.Fatalf("%d bytes: %v", size, err)
		}
		if !bytes.Equal(s.object, want) || s.aborted {
			t.Errorf("%d bytes: stored %d, aborted %v", size, len(s.object), s.aborted)
		}
	}
}

// A part that is cut off, or that the storage is too busy for, is sent again,
// whole and alone. So is the list of parts, whose answer can turn into an error
// after it said 200.
func TestPartsAreSentAgain(t *testing.T) {
	tries := map[string]int{}
	s := &partStore{answer: func(w http.ResponseWriter, r *http.Request) bool {
		k := r.Method + r.URL.Query().Get("partNumber")
		tries[k]++
		switch {
		case k == "PUT2" && tries[k] == 1:
			w.WriteHeader(http.StatusServiceUnavailable)
			io.WriteString(w, "<Error><Code>SlowDown</Code><Message>Please reduce your request rate.</Message></Error>")
			return true
		case k == "PUT2" && tries[k] == 2:
			panic(http.ErrAbortHandler)
		case k == "POST" && tries[k] == 1:
			io.WriteString(w, "\n\n<Error><Code>InternalError</Code><Message>We encountered an internal error.</Message></Error>")
			return true
		}
		return false
	}}
	_, upload := inParts(t, s, 2500)
	want := numbered(2500)
	if err := upload(context.Background(), want); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(s.seen, " "); got != "PUT1 PUT2 PUT2 PUT2 PUT3 POST POST" || !bytes.Equal(s.object, want) || s.aborted {
		t.Fatalf("saw %s, stored %d bytes, aborted %v", got, len(s.object), s.aborted)
	}
}

// An upload that does not work says why, without a URL, and leaves nothing
// behind.
func TestFailedPartsAreRemoved(t *testing.T) {
	for name, c := range map[string]struct {
		answer func(w http.ResponseWriter, r *http.Request) bool
		want   string
		seen   string
	}{
		"refused": {func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Query().Get("partNumber") != "2" {
				return false
			}
			w.WriteHeader(http.StatusForbidden)
			io.WriteString(w, "<Error><Code>AccessDenied</Code><Message>Request has expired</Message></Error>")
			return true
		}, "part 2 of 3: upload: storage answered 403 Forbidden: Request has expired", "PUT1 PUT2 DELETE"},
		"never answers": {func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Query().Get("partNumber") == "1" {
				panic(http.ErrAbortHandler)
			}
			return false
		}, "part 1 of 3: upload: Put: ", "PUT1 PUT1 PUT1 DELETE"},
		"no ETag": {func(_ http.ResponseWriter, r *http.Request) bool { return r.Method == http.MethodPut }, "no ETag", "PUT1 DELETE"},
		"not put together": {func(w http.ResponseWriter, r *http.Request) bool {
			if r.Method != http.MethodPost {
				return false
			}
			io.WriteString(w, "<Error><Code>InternalError</Code><Message>We encountered an internal error.</Message></Error>")
			return true
		}, "put the parts together: upload: storage answered InternalError: We encountered", "PUT1 PUT2 PUT3 POST POST POST DELETE"},
	} {
		s := &partStore{answer: c.answer}
		_, upload := inParts(t, s, 2500)
		err := upload(context.Background(), numbered(2500))
		if err == nil || !strings.Contains(err.Error(), c.want) || strings.Contains(err.Error(), "X-Amz") {
			t.Errorf("%s: %v", name, err)
		}
		if got := strings.Join(s.seen, " "); got != c.seen || !s.aborted {
			t.Errorf("%s: saw %s, aborted %v", name, got, s.aborted)
		}
	}
}

// One that is stopped removes its parts too.
func TestStoppedPartsAreRemoved(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	s := &partStore{answer: func(_ http.ResponseWriter, r *http.Request) bool {
		if r.URL.Query().Get("partNumber") == "2" {
			cancel()
		}
		return false
	}}
	_, upload := inParts(t, s, 2500)
	if err := upload(ctx, numbered(2500)); err == nil {
		t.Fatal("it went on")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.aborted || s.object != nil {
		t.Fatalf("saw %v", s.seen)
	}
}

// Parts that do not fit the backup are not uploaded.
func TestWrongParts(t *testing.T) {
	s := &partStore{}
	r, _ := inParts(t, s, 2500)
	err := r.uploadParts(context.Background(), &agentv1.MultipartUpload{PartSize: partOf, PartUrls: []string{"http://127.0.0.1:1/a"}, AbortUrl: "http://127.0.0.1:1/a"}, bytes.NewReader(numbered(2500)), 2500)
	if err == nil || !strings.Contains(err.Error(), "are not a backup of 2500") {
		t.Fatal(err)
	}
}

// A small backup that is cut off goes up again, whole, and so does one that
// dokd could not be asked about. One that is refused does not.
func TestSmallBackupIsSentAgain(t *testing.T) {
	s := &partStore{parts: map[string][]byte{}}
	srv := httptest.NewServer(s)
	defer srv.Close()
	asked := 0
	r := &Runner{Retry: []time.Duration{0, 0}, Upload: func(context.Context, string, uint64, int64) (*agentv1.GetBackupURLResponse, error) {
		if asked++; asked == 1 {
			return nil, errors.New("not connected to the control plane")
		}
		return &agentv1.GetBackupURLResponse{Url: srv.URL + "/o"}, nil
	}}
	r.defaults()
	s.answer = func(w http.ResponseWriter, _ *http.Request) bool {
		if len(s.seen) < 3 {
			panic(http.ErrAbortHandler)
		}
		return false
	}
	want := numbered(300)
	up := func() error {
		return r.upload(context.Background(), &agentv1.Backup{Workload: "shop-db", Number: 7}, bytes.NewReader(want), int64(len(want)))
	}
	if err := up(); err != nil || asked != 2 || !bytes.Equal(s.parts[""], want) {
		t.Fatalf("%v, asked %d, stored %d bytes", err, asked, len(s.parts[""]))
	}
	s.seen = nil
	s.answer = func(w http.ResponseWriter, _ *http.Request) bool { w.WriteHeader(http.StatusForbidden); return true }
	if err := up(); err == nil || len(s.seen) != 1 {
		t.Fatalf("refused: %v, sent %d times", err, len(s.seen))
	}
	asked = 0
	r.Upload = func(context.Context, string, uint64, int64) (*agentv1.GetBackupURLResponse, error) {
		asked++
		return nil, status.Error(codes.FailedPrecondition, "no bucket")
	}
	if err := up(); err == nil || asked != 1 {
		t.Fatalf("no bucket: %v, asked %d times", err, asked)
	}
}
