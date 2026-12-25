package gitsource

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// failing answers with fail for the first requests and with serve after.
func failing(t *testing.T, times int32, fail, serve http.HandlerFunc) (*httptest.Server, *atomic.Int32) {
	var asked atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if asked.Add(1) <= times {
			fail(w, r)
			return
		}
		serve(w, r)
	}))
	t.Cleanup(srv.Close)
	old := readWait
	readWait = time.Millisecond
	t.Cleanup(func() { readWait = old })
	return srv, &asked
}

func answer(code int) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(code) }
}

// hangUp breaks the connection without an answer.
func hangUp(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }

func TestReadsTryAgain(t *testing.T) {
	file := func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("services: {}")) }
	refs := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/x-git-upload-pack-advertisement")
		_, _ = w.Write([]byte(advertisement()))
	}
	cut := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/x-git-upload-pack-advertisement")
		w.Header().Set("Content-Length", "100")
		_, _ = w.Write([]byte("0"))
	}
	for name, fail := range map[string]http.HandlerFunc{
		"429": answer(http.StatusTooManyRequests), "500": answer(http.StatusInternalServerError),
		"503": answer(http.StatusServiceUnavailable), "no answer": hangUp, "half an answer": cut,
	} {
		t.Run(name, func(t *testing.T) {
			srv, asked := failing(t, 2, fail, file)
			defer func(old string) { rawGitHub = old }(rawGitHub)
			rawGitHub = srv.URL
			got, err := ReadFile(context.Background(), srv.Client(), "", "https://github.com/acme/shop", "abc", "compose.yaml", "")
			if err != nil || string(got) != "services: {}" || asked.Load() != 3 {
				t.Errorf("file: %q, %v after %d requests", got, err, asked.Load())
			}
			srv, asked = failing(t, 2, fail, refs)
			sha, err := ResolveBranch(context.Background(), srv.Client(), srv.URL+"/acme/web.git", "main", "")
			if err != nil || sha != mainSHA || asked.Load() != 3 {
				t.Errorf("branch: %q, %v after %d requests", sha, err, asked.Load())
			}
		})
	}
}

// A host that stays broken is asked three times, and its answer is the error.
func TestReadsGiveUp(t *testing.T) {
	srv, asked := failing(t, 100, answer(http.StatusBadGateway), nil)
	_, err := ResolveBranch(context.Background(), srv.Client(), srv.URL+"/acme/web.git", "main", "")
	if err == nil || !strings.Contains(err.Error(), "answered 502 Bad Gateway") || asked.Load() != 3 {
		t.Errorf("%v after %d requests", err, asked.Load())
	}
}

// What another try cannot mend is asked for once.
func TestReadsOnlyOnce(t *testing.T) {
	for name, c := range map[string]struct {
		fail http.HandlerFunc
		want string
	}{
		"missing or private": {answer(http.StatusNotFound), ErrAccess.Error()},
		"not a git host":     {answer(http.StatusTeapot), "answered 418"},
		"asks for an hour": {func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Retry-After", "3600")
			w.WriteHeader(http.StatusTooManyRequests)
		}, "answered 429"},
	} {
		srv, asked := failing(t, 100, c.fail, nil)
		_, err := ResolveBranch(context.Background(), srv.Client(), srv.URL+"/acme/web.git", "main", "")
		if err == nil || !strings.Contains(err.Error(), c.want) || asked.Load() != 1 {
			t.Errorf("%s: %v after %d requests", name, err, asked.Load())
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	srv, asked := failing(t, 100, func(w http.ResponseWriter, _ *http.Request) {
		cancel()
		w.WriteHeader(http.StatusBadGateway)
	}, nil)
	if _, err := ResolveBranch(ctx, srv.Client(), srv.URL+"/acme/web.git", "main", ""); err == nil || asked.Load() != 1 {
		t.Errorf("cancelled: %v after %d requests", err, asked.Load())
	}
	if _, err := ReadFile(ctx, srv.Client(), "", srv.URL+"/acme/web.git", "abc", "x", ""); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled before: %v", err)
	}
}
