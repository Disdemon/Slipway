package ai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"
)

// Provider is a model diagnosis can ask. Anthropic is the only one for now;
// OpenAI-compatible endpoints and Ollama can follow behind this interface.
type Provider interface {
	// Check confirms the key works and the model exists, without spending
	// tokens.
	Check(ctx context.Context) error
	// Complete sends one request and returns the reply.
	Complete(ctx context.Context, req Request) (Reply, error)
	// Converse answers a question, looking things up with tools first.
	Converse(ctx context.Context, c Conversation) (Reply, error)
}

// Request is one question for the model.
type Request struct {
	System string
	Prompt string
	// Schema, if set, is the JSON schema the reply must follow; the reply's
	// Text is then that JSON.
	Schema json.RawMessage
}

// Reply is the model's answer.
type Reply struct {
	Text string
	// Model is the model that answered, which may be a fallback.
	Model        string
	InputTokens  int
	OutputTokens int
}

// ErrRefused means the model declined to answer.
var ErrRefused = errors.New("the model declined to answer")

// Anthropic calls Claude through the Messages API with the user's own key.
type Anthropic struct {
	APIKey string
	Model  string
	// BaseURL and HTTP are for tests; empty and nil mean Anthropic's API.
	BaseURL string
	HTTP    *http.Client
}

// maxOutputTokens leaves room for thinking and a full diagnosis while
// staying under the SDK's timeout for a request that does not stream.
const maxOutputTokens = 16000

// stopSchema ends a reply that did not follow its schema, which is rare and
// worth asking again: at most schemaTries times in all.
const (
	stopSchema  = anthropic.BetaStopReasonSchemaEnforcementFailed
	schemaTries = 2
)

func (a *Anthropic) client() anthropic.Client {
	opts := []option.RequestOption{option.WithAPIKey(a.APIKey)}
	if a.BaseURL != "" {
		opts = append(opts, option.WithBaseURL(a.BaseURL))
	}
	if a.HTTP != nil {
		opts = append(opts, option.WithHTTPClient(a.HTTP))
	}
	return anthropic.NewClient(opts...)
}

// Check implements Provider.
func (a *Anthropic) Check(ctx context.Context) error {
	c := a.client()
	if _, err := c.Models.Get(ctx, a.Model, anthropic.ModelGetParams{}); err != nil {
		return describe(err)
	}
	return nil
}

// Complete implements Provider. It uses adaptive thinking at high effort,
// and the API's own fallback when the model refuses, so a refusal by a
// safety check does not end the diagnosis.
//
// A request with a schema asks for structured output at medium effort,
// without the fallback: a plan is short, and must follow its schema.
func (a *Anthropic) Complete(ctx context.Context, req Request) (Reply, error) {
	c := a.client()
	params := anthropic.BetaMessageNewParams{
		Model:        anthropic.Model(a.Model),
		MaxTokens:    maxOutputTokens,
		System:       []anthropic.BetaTextBlockParam{{Text: req.System}},
		Messages:     []anthropic.BetaMessageParam{anthropic.NewBetaUserMessage(anthropic.NewBetaTextBlock(req.Prompt))},
		OutputConfig: anthropic.BetaOutputConfigParam{Effort: anthropic.BetaOutputConfigEffortHigh},
		Betas:        []anthropic.AnthropicBeta{anthropic.AnthropicBetaServerSideFallback2026_07_01},
		Fallbacks:    anthropic.BetaFallbacksParamOfDefault(),
	}
	if len(req.Schema) > 0 {
		params.OutputConfig = anthropic.BetaOutputConfigParam{Effort: anthropic.BetaOutputConfigEffortMedium,
			Format: anthropic.BetaJSONOutputFormatParam{Schema: req.Schema}}
		params.Betas, params.Fallbacks = nil, anthropic.BetaFallbacksParamUnion{}
	}
	var out Reply
	var msg *anthropic.BetaMessage
	for range schemaTries {
		var err error
		if msg, err = c.Beta.Messages.New(ctx, params); err != nil {
			return out, describe(err)
		}
		out.Model = string(msg.Model)
		out.InputTokens += int(msg.Usage.InputTokens)
		out.OutputTokens += int(msg.Usage.OutputTokens)
		if msg.StopReason != stopSchema {
			break
		}
	}
	if msg.StopReason == stopSchema {
		return out, errors.New("the model's plan did not follow its format; try again")
	}
	if msg.StopReason == anthropic.BetaStopReasonRefusal {
		return out, ErrRefused
	}
	var text strings.Builder
	for _, block := range msg.Content {
		if t, ok := block.AsAny().(anthropic.BetaTextBlock); ok {
			if len(req.Schema) > 0 {
				text.Reset() // an earlier block can hold unfinished JSON
			}
			text.WriteString(t.Text)
		}
	}
	out.Text = strings.TrimSpace(text.String())
	if out.Text == "" {
		return out, fmt.Errorf("the model returned no text (stop reason %q)", msg.StopReason)
	}
	if msg.StopReason == anthropic.BetaStopReasonMaxTokens {
		if len(req.Schema) > 0 {
			return out, errors.New("the model's plan was cut off at its length limit")
		}
		out.Text += "\n\n_(The diagnosis was cut off at its length limit.)_"
	}
	return out, nil
}

// describe turns an API error into a message for the user, without the
// request it came from.
func describe(err error) error {
	var apierr *anthropic.Error
	if !errors.As(err, &apierr) {
		return fmt.Errorf("could not reach Anthropic: %w", err)
	}
	switch apierr.StatusCode {
	case http.StatusUnauthorized:
		return errors.New("Anthropic refused the API key")
	case http.StatusForbidden:
		return errors.New("the API key may not use this model")
	case http.StatusNotFound:
		return errors.New("Anthropic does not know this model")
	case http.StatusTooManyRequests:
		return errors.New("Anthropic's rate limit was reached; try again shortly")
	case http.StatusPaymentRequired:
		return errors.New("the Anthropic account has no credit left")
	}
	// Accounts that keep nothing at Anthropic cannot use every model. The API
	// has no code of its own for it.
	if apierr.StatusCode == http.StatusBadRequest && strings.Contains(strings.ToLower(apierr.RawJSON()), "retention") {
		return errors.New("this model needs an Anthropic account that keeps data for 30 days, and yours does not; choose Claude Opus 5.5 instead")
	}
	if apierr.StatusCode >= 500 {
		return fmt.Errorf("Anthropic had an error (%d); try again shortly", apierr.StatusCode)
	}
	return fmt.Errorf("Anthropic answered %d: %s", apierr.StatusCode, apierr.Type())
}
