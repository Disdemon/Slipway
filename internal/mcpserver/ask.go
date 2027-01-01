package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The tools behind the dashboard's search box: the reading ones an agent
// has, and changes that wait. See docs/adr/0103-ask-or-change.md.

// Touched is what a question changed: a service with changes that wait in
// its environment's review, or a plan that waits for approval.
type Touched struct {
	Project     string `json:"project"`
	Environment string `json:"environment"`
	Service     string `json:"service,omitempty"`
	Plan        int64  `json:"plan,omitempty"`
}

// NewAsk returns a server with the tools for what a person asks in the
// dashboard. Unlike an agent's, none of its changes runs by itself, whatever
// the policies allow; one they turn off is refused. touched is told of each
// change.
func NewAsk(api *API, who Session, opts Options, touched func(Touched)) *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: "dokforge", Title: "DokForge", Version: opts.Version}, nil)
	t := &tools{api: api, opts: opts}
	t.addReadTools(s)
	if who.CanWrite() {
		(&asked{tools: t, touched: touched}).add(s)
	}
	return s
}

type asked struct {
	*tools
	touched func(Touched)
	// mu lets one change be made at a time: variables are saved together,
	// so two at once could lose one.
	mu sync.Mutex
}

type changeSettingsIn struct {
	serviceIn
	MemoryMiB     *int64   `json:"memory_mib,omitempty" jsonschema:"the most memory it may use, in MiB; 0 for no limit"`
	CPUs          *float64 `json:"cpus,omitempty" jsonschema:"the most CPU it may use, in cores, such as 0.5; 0 for no limit"`
	Command       *string  `json:"command,omitempty" jsonschema:"what the container runs instead of its image's own command; empty for the image's own"`
	HealthPath    *string  `json:"health_path,omitempty" jsonschema:"the HTTP path a new version must answer before it gets traffic; empty for a TCP connection"`
	HealthSeconds *int     `json:"health_timeout_seconds,omitempty" jsonschema:"how long a new version has to pass its health check"`
}

// service is what the tools need to know of a service.
type service struct {
	Spec struct {
		Image  string            `json:"image"`
		Env    map[string]string `json:"env"`
		Health map[string]any    `json:"health"`
	} `json:"spec"`
	SecretKeys []string        `json:"secret_keys"`
	Git        json.RawMessage `json:"git"`
	Database   json.RawMessage `json:"database"`
	Stack      string          `json:"stack"`
	Held       *struct {
		Changes []struct {
			Name   string `json:"name"`
			Action string `json:"action"`
			From   string `json:"from"`
			To     string `json:"to"`
			Secret bool   `json:"secret"`
		} `json:"changes"`
		Spec struct {
			Env    map[string]string `json:"env"`
			Health map[string]any    `json:"health"`
		} `json:"spec"`
		SecretKeys []string `json:"secret_keys"`
	} `json:"held"`
}

func (a *asked) get(ctx context.Context, in serviceIn) (service, error) {
	var s service
	err := a.api.do(ctx, http.MethodGet, servicePath(in.Project, in.Environment, in.Service, "", nil), nil, &s)
	if err == nil && s.Held != nil {
		s.Spec.Env, s.Spec.Health, s.SecretKeys = s.Held.Spec.Env, s.Held.Spec.Health, s.Held.SecretKeys
	}
	return s, err
}

// allowed refuses a change that a policy of the team turns off.
func (a *asked) allowed(ctx context.Context, in serviceIn, tool string) error {
	q := url.Values{"project": {in.Project}}
	if in.Environment != "" {
		q.Set("environment", in.Environment)
	}
	var res struct {
		Tools []struct {
			Name     string `json:"name"`
			Decision struct {
				Mode   string `json:"mode"`
				Reason string `json:"reason"`
			} `json:"decision"`
		} `json:"tools"`
	}
	if err := a.api.do(ctx, http.MethodGet, "/api/v1/ai/tools?"+q.Encode(), nil, &res); err != nil {
		return err
	}
	for _, t := range res.Tools {
		if t.Name == tool {
			if t.Decision.Mode == "off" {
				return errors.New(t.Decision.Reason + " The person can make the change themselves.")
			}
			return nil
		}
	}
	return fmt.Errorf("there is no policy for %s", tool)
}

