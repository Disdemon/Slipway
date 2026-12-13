package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"
)

// slip ai plans, show, approve, deny, undo and policies; see
// docs/adr/0039-ai-actions.md.

type planAction struct {
	Tool     string `json:"tool"`
	Service  string `json:"service"`
	Deploy   int    `json:"deploy"`
	Replicas int    `json:"replicas"`
	Key      string `json:"key"`
	Value    string `json:"value"`
}

type planStepView struct {
	planAction
	Why          string      `json:"why"`
	Description  string      `json:"description"`
	Decision     string      `json:"decision"`
	Reason       string      `json:"reason"`
	Status       string      `json:"status"`
	Message      string      `json:"message"`
	DeployNumber int         `json:"deploy_number"`
	Undo         *planAction `json:"undo"`
}

type planView struct {
	ID              int64          `json:"id"`
	Project         string         `json:"project"`
	Environment     string         `json:"environment"`
	Service         string         `json:"service"`
	DiagnosisNumber int            `json:"diagnosis_number"`
	AlertID         int64          `json:"alert_id"`
	Summary         string         `json:"summary"`
	Steps           []planStepView `json:"steps"`
	Status          string         `json:"status"`
	RequestedBy     string         `json:"requested_by"`
	DecidedBy       string         `json:"decided_by"`
	Auto            bool           `json:"auto"`
	UndoneBy        string         `json:"undone_by"`
	Verification    string         `json:"verification"`
	Message         string         `json:"message"`
	CreatedAt       time.Time      `json:"created_at"`
}

func (p planView) where() string {
	env := p.Environment
	if env == "" {
		env = "production"
	}
	return p.Project + "/" + env + "/" + p.Service
}

type aiPolicyView struct {
	ID          int64    `json:"id"`
	Project     string   `json:"project"`
	Environment string   `json:"environment"`
	Tools       []string `json:"tools"`
	Mode        string   `json:"mode"`
	Days        []int    `json:"days"`
	Start       string   `json:"start"`
	End         string   `json:"end"`
	TimeZone    string   `json:"time_zone"`
	CreatedBy   string   `json:"created_by"`
}

const aiActionsUsage = `
  slip ai plans [--project P] [--environment E] [--all]
                                   Plans waiting for approval (with --all, recent plans too)
  slip ai show [--project P] <id>  A plan's steps, what policies decided, and how it went
  slip ai approve [--project P] <id>
                                   Let the AI take a plan's steps, as you
  slip ai deny [--project P] <id>  Turn a plan down
  slip ai undo [--project P] <id>  Put back what a plan changed
  slip ai policies                 List the policies on what the AI may do without approval
  slip ai policies add --mode auto|approve|off [--project P] [--environment E] [--tools T,...]
                       [--days mon-fri] [--from 09:00 --to 18:00] [--time-zone Europe/Berlin]
  slip ai policies rm <id>`

// aiActionsCommand runs the plan and policy commands of slip ai; ok is
// false for anything else.
func aiActionsCommand(c *client, args []string, stdout, stderr io.Writer) (bool, error) {
	if len(args) == 0 {
		return false, nil
	}
	switch args[0] {
	case "plans":
		return true, aiPlans(c, args[1:], stdout, stderr)
	case "show", "approve", "deny", "undo":
		return true, aiPlan(c, args[0], args[1:], stdout, stderr)
	case "policies":
		return true, aiPolicies(c, args[1:], stdout, stderr)
	}
	return false, nil
}

func aiPlans(c *client, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("ai plans", flag.ContinueOnError)
	fs.SetOutput(stderr)
	project := fs.String("project", "", "only this project's plans")
	env := fs.String("environment", "", "only this environment's plans, with --project")
	all := fs.Bool("all", false, "recent plans whatever their status, not only those waiting")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("usage: slip ai plans [--project P] [--environment E] [--all]")
	}
	q := url.Values{"limit": {"50"}}
	if !*all {
		q.Set("status", "proposed,blocked")
	}
	path := "/api/v1/ai/plans"
	if *project != "" {
		path = projectPath(*project) + "/ai/plans"
		if *env != "" {
			q.Set("environment", *env)
		}
	} else if *env != "" {
		return errors.New("--environment goes with --project")
	}
	var res struct {
		Plans []planView `json:"plans"`
	}
	if err := c.do(http.MethodGet, withQuery(path, q), nil, &res); err != nil {
		return err
	}
	if len(res.Plans) == 0 {
		if *all {
			fmt.Fprintln(stdout, "The AI has proposed no plans.")
		} else {
			fmt.Fprintln(stdout, "No plan is waiting for approval.")
		}
		return nil
	}
	tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tSERVICE\tSTATUS\tSTEPS\tASKED BY\tSUMMARY")
	for _, p := range res.Plans {
		fmt.Fprintf(tw, "%d\t%s\t%s\t%d\t%s\t%s\n", p.ID, p.where(), strings.ReplaceAll(p.Status, "_", " "), len(p.Steps), p.RequestedBy, firstLine(p.Summary, 60))
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	if !*all {
		fmt.Fprintln(stderr, "See a plan with: slip ai show --project P <id>; approve it with: slip ai approve --project P <id>")
	}
	return nil
}

