package ai

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestPlanSchema(t *testing.T) {
	var schema map[string]any
	if err := json.Unmarshal(PlanSchema(), &schema); err != nil {
		t.Fatal(err)
	}
	for _, tool := range Tools {
		if !strings.Contains(string(PlanSchema()), `"`+tool.Name+`"`) || !strings.Contains(PlanSystemPrompt(), tool.Name) {
			t.Errorf("%s missing", tool.Name)
		}
		if tool.Tier != TierReversible {
			t.Errorf("%s is %s", tool.Name, tool.Tier)
		}
	}
}

func TestParsePlan(t *testing.T) {
	p, err := ParsePlan(`{"summary": " Fix it. ", "steps": [
		{"tool": "scale_service", "service": " web ", "deploy": 3, "replicas": 2, "key": "X", "value": "y", "why": "More load."},
		{"tool": "restart_service", "service": "web", "deploy": 1, "replicas": 1, "key": "K", "value": "v", "why": ""},
		{"tool": "unset_env_var", "service": "web", "deploy": 0, "replicas": 0, "key": "DEBUG", "value": "1", "why": ""}]}`)
	if err != nil {
		t.Fatal(err)
	}
	if p.Summary != "Fix it." || p.Steps[0] != (Step{Tool: ToolScale, Service: "web", Replicas: 2, Why: "More load."}) ||
		p.Steps[1] != (Step{Tool: ToolRestart, Service: "web"}) || p.Steps[2] != (Step{Tool: ToolUnsetEnv, Service: "web", Key: "DEBUG"}) {
		t.Fatalf("%+v", p)
	}
	if _, err := ParsePlan("not json"); err == nil {
		t.Fatal("parsed text")
	}
	many := `{"summary": "", "steps": [` + strings.Repeat(`{"tool": "restart_service", "service": "web"},`, 8) + `{"tool": "restart_service", "service": "web"}]}`
	if p, _ := ParsePlan(many); len(p.Steps) != MaxPlanSteps {
		t.Fatalf("%d steps", len(p.Steps))
	}
}

func TestStepCheck(t *testing.T) {
	good := []Step{
		{Tool: ToolRestart, Service: "web"},
		{Tool: ToolRollback, Service: "web"},
		{Tool: ToolScale, Service: "web", Replicas: 3},
		{Tool: ToolSetEnv, Service: "web", Key: "LOG_LEVEL", Value: "debug"},
	}
	for _, s := range good {
		if err := s.Check(); err != nil {
			t.Errorf("%+v: %v", s, err)
		}
		if s.Describe() == "" {
			t.Errorf("%+v: no description", s)
		}
	}
	bad := []Step{
		{Tool: "drop_database", Service: "db"},
		{Tool: ToolRestart},
		{Tool: ToolRollback, Service: "web", Deploy: -1},
		{Tool: ToolScale, Service: "web", Replicas: 0},
		{Tool: ToolScale, Service: "web", Replicas: MaxReplicas + 1},
		{Tool: ToolSetEnv, Service: "web", Key: "1BAD"},
		{Tool: ToolSetEnv, Service: "web", Key: "SLIPWAY_PRIVATE_HOST", Value: "x"},
		{Tool: ToolSetEnv, Service: "web", Key: "K", Value: strings.Repeat("x", 5000)},
	}
	for _, s := range bad {
		if err := s.Check(); err == nil {
			t.Errorf("%+v passed", s)
		}
	}
}
