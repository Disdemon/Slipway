package mcpserver

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Disdemon/DokForge/internal/traceview"
)

// Options configure a server.
type Options struct {
	// Version is DokForge's version, for the client.
	Version string
	// DashboardURL, when known, is where people approve plans.
	DashboardURL string
	// DiagnoseWait is how long diagnose waits for the AI; 0 is 2 minutes.
	DiagnoseWait time.Duration
}

const instructions = `DokForge is a self-hosted platform that runs apps, databases and their deploys on the user's own servers. Projects hold environments (production unless named), and environments hold services.

These tools act with the user's own DokForge token, so they can do what that token can do and no more.

How changes work:
- restart_service, rollback_service, scale_service, set_env_var, unset_env_var and deploy_image do not run directly. Each becomes a plan that the team's AI policies decide on.
- Outside production a plan usually runs at once. In production a person usually has to approve it, in the DokForge dashboard or with "dok ai approve". When a tool says a plan waits for approval, tell the user, and check on it later with get_plan.
- Never try to approve a plan yourself, and never ask the user for passwords or tokens.

Nothing here deletes services, databases or data. When something is broken, start with get_service and get_logs, or with diagnose, which asks DokForge's own AI and may propose a fix.`

// Session is who the token acts as.
type Session struct {
	User struct {
		Email       string   `json:"email"`
		Role        string   `json:"role"`
		AllProjects bool     `json:"all_projects"`
		Projects    []string `json:"projects"`
	} `json:"user"`
}

// CanWrite reports whether the token may change things.
func (s Session) CanWrite() bool { return s.User.Role != "viewer" && s.User.Role != "" }

// WhoAmI asks DokForge who the token acts as.
func (a *API) WhoAmI(ctx context.Context) (Session, error) {
	var s Session
	err := a.do(ctx, http.MethodGet, "/api/v1/auth/session", nil, &s)
	if err == nil && s.User.Email == "" {
		err = &APIError{Status: http.StatusUnauthorized, Message: "DokForge did not accept the token"}
	}
	return s, err
}

// New returns an MCP server whose tools call api. Write tools are left out
// when the token is read-only.
func New(api *API, who Session, opts Options) *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: "dokforge", Title: "DokForge", Version: opts.Version},
		&mcp.ServerOptions{Instructions: instructions})
	t := &tools{api: api, opts: opts}
	t.addReadTools(s)
	if who.CanWrite() {
		t.addWriteTools(s)
	}
	return s
}

type tools struct {
	api  *API
	opts Options
}

// Inputs. The SDK makes each one's schema: fields without omitempty are
// required.

type noInput struct{}

type scopeIn struct {
	Project     string `json:"project" jsonschema:"the project"`
	Environment string `json:"environment,omitempty" jsonschema:"the environment; production when left out"`
}

type serviceIn struct {
	Project     string `json:"project" jsonschema:"the project"`
	Environment string `json:"environment,omitempty" jsonschema:"the environment; production when left out"`
	Service     string `json:"service" jsonschema:"the service's name"`
}

type listServicesIn struct {
	Project     string `json:"project,omitempty" jsonschema:"only this project's services"`
	Environment string `json:"environment,omitempty" jsonschema:"only this environment's, with project"`
}

type deploysIn struct {
	serviceIn
	Limit int `json:"limit,omitempty" jsonschema:"how many of the newest deploys (default 10)"`
}

type logsIn struct {
	serviceIn
	Lines  int    `json:"lines,omitempty" jsonschema:"lines from the end, up to 1000 (default 200)"`
	Grep   string `json:"grep,omitempty" jsonschema:"only lines containing this text, ignoring case"`
	Failed bool   `json:"failed,omitempty" jsonschema:"the output of the last failed deploy's container instead"`
}

type tracesIn struct {
	scopeIn
	Services []string `json:"services,omitempty" jsonschema:"only requests that went through one of these services"`
	Since    string   `json:"since,omitempty" jsonschema:"how far back: 15m, 1h, 6h, 24h or 72h (default 1h)"`
	Order    string   `json:"order,omitempty" jsonschema:"slowest (default) or newest"`
	Failed   bool     `json:"failed,omitempty" jsonschema:"only those that failed"`
	Text     string   `json:"text,omitempty" jsonschema:"only those whose method and path contain this"`
}

type traceIn struct {
	scopeIn
	ID string `json:"id" jsonschema:"the request's id, from list_traces"`
}

type metricsIn struct {
	serviceIn
	Range string `json:"range,omitempty" jsonschema:"1h, 6h, 24h, 7d or 30d (default 1h)"`
}

type connectionsIn struct {
	scopeIn
	Range string `json:"range,omitempty" jsonschema:"1h, 6h, 24h, 7d or 30d (default 1h)"`
}

// literals are the values in a statement.
var literals = regexp.MustCompile(`'(?:[^'\\\\]|\\\\.)*'`)

type timelineIn struct {
	Project     string `json:"project" jsonschema:"the project"`
	Environment string `json:"environment,omitempty" jsonschema:"only this environment"`
	Service     string `json:"service,omitempty" jsonschema:"only this service"`
	Since       string `json:"since,omitempty" jsonschema:"how far back: 1h, 6h, 24h or 7d (default the newest 50 events)"`
}