func firstLine(s string, n int) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	if len(s) > n {
		s = s[:n-1] + "…"
	}
	return s
}

func aiPlan(c *client, verb string, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("ai "+verb, flag.ContinueOnError)
	fs.SetOutput(stderr)
	project := fs.String("project", "default", "project the plan belongs to")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return fmt.Errorf("usage: slip ai %s [--project P] <id>", verb)
	}
	id, err := strconv.ParseInt(strings.TrimPrefix(fs.Arg(0), "#"), 10, 64)
	if err != nil || id < 1 {
		return fmt.Errorf("%q is not a plan number", fs.Arg(0))
	}
	path := fmt.Sprintf("%s/ai/plans/%d", projectPath(*project), id)
	var p planView
	if verb == "show" {
		if err := c.do(http.MethodGet, path, nil, &p); err != nil {
			return err
		}
		printPlan(stdout, p)
		return nil
	}
	if err := c.do(http.MethodPost, path+"/"+verb, nil, &p); err != nil {
		return err
	}
	switch verb {
	case "approve":
		fmt.Fprintf(stdout, "Plan #%d approved: the AI is taking its %d steps on %s. Follow it with: slip ai show --project %s %d\n",
			p.ID, len(p.Steps), p.where(), p.Project, p.ID)
	case "deny":
		fmt.Fprintf(stdout, "Plan #%d denied.\n", p.ID)
	case "undo":
		fmt.Fprintf(stdout, "Undoing plan #%d. Follow it with: slip ai show --project %s %d\n", p.ID, p.Project, p.ID)
	}
	return nil
}

func printPlan(w io.Writer, p planView) {
	fmt.Fprintf(w, "Plan #%d for %s: %s\n", p.ID, p.where(), strings.ReplaceAll(p.Status, "_", " "))
	from := fmt.Sprintf("diagnosis #%d", p.DiagnosisNumber)
	if p.AlertID > 0 {
		from += fmt.Sprintf(", started by alert #%d", p.AlertID)
	}
	fmt.Fprintf(w, "From %s, asked by %s.\n", from, p.RequestedBy)
	if p.DecidedBy != "" {
		how := "Approved by "
		if p.Status == "denied" {
			how = "Denied by "
		} else if p.Auto {
			how = "Run without approval, as allowed by "
		}
		fmt.Fprintln(w, how+p.DecidedBy+".")
	}
	if p.UndoneBy != "" {
		fmt.Fprintln(w, "Undone by "+p.UndoneBy+".")
	}
	fmt.Fprintf(w, "\n%s\n", strings.TrimSpace(p.Summary))
	if len(p.Steps) > 0 {
		fmt.Fprintln(w)
	}
	for i, s := range p.Steps {
		state := s.Decision
		if s.Status != "" {
			state = s.Status
		}
		fmt.Fprintf(w, "%d. %s [%s]\n", i+1, s.Description, state)
		if s.Why != "" {
			fmt.Fprintf(w, "   Why: %s\n", s.Why)
		}
		fmt.Fprintf(w, "   %s\n", s.Reason)
		if s.Message != "" {
			fmt.Fprintf(w, "   %s\n", s.Message)
		}
	}
	if p.Message != "" {
		fmt.Fprintf(w, "\n%s\n", p.Message)
	}
	if p.Verification != "" {
		fmt.Fprintf(w, "\nChecked:\n%s\n", p.Verification)
	}
	switch p.Status {
	case "proposed":
		fmt.Fprintf(w, "\nApprove it with: slip ai approve --project %s %d\n", p.Project, p.ID)
	case "succeeded", "failed":
		for _, s := range p.Steps {
			if s.Status == "done" && s.Undo != nil {
				fmt.Fprintf(w, "\nPut it back with: slip ai undo --project %s %d\n", p.Project, p.ID)
				break
			}
		}
	}
}

var weekdays = []string{"sun", "mon", "tue", "wed", "thu", "fri", "sat"}