// hold makes a change that waits in the review, and says what waits.
func (a *asked) hold(ctx context.Context, in serviceIn, tool, method, path string, body any) (*mcp.CallToolResult, any, error) {
	if err := a.allowed(ctx, in, tool); err != nil {
		return nil, nil, err
	}
	var s service
	if err := a.api.do(ctx, method, servicePath(in.Project, in.Environment, in.Service, path, url.Values{"review": {"always"}}), body, &s); err != nil {
		return nil, nil, err
	}
	if s.Held == nil || len(s.Held.Changes) == 0 {
		return textResult("Nothing changes: it is like that already.")
	}
	a.touched(Touched{Project: in.Project, Environment: in.Environment, Service: in.Service})
	var b strings.Builder
	fmt.Fprintf(&b, "Not deployed yet. Now waiting in the review for %s:\n", in.Service)
	for _, c := range s.Held.Changes {
		switch {
		case c.Secret:
			fmt.Fprintf(&b, "- %s, a secret\n", c.Name)
		case c.Action == "remove":
			fmt.Fprintf(&b, "- %s: removed, was %s\n", c.Name, orNone(c.From))
		default:
			fmt.Fprintf(&b, "- %s: %s -> %s\n", c.Name, orNone(c.From), orNone(c.To))
		}
	}
	return textResult(b.String())
}

func orNone(s string) string {
	if s == "" {
		return "none"
	}
	return s
}

// propose makes a plan that waits for approval.
func (a *asked) propose(ctx context.Context, in serviceIn, tool, why string, args map[string]any) (*mcp.CallToolResult, any, error) {
	step := map[string]any{"tool": tool, "service": in.Service, "why": why}
	for k, v := range args {
		step[k] = v
	}
	if err := a.allowed(ctx, in, tool); err != nil {
		return nil, nil, err
	}
	var p plan
	body := map[string]any{"environment": in.Environment, "steps": []any{step}, "wait": true}
	if err := a.api.do(ctx, http.MethodPost, projectPath(in.Project)+"/ai/plans", body, &p); err != nil {
		return nil, nil, err
	}
	a.touched(Touched{Project: in.Project, Environment: in.Environment, Plan: p.ID})
	return textResult(fmt.Sprintf("Not run yet. It waits for the person's approval, below your answer: %s", p.Summary))
}