type alertsIn struct {
	FiringOnly bool `json:"firing_only,omitempty" jsonschema:"only alerts firing now"`
}

type templatesIn struct {
	Search string `json:"search,omitempty" jsonschema:"only templates whose name, title, description or tags contain this"`
}

type plansIn struct {
	Project string `json:"project,omitempty" jsonschema:"only this project's plans"`
	Waiting bool   `json:"waiting,omitempty" jsonschema:"only plans waiting for approval"`
}

type planIn struct {
	Project string `json:"project" jsonschema:"the plan's project"`
	ID      int64  `json:"id" jsonschema:"the plan's number"`
}

type rollbackIn struct {
	serviceIn
	Deploy int    `json:"deploy,omitempty" jsonschema:"the deploy to go back to; the newest earlier good one when left out"`
	Why    string `json:"why,omitempty" jsonschema:"why, in a sentence, for the people who approve it"`
}

type restartIn struct {
	serviceIn
	Why string `json:"why,omitempty" jsonschema:"why, in a sentence, for the people who approve it"`
}

type scaleIn struct {
	serviceIn
	Replicas int    `json:"replicas" jsonschema:"how many replicas, 1 to 10"`
	Why      string `json:"why,omitempty" jsonschema:"why, in a sentence"`
}

type setEnvIn struct {
	serviceIn
	Key   string `json:"key" jsonschema:"the variable's name"`
	Value string `json:"value" jsonschema:"its value; secrets are set by people in the dashboard, not here"`
	Why   string `json:"why,omitempty" jsonschema:"why, in a sentence"`
}

type unsetEnvIn struct {
	serviceIn
	Key string `json:"key" jsonschema:"the variable's name"`
	Why string `json:"why,omitempty" jsonschema:"why, in a sentence"`
}

type deployImageIn struct {
	serviceIn
	Image string `json:"image" jsonschema:"the image to run, such as ghcr.io/acme/web:1.4.2"`
	Why   string `json:"why,omitempty" jsonschema:"why, in a sentence"`
}

type deployTemplateIn struct {
	scopeIn
	Template       string            `json:"template" jsonschema:"the template's name, from list_templates"`
	Catalogue      string            `json:"catalogue,omitempty" jsonschema:"the catalogue of a community template, from list_templates"`
	Stack          string            `json:"stack,omitempty" jsonschema:"what to call the stack; the template's name when left out"`
	Inputs         map[string]string `json:"inputs,omitempty" jsonschema:"answers to the template's inputs, such as a domain"`
	AcceptUntested bool              `json:"accept_untested,omitempty" jsonschema:"set only after the user agreed to deploy a community template, which nobody tested"`
}

func readOnly(title string) *mcp.ToolAnnotations {
	return &mcp.ToolAnnotations{Title: title, ReadOnlyHint: true, OpenWorldHint: new(false)}
}

func change(title string) *mcp.ToolAnnotations {
	return &mcp.ToolAnnotations{Title: title, DestructiveHint: new(false), OpenWorldHint: new(false)}
}