// parseDays reads "mon-fri", "sat,sun" or "1,2,3" into weekday numbers,
// Sunday 0.
func parseDays(s string) ([]int, error) {
	day := func(v string) (int, error) {
		v = strings.ToLower(strings.TrimSpace(v))
		for i, d := range weekdays {
			if strings.HasPrefix(v, d) {
				return i, nil
			}
		}
		if n, err := strconv.Atoi(v); err == nil && n >= 0 && n <= 6 {
			return n, nil
		}
		return 0, fmt.Errorf("%q is not a day; use mon, tue, … or 0–6 from Sunday", v)
	}
	var out []int
	for _, part := range strings.Split(s, ",") {
		if part = strings.TrimSpace(part); part == "" {
			continue
		}
		from, to, isRange := strings.Cut(part, "-")
		a, err := day(from)
		if err != nil {
			return nil, err
		}
		b := a
		if isRange {
			if b, err = day(to); err != nil {
				return nil, err
			}
		}
		for d := a; ; d = (d + 1) % 7 {
			out = append(out, d)
			if d == b {
				break
			}
		}
	}
	return out, nil
}

func aiPolicies(c *client, args []string, stdout, stderr io.Writer) error {
	switch {
	case len(args) == 0 || (len(args) == 1 && args[0] == "ls"):
		var res struct {
			Policies []aiPolicyView `json:"policies"`
		}
		if err := c.do(http.MethodGet, "/api/v1/ai/policies", nil, &res); err != nil {
			return err
		}
		if len(res.Policies) == 0 {
			fmt.Fprintln(stdout, "No policies: outside production the AI acts without approval; in production it asks first.")
			return nil
		}
		tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "ID\tPROJECT\tENVIRONMENT\tTOOLS\tMODE\tWHEN")
		for _, p := range res.Policies {
			fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%s\t%s\n", p.ID, orAny(p.Project), orAny(p.Environment), orAny(strings.Join(p.Tools, ",")), p.Mode, policyWhen(p))
		}
		return tw.Flush()
	case args[0] == "rm" && len(args) == 2:
		if err := c.do(http.MethodDelete, "/api/v1/ai/policies/"+url.PathEscape(args[1]), nil, nil); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "Policy #%s removed.\n", args[1])
		return nil
	case args[0] == "add":
		fs := flag.NewFlagSet("ai policies add", flag.ContinueOnError)
		fs.SetOutput(stderr)
		project := fs.String("project", "", "only this project (default every project)")
		env := fs.String("environment", "", "only this environment (default every environment)")
		tools := fs.String("tools", "", "only these tools, comma-separated (default every tool): restart_service, rollback_service, scale_service, set_env_var, unset_env_var")
		mode := fs.String("mode", "", "auto (no approval), approve (a person approves) or off (never)")
		days := fs.String("days", "", "only on these days, such as mon-fri")
		from := fs.String("from", "", "only from this time, HH:MM")
		to := fs.String("to", "", "only until this time, HH:MM")
		tz := fs.String("time-zone", "", "the time zone of --days, --from and --to (default UTC)")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if fs.NArg() != 0 || *mode == "" {
			return errors.New("usage: slip ai policies add --mode auto|approve|off [--project P] [--environment E] [--tools T,...] [--days mon-fri] [--from HH:MM --to HH:MM] [--time-zone Z]")
		}
		body := map[string]any{"project": *project, "environment": *env, "mode": *mode, "start": *from, "end": *to, "time_zone": *tz}
		if *tools != "" {
			body["tools"] = strings.Split(*tools, ",")
		}
		if *days != "" {
			d, err := parseDays(*days)
			if err != nil {
				return err
			}
			body["days"] = d
		}
		var p aiPolicyView
		if err := c.do(http.MethodPost, "/api/v1/ai/policies", body, &p); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "Policy #%d added: %s for %s in %s, %s.\n", p.ID, p.Mode, orAny(strings.Join(p.Tools, ", ")), scopeText(p), policyWhen(p))
		return nil
	}
	return errors.New("usage: slip ai policies [ls | add ... | rm <id>]")
}

func orAny(s string) string {
	if s == "" {
		return "any"
	}
	return s
}

func scopeText(p aiPolicyView) string {
	switch {
	case p.Project != "" && p.Environment != "":
		return p.Project + "/" + p.Environment
	case p.Project != "":
		return "every environment of " + p.Project
	case p.Environment != "":
		return p.Environment + " of every project"
	}
	return "every project"
}

func policyWhen(p aiPolicyView) string {
	var parts []string
	if len(p.Days) > 0 && len(p.Days) < 7 {
		names := make([]string, len(p.Days))
		for i, d := range p.Days {
			names[i] = weekdays[d]
		}
		parts = append(parts, strings.Join(names, ","))
	}
	if p.Start != "" {
		parts = append(parts, p.Start+"–"+p.End)
	}
	if len(parts) == 0 {
		return "always"
	}
	tz := p.TimeZone
	if tz == "" {
		tz = "UTC"
	}
	return strings.Join(parts, " ") + " " + tz
}
