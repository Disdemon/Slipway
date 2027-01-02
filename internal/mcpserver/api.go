// Package mcpserver is DokForge's MCP server: tools an AI agent such as
// Claude Code or Cursor calls to deploy, inspect and fix what DokForge runs.
// Every tool calls DokForge's public API with the agent's token, so the
// member's role, the token's scope, the AI policies and the audit log all
// apply as they do to the CLI. See docs/adr/0040-mcp-server.md.
package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// API calls DokForge's public API as one token.
type API struct {
	// Base is the server's address, such as https://panel.example.com.
	Base  string
	Token string
	// HTTP sends the requests; nil uses a client with a timeout.
	HTTP *http.Client
	// UserAgent names the agent in the audit log.
	UserAgent string
	// Header replaces the token with other headers, for requests that act as
	// one that came in.
	Header http.Header
}

// APIError is an error answer from the API.
type APIError struct {
	Status  int
	Message string
}

func (e *APIError) Error() string { return e.Message }

func (a *API) client() *http.Client {
	if a.HTTP != nil {
		return a.HTTP
	}
	return &http.Client{Timeout: 2 * time.Minute}
}

// do sends a request and decodes the JSON answer into out, if not nil.
func (a *API) do(ctx context.Context, method, path string, body, out any) error {
	var rd io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(a.Base, "/")+path, rd)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range a.Header {
		req.Header[k] = v
	}
	if a.Token != "" {
		req.Header.Set("Authorization", "Bearer "+a.Token)
	}
	req.Header.Set("User-Agent", a.UserAgent)
	res, err := a.client().Do(req)
	if err != nil {
		return fmt.Errorf("could not reach DokForge: %w", err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 8<<20))
	if err != nil {
		return err
	}
	if res.StatusCode >= 300 {
		var e struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(raw, &e)
		if e.Error == "" {
			e.Error = fmt.Sprintf("DokForge answered %s", res.Status)
		}
		return &APIError{Status: res.StatusCode, Message: e.Error}
	}
	if out == nil || len(raw) == 0 {
		return nil
	}
	return json.Unmarshal(raw, out)
}

// projectPath is a project's API path.
func projectPath(project string) string {
	return "/api/v1/projects/" + url.PathEscape(project)
}

// servicePath is a service's API path, then suffix, then its environment.
func servicePath(project, env, name, suffix string, q url.Values) string {
	if q == nil {
		q = url.Values{}
	}
	if env != "" && env != "production" {
		q.Set("environment", env)
	}
	p := projectPath(project) + "/services/" + url.PathEscape(name) + suffix
	if len(q) > 0 {
		p += "?" + q.Encode()
	}
	return p
}

type inProcessKey struct{}

// InProcess reports whether a tool made a request, through
// HandlerTransport. No request from outside can say so.
func InProcess(ctx context.Context) bool { return ctx.Value(inProcessKey{}) != nil }

// HandlerTransport sends requests straight to an http.Handler in the same
// process, as dokd's /mcp endpoint does with its own API. From names the
// client the requests act for, for the audit log.
type HandlerTransport struct {
	Handler http.Handler
	From    string
}

// RoundTrip implements http.RoundTripper.
func (t HandlerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Body == nil {
		r.Body = http.NoBody
	}
	r = r.Clone(context.WithValue(r.Context(), inProcessKey{}, true))
	r.RemoteAddr = t.From
	r.RequestURI = r.URL.RequestURI()
	w := &recorder{header: http.Header{}, status: http.StatusOK}
	t.Handler.ServeHTTP(w, r)
	return &http.Response{
		Status:        http.StatusText(w.status),
		StatusCode:    w.status,
		Proto:         "HTTP/1.1",
		ProtoMajor:    1,
		ProtoMinor:    1,
		Header:        w.header,
		Body:          io.NopCloser(&w.body),
		ContentLength: int64(w.body.Len()),
		Request:       r,
	}, nil
}

// recorder is the response of a request served in process.
type recorder struct {
	header http.Header
	status int
	wrote  bool
	body   bytes.Buffer
}

func (w *recorder) Header() http.Header { return w.header }

func (w *recorder) WriteHeader(status int) {
	if !w.wrote {
		w.status, w.wrote = status, true
	}
}

func (w *recorder) Write(p []byte) (int, error) {
	w.wrote = true
	if w.body.Len()+len(p) > 16<<20 {
		return 0, errors.New("response too large")
	}
	return w.body.Write(p)
}

func withValue(r *http.Request, key, value any) context.Context {
	return context.WithValue(r.Context(), key, value)
}

func quote(s string) string {
	raw, _ := json.Marshal(s)
	return string(raw)
}