func (t *tools) addReadTools(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{Name: "list_projects", Description: "List the projects and their environments.", Annotations: readOnly("List projects")},
		func(ctx context.Context, _ *mcp.CallToolRequest, _ noInput) (*mcp.CallToolResult, any, error) {
			var res struct {
				Projects []struct {
					Name         string `json:"name"`
					Environments []struct {
						Name string `json:"name"`
					} `json:"environments"`
				} `json:"projects"`
			}
			if err := t.api.do(ctx, http.MethodGet, "/api/v1/projects", nil, &res); err != nil {
				return nil, nil, err
			}
			return jsonResult(res.Projects)
		})

	mcp.AddTool(s, &mcp.Tool{Name: "list_services", Description: "List services with their state, image or repository, current deploy and domains.", Annotations: readOnly("List services")},
		func(ctx context.Context, _ *mcp.CallToolRequest, in listServicesIn) (*mcp.CallToolResult, any, error) {
			path := "/api/v1/services"
			if in.Project != "" {
				path = projectPath(in.Project) + "/services"
				if in.Environment != "" {
					path += "?environment=" + url.QueryEscape(in.Environment)
				}
			} else if in.Environment != "" {
				return nil, nil, errors.New("environment goes with project")
			}
			var res struct {
				Services []json.RawMessage `json:"services"`
			}
			if err := t.api.do(ctx, http.MethodGet, path, nil, &res); err != nil {
				return nil, nil, err
			}
			out := make([]map[string]any, 0, len(res.Services))
			for _, raw := range res.Services {
				out = append(out, summarizeService(raw))
			}
			return jsonResult(out)
		})

	mcp.AddTool(s, &mcp.Tool{Name: "get_service", Description: "Everything about one service: its spec (image, env var names and plain values, ports, volumes), state, replicas, domains, current deploy and build. Secret values are never shown.", Annotations: readOnly("Get a service")},
		func(ctx context.Context, _ *mcp.CallToolRequest, in serviceIn) (*mcp.CallToolResult, any, error) {
			var res json.RawMessage
			if err := t.api.do(ctx, http.MethodGet, servicePath(in.Project, in.Environment, in.Service, "", nil), nil, &res); err != nil {
				return nil, nil, err
			}
			return rawResult(res)
		})

	mcp.AddTool(s, &mcp.Tool{Name: "list_deploys", Description: "A service's newest deploys: number, status, message (why one failed) and when. Use the numbers with rollback_service.", Annotations: readOnly("List deploys")},
		func(ctx context.Context, _ *mcp.CallToolRequest, in deploysIn) (*mcp.CallToolResult, any, error) {
			var res struct {
				Deploys []struct {
					Number     int        `json:"number"`
					Status     string     `json:"status"`
					Message    string     `json:"message,omitempty"`
					RollbackOf int        `json:"rollback_of,omitempty"`
					Automatic  bool       `json:"automatic,omitempty"`
					Image      string     `json:"image,omitempty"`
					CreatedAt  time.Time  `json:"created_at"`
					FinishedAt *time.Time `json:"finished_at,omitempty"`
					Spec       struct {
						Image string `json:"image"`
					} `json:"spec"`
				} `json:"deploys"`
			}
			if err := t.api.do(ctx, http.MethodGet, servicePath(in.Project, in.Environment, in.Service, "/deploys", nil), nil, &res); err != nil {
				return nil, nil, err
			}
			limit := in.Limit
			if limit <= 0 {
				limit = 10
			}
			list := res.Deploys
			if len(list) > limit {
				list = list[:limit]
			}
			for i := range list {
				list[i].Image = list[i].Spec.Image
			}
			type deployOut struct {
				Number     int        `json:"number"`
				Status     string     `json:"status"`
				Message    string     `json:"message,omitempty"`
				RollbackOf int        `json:"rollback_of,omitempty"`
				Automatic  bool       `json:"automatic,omitempty"`
				Image      string     `json:"image,omitempty"`
				CreatedAt  time.Time  `json:"created_at"`
				FinishedAt *time.Time `json:"finished_at,omitempty"`
			}
			out := make([]deployOut, len(list))
			for i, d := range list {
				out[i] = deployOut{d.Number, d.Status, d.Message, d.RollbackOf, d.Automatic, d.Image, d.CreatedAt, d.FinishedAt}
			}
			return jsonResult(out)
		})

	mcp.AddTool(s, &mcp.Tool{Name: "get_logs", Description: "The end of a service's output, read from its server, optionally only lines containing some text. With failed, the output of the last failed deploy's container, which DokForge removed.", Annotations: readOnly("Read logs")},
		func(ctx context.Context, _ *mcp.CallToolRequest, in logsIn) (*mcp.CallToolResult, any, error) {
			lines := in.Lines
			if lines <= 0 {
				lines = 200
			}
			q := url.Values{"lines": {strconv.Itoa(min(lines, 1000))}}
			if in.Grep != "" {
				q.Set("q", in.Grep)
			}
			var res struct {
				Logs           string `json:"logs"`
				ContainerState string `json:"container_state"`
				FailedDeploy   int    `json:"failed_deploy"`
				FailedLogs     string `json:"failed_logs"`
			}
			if err := t.api.do(ctx, http.MethodGet, servicePath(in.Project, in.Environment, in.Service, "/logs", q), nil, &res); err != nil {
				return nil, nil, err
			}
			if in.Failed {
				if res.FailedDeploy == 0 {
					return textResult("The last deploy did not fail.")
				}
				return textResult(fmt.Sprintf("Output of the container of failed deploy #%d:\n%s", res.FailedDeploy, res.FailedLogs))
			}
			if res.ContainerState == "" {
				return textResult("The service has no container on its server.")
			}
			text := fmt.Sprintf("Container %s.\n%s", res.ContainerState, res.Logs)
			if res.FailedDeploy > 0 {
				text += fmt.Sprintf("\nDeploy #%d failed; read its container's output with failed: true.", res.FailedDeploy)
			}
			return textResult(text)
		})

	mcp.AddTool(s, &mcp.Tool{Name: "get_metrics", Description: "A service's CPU, memory, network and disk use over a range, as points.", Annotations: readOnly("Get metrics")},
		func(ctx context.Context, _ *mcp.CallToolRequest, in metricsIn) (*mcp.CallToolResult, any, error) {
			q := url.Values{}
			if in.Range != "" {
				q.Set("range", in.Range)
			}
			var res json.RawMessage
			if err := t.api.do(ctx, http.MethodGet, servicePath(in.Project, in.Environment, in.Service, "/metrics", q), nil, &res); err != nil {
				return nil, nil, err
			}
			return rawResult(res)
		})

	mcp.AddTool(s, &mcp.Tool{Name: "get_traffic", Description: "The requests visitors made to a service over a range: how many, how they were answered (status classes) and how long they took (p50 and p95 in milliseconds), as a total and as points, and the pages most asked for, slowest and failing most. Paths have :id for numbers and IDs. Search the logs with source http for single requests.", Annotations: readOnly("Get traffic")},
		func(ctx context.Context, _ *mcp.CallToolRequest, in metricsIn) (*mcp.CallToolResult, any, error) {
			q := url.Values{}
			if in.Range != "" {
				q.Set("range", in.Range)
			}
			var res struct {
				Traffic json.RawMessage `json:"traffic"`
				Pages   json.RawMessage `json:"pages"`
			}
			for path, to := range map[string]*json.RawMessage{"/traffic": &res.Traffic, "/traffic/pages": &res.Pages} {
				if err := t.api.do(ctx, http.MethodGet, servicePath(in.Project, in.Environment, in.Service, path, q), nil, to); err != nil {
					return nil, nil, err
				}
			}
			raw, err := json.Marshal(res)
			if err != nil {
				return nil, nil, err
			}
			return rawResult(raw)
		})

	mcp.AddTool(s, &mcp.Tool{Name: "list_traces", Description: "Single requests that were followed through the apps of an environment, slowest first: id, method and path, how long each took and how it was answered. recorders names the services whose requests are followed; it is off for a service unless somebody turned it on in the dashboard's Traces tab. Read one with get_trace.", Annotations: readOnly("List followed requests")},
		func(ctx context.Context, _ *mcp.CallToolRequest, in tracesIn) (*mcp.CallToolResult, any, error) {
			q := url.Values{"limit": {"30"}, "service": in.Services, "sort": {cmp.Or(in.Order, "slowest")}}
			if in.Environment != "" {
				q.Set("environment", in.Environment)
			}
			if in.Failed {
				q.Set("failed", "true")
			}
			if in.Text != "" {
				q.Set("q", in.Text)
			}
			d, err := time.ParseDuration(cmp.Or(in.Since, "1h"))
			if err != nil || d <= 0 {
				return nil, nil, errors.New("since is how far back, such as 1h or 24h")
			}
			q.Set("since", time.Now().Add(-d).UTC().Format(time.RFC3339))
			var res json.RawMessage
			if err := t.api.do(ctx, http.MethodGet, projectPath(in.Project)+"/traces?"+q.Encode(), nil, &res); err != nil {
				return nil, nil, err
			}
			return rawResult(res)
		})

	mcp.AddTool(s, &mcp.Tool{Name: "get_trace", Description: "What one request did: what stands out, where its time went, and each step in order (its apps' own work, database queries without their values, calls to other apps and addresses) with when it began and how long it took. Use it to say why a request was slow or where it failed.", Annotations: readOnly("Read a followed request")},
		func(ctx context.Context, _ *mcp.CallToolRequest, in traceIn) (*mcp.CallToolResult, any, error) {
			q := url.Values{}
			if in.Environment != "" {
				q.Set("environment", in.Environment)
			}
			var res traceview.Trace
			if err := t.api.do(ctx, http.MethodGet, projectPath(in.Project)+"/traces/"+url.PathEscape(in.ID)+"?"+q.Encode(), nil, &res); err != nil {
				return nil, nil, err
			}
			var b strings.Builder
			traceview.Write(&b, res, false, 120)
			return textResult(b.String())
		})

	mcp.AddTool(s, &mcp.Tool{Name: "get_connections", Description: "What the services of an environment sent each other over a range, busiest first: from calls to, with the bytes sent and received and how many connections were started. Use it to find what a service depends on.", Annotations: readOnly("Get traffic between services")},
		func(ctx context.Context, _ *mcp.CallToolRequest, in connectionsIn) (*mcp.CallToolResult, any, error) {
			q := url.Values{}
			if in.Environment != "" {
				q.Set("environment", in.Environment)
			}
			if in.Range != "" {
				q.Set("range", in.Range)
			}
			var res struct {
				Links []struct {
					From     string `json:"from"`
					To       string `json:"to"`
					Sent     uint64 `json:"bytes_sent"`
					Received uint64 `json:"bytes_received"`
					SentIn   uint64 `json:"sent,omitempty"`
					GotIn    uint64 `json:"received,omitempty"`
					Opened   uint64 `json:"opened"`
				} `json:"links"`
				Uncounted json.RawMessage `json:"uncounted,omitempty"`
			}
			if err := t.api.do(ctx, http.MethodGet, projectPath(in.Project)+"/traffic/between?"+q.Encode(), nil, &res); err != nil {
				return nil, nil, err
			}
			for i := range res.Links {
				l := &res.Links[i]
				l.Sent, l.Received, l.SentIn, l.GotIn = l.SentIn, l.GotIn, 0, 0
			}
			return jsonResult(res)
		})

	mcp.AddTool(s, &mcp.Tool{Name: "get_database_health", Description: "How a database is doing: size, connections and their limit, statements that run now, its largest tables, and the queries that took most of its time.", Annotations: readOnly("Get a database's health")},
		func(ctx context.Context, _ *mcp.CallToolRequest, in serviceIn) (*mcp.CallToolResult, any, error) {
			var res json.RawMessage
			if err := t.api.do(ctx, http.MethodGet, servicePath(in.Project, in.Environment, in.Service, "/data/health", nil), nil, &res); err != nil {
				return nil, nil, err
			}
			// What somebody looks up is not for the model, only how.
			return rawResult(json.RawMessage(literals.ReplaceAll(res, []byte("'…'"))))
		})

	mcp.AddTool(s, &mcp.Tool{Name: "list_servers", Description: "The servers: whether each is connected, its cores, and how much memory, CPU and disk are used and reserved.", Annotations: readOnly("List servers")},
		func(ctx context.Context, _ *mcp.CallToolRequest, _ noInput) (*mcp.CallToolResult, any, error) {
			var res struct {
				Nodes []struct {
					ID        string          `json:"id"`
					Hostname  string          `json:"hostname"`
					Connected bool            `json:"connected"`
					LastSeen  *time.Time      `json:"last_seen,omitempty"`
					Capacity  json.RawMessage `json:"capacity,omitempty"`
				} `json:"nodes"`
			}
			if err := t.api.do(ctx, http.MethodGet, "/api/v1/nodes", nil, &res); err != nil {
				return nil, nil, err
			}
			return jsonResult(res.Nodes)
		})

	mcp.AddTool(s, &mcp.Tool{Name: "get_timeline", Description: "What changed and what broke in a project, newest first: deploys and rollbacks with what each changed (variable and secret names, never values), settings changes, scaling, alerts with when they resolved, failed backups and cron runs, restores and AI plans. Use it to find what changed just before something broke.", Annotations: readOnly("Get the timeline")},
		func(ctx context.Context, _ *mcp.CallToolRequest, in timelineIn) (*mcp.CallToolResult, any, error) {
			q := url.Values{"limit": {"50"}}
			if in.Environment != "" {
				q.Set("environment", in.Environment)
			}
			if in.Service != "" {
				q.Set("service", in.Service)
			}
			if in.Since != "" {
				q.Del("limit")
				q.Set("range", in.Since)
			}
			var res json.RawMessage
			if err := t.api.do(ctx, http.MethodGet, "/api/v1/projects/"+url.PathEscape(in.Project)+"/timeline?"+q.Encode(), nil, &res); err != nil {
				return nil, nil, err
			}
			return rawResult(res)
		})

	mcp.AddTool(s, &mcp.Tool{Name: "list_alerts", Description: "Alerts DokForge raised: a service down, a failed deploy or backup, a restart loop, a server offline, a full disk.", Annotations: readOnly("List alerts")},
		func(ctx context.Context, _ *mcp.CallToolRequest, in alertsIn) (*mcp.CallToolResult, any, error) {
			path := "/api/v1/alerts"
			if in.FiringOnly {
				path += "?firing=1"
			}
			var res json.RawMessage
			if err := t.api.do(ctx, http.MethodGet, path, nil, &res); err != nil {
				return nil, nil, err
			}
			return rawResult(res)
		})

	mcp.AddTool(s, &mcp.Tool{Name: "list_uptime", Description: "Uptime checks of domains and other addresses, checked from outside: status (up, down, unknown), latency, the last error, uptime over 1, 7, 30 and 90 days, and recent incidents.", Annotations: readOnly("List uptime checks")},
		func(ctx context.Context, _ *mcp.CallToolRequest, _ noInput) (*mcp.CallToolResult, any, error) {
			var checks struct {
				Checks json.RawMessage `json:"checks"`
			}
			var incidents struct {
				Incidents json.RawMessage `json:"incidents"`
			}
			if err := t.api.do(ctx, http.MethodGet, "/api/v1/uptime/checks", nil, &checks); err != nil {
				return nil, nil, err
			}
			if err := t.api.do(ctx, http.MethodGet, "/api/v1/incidents", nil, &incidents); err != nil {
				return nil, nil, err
			}
			res, err := json.Marshal(map[string]json.RawMessage{"checks": checks.Checks, "incidents": incidents.Incidents})
			if err != nil {
				return nil, nil, err
			}
			return rawResult(res)
		})

	mcp.AddTool(s, &mcp.Tool{Name: "list_templates", Description: "Apps DokForge can deploy from a template. Verified ones are tested by DokForge; community ones are not.", Annotations: readOnly("List templates")},
		func(ctx context.Context, _ *mcp.CallToolRequest, in templatesIn) (*mcp.CallToolResult, any, error) {
			var res struct {
				Templates []struct {
					Name        string   `json:"name"`
					Title       string   `json:"title"`
					Description string   `json:"description"`
					Category    string   `json:"category"`
					Tier        string   `json:"tier"`
					Catalogue   string   `json:"catalogue,omitempty"`
					Tags        []string `json:"tags,omitempty"`
					Inputs      []struct {
						Name  string `json:"name"`
						Label string `json:"label,omitempty"`
					} `json:"inputs,omitempty"`
				} `json:"templates"`
			}
			if err := t.api.do(ctx, http.MethodGet, "/api/v1/templates", nil, &res); err != nil {
				return nil, nil, err
			}
			out := res.Templates[:0]
			needle := strings.ToLower(strings.TrimSpace(in.Search))
			for _, tp := range res.Templates {
				hay := strings.ToLower(tp.Name + " " + tp.Title + " " + tp.Description + " " + strings.Join(tp.Tags, " "))
				if needle == "" || strings.Contains(hay, needle) {
					out = append(out, tp)
				}
			}
			if len(out) > 60 {
				out = out[:60]
			}
			return jsonResult(out)
		})

	mcp.AddTool(s, &mcp.Tool{Name: "list_backups", Description: "A database's or a service's volume backups, newest first.", Annotations: readOnly("List backups")},
		func(ctx context.Context, _ *mcp.CallToolRequest, in serviceIn) (*mcp.CallToolResult, any, error) {
			var res json.RawMessage
			if err := t.api.do(ctx, http.MethodGet, servicePath(in.Project, in.Environment, in.Service, "/backups", nil), nil, &res); err != nil {
				return nil, nil, err
			}
			return rawResult(res)
		})

	mcp.AddTool(s, &mcp.Tool{Name: "list_plans", Description: "Plans: changes that agents or DokForge's AI proposed, what the policies decided, and how they went.", Annotations: readOnly("List plans")},
		func(ctx context.Context, _ *mcp.CallToolRequest, in plansIn) (*mcp.CallToolResult, any, error) {
			path := "/api/v1/ai/plans?limit=30"
			if in.Project != "" {
				path = projectPath(in.Project) + "/ai/plans?limit=30"
			}
			if in.Waiting {
				path += "&status=proposed"
			}
			var res json.RawMessage
			if err := t.api.do(ctx, http.MethodGet, path, nil, &res); err != nil {
				return nil, nil, err
			}
			return rawResult(res)
		})

	mcp.AddTool(s, &mcp.Tool{Name: "get_plan", Description: "One plan: its steps, what the policies decided, whether it waits for approval, ran, failed or was undone, and the health checks of the deploys it made.", Annotations: readOnly("Get a plan")},
		func(ctx context.Context, _ *mcp.CallToolRequest, in planIn) (*mcp.CallToolResult, any, error) {
			var p plan
			if err := t.api.do(ctx, http.MethodGet, fmt.Sprintf("%s/ai/plans/%d", projectPath(in.Project), in.ID), nil, &p); err != nil {
				return nil, nil, err
			}
			return t.planResult(p)
		})
}

