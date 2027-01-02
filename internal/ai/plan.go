package ai

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// Plans: after a diagnosis, the model proposes the actions that would fix
// what it found, as calls to typed tools. DokForge checks each call against
// the tools and the environment, then runs it when a policy allows it or
// a person approves. See docs/adr/0039-ai-actions.md.

// Tier is how much harm a tool can do.
type Tier string

const (
	// TierReversible tools change a service in a way one more call undoes.
	TierReversible Tier = "reversible"
)

// Tool names.
const (
	ToolRestart  = "restart_service"
	ToolRollback = "rollback_service"
	ToolScale    = "scale_service"
	ToolSetEnv   = "set_env_var"
	ToolUnsetEnv = "unset_env_var"
	// ToolDeployImage is offered to agents over MCP, not to the diagnosis
	// model: see docs/adr/0040-mcp-server.md.
	ToolDeployImage = "deploy_image"
	// ToolSettings is offered to what people ask in the search box, whose
	// changes wait in the review: see docs/adr/0103-ask-or-change.md.
	ToolSettings = "change_settings"
	// ToolOpenPull opens a pull request with a fix of the code, which the
	// model wrote when a person asked for it: see
	// docs/adr/0118-code-fixes.md. ToolClosePull undoes it, and is no tool
	// anyone may ask for.
	ToolOpenPull  = "open_pull_request"
	ToolClosePull = "close_pull_request"
)

// Tool is an action a plan may take.
type Tool struct {
	Name        string `json:"name"`
	Title       string `json:"title"`
	Description string `json:"description"`
	Tier        Tier   `json:"tier"`
	// AgentOnly tools are for agents a person drives (MCP), not for plans
	// the AI proposes after a diagnosis.
	AgentOnly bool `json:"agent_only,omitempty"`
}

// Tools are the actions a plan may take, all reversible. Deleting data,
// dropping databases and shells are never run by the AI: it may only
// suggest them in its diagnosis.
var Tools = []Tool{
	{ToolRestart, "Restart", "Start fresh containers from the service's current spec (a redeploy), health-checked like any deploy.", TierReversible, false},
	{ToolRollback, "Roll back", "Deploy the spec of an earlier deploy that succeeded (deploy: its number), or of the newest one before the current deploy (deploy: 0).", TierReversible, false},
	{ToolScale, "Scale", "Set how many replicas the service runs (replicas: 1 to 10). Services with volumes run one replica.", TierReversible, false},
	{ToolSetEnv, "Set variable", "Set a plain (not secret) variable to a value, and deploy the change (key, value).", TierReversible, false},
	{ToolUnsetEnv, "Remove variable", "Remove a plain (not secret) variable, and deploy the change (key).", TierReversible, false},
	{ToolDeployImage, "Deploy image", "Deploy another image, such as a new tag, to a service that runs an image (value: the image reference). Rolling back undoes it.", TierReversible, true},
	{ToolSettings, "Change settings", "Change a service's memory or CPU limit, command or health check, when someone asks for it in the search box. It waits in the review of its environment.", TierReversible, true},
	{ToolOpenPull, "Open a pull request", "Write a fix of the service's code after a diagnosis, when someone asks for it, and open a pull request with it once someone approves the change.", TierReversible, true},
}

// ModelTools are the tools a plan after a diagnosis may use.
func ModelTools() []Tool {
	var out []Tool
	for _, t := range Tools {
		if !t.AgentOnly {
			out = append(out, t)
		}
	}
	return out
}

// ToolByName returns a tool.
func ToolByName(name string) (Tool, bool) {
	for _, t := range Tools {
		if t.Name == name {
			return t, true
		}
	}
	return Tool{}, false
}

// MaxReplicas is the most replicas a plan may scale a service to.
const MaxReplicas = 10

// MaxPlanSteps bounds a plan.
const MaxPlanSteps = 5

