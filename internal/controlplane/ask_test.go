package controlplane

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Disdemon/DokForge/internal/ai"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/workload"
)

func TestAsk(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	cp := newControlPlane(t, func() time.Time { return now })
	model := &fakeModel{}
	cp.newProvider = model.provider
	ctx := context.Background()
	if _, err := cp.Ask(ctx, AskRequest{Question: "why?"}, nil, nil); !errors.Is(err, ErrInvalidArgument) || !strings.Contains(err.Error(), "Settings") {
		t.Fatalf("without a key: %v", err)
	}
	if _, err := cp.SetAISettings(ctx, state.AISettings{Provider: "anthropic", Model: "claude-opus-5-5", APIKey: "sk-ant-0123456789abcdef"}); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.CreateProject(ctx, "shop"); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.PutService(ctx, "shop", "", workload.Spec{Name: "db"}, state.ServiceOptions{Database: &state.Database{Engine: "postgres"}}); err != nil {
		t.Fatal(err)
	}
	shared := "whsec-very-shared"
	if _, err := cp.SetShared(ctx, "shop", "", state.EnvChange{Secrets: map[string]*string{"HOOK": &shared}}); err != nil {
		t.Fatal(err)
	}
	db, _ := cp.store.GetService(ctx, "shop", "", "db")
	password := db.Secrets["POSTGRES_PASSWORD"]

	tools := []ai.Callable{
		{Name: "get_logs", Call: func(context.Context, json.RawMessage) (string, error) {
			return "password was " + password + " and " + shared + strings.Repeat(".", maxToolText), nil
		}},
		{Name: "get_service", Call: func(context.Context, json.RawMessage) (string, error) {
			return "", errors.New("refused for " + password)
		}},
	}
	rep, err := cp.Ask(ctx, AskRequest{Question: " why does " + password + " fail? ", Project: "shop", Service: "db",
		Earlier: []ai.Turn{{Question: "is it up?", Answer: "Yes, with " + shared}, {Question: "", Answer: "x"}}}, tools, func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	sent := strings.Join(model.prompts, "\n") + rep.Text
	if strings.Contains(sent, password) || strings.Contains(sent, shared) || strings.Count(sent, "[secret]") != 5 {
		t.Fatalf("a secret reached the model, or something else was taken out: %.600s", sent)
	}
	if !strings.Contains(sent, "Friday 2026-12-25") || !strings.Contains(sent, "project shop, environment production, service db") || !strings.Contains(rep.Text, "was cut") {
		t.Fatalf("sent %.600s", sent)
	}
	if rep.Model != "claude-opus-5-5" {
		t.Fatalf("%+v", rep)
	}

	// No more than a few at the same time.
	cp.asks.Store(maxAsks)
	if _, err := cp.Ask(ctx, AskRequest{Question: "why?"}, nil, nil); !errors.Is(err, ErrUnavailable) || cp.asks.Load() != maxAsks {
		t.Fatalf("busy: %v, %d", err, cp.asks.Load())
	}
	cp.asks.Store(0)
	if _, err := cp.Ask(ctx, AskRequest{Question: strings.Repeat("a", maxQuestion+1)}, nil, nil); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("too long: %v", err)
	}
}