func (t *tools) addWriteTools(s *mcp.Server) {
	step := func(tool string, in serviceIn, why string, extra func(map[string]any)) map[string]any {
		st := map[string]any{"tool": tool, "service": in.Service, "why": why}
		if extra != nil {
			extra(st)
		}
		return st
	}
	propose := func(ctx context.Context, in serviceIn, st map[string]any) (*mcp.CallToolResult, any, error) {
		var p plan
		body := map[string]any{"environment": in.Environment, "steps": []any{st}}
		if err := t.api.do(ctx, http.MethodPost, projectPath(in.Project)+"/ai/plans", body, &p); err != nil {
			return nil, nil, err
		}
		return t.planResult(p)
	}

	mcp.AddTool(s, &mcp.Tool{Name: "restart_service", Description: "Restart a service: fresh containers from its current spec, health-checked like any deploy. Runs as the team's AI policies allow; in production it usually waits for a person's approval.", Annotations: change("Restart a service")},
		func(ctx context.Context, _ *mcp.CallToolRequest, in restartIn) (*mcp.CallToolResult, any, error) {
			return propose(ctx, in.serviceIn, step("restart_service", in.serviceIn, in.Why, nil))
		})

	mcp.AddTool(s, &mcp.Tool{Name: "rollback_service", Description: "Roll a service back to an earlier deploy that succeeded. Runs as the team's AI policies allow; in production it usually waits for approval.", Annotations: change("Roll back a service")},
		func(ctx context.Context, _ *mcp.CallToolRequest, in rollbackIn) (*mcp.CallToolResult, any, error) {
			return propose(ctx, in.serviceIn, step("rollback_service", in.serviceIn, in.Why, func(m map[string]any) { m["deploy"] = in.Deploy }))
		})

	mcp.AddTool(s, &mcp.Tool{Name: "scale_service", Description: "Set how many replicas a service runs (1 to 10). Services with volumes and databases run one, and those that scale automatically choose it themselves. Runs as the team's AI policies allow.", Annotations: change("Scale a service")},
		func(ctx context.Context, _ *mcp.CallToolRequest, in scaleIn) (*mcp.CallToolResult, any, error) {
			return propose(ctx, in.serviceIn, step("scale_service", in.serviceIn, in.Why, func(m map[string]any) { m["replicas"] = in.Replicas }))
		})

	mcp.AddTool(s, &mcp.Tool{Name: "set_env_var", Description: "Set a plain environment variable on a service and deploy the change. Secrets cannot be set or changed here. Runs as the team's AI policies allow.", Annotations: change("Set a variable")},
		func(ctx context.Context, _ *mcp.CallToolRequest, in setEnvIn) (*mcp.CallToolResult, any, error) {
			return propose(ctx, in.serviceIn, step("set_env_var", in.serviceIn, in.Why, func(m map[string]any) { m["key"], m["value"] = in.Key, in.Value }))
		})

	mcp.AddTool(s, &mcp.Tool{Name: "unset_env_var", Description: "Remove a plain environment variable from a service and deploy the change. Runs as the team's AI policies allow.", Annotations: change("Remove a variable")},
		func(ctx context.Context, _ *mcp.CallToolRequest, in unsetEnvIn) (*mcp.CallToolResult, any, error) {
			return propose(ctx, in.serviceIn, step("unset_env_var", in.serviceIn, in.Why, func(m map[string]any) { m["key"] = in.Key }))
		})

	mcp.AddTool(s, &mcp.Tool{Name: "deploy_image", Description: "Deploy another image, such as a new tag, to a service that runs an image. Services built from git deploy when their branch is pushed. Rolling back undoes it. Runs as the team's AI policies allow.", Annotations: change("Deploy an image")},
		func(ctx context.Context, _ *mcp.CallToolRequest, in deployImageIn) (*mcp.CallToolResult, any, error) {
			return propose(ctx, in.serviceIn, step("deploy_image", in.serviceIn, in.Why, func(m map[string]any) { m["value"] = in.Image }))
		})

	mcp.AddTool(s, &mcp.Tool{Name: "diagnose", Description: "Ask DokForge's AI why a service is failing. It reads the service's deploys, changes, build log and output with secrets taken out, explains the cause, and may propose a fix as a plan.", Annotations: change("Diagnose a service")},
		func(ctx context.Context, _ *mcp.CallToolRequest, in serviceIn) (*mcp.CallToolResult, any, error) {
			return t.diagnose(ctx, in)
		})

	mcp.AddTool(s, &mcp.Tool{Name: "deploy_template", Description: "Deploy an app from a template into an environment, as new services. Community templates are untested: deploy one only after the user agreed, with accept_untested.", Annotations: change("Deploy a template")},
		func(ctx context.Context, _ *mcp.CallToolRequest, in deployTemplateIn) (*mcp.CallToolResult, any, error) {
			if in.Catalogue != "" && !in.AcceptUntested {
				return nil, nil, errors.New("community templates are not tested by DokForge: ask the user first, then call again with accept_untested")
			}
			path := projectPath(in.Project) + "/templates/" + url.PathEscape(in.Template)
			if in.Catalogue != "" {
				path += "?catalogue=" + url.QueryEscape(in.Catalogue)
			}
			inputs := in.Inputs
			if inputs == nil {
				inputs = map[string]string{}
			}
			var res json.RawMessage
			if err := t.api.do(ctx, http.MethodPost, path, map[string]any{"environment": in.Environment, "stack": in.Stack, "inputs": inputs}, &res); err != nil {
				return nil, nil, err
			}
			return rawResult(res)
		})

	mcp.AddTool(s, &mcp.Tool{Name: "backup_now", Description: "Start a backup of a database, or of a service's volumes, to the team's S3 storage.", Annotations: change("Back up now")},
		func(ctx context.Context, _ *mcp.CallToolRequest, in serviceIn) (*mcp.CallToolResult, any, error) {
			var res json.RawMessage
			if err := t.api.do(ctx, http.MethodPost, servicePath(in.Project, in.Environment, in.Service, "/backups", nil), nil, &res); err != nil {
				return nil, nil, err
			}
			return rawResult(res)
		})
}

