package ai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

// streamed writes a message as the API streams it.
func streamed(w http.ResponseWriter, stop string, blocks ...string) {
	w.Header().Set("Content-Type", "text/event-stream")
	send := func(kind, data string) { fmt.Fprintf(w, "event: %s\ndata: %s\n\n", kind, data) }
	send("message_start", `{"type":"message_start","message":{"id":"m","type":"message","role":"assistant","model":"claude-opus-5-5","content":[],"stop_reason":null,"usage":{"input_tokens":100,"output_tokens":1}}}`)
	for i, b := range blocks {
		if input, ok := strings.CutPrefix(b, "tool:"); ok {
			name, args, _ := strings.Cut(input, " ")
			raw, _ := json.Marshal(args)
			send("content_block_start", fmt.Sprintf(`{"type":"content_block_start","index":%d,"content_block":{"type":"tool_use","id":"tu_%d","name":%q,"input":{}}}`, i, i, name))
			send("content_block_delta", fmt.Sprintf(`{"type":"content_block_delta","index":%d,"delta":{"type":"input_json_delta","partial_json":%s}}`, i, raw))
		} else {
			raw, _ := json.Marshal(b)
			send("content_block_start", fmt.Sprintf(`{"type":"content_block_start","index":%d,"content_block":{"type":"text","text":""}}`, i))
			send("content_block_delta", fmt.Sprintf(`{"type":"content_block_delta","index":%d,"delta":{"type":"text_delta","text":%s}}`, i, raw))
		}
		send("content_block_stop", fmt.Sprintf(`{"type":"content_block_stop","index":%d}`, i))
	}
	send("message_delta", fmt.Sprintf(`{"type":"message_delta","delta":{"stop_reason":%q,"stop_sequence":null},"usage":{"output_tokens":20}}`, stop))
	send("message_stop", `{"type":"message_stop"}`)
}

func TestConverse(t *testing.T) {
	round := 0
	a := fakeAnthropic(t, func(w http.ResponseWriter, body map[string]any) {
		round++
		messages, _ := body["messages"].([]any)
		if round == 1 {
			if len(messages) != 3 || body["stream"] != true || body["cache_control"] == nil {
				t.Errorf("first request: %v", body)
			}
			tools, _ := body["tools"].([]any)
			schema, _ := tools[0].(map[string]any)["input_schema"].(map[string]any)
			if props, _ := schema["properties"].(map[string]any); len(tools) != 1 || props["service"] == nil {
				t.Errorf("tools: %v", body["tools"])
			}
			streamed(w, "tool_use", "I'll read the logs.", `tool:get_logs {"service":"web"}`)
			return
		}
		raw, _ := json.Marshal(messages[len(messages)-1])
		if !strings.Contains(string(raw), "out of memory") || !strings.Contains(string(raw), "tool_result") {
			t.Errorf("the tool's result did not reach the model: %s", raw)
		}
		streamed(w, "end_turn", "**It ran out of memory.**")
	})
	var pieces []string
	rep, err := a.Converse(context.Background(), Conversation{System: AskSystemPrompt, Question: "why?", Earlier: []Turn{{"hi", "hello"}},
		Tools: []Callable{{Name: "get_logs", Description: "Read logs.", Schema: json.RawMessage(`{"type":"object","properties":{"service":{"type":"string"}},"required":["service"],"additionalProperties":false}`),
			Call: func(_ context.Context, input json.RawMessage) (string, error) {
				if string(input) != `{"service":"web"}` {
					t.Errorf("input %s", input)
				}
				return "out of memory", nil
			}}},
		Text: func(s string) { pieces = append(pieces, s) }})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Text != "**It ran out of memory.**" || rep.InputTokens != 200 || rep.OutputTokens != 40 || len(pieces) != 2 {
		t.Fatalf("%+v %q", rep, pieces)
	}
}

func TestConverseEnds(t *testing.T) {
	calls := 0
	tool := Callable{Name: "get_logs", Description: "Read logs.", Schema: json.RawMessage(`{"type":"object","properties":{}}`),
		Call: func(context.Context, json.RawMessage) (string, error) {
			calls++
			return "", errors.New("no such service")
		}}
	a := fakeAnthropic(t, func(w http.ResponseWriter, _ map[string]any) { streamed(w, "tool_use", `tool:get_logs {}`) })
	if _, err := a.Converse(context.Background(), Conversation{Question: "why?", Tools: []Callable{tool}}); !errors.Is(err, ErrTooLong) || calls >= MaxRounds+1 || calls < MaxRounds-1 {
		t.Fatalf("a model that never answers: %v after %d calls", err, calls)
	}
	a = fakeAnthropic(t, func(w http.ResponseWriter, _ map[string]any) { streamed(w, "refusal") })
	if _, err := a.Converse(context.Background(), Conversation{Question: "why?"}); !errors.Is(err, ErrRefused) {
		t.Fatalf("refusal: %v", err)
	}
	a = fakeAnthropic(t, func(w http.ResponseWriter, _ map[string]any) {
		w.WriteHeader(http.StatusPaymentRequired)
		_, _ = io.WriteString(w, `{"type":"error","error":{"type":"billing_error","message":"x"}}`)
	})
	if _, err := a.Converse(context.Background(), Conversation{Question: "why?"}); err == nil || !strings.Contains(err.Error(), "no credit left") {
		t.Fatalf("no credit: %v", err)
	}
}
