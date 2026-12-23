package api

import (
	"errors"
	"io"
	"mime"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/Disdemon/Slipway/internal/controlplane"
	"github.com/Disdemon/Slipway/internal/files"
)

// The Files tab of a service. Developers and up may use it, as they may
// open a shell, which shows the same. The audit log has who opened,
// downloaded or changed which file, never what is in it. See
// docs/adr/0069-file-browser.md.

// failFile is fail, with a code the dashboard can act on.
func (s *server) failFile(w http.ResponseWriter, err error) {
	var e *files.Error
	if !errors.As(err, &e) {
		s.fail(w, err)
		return
	}
	status := http.StatusServiceUnavailable
	switch {
	case errors.Is(err, controlplane.ErrInvalidArgument):
		status = http.StatusBadRequest
	case errors.Is(err, controlplane.ErrNotFound):
		status = http.StatusNotFound
	case errors.Is(err, controlplane.ErrForbidden):
		status = http.StatusForbidden
	case errors.Is(err, controlplane.ErrConflict):
		status = http.StatusConflict
	}
	writeJSON(w, status, map[string]string{"error": e.Message, "code": e.Code})
}

func (s *server) listFiles(w http.ResponseWriter, r *http.Request) {
	out, err := s.cp.ListFiles(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"), r.URL.Query().Get("path"))
	if err != nil {
		s.failFile(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *server) readFile(w http.ResponseWriter, r *http.Request) {
	out, err := s.cp.ReadFile(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"), r.URL.Query().Get("path"))
	if err != nil {
		s.failFile(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// SaveFileRequest is a file's new text.
type SaveFileRequest struct {
	Path string `json:"path"`
	Text string `json:"text"`
	// Version is the one the text was made from, "new" for a file that is
	// not there yet, or "any" to replace whatever is there.
	Version string `json:"version"`
}

func (s *server) saveFile(w http.ResponseWriter, r *http.Request) {
	note := auditNoteFrom(r.Context())
	// Until the path is known, and in place of the text after that.
	note.set("request", map[string]any{"bytes": r.ContentLength})
	var req SaveFileRequest
	// JSON writes some characters as six.
	if !decodeStrict(w, r, &req, 6*files.MaxText+64<<10) {
		return
	}
	note.set("request", map[string]any{"path": req.Path, "bytes": len(req.Text), "version": req.Version})
	if len(req.Text) > files.MaxText {
		writeError(w, http.StatusRequestEntityTooLarge, "the text is longer than 1 MiB; upload it as a file instead")
		return
	}
	v, err := s.cp.WriteFile(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"), req.Path, req.Version, int64(len(req.Text)), strings.NewReader(req.Text))
	if err != nil {
		s.failFile(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"version": v})
}

// uploadFile takes a file as the body, for the path in the query.
func (s *server) uploadFile(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	auditNoteFrom(r.Context()).set("request", map[string]any{"path": q.Get("path"), "bytes": r.ContentLength, "replace": q.Get("replace") == "true"})
	switch {
	case r.ContentLength < 0:
		writeError(w, http.StatusLengthRequired, "say how long the file is, with Content-Length")
		return
	case r.ContentLength > files.MaxUpload:
		writeError(w, http.StatusRequestEntityTooLarge, "a file can be up to "+strconv.Itoa(files.MaxUpload>>20)+" MiB")
		return
	}
	version := files.NewFile
	if q.Get("replace") == "true" {
		version = files.AnyVersion
	}
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(controlplane.FileTransfer))
	v, err := s.cp.WriteFile(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"), q.Get("path"), version, r.ContentLength, r.Body)
	if err != nil {
		s.failFile(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"version": v})
}

// downloadFile sends a file, or a folder as a .tar.gz.
func (s *server) downloadFile(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Query().Get("path")
	started := false
	err := s.cp.FetchFile(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"), p, func(d files.Download) io.Writer {
		started = true
		name := path.Base(path.Clean(p))
		if name == "/" || name == "." {
			name = "files"
		}
		if d.Folder {
			name += ".tar.gz"
		} else if d.Size > 0 {
			w.Header().Set("Content-Length", strconv.FormatInt(d.Size, 10))
		}
		// A file from an app is never shown as a page of the dashboard's.
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
		_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(controlplane.FileTransfer))
		w.WriteHeader(http.StatusOK)
		return w
	})
	switch {
	case err == nil:
		_ = http.NewResponseController(w).SetWriteDeadline(time.Time{})
	case !started:
		s.failFile(w, err)
	default:
		auditNoteFrom(r.Context()).set("cut_off", true)
		s.log.Warn("a download was cut off", "service", r.PathValue("project")+"/"+r.PathValue("name"), "err", err)
		// The browser must not take what it has for the whole file.
		panic(http.ErrAbortHandler)
	}
}

func (s *server) changeFiles(w http.ResponseWriter, r *http.Request) {
	var req controlplane.FileChange
	if !decodeStrict(w, r, &req, 64<<10) {
		return
	}
	if err := s.cp.ChangeFiles(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"), req); err != nil {
		s.failFile(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