// plan is the part of a plan the tools show.
type plan struct {
	ID              int64  `json:"id"`
	Project         string `json:"project"`
	Environment     string `json:"environment"`
	Service         string `json:"service"`
	DiagnosisNumber int    `json:"diagnosis_number,omitempty"`
	Summary         string `json:"summary"`
	Steps           []struct {
		Description  string `json:"description"`
		Decision     string `json:"decision"`
		Reason       string `json:"reason"`
		Status       string `json:"status,omitempty"`
		Message      string `json:"message,omitempty"`
		DeployNumber int    `json:"deploy_number,omitempty"`
	} `json:"steps"`
	Status       string `json:"status"`
	DecidedBy    string `json:"decided_by,omitempty"`
	Auto         bool   `json:"auto"`
	Verification string `json:"verification,omitempty"`
	Message      string `json:"message,omitempty"`
}

// planResult says where a plan stands and what to do next.
func (t *tools) planResult(p plan) (*mcp.CallToolResult, any, error) {
	var b strings.Builder
	fmt.Fprintf(&b, "Plan #%d in %s/%s: %s\n", p.ID, p.Project, p.Environment, p.Summary)
	for i, s := range p.Steps {
		state := s.Decision
		if s.Status != "" {
			state = s.Status
		}
		fmt.Fprintf(&b, "%d. %s [%s] %s", i+1, s.Description, state, s.Reason)
		if s.Message != "" {
			b.WriteString(" " + s.Message)
		}
		b.WriteString("\n")
	}
	approve := fmt.Sprintf("dok ai approve --project %s %d", p.Project, p.ID)
	where := "in the DokForge dashboard's Approvals page"
	if t.opts.DashboardURL != "" {
		where = "at " + strings.TrimRight(t.opts.DashboardURL, "/") + "/approvals"
	}
	switch p.Status {
	case "proposed":
		fmt.Fprintf(&b, "\nWaiting for approval. Ask the user to approve it %s, or with `%s` from a sign-in other than this agent's token. Do not approve it yourself. Check on it later with get_plan.", where, approve)
	case "blocked":
		b.WriteString("\nA policy does not let agents take a step of this plan, so it will not run. Tell the user; they can make the change themselves or ask an Admin to change the policy.")
	case "running":
		fmt.Fprintf(&b, "\nRunning now, approved by %s. DokForge waits for its deploys to pass their health checks; check with get_plan.", p.DecidedBy)
	case "succeeded":
		b.WriteString("\nDone. Every deploy it made passed its health check. It can be undone in the dashboard or with `dok ai undo`.")
	case "failed":
		b.WriteString("\nIt failed. A person can undo it in the dashboard or with `dok ai undo`.")
	case "denied", "expired", "undone", "undoing":
		fmt.Fprintf(&b, "\nIt is %s.", p.Status)
	}
	if p.Message != "" {
		b.WriteString("\n" + p.Message)
	}
	if p.Verification != "" {
		b.WriteString("\nChecked:\n" + p.Verification)
	}
	return textResult(b.String())
}