func (a *asked) add(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{Name: "change_settings", Description: "Change a service's memory limit, CPU limit, command or health check. Leave out what stays as it is. The change waits in the review until the person deploys it.", Annotations: change("Change settings")},
		func(ctx context.Context, _ *mcp.CallToolRequest, in changeSettingsIn) (*mcp.CallToolResult, any, error) {
			a.mu.Lock()
			defer a.mu.Unlock()
			body := map[string]any{}
			if in.MemoryMiB != nil {
				body["memory_bytes"] = *in.MemoryMiB << 20
			}
			if in.CPUs != nil {
				body["cpu_millis"] = int64(*in.CPUs*1000 + 0.5)
			}
			if in.Command != nil {
				body["command"] = *in.Command
			}
			if in.HealthPath != nil || in.HealthSeconds != nil {
				// The health check is saved whole, so what is not asked for is
				// sent as it is.
				cur, err := a.get(ctx, in.serviceIn)
				if err != nil {
					return nil, nil, err
				}
				health := cur.Spec.Health
				if health == nil {
					health = map[string]any{}
				}
				if in.HealthPath != nil {
					health["path"] = *in.HealthPath
				}
				if in.HealthSeconds != nil {
					health["timeout_seconds"] = *in.HealthSeconds
				}
				body["health"] = health
			}
			if len(body) == 0 {
				return nil, nil, errors.New("say what to change")
			}
			return a.hold(ctx, in.serviceIn, "change_settings", http.MethodPatch, "/settings", body)
		})

	mcp.AddTool(s, &mcp.Tool{Name: "set_env_var", Description: "Set a plain environment variable on a service. The change waits in the review until the person deploys it. Secrets cannot be set or changed here.", Annotations: change("Set a variable")},
		func(ctx context.Context, _ *mcp.CallToolRequest, in setEnvIn) (*mcp.CallToolResult, any, error) {
			return a.env(ctx, in.serviceIn, "set_env_var", in.Key, func(env map[string]string) error {
				env[in.Key] = in.Value
				return nil
			})
		})

	mcp.AddTool(s, &mcp.Tool{Name: "unset_env_var", Description: "Remove a plain environment variable from a service. The change waits in the review until the person deploys it.", Annotations: change("Remove a variable")},
		func(ctx context.Context, _ *mcp.CallToolRequest, in unsetEnvIn) (*mcp.CallToolResult, any, error) {
			return a.env(ctx, in.serviceIn, "unset_env_var", in.Key, func(env map[string]string) error {
				if _, ok := env[in.Key]; !ok {
					return fmt.Errorf("%s has no variable %s", in.Service, in.Key)
				}
				delete(env, in.Key)
				return nil
			})
		})

	mcp.AddTool(s, &mcp.Tool{Name: "deploy_image", Description: "Make a service run another image, such as a new tag. For services that run an image; those built from git deploy when their branch is pushed. The change waits in the review until the person deploys it.", Annotations: change("Change the image")},
		func(ctx context.Context, _ *mcp.CallToolRequest, in deployImageIn) (*mcp.CallToolResult, any, error) {
			a.mu.Lock()
			defer a.mu.Unlock()
			cur, err := a.get(ctx, in.serviceIn)
			switch {
			case err != nil:
				return nil, nil, err
			case len(cur.Git) > 0:
				return nil, nil, fmt.Errorf("%s is built from git: push to its branch to deploy a change", in.Service)
			case len(cur.Database) > 0:
				return nil, nil, fmt.Errorf("%s is a database; DokForge picks its image", in.Service)
			case cur.Stack != "":
				return nil, nil, fmt.Errorf("%s belongs to the Compose stack %s: change the image in the stack", in.Service, cur.Stack)
			}
			return a.hold(ctx, in.serviceIn, "deploy_image", http.MethodPut, "/image", map[string]any{"image": strings.TrimSpace(in.Image)})
		})

	mcp.AddTool(s, &mcp.Tool{Name: "restart_service", Description: "Restart a service: fresh containers of what it runs now, health-checked like any deploy. It waits for the person's approval.", Annotations: change("Restart a service")},
		func(ctx context.Context, _ *mcp.CallToolRequest, in restartIn) (*mcp.CallToolResult, any, error) {
			return a.propose(ctx, in.serviceIn, "restart_service", in.Why, nil)
		})

	mcp.AddTool(s, &mcp.Tool{Name: "rollback_service", Description: "Roll a service back to an earlier deploy that succeeded. It waits for the person's approval.", Annotations: change("Roll back a service")},
		func(ctx context.Context, _ *mcp.CallToolRequest, in rollbackIn) (*mcp.CallToolResult, any, error) {
			return a.propose(ctx, in.serviceIn, "rollback_service", in.Why, map[string]any{"deploy": in.Deploy})
		})

	mcp.AddTool(s, &mcp.Tool{Name: "scale_service", Description: "Set how many replicas a service runs (1 to 10). Services with volumes and databases run one, and those that scale automatically choose it themselves. It waits for the person's approval.", Annotations: change("Scale a service")},
		func(ctx context.Context, _ *mcp.CallToolRequest, in scaleIn) (*mcp.CallToolResult, any, error) {
			return a.propose(ctx, in.serviceIn, "scale_service", in.Why, map[string]any{"replicas": in.Replicas})
		})
}

// env changes the plain variables of a service.
func (a *asked) env(ctx context.Context, in serviceIn, tool, key string, edit func(map[string]string) error) (*mcp.CallToolResult, any, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	cur, err := a.get(ctx, in)
	if err != nil {
		return nil, nil, err
	}
	switch {
	case slices.Contains(cur.SecretKeys, key):
		return nil, nil, fmt.Errorf("%s is a secret, which only a person may change, in the service's Variables tab", key)
	case strings.HasPrefix(key, "DOKFORGE_"):
		return nil, nil, errors.New("variables starting DOKFORGE_ are set by DokForge")
	}
	env := cur.Spec.Env
	if env == nil {
		env = map[string]string{}
	}
	if err := edit(env); err != nil {
		return nil, nil, err
	}
	return a.hold(ctx, in, tool, http.MethodPut, "/env", map[string]any{"env": env})
}
