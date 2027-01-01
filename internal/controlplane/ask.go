package controlplane

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Disdemon/DokForge/internal/ai"
	"github.com/Disdemon/DokForge/internal/state"
)

// Asking and changing in the search box: see docs/adr/0103-ask-or-change.md.

const (
	// AskTimeout bounds the answer to one question.
	AskTimeout = 5 * time.Minute
	// maxAsks is how many questions are answered at the same time.
	maxAsks = 4
	// maxToolText caps what one tool call gives the model.
	maxToolText = 24_000
	// maxQuestion, maxEarlier and maxEarlierAnswer cap what is asked.
	maxQuestion      = 2_000
	maxEarlier       = 6
	maxEarlierAnswer = 6_000
)

// AskRequest is a question or a change someone typed, where in the
// dashboard they were, and what was asked and answered before it.
type AskRequest struct {
	Question    string    `json:"question"`
	Project     string    `json:"project,omitempty"`
	Environment string    `json:"environment,omitempty"`
	Service     string    `json:"service,omitempty"`
	Earlier     []ai.Turn `json:"earlier,omitempty"`
}

// AskReply is the answer.
type AskReply struct {
	Text         string `json:"text"`
	Model        string `json:"model"`
	InputTokens  int    `json:"input_tokens"`
	OutputTokens int    `json:"output_tokens"`
}

// Ask answers a question with the tools given, which act as the member who
// asks. What they return reaches the model without the secrets of any
// project. text is called with each piece the model writes.
func (cp *ControlPlane) Ask(ctx context.Context, req AskRequest, tools []ai.Callable, text func(string)) (AskReply, error) {
	question := strings.TrimSpace(req.Question)
	switch {
	case question == "":
		return AskReply{}, &invalidArgError{errors.New("ask something")}
	case len([]rune(question)) > maxQuestion:
		return AskReply{}, &invalidArgError{fmt.Errorf("a question has at most %d characters", maxQuestion)}
	}
	settings, err := cp.store.AISettings(ctx)
	if errors.Is(err, state.ErrNotFound) {
		return AskReply{}, &invalidArgError{errors.New("no AI provider is set: add an Anthropic API key in Settings first")}
	}
	if err != nil {
		return AskReply{}, err
	}
	if cp.asks.Add(1) > maxAsks {
		cp.asks.Add(-1)
		return AskReply{}, fmt.Errorf("%w: other questions are being answered; try again in a minute", ErrUnavailable)
	}
	defer cp.asks.Add(-1)
	secrets, err := cp.allSecrets(ctx)
	if err != nil {
		return AskReply{}, fmt.Errorf("read the secrets to leave out: %w", err)
	}
	redactor := ai.NewRedactor(append(secrets, settings.APIKey))
	ctx, cancel := context.WithTimeout(ctx, AskTimeout)
	defer cancel()

	conv := ai.Conversation{System: ai.AskSystemPrompt, Text: text}
	earlier := req.Earlier
	if len(earlier) > maxEarlier {
		earlier = earlier[len(earlier)-maxEarlier:]
	}
	for _, t := range earlier {
		if t.Question = clip(t.Question, maxQuestion); t.Question == "" || strings.TrimSpace(t.Answer) == "" {
			continue
		}
		conv.Earlier = append(conv.Earlier, ai.Turn{Question: redactor.Redact(t.Question), Answer: redactor.Redact(clip(t.Answer, maxEarlierAnswer))})
	}
	conv.Question = redactor.Redact(question) + "\n\n(" + askedFrom(req, cp.now()) + ")"
	for _, t := range tools {
		call := t.Call
		t.Call = func(ctx context.Context, input json.RawMessage) (string, error) {
			out, err := call(ctx, input)
			if err != nil {
				return "", errors.New(redactor.Redact(err.Error()))
			}
			// Redacted before it is cut: half a secret would not be known.
			return clip(redactor.Redact(out), maxToolText), nil
		}
		conv.Tools = append(conv.Tools, t)
	}
	rep, err := cp.provider(settings).Converse(ctx, conv)
	out := AskReply{Text: rep.Text, Model: cmpOr(rep.Model, settings.Model), InputTokens: rep.InputTokens, OutputTokens: rep.OutputTokens}
	if errors.Is(err, context.DeadlineExceeded) {
		err = ai.ErrTooLong
	}
	return out, err
}

// askedFrom says when and where a question was asked.
func askedFrom(req AskRequest, now time.Time) string {
	at := "Asked at " + now.UTC().Format("Monday 2006-01-02 15:04 MST")
	if req.Project == "" {
		return at + ", from no project in particular."
	}
	at += ", on the page of project " + req.Project + ", environment " + cmpOr(req.Environment, "production")
	if req.Service != "" {
		at += ", service " + req.Service
	}
	return at + "."
}

func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "\n[... the rest was cut ...]"
	}
	return s
}

// allSecrets returns every secret value of every project.
func (cp *ControlPlane) allSecrets(ctx context.Context) ([]string, error) {
	services, err := cp.store.ListServices(ctx, "", "")
	if err != nil {
		return nil, err
	}
	projects, err := cp.store.ListProjects(ctx)
	if err != nil {
		return nil, err
	}
	for _, p := range projects {
		for _, e := range p.Environments {
			shared, err := cp.store.SharedService(ctx, p.Name, e.Name)
			if err != nil {
				return nil, err
			}
			services = append(services, shared)
		}
	}
	var out []string
	for _, s := range services {
		for _, v := range s.Secrets {
			out = append(out, v)
		}
	}
	return out, nil
}
