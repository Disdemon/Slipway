package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"text/tabwriter"
	"time"
)

// slip cron: see docs/adr/0033-cron-jobs.md.

const cronUsage = `usage:
  slip cron [--project P] [--environment E] <service>   List a service's cron jobs
  slip cron add [...] --schedule S [--timezone Z] [--timeout 1h] [--retries N]
                [--overlap skip|queue|replace] [--disabled] <service> <job> -- command...
                                     Run a command on a schedule, in a fresh container
                                     from the service's image
  slip cron set [...] [--schedule S] [--timezone Z] [--timeout D] [--retries N]
                [--overlap P] [--enable|--disable] <service> <job> [-- command...]
                                     Change a job
  slip cron rm [...] <service> <job>       Remove a job; a run that is going is stopped
  slip cron run [...] [--wait] <service> <job>
                                     Run it now; --wait prints its output and exits
                                     with its exit code
  slip cron runs [...] <service> <job>     A job's recent runs
  slip cron logs [...] <service> <job> [number]
                                     The output of a run, the newest by default

The schedule is five cron fields (minute hour day month weekday), such as
"*/5 * * * *" or "0 3 * * MON-FRI", or @hourly, @daily, @weekly or @monthly,
read in --timezone (default UTC). A command with shell syntax, such as a pipe,
&& or $VARIABLE, runs with /bin/sh -c; a plain one runs directly.`

type cronJobView struct {
	Name           string       `json:"name"`
	Schedule       string       `json:"schedule"`
	Timezone       string       `json:"timezone"`
	Command        string       `json:"command"`
	Overlap        string       `json:"overlap"`
	TimeoutSeconds int          `json:"timeout_seconds"`
	Retries        int          `json:"retries"`
	Enabled        bool         `json:"enabled"`
	NextRuns       []time.Time  `json:"next_runs"`
	LastRun        *cronRunView `json:"last_run"`
}

type cronRunView struct {
	Number       int        `json:"number"`
	Trigger      string     `json:"trigger"`
	Attempt      int        `json:"attempt"`
	Status       string     `json:"status"`
	NodeID       string     `json:"node_id"`
	ScheduledFor *time.Time `json:"scheduled_for"`
	StartedAt    *time.Time `json:"started_at"`
	FinishedAt   *time.Time `json:"finished_at"`
	ExitCode     *int       `json:"exit_code"`
	Message      string     `json:"message"`
	// Hold says what the run waited, or waits, for before it could start.
	Hold      string    `json:"hold"`
	Output    string    `json:"output"`
	CreatedAt time.Time `json:"created_at"`
}

func (r cronRunView) done() bool { return r.Status != "queued" && r.Status != "running" }

// note is what there is to say of a run: why it ended, and what it waited for.
func (r cronRunView) note() string {
	if r.Message == "" || r.Hold == "" {
		return r.Message + r.Hold
	}
	return r.Message + "; " + r.Hold
}

// shellJoin makes one command line of words, quoting those a shell would
// read differently, so they reach the program as they were given.
func shellJoin(words []string) string {
	if len(words) == 1 {
		return words[0]
	}
	out := make([]string, len(words))
	for i, w := range words {
		if w != "" && strings.Trim(w, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_@%+=:,./-") == "" {
			out[i] = w
			continue
		}
		out[i] = "'" + strings.ReplaceAll(w, "'", `'\''`) + "'"
	}
	return strings.Join(out, " ")
}

// cronPollInterval is how often slip cron run --wait looks again.
var cronPollInterval = 2 * time.Second

