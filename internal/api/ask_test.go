package api

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Disdemon/DokForge/internal/ai"
	"github.com/Disdemon/DokForge/internal/controlplane"
)

// Ask uses the tools named in the question, with the input after each.
func (f *fakeControlPlane) Ask(ctx context.Context, req controlplane.AskRequest, tools []ai.Callable, text func(string)) (controlplane.AskReply, error) {
	if req.Question == "no key" {
		return controlplane.AskReply{}, controlplane.ErrInvalidArgument
	}
	if req.Question == "take your time" {
		select {
		case <-ctx.Done():
			return controlplane.AskReply{}, ctx.Err()
		case <-time.After(400 * time.Millisecond):
			return controlplane.AskReply{Text: "Took it."}, nil
		}
	}
	for _, line := range strings.Split(req.Question, "\n") {
		name, input, _ := strings.Cut(line, " ")
		i := slices.IndexFunc(tools, func(t ai.Callable) bool { return t.Name == name })
		if i < 0 {
			return controlplane.AskReply{}, errors.New("no tool " + name)
		}
		out, err := tools[i].Call(ctx, json.RawMessage(input))
		if err != nil {
			text("refused: " + err.Error())
			continue
		}
		text(out)
	}
	return controlplane.AskReply{Text: "Done.", Model: "m", InputTokens: 5}, nil
}

func TestAsk(t *testing.T) {
	cp := &fakeControlPlane{}
	srv := httptest.NewServer(NewHandler(cp, Options{Auth: teamAuth(), Log: slog.New(slog.DiscardHandler)}))
	defer srv.Close()
	cookie := "c-dev"
	ask := func(question string) (int, []AskEvent) {
		t.Helper()
		raw, _ := json.Marshal(controlplane.AskRequest{Question: question, Project: "default", Environment: "production"})
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/ai/ask", strings.NewReader(string(raw)))
		req.Header.Set("Cookie", SessionCookie+"="+cookie)
		req.Header.Set("X-Dokforge-Request", "1")
		req.Header.Set("Content-Type", "application/json")
		res, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var out []AskEvent
		for sc := bufio.NewScanner(res.Body); sc.Scan(); {
			var e AskEvent
			if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
				t.Fatalf("%q: %v", sc.Text(), err)
			}
			out = append(out, e)
		}
		return res.StatusCode, out
	}

	// The tools reach this same API, signed in as who asks.
	code, events := ask(`list_deploys {"project":"default","service":"web"}`)
	if code != http.StatusOK || len(events) != 3 {
		t.Fatalf("%d %+v", code, events)
	}
	if e := events[0]; e.Kind != "step" || e.Tool != "list_deploys" || !strings.Contains(string(e.Input), "web") {
		t.Errorf("step %+v", e)
	}
	if e := events[1]; e.Kind != "text" || !strings.Contains(e.Text, "health check did not pass") {
		t.Errorf("text %+v", e)
	}
	if e := events[2]; e.Kind != "answer" || e.Text != "Done." || len(e.Changed) != 0 {
		t.Errorf("answer %+v", e)
	}
	// Before anything is sent, an error is an ordinary answer.
	if code, _ := ask("no key"); code != http.StatusBadRequest {
		t.Errorf("without a key: %d", code)
	}
	// It costs money, so it is for those who may change things, in the projects
	// they can reach.
	for c, want := range map[string]int{"c-viewer": http.StatusForbidden, "c-shopdev": http.StatusNotFound} {
		cookie = c
		if code, _ := ask("list_projects {}"); code != want {
			t.Errorf("%s: %d", c, code)
		}
	}
	last := cp.audits[0]
	if last.Action != "ai.ask" || last.Project != "default" || !strings.Contains(string(last.Details), `"looked_at":["list_deploys"]`) || strings.Contains(string(last.Details), "question") {
		t.Errorf("audited as %+v %s", last, last.Details)
	}
}

// An answer may take longer than the server gives a request to arrive.
func TestAskOutlivesReadTimeout(t *testing.T) {
	srv := httptest.NewUnstartedServer(NewHandler(&fakeControlPlane{}, Options{Auth: teamAuth(), Log: slog.New(slog.DiscardHandler)}))
	srv.Config.ReadTimeout = 100 * time.Millisecond
	srv.Start()
	defer srv.Close()
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/ai/ask", strings.NewReader(`{"question":"take your time"}`))
	req.Header.Set("Cookie", SessionCookie+"=c-dev")
	req.Header.Set("X-Dokforge-Request", "1")
	res, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if body, _ := io.ReadAll(res.Body); res.StatusCode != http.StatusOK || !strings.Contains(string(body), "Took it.") {
		t.Fatalf("%d %s", res.StatusCode, body)
	}
}