// diagnose starts a diagnosis and waits for it, then for the plan it may
// propose.
func (t *tools) diagnose(ctx context.Context, in serviceIn) (*mcp.CallToolResult, any, error) {
	type diagnosis struct {
		Number  int    `json:"number"`
		Status  string `json:"status"`
		Result  string `json:"result"`
		Message string `json:"message"`
	}
	var d diagnosis
	if err := t.api.do(ctx, http.MethodPost, servicePath(in.Project, in.Environment, in.Service, "/diagnoses", nil), map[string]any{}, &d); err != nil {
		return nil, nil, err
	}
	wait := t.opts.DiagnoseWait
	if wait == 0 {
		wait = 2 * time.Minute
	}
	deadline := time.Now().Add(wait)
	for d.Status == "running" {
		if time.Now().After(deadline) {
			return textResult(fmt.Sprintf("Diagnosis #%d is still running. Look again later in the dashboard's Diagnosis tab.", d.Number))
		}
		select {
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		case <-time.After(poll(wait)):
		}
		if err := t.api.do(ctx, http.MethodGet, servicePath(in.Project, in.Environment, in.Service, fmt.Sprintf("/diagnoses/%d", d.Number), nil), nil, &d); err != nil {
			return nil, nil, err
		}
	}
	if d.Status == "failed" {
		return nil, nil, fmt.Errorf("the diagnosis failed: %s", d.Message)
	}
	text := fmt.Sprintf("Diagnosis #%d of %s:\n\n%s", d.Number, in.Service, d.Result)
	// The plan follows the diagnosis; give it a few seconds.
	q := url.Values{"diagnosis": {strconv.Itoa(d.Number)}, "service": {in.Service}}
	if in.Environment != "" {
		q.Set("environment", in.Environment)
	}
	for i := 0; i < 10; i++ {
		var res struct {
			Plans []plan `json:"plans"`
		}
		if err := t.api.do(ctx, http.MethodGet, projectPath(in.Project)+"/ai/plans?"+q.Encode(), nil, &res); err == nil && len(res.Plans) > 0 {
			p := res.Plans[0]
			if p.Status == "no_action" {
				return textResult(text + "\n\nNo action DokForge can take would fix it: " + p.Summary)
			}
			pr, _, _ := t.planResult(p)
			return textResult(text + "\n\nDokForge's AI proposed a fix:\n" + pr.Content[0].(*mcp.TextContent).Text)
		}
		select {
		case <-ctx.Done():
			return textResult(text)
		case <-time.After(poll(wait) * 2):
		}
	}
	return textResult(text)
}