// Step is one tool call of a plan. Only the arguments its tool reads are
// set.
type Step struct {
	Tool     string `json:"tool"`
	Service  string `json:"service"`
	Deploy   int    `json:"deploy,omitempty"`
	Replicas int    `json:"replicas,omitempty"`
	Key      string `json:"key,omitempty"`
	Value    string `json:"value,omitempty"`
	// Why says what the step is for, in a sentence.
	Why string `json:"why"`
}

// Describe says what a step does, for people.
func (s Step) Describe() string {
	switch s.Tool {
	case ToolRestart:
		return "Restart " + s.Service
	case ToolRollback:
		if s.Deploy > 0 {
			return fmt.Sprintf("Roll %s back to deploy #%d", s.Service, s.Deploy)
		}
		return "Roll " + s.Service + " back to its previous good deploy"
	case ToolScale:
		return fmt.Sprintf("Scale %s to %d replicas", s.Service, s.Replicas)
	case ToolSetEnv:
		return fmt.Sprintf("Set %s=%s on %s", s.Key, s.Value, s.Service)
	case ToolUnsetEnv:
		return fmt.Sprintf("Remove %s from %s", s.Key, s.Service)
	case ToolDeployImage:
		return fmt.Sprintf("Deploy %s to %s", s.Value, s.Service)
	}
	return s.Tool + " " + s.Service
}

var envKeyRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)

// Check reports whether the step's arguments fit its tool. Whether the
// service, deploy or variable exists is the caller's to check.
func (s Step) Check() error {
	if _, ok := ToolByName(s.Tool); !ok {
		return fmt.Errorf("there is no tool %q", s.Tool)
	}
	if s.Service == "" {
		return errors.New("a step names its service")
	}
	switch s.Tool {
	case ToolSettings:
		return errors.New("settings are changed from the search box, not by a plan")
	case ToolOpenPull:
		return errors.New("ask for a code fix on a diagnosis of the service instead")
	case ToolRollback:
		if s.Deploy < 0 {
			return errors.New("a rollback's deploy is a deploy number, or 0 for the previous good one")
		}
	case ToolScale:
		if s.Replicas < 1 || s.Replicas > MaxReplicas {
			return fmt.Errorf("replicas is from 1 to %d", MaxReplicas)
		}
	case ToolSetEnv, ToolUnsetEnv:
		if !envKeyRe.MatchString(s.Key) {
			return fmt.Errorf("%q is not a variable name", s.Key)
		}
		if strings.HasPrefix(s.Key, "DOKFORGE_") {
			return errors.New("variables starting DOKFORGE_ are set by DokForge")
		}
		if len(s.Value) > 4096 || strings.ContainsRune(s.Value, 0) {
			return errors.New("the value is too long")
		}
	case ToolDeployImage:
		if s.Value == "" || len(s.Value) > 512 || strings.ContainsAny(s.Value, " \t\r\n") {
			return errors.New("value is the image to deploy, such as ghcr.io/acme/web:1.4.2")
		}
	}
	return nil
}

// Plan is what the model proposes.
type Plan struct {
	// Summary says, in a sentence, what the plan does, or why no action
	// would help.
	Summary string `json:"summary"`
	Steps   []Step `json:"steps"`
	// CodeFix says the cause is in the app's code, so a change there would
	// fix it for good.
	CodeFix bool `json:"code_fix"`
}

// PlanSchema is the JSON schema the model's plan follows.
func PlanSchema() json.RawMessage {
	var names []string
	for _, t := range ModelTools() {
		names = append(names, t.Name)
	}
	enum, _ := json.Marshal(names)
	return json.RawMessage(`{
  "type": "object",
  "additionalProperties": false,
  "required": ["summary", "steps", "code_fix"],
  "properties": {
    "summary": {"type": "string"},
    "code_fix": {"type": "boolean"},
    "steps": {
      "type": "array",
      "items": {
        "type": "object",
        "additionalProperties": false,
        "required": ["tool", "service", "deploy", "replicas", "key", "value", "why"],
        "properties": {
          "tool": {"type": "string", "enum": ` + string(enum) + `},
          "service": {"type": "string"},
          "deploy": {"type": "integer"},
          "replicas": {"type": "integer"},
          "key": {"type": "string"},
          "value": {"type": "string"},
          "why": {"type": "string"}
        }
      }
    }
  }
}`)
}