func cronCommand(c *client, args []string, stdout, stderr io.Writer) error {
	sub := ""
	if len(args) > 0 {
		switch args[0] {
		case "add", "set", "rm", "run", "runs", "logs", "help", "ls", "list":
			sub, args = args[0], args[1:]
		}
	}
	if sub == "help" {
		fmt.Fprintln(stdout, cronUsage)
		return nil
	}
	var command []string
	hasCommand := false
	for i, a := range args {
		if a == "--" {
			command, args, hasCommand = args[i+1:], args[:i], true
			break
		}
	}
	fs := flag.NewFlagSet("cron "+sub, flag.ContinueOnError)
	fs.SetOutput(stderr)
	scope := addScopeFlags(fs)
	schedule := fs.String("schedule", "", "when it runs: five cron fields, or @hourly, @daily, @weekly, @monthly")
	timezone := fs.String("timezone", "", "the time zone the schedule is read in, such as Europe/Berlin (default UTC)")
	timeout := fs.Duration("timeout", 0, "how long a run may take before it is stopped (default 1h)")
	retries := fs.Int("retries", 0, "how many times a run that fails is tried again, 0 to 5")
	overlap := fs.String("overlap", "", "when a run is due while the last still goes: skip (default), queue or replace")
	disabled := fs.Bool("disabled", false, "add the job switched off")
	enable := fs.Bool("enable", false, "switch the job on")
	disable := fs.Bool("disable", false, "switch the job off")
	wait := fs.Bool("wait", false, "wait for the run, print its output and exit with its exit code")
	if err := fs.Parse(args); err != nil {
		return err
	}
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })

	want := map[string][]int{"": {1}, "ls": {1}, "list": {1}, "add": {2}, "set": {2}, "rm": {2}, "run": {2}, "runs": {2}, "logs": {2, 3}}[sub]
	if !intIn(fs.NArg(), want) || (hasCommand && sub != "add" && sub != "set") {
		return errors.New(cronUsage)
	}
	ref := scope.ref(fs.Arg(0))
	job := url.PathEscape(fs.Arg(1))
	jobPath := func(suffix string) string { return ref.path("/crons/" + job + suffix) }
	label := fmt.Sprintf("%s cron %s", ref, fs.Arg(1))

	switch sub {
	case "add":
		if *schedule == "" || len(command) == 0 {
			return errors.New("give --schedule and the command after --, such as: slip cron add --schedule '0 3 * * *' web report -- ./report\n\n" + cronUsage)
		}
		body := map[string]any{"name": fs.Arg(1), "schedule": *schedule, "command": shellJoin(command)}
		if *timezone != "" {
			body["timezone"] = *timezone
		}
		if *timeout != 0 {
			body["timeout_seconds"] = int(timeout.Seconds())
		}
		if *retries != 0 {
			body["retries"] = *retries
		}
		if *overlap != "" {
			body["overlap"] = *overlap
		}
		if *disabled {
			body["enabled"] = false
		}
		var j cronJobView
		if err := c.do(http.MethodPost, ref.path("/crons"), body, &j); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "Added %s: %s (%s).\n", label, j.Schedule, j.Timezone)
		printNextRuns(stdout, j)
		return nil
	case "set":
		body := map[string]any{}
		if set["schedule"] {
			body["schedule"] = *schedule
		}
		if set["timezone"] {
			body["timezone"] = *timezone
		}
		if set["timeout"] {
			body["timeout_seconds"] = int(timeout.Seconds())
		}
		if set["retries"] {
			body["retries"] = *retries
		}
		if set["overlap"] {
			body["overlap"] = *overlap
		}
		if *enable && *disable {
			return errors.New("give --enable or --disable, not both")
		}
		if *enable || *disable {
			body["enabled"] = *enable
		}
		if hasCommand {
			if len(command) == 0 {
				return errors.New("give the command after --")
			}
			body["command"] = shellJoin(command)
		}
		if len(body) == 0 {
			return errors.New("nothing to change\n\n" + cronUsage)
		}
		var j cronJobView
		if err := c.do(http.MethodPatch, jobPath(""), body, &j); err != nil {
			return err
		}
		state := "on"
		if !j.Enabled {
			state = "off"
		}
		fmt.Fprintf(stdout, "Changed %s: %s (%s), %s.\n", label, j.Schedule, j.Timezone, state)
		printNextRuns(stdout, j)
		return nil
	case "rm":
		if err := c.do(http.MethodDelete, jobPath(""), nil, nil); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "Removed %s.\n", label)
		return nil
	case "run":
		var r cronRunView
		if err := c.do(http.MethodPost, jobPath("/run"), nil, &r); err != nil {
			return err
		}
		if !*wait {
			fmt.Fprintf(stdout, "Run #%d of %s is queued. See its output with: slip cron logs%s %s %s %d\n",
				r.Number, label, ref.flags(), ref.name, fs.Arg(1), r.Number)
			return nil
		}
		fmt.Fprintf(stderr, "Run #%d of %s is queued; waiting for it…\n", r.Number, label)
		told := ""
		for !r.done() {
			time.Sleep(cronPollInterval)
			if err := c.do(http.MethodGet, jobPath(fmt.Sprintf("/runs/%d", r.Number)), nil, &r); err != nil {
				return err
			}
			if r.Hold != told {
				told = r.Hold
				fmt.Fprintf(stderr, "Run #%d: %s.\n", r.Number, told)
			}
		}
		fmt.Fprint(stdout, r.Output)
		return cronRunResult(r)
	case "runs":
		var resp struct {
			Runs []cronRunView `json:"runs"`
		}
		if err := c.do(http.MethodGet, jobPath("/runs"), nil, &resp); err != nil {
			return err
		}
		if len(resp.Runs) == 0 {
			fmt.Fprintf(stdout, "%s has not run yet. Run it now with: slip cron run%s %s %s\n", label, ref.flags(), ref.name, fs.Arg(1))
			return nil
		}
		tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "RUN\tSTATUS\tTRIGGER\tSTARTED\tTOOK\tEXIT\tNOTE")
		for _, r := range resp.Runs {
			fmt.Fprintf(tw, "#%d\t%s\t%s\t%s\t%s\t%s\t%s\n", r.Number, r.Status, runTrigger(r), runStarted(r), runTook(r), runExit(r), r.note())
		}
		return tw.Flush()
	case "logs":
		number := 0
		if fs.NArg() == 3 {
			if _, err := fmt.Sscanf(strings.TrimPrefix(fs.Arg(2), "#"), "%d", &number); err != nil || number < 1 {
				return fmt.Errorf("%q is not a run number", fs.Arg(2))
			}
		} else {
			var resp struct {
				Runs []cronRunView `json:"runs"`
			}
			if err := c.do(http.MethodGet, jobPath("/runs"), nil, &resp); err != nil {
				return err
			}
			if len(resp.Runs) == 0 {
				return fmt.Errorf("%s has not run yet", label)
			}
			number = resp.Runs[0].Number
		}
		var r cronRunView
		if err := c.do(http.MethodGet, jobPath(fmt.Sprintf("/runs/%d", number)), nil, &r); err != nil {
			return err
		}
		fmt.Fprintf(stderr, "Run #%d of %s: %s%s\n", r.Number, label, r.Status, map[bool]string{true: ", " + r.note(), false: ""}[r.note() != ""])
		fmt.Fprint(stdout, r.Output)
		return nil
	}

	var resp struct {
		Crons []cronJobView `json:"crons"`
	}
	if err := c.do(http.MethodGet, ref.path("/crons"), nil, &resp); err != nil {
		return err
	}
	if len(resp.Crons) == 0 {
		fmt.Fprintf(stdout, "%s has no cron jobs. Add one with: slip cron add%s --schedule '0 3 * * *' %s <job> -- <command>\n", ref, ref.flags(), ref.name)
		return nil
	}
	tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "JOB\tSCHEDULE\tTIMEZONE\tNEXT\tLAST RUN\tCOMMAND")
	for _, j := range resp.Crons {
		next := "off"
		if len(j.NextRuns) > 0 {
			next = j.NextRuns[0].Local().Format(time.DateTime)
		}
		last := "-"
		if r := j.LastRun; r != nil {
			last = fmt.Sprintf("#%d %s", r.Number, r.Status)
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", j.Name, j.Schedule, j.Timezone, next, last, truncate(j.Command, 50))
	}
	return tw.Flush()
}

