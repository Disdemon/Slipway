package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Disdemon/Slipway/internal/ai"
	"github.com/Disdemon/Slipway/internal/controlplane"
	"github.com/Disdemon/Slipway/internal/mcpserver"
	"github.com/Disdemon/Slipway/internal/version"
)

// Asking and changing in the search box: see docs/adr/0103-ask-or-change.md.

type askedKey struct{}

// askedFor marks the requests slipd makes to itself to answer a question.
// Nothing from outside can carry it.
func askedFor(ctx context.Context) bool {
	on, _ := ctx.Value(askedKey{}).(bool)
	return on
}

// AskEvent is one line of the answer of POST /api/v1/ai/ask, which arrives
// while the question is being answered.
type AskEvent struct {
	// Kind is step when something is looked up or changed, text for a piece
	// of what the model writes, answer at the end, or error.
	Kind string `json:"kind"`
	Text string `json:"text,omitempty"`
	// Tool and Input are what a step does.
	Tool  string          `json:"tool,omitempty"`
	Input json.RawMessage `json:"input,omitempty"`
	// Changed is what now waits for a yes, with an answer or an error.
	Changed      []mcpserver.Touched `json:"changed,omitempty"`
	Model        string              `json:"model,omitempty"`
	InputTokens  int                 `json:"input_tokens,omitempty"`
	OutputTokens int                 `json:"output_tokens,omitempty"`
}

// ask answers POST /api/v1/ai/ask, a line of JSON for each AskEvent. The
// tools the model gets call this API as the member who asks, so they can see
// and do what the member can.
func (s *server) ask(w http.ResponseWriter, r *http.Request) {
	var req controlplane.AskRequest
	if !decodeStrict(w, r, &req, 256<<10) {
		return
	}
	if req.Project != "" && !principalFrom(r.Context()).User.CanReach(req.Project) {
		writeError(w, http.StatusNotFound, "project "+req.Project+" does not exist")
		return
	}
	var mu sync.Mutex // what is sent, and what follows
	var changed []mcpserver.Touched
	var used []string
	started := false
	out := http.NewResponseController(w)
	send := func(e AskEvent) {
		mu.Lock()
		defer mu.Unlock()
		if !started {
			started = true
			w.Header().Set("Content-Type", "application/x-ndjson")
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("X-Accel-Buffering", "no")
			_ = out.SetWriteDeadline(time.Time{})
			w.WriteHeader(http.StatusOK)
		}
		_ = json.NewEncoder(w).Encode(e)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
	}
	tools, closeTools, err := s.askTools(r, func(t mcpserver.Touched) {
		mu.Lock()
		defer mu.Unlock()
		if !slices.Contains(changed, t) {
			changed = append(changed, t)
		}
	})
	if err != nil {
		s.fail(w, err)
		return
	}
	defer closeTools()
	for i, t := range tools {
		tools[i].Call = func(ctx context.Context, input json.RawMessage) (string, error) {
			mu.Lock()
			used = append(used, t.Name)
			mu.Unlock()
			send(AskEvent{Kind: "step", Tool: t.Name, Input: input})
			return t.Call(ctx, input)
		}
	}
	rep, err := s.cp.Ask(r.Context(), req, tools, func(piece string) { send(AskEvent{Kind: "text", Text: piece}) })
	note := auditNoteFrom(r.Context())
	note.set("looked_at", used)
	note.set("tokens", rep.InputTokens+rep.OutputTokens)
	if err != nil {
		note.set("error", err.Error())
		if !started {
			s.fail(w, err)
			return
		}
		send(AskEvent{Kind: "error", Text: err.Error(), Changed: changed})
		return
	}
	send(AskEvent{Kind: "answer", Text: rep.Text, Changed: changed, Model: rep.Model, InputTokens: rep.InputTokens, OutputTokens: rep.OutputTokens})
}

// askTools are the MCP server's tools, calling this API in process with the
// sign-in the question came with.
func (s *server) askTools(r *http.Request, touched func(mcpserver.Touched)) ([]ai.Callable, func(), error) {
	head := http.Header{RequestHeader: {"1"}}
	for _, k := range []string{"Authorization", "Cookie"} {
		if v := r.Header.Values(k); len(v) > 0 {
			head[k] = v
		}
	}
	api := &mcpserver.API{Base: "http://slipd", Header: head, UserAgent: r.UserAgent(),
		HTTP: &http.Client{Transport: mcpserver.HandlerTransport{Handler: s.self, From: r.RemoteAddr}}}
	var who mcpserver.Session
	who.User.Role = principalFrom(r.Context()).User.Role
	server := mcpserver.NewAsk(api, who, mcpserver.Options{Version: version.Version}, touched)

	ctx := context.WithValue(r.Context(), askedKey{}, true)
	here, there := mcp.NewInMemoryTransports()
	ss, err := server.Connect(ctx, there, nil)
	if err != nil {
		return nil, nil, err
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "slipd", Version: version.Version}, nil)
	cs, err := client.Connect(ctx, here, nil)
	if err != nil {
		_ = ss.Close()
		return nil, nil, err
	}
	closeAll := func() { _ = cs.Close(); _ = ss.Close() }
	var tools []ai.Callable
	for t, err := range cs.Tools(ctx, nil) {
		if err != nil {
			closeAll()
			return nil, nil, err
		}
		schema, err := json.Marshal(t.InputSchema)
		if err != nil {
			closeAll()
			return nil, nil, err
		}
		tools = append(tools, ai.Callable{Name: t.Name, Description: t.Description, Schema: schema,
			Call: func(ctx context.Context, input json.RawMessage) (string, error) {
				res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: t.Name, Arguments: input})
				if err != nil {
					return "", err
				}
				text := ""
				for _, c := range res.Content {
					if c, ok := c.(*mcp.TextContent); ok {
						text += c.Text
					}
				}
				if res.IsError {
					return "", errors.New(text)
				}
				return compact(text), nil
			}})
	}
	return tools, closeAll, nil
}

// compact drops the spaces that are only there to read JSON by eye.
func compact(text string) string {
	var v json.RawMessage
	if json.Unmarshal([]byte(text), &v) != nil {
		return text
	}
	out, err := json.Marshal(v)
	if err != nil {
		return text
	}
	return string(out)
}

// askedBy names who the changes made for a question are by.
func askedBy(name string) string { return fmt.Sprintf("AI, asked by %s", name) }