// poll is how often to look again while waiting up to wait.
func poll(wait time.Duration) time.Duration {
	return min(2*time.Second, max(wait/50, 10*time.Millisecond))
}

// summarizeService keeps what a list of services needs.
func summarizeService(raw json.RawMessage) map[string]any {
	var s struct {
		Project     string `json:"project"`
		Environment string `json:"environment"`
		Name        string `json:"name"`
		Spec        struct {
			Image string `json:"image"`
		} `json:"spec"`
		Git *struct {
			Repository string `json:"repository"`
			Branch     string `json:"branch"`
		} `json:"git"`
		Database *struct {
			Engine string `json:"engine"`
		} `json:"database"`
		Replicas  int `json:"replicas"`
		Autoscale *struct {
			Min int `json:"min"`
			Max int `json:"max"`
		} `json:"autoscale"`
		NodeID  string
		Domains []struct {
			Host string `json:"host"`
		} `json:"domains"`
		Deploy struct {
			Number int    `json:"number"`
			Status string `json:"status"`
		} `json:"deploy"`
		Status *struct {
			State   string `json:"state"`
			Message string `json:"message"`
			Trouble *struct {
				Text string `json:"text"`
				At   string `json:"at"`
			} `json:"trouble"`
		} `json:"status"`
	}
	_ = json.Unmarshal(raw, &s)
	out := map[string]any{"project": s.Project, "environment": s.Environment, "name": s.Name, "replicas": s.Replicas,
		"deploy": fmt.Sprintf("#%d %s", s.Deploy.Number, s.Deploy.Status)}
	if a := s.Autoscale; a != nil {
		out["scales_automatically"] = fmt.Sprintf("between %d and %d replicas", a.Min, a.Max)
	}
	switch {
	case s.Database != nil:
		out["database"] = s.Database.Engine
	case s.Git != nil:
		out["git"] = s.Git.Repository + "@" + s.Git.Branch
	default:
		out["image"] = s.Spec.Image
	}
	if s.Status != nil {
		out["state"] = s.Status.State
		if s.Status.Message != "" {
			out["message"] = s.Status.Message
		}
		if t := s.Status.Trouble; t != nil {
			out["trouble"] = t.Text + " (" + t.At + ")"
		}
	} else {
		out["state"] = "not running yet"
	}
	var hosts []string
	for _, d := range s.Domains {
		hosts = append(hosts, d.Host)
	}
	if len(hosts) > 0 {
		out["domains"] = hosts
	}
	return out
}

func textResult(text string) (*mcp.CallToolResult, any, error) {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}, nil, nil
}

func jsonResult(v any) (*mcp.CallToolResult, any, error) {
	raw, err := json.MarshalIndent(v, "", " ")
	if err != nil {
		return nil, nil, err
	}
	return textResult(string(raw))
}

func rawResult(raw json.RawMessage) (*mcp.CallToolResult, any, error) {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return textResult(string(raw))
	}
	return jsonResult(v)
}