func intIn(n int, set []int) bool {
	for _, s := range set {
		if n == s {
			return true
		}
	}
	return false
}

func truncate(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

func printNextRuns(w io.Writer, j cronJobView) {
	if len(j.NextRuns) == 0 {
		fmt.Fprintln(w, "It is switched off.")
		return
	}
	fmt.Fprint(w, "Next runs:")
	for _, t := range j.NextRuns[:min(3, len(j.NextRuns))] {
		fmt.Fprint(w, "  "+t.Local().Format(time.DateTime))
	}
	fmt.Fprintln(w)
}

// cronRunResult is slip's exit for a run it waited for: the command's exit
// code, or an error for a run that did not finish by itself.
func cronRunResult(r cronRunView) error {
	switch {
	case r.Status == "succeeded":
		return nil
	case r.ExitCode != nil && *r.ExitCode != 0:
		return exitStatus(*r.ExitCode)
	case r.Message != "":
		return fmt.Errorf("run #%d %s: %s", r.Number, strings.ReplaceAll(r.Status, "_", " "), r.Message)
	}
	return fmt.Errorf("run #%d %s", r.Number, strings.ReplaceAll(r.Status, "_", " "))
}

func runTrigger(r cronRunView) string {
	if r.Attempt > 1 {
		return fmt.Sprintf("retry %d", r.Attempt-1)
	}
	return r.Trigger
}

func runStarted(r cronRunView) string {
	switch {
	case r.StartedAt != nil:
		return r.StartedAt.Local().Format(time.DateTime)
	case r.ScheduledFor != nil:
		return r.ScheduledFor.Local().Format(time.DateTime)
	}
	return r.CreatedAt.Local().Format(time.DateTime)
}

func runTook(r cronRunView) string {
	if r.StartedAt == nil || r.FinishedAt == nil {
		return "-"
	}
	return r.FinishedAt.Sub(*r.StartedAt).Round(time.Second).String()
}

func runExit(r cronRunView) string {
	if r.ExitCode == nil {
		return "-"
	}
	return fmt.Sprint(*r.ExitCode)
}