// PlanSystemPrompt tells the model how to turn a diagnosis into a plan.
func PlanSystemPrompt() string {
	var b strings.Builder
	b.WriteString(`You turn a diagnosis of a service that DokForge runs into a plan of actions DokForge can take to fix it. DokForge checks every step, and a person or a policy the team wrote approves it before it runs.

The only actions are these tools; each can be undone:
`)
	for _, t := range ModelTools() {
		fmt.Fprintf(&b, "- %s: %s\n", t.Name, t.Description)
	}
	fmt.Fprintf(&b, `
Rules:
- Propose a plan only when the evidence shows the actions will help. When the fix needs a change to the code, the Dockerfile, a secret, a database or the server, or when the cause is unclear, return no steps and say so in the summary.
- Prefer the smallest change: a rollback when a deploy broke the service, a restart when a container is stuck, a variable when one is plainly wrong.
- Never set a variable to a value you were not shown, or that you would have to guess. Never touch secrets: their values are withheld from you.
- Services are named as in the evidence, without the project or environment. Use at most %d steps, in the order they should run.
- Fill every field: deploy and replicas 0, key, value and why "" where a tool does not read them; why is one sentence for each step.
- code_fix is true only when the evidence shows that the cause is in the app's own source code or its Dockerfile, and the service is built from git. It may be true beside steps that help until then, such as a rollback.
- summary is one sentence.`, MaxPlanSteps)
	return b.String()
}

// PlanPrompt asks for a plan for a diagnosis.
func PlanPrompt(diagnosis string, services []string, evidence string) string {
	return fmt.Sprintf("Propose a plan for this diagnosis.\n\n## Diagnosis\n\n<<<\n%s\n>>>\n\n## Services in the environment\n\n%s\n\n## Evidence the diagnosis used\n\n<<<\n%s\n>>>\n",
		strings.TrimSpace(diagnosis), strings.Join(services, ", "), evidence)
}

// ParsePlan reads the model's plan, keeping the arguments each tool reads.
func ParsePlan(text string) (Plan, error) {
	var p Plan
	if err := json.Unmarshal([]byte(strings.TrimSpace(text)), &p); err != nil {
		return Plan{}, fmt.Errorf("the model's plan is not the JSON asked for: %w", err)
	}
	p.Summary = clipText(strings.TrimSpace(p.Summary), 500)
	if len(p.Steps) > MaxPlanSteps {
		p.Steps = p.Steps[:MaxPlanSteps]
	}
	for i, s := range p.Steps {
		p.Steps[i] = s.Clean()
	}
	return p, nil
}

// Clean trims a step and zeroes the arguments its tool does not read.
func (s Step) Clean() Step {
	s.Why = clipText(strings.TrimSpace(s.Why), 500)
	s.Service = strings.TrimSpace(s.Service)
	s.Key = strings.TrimSpace(s.Key)
	switch s.Tool {
	case ToolRollback:
		s.Replicas, s.Key, s.Value = 0, "", ""
	case ToolScale:
		s.Deploy, s.Key, s.Value = 0, "", ""
	case ToolSetEnv:
		s.Deploy, s.Replicas = 0, 0
	case ToolUnsetEnv:
		s.Deploy, s.Replicas, s.Value = 0, 0, ""
	case ToolDeployImage:
		s.Deploy, s.Replicas, s.Key = 0, 0, ""
		s.Value = strings.TrimSpace(s.Value)
	default:
		s.Deploy, s.Replicas, s.Key, s.Value = 0, 0, "", ""
	}
	return s
}

func clipText(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}
