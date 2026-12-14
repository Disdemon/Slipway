package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"text/tabwriter"
	"time"
)

// alertRule is a built-in alert rule with the values in effect.
type alertRule struct {
	ID            string `json:"id"`
	Description   string `json:"description"`
	Enabled       bool   `json:"enabled"`
	EnabledFrom   string `json:"enabled_from"`
	Threshold     *int   `json:"threshold"`
	Unit          string `json:"unit"`
	ThresholdFrom string `json:"threshold_from"`
	ForSeconds    *int   `json:"for_seconds"`
	ForFrom       string `json:"for_from"`
}

// from marks a value that was changed, with where.
func from(value, source string) string {
	if source == "" || source == "default" {
		return value
	}
	return value + " (" + source + ")"
}

func (r alertRule) on() string {
	if r.Enabled {
		return "on"
	}
	return from("off", r.EnabledFrom)
}

func (r alertRule) threshold() string {
	if r.Threshold == nil {
		return "-"
	}
	n := strconv.Itoa(*r.Threshold)
	switch r.Unit {
	case "percent":
		n += "%"
	default:
		n += " " + r.Unit
	}
	return from(n, r.ThresholdFrom)
}

func (r alertRule) wait() string {
	if r.ForSeconds == nil {
		return "-"
	}
	d := "0"
	if *r.ForSeconds > 0 {
		d = shortDuration(time.Duration(*r.ForSeconds) * time.Second)
	}
	return from(d, r.ForFrom)
}

// rulesPath is where a project's rules are, or everyone's without one.
func rulesPath(project string) string {
	if project == "" {
		return "/api/v1/alert-rules"
	}
	return projectPath(project) + "/alert-rules"
}

// alertRulesCommand lists the rules: slip alerts rules.
func alertRulesCommand(c *client, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("alerts rules", flag.ContinueOnError)
	fs.SetOutput(stderr)
	project := fs.String("project", "", "show the rules as they apply to this project")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New(alertsUsage)
	}
	var out struct {
		Rules []alertRule `json:"rules"`
	}
	if err := c.do(http.MethodGet, rulesPath(*project), nil, &out); err != nil {
		return err
	}
	tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "RULE\tON\tTHRESHOLD\tFOR\tWHEN")
	for _, r := range out.Rules {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", r.ID, r.on(), r.threshold(), r.wait(), r.Description)
	}
	return tw.Flush()
}

// alertRuleCommand changes one rule, for everyone or for a project: slip
// alerts rule.
func alertRuleCommand(c *client, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return errors.New(alertsUsage)
	}
	id, args := args[0], args[1:]
	action := ""
	if len(args) > 0 && (args[0] == "on" || args[0] == "off" || args[0] == "reset") {
		action, args = args[0], args[1:]
	}
	fs := flag.NewFlagSet("alerts rule", flag.ContinueOnError)
	fs.SetOutput(stderr)
	project := fs.String("project", "", "change the rule for this project only")
	threshold := fs.String("threshold", "", "the rule's number, or default to inherit it again")
	wait := fs.String("for", "", "how long the condition must hold, such as 5m, or default")
	if err := fs.Parse(args); err != nil {
		return err
	}
	changes := *threshold != "" || *wait != ""
	if fs.NArg() != 0 || (action == "" && !changes) || (action == "reset" && changes) {
		return errors.New(alertsUsage)
	}
	path := rulesPath(*project) + "/" + url.PathEscape(id)
	var rule alertRule
	if action == "reset" {
		if err := c.do(http.MethodDelete, path, nil, &rule); err != nil {
			return err
		}
	} else {
		req := map[string]any{}
		if action != "" {
			req["enabled"] = action == "on"
		}
		if *threshold == "default" {
			req["threshold"] = nil
		} else if *threshold != "" {
			n, err := strconv.Atoi(*threshold)
			if err != nil {
				return fmt.Errorf("--threshold is a whole number or default, not %q", *threshold)
			}
			req["threshold"] = n
		}
		if *wait == "default" {
			req["for_seconds"] = nil
		} else if *wait != "" {
			d, err := time.ParseDuration(*wait)
			if err != nil || d%time.Second != 0 {
				return fmt.Errorf("--for is a duration such as 90s, 5m or 1h, or default, not %q", *wait)
			}
			req["for_seconds"] = int(d / time.Second)
		}
		if err := c.do(http.MethodPut, path, req, &rule); err != nil {
			return err
		}
	}
	whose := ""
	if *project != "" {
		whose = " for project " + *project
	}
	fmt.Fprintf(stdout, "Rule %s%s is %s: threshold %s, for %s.\n", id, whose, rule.on(), rule.threshold(), rule.wait())
	return nil
}
