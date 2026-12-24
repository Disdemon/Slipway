package backup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	agentv1 "github.com/Disdemon/Slipway/gen/go/slipway/agent/v1"
)

// The server restic talks to: its REST protocol, version 2, on a socket the
// restic container shares with the agent. It holds no keys of the storage:
// for each object it asks slipd, which answers with a URL for that one, so
// the data goes between this server and the bucket.

// repoPath is where the repository is on the server.
const repoPath = "/repo/"

// listType is the content type of a version 2 listing.
const listType = "application/vnd.x.restic.rest.v2"

var (
	objectTypes = []string{"keys", "locks", "data", "index", "snapshots"}
	objectName  = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// repository serves one job's repository.
type repository struct {
	// ask asks slipd about one object, for this job.
	ask  func(ctx context.Context, op agentv1.ObjectOp, typ, name string, size int64) (*agentv1.BackupObjectResponse, error)
	http *http.Client

	mu   sync.Mutex
	last error
}

// reason is why the last request that failed did, which restic's own message
// does not say.
func (s *repository) reason() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.last == nil {
		return ""
	}
	return s.last.Error()
}

func (s *repository) fail(w http.ResponseWriter, code int, err error) {
	s.mu.Lock()
	s.last = err
	s.mu.Unlock()
	http.Error(w, err.Error(), code)
}

// refused answers an error of slipd's: what it forbids is not tried again.
func (s *repository) refused(w http.ResponseWriter, err error) {
	code := http.StatusInternalServerError
	switch status.Code(err) {
	case codes.NotFound, codes.PermissionDenied, codes.InvalidArgument:
		code = http.StatusForbidden
	}
	if st, ok := status.FromError(err); ok {
		err = errors.New(st.Message())
	}
	s.fail(w, code, err)
}

func (s *repository) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p, ok := strings.CutPrefix(r.URL.Path, repoPath)
	if !ok {
		http.NotFound(w, r)
		return
	}
	typ, name, sub := strings.Cut(p, "/")
	switch {
	case p == "" && r.Method == http.MethodPost && r.URL.Query().Get("create") == "true":
		// Folders need no making in a bucket.
	case p == "config":
		s.object(w, r, "config", "")
	case sub && slices.Contains(objectTypes, typ) && name == "" && r.Method == http.MethodGet:
		s.list(w, r, typ)
	case sub && slices.Contains(objectTypes, typ) && objectName.MatchString(name):
		s.object(w, r, typ, name)
	default:
		http.NotFound(w, r)
	}
}

func (s *repository) list(w http.ResponseWriter, r *http.Request, typ string) {
	resp, err := s.ask(r.Context(), agentv1.ObjectOp_OBJECT_OP_LIST, typ, "", 0)
	if err != nil {
		s.refused(w, err)
		return
	}
	type entry struct {
		Name string `json:"name"`
		Size uint64 `json:"size"`
	}
	out := []entry{}
	for _, o := range resp.GetObjects() {
		out = append(out, entry{o.GetName(), o.GetSize()})
	}
	w.Header().Set("Content-Type", listType)
	_ = json.NewEncoder(w).Encode(out)
}

func (s *repository) object(w http.ResponseWriter, r *http.Request, typ, name string) {
	switch r.Method {
	case http.MethodHead:
		resp, err := s.ask(r.Context(), agentv1.ObjectOp_OBJECT_OP_STAT, typ, name, 0)
		switch {
		case err != nil:
			s.refused(w, err)
		case !resp.GetExists():
			w.WriteHeader(http.StatusNotFound)
		default:
			w.Header().Set("Content-Length", strconv.FormatUint(resp.GetSize(), 10))
		}
	case http.MethodGet:
		s.get(w, r, typ, name)
	case http.MethodPost:
		s.put(w, r, typ, name)
	case http.MethodDelete:
		if _, err := s.ask(r.Context(), agentv1.ObjectOp_OBJECT_OP_DELETE, typ, name, 0); err != nil {
			s.refused(w, err)
		}
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (s *repository) get(w http.ResponseWriter, r *http.Request, typ, name string) {
	resp, err := s.ask(r.Context(), agentv1.ObjectOp_OBJECT_OP_GET, typ, name, 0)
	if err != nil {
		s.refused(w, err)
		return
	}
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, resp.GetUrl(), nil)
	if err != nil {
		s.fail(w, http.StatusInternalServerError, redact(err))
		return
	}
	// restic reads parts of packs.
	if rng := r.Header.Get("Range"); rng != "" {
		req.Header.Set("Range", rng)
	}
	got, err := s.http.Do(req)
	if err != nil {
		s.fail(w, http.StatusInternalServerError, fmt.Errorf("download: %w", redact(err)))
		return
	}
	defer got.Body.Close()
	switch got.StatusCode {
	case http.StatusOK, http.StatusPartialContent:
	case http.StatusNotFound:
		w.WriteHeader(http.StatusNotFound)
		return
	default:
		s.fail(w, http.StatusInternalServerError, fmt.Errorf("download: storage answered %s%s", got.Status, storageMessage(got.Body)))
		return
	}
	for _, h := range []string{"Content-Length", "Content-Range"} {
		if v := got.Header.Get(h); v != "" {
			w.Header().Set(h, v)
		}
	}
	w.WriteHeader(got.StatusCode)
	_, _ = io.Copy(w, got.Body)
}

func (s *repository) put(w http.ResponseWriter, r *http.Request, typ, name string) {
	size := r.ContentLength
	if size < 0 {
		s.fail(w, http.StatusLengthRequired, errors.New("an object of unknown size"))
		return
	}
	resp, err := s.ask(r.Context(), agentv1.ObjectOp_OBJECT_OP_PUT, typ, name, size)
	if err != nil {
		s.refused(w, err)
		return
	}
	if resp.GetExists() {
		// restic tries again when an answer was lost: what is there under
		// this name and of this size is what it sends. config is not named
		// after what is in it.
		if typ == "config" || resp.GetSize() != uint64(size) {
			s.fail(w, http.StatusForbidden, fmt.Errorf("%s %s is in the storage already", typ, name))
			return
		}
		_, _ = io.Copy(io.Discard, r.Body)
		return
	}
	var body io.Reader = http.NoBody
	if size > 0 {
		body = io.NopCloser(r.Body)
	}
	req, err := http.NewRequestWithContext(r.Context(), http.MethodPut, resp.GetUrl(), body)
	if err != nil {
		s.fail(w, http.StatusInternalServerError, redact(err))
		return
	}
	req.ContentLength = size
	got, err := s.http.Do(req)
	if err != nil {
		s.fail(w, http.StatusInternalServerError, fmt.Errorf("upload: %w", redact(err)))
		return
	}
	defer got.Body.Close()
	if got.StatusCode >= 300 {
		s.fail(w, http.StatusInternalServerError, fmt.Errorf("upload: storage answered %s%s", got.Status, storageMessage(got.Body)))
	}
}
