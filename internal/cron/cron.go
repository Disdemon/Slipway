// Package cron parses the schedules of cron jobs and turns their commands
// into what a container runs. See docs/adr/0033-cron-jobs.md.
package cron

import (
	"errors"
	"fmt"
	"strings"
	"time"
	// Time zones come with the binary, so a server without tzdata still
	// knows them.
	_ "time/tzdata"

	robfig "github.com/robfig/cron/v3"
)

// parser reads the five standard fields, month and weekday names, and the
// @hourly-style shorthands.
var parser = robfig.NewParser(robfig.Minute | robfig.Hour | robfig.Dom | robfig.Month | robfig.Dow | robfig.Descriptor)

// Schedule is a cron expression in a time zone.
type Schedule struct {
	expr string
	loc  *time.Location
	s    robfig.Schedule
	// hourly is true when the schedule fires in every hour, so it follows
	// the real clock through changes of clocks rather than the wall clock.
	hourly bool
}

// MaxExpression bounds an expression's length.
const MaxExpression = 128

// Parse reads a five-field cron expression, such as "*/5 * * * *" or
// "0 3 * * MON-FRI", or a shorthand such as @daily, in the named time
// zone; an empty zone is UTC.
func Parse(expr, timezone string) (Schedule, error) {
	expr = strings.Join(strings.Fields(expr), " ")
	tz, err := Timezone(timezone)
	if err != nil {
		return Schedule{}, err
	}
	switch {
	case expr == "":
		return Schedule{}, errors.New("give a schedule, such as */5 * * * * or @daily")
	case len(expr) > MaxExpression:
		return Schedule{}, errors.New("the schedule is too long")
	case strings.HasPrefix(expr, "@every"):
		return Schedule{}, errors.New("@every is not a cron schedule; use a cron expression such as */5 * * * *")
	case strings.Contains(expr, "TZ="):
		return Schedule{}, errors.New("set the time zone on its own, not in the schedule")
	}
	s, err := parser.Parse(expr)
	if err != nil {
		return Schedule{}, fmt.Errorf("%w; a schedule is minute hour day-of-month month day-of-week, such as 0 3 * * *", err)
	}
	loc, _ := time.LoadLocation(tz)
	sched := Schedule{expr: expr, loc: loc, s: s}
	if spec, ok := s.(*robfig.SpecSchedule); ok {
		const allHours = 1<<24 - 1
		sched.hourly = spec.Hour&allHours == allHours
	}
	if sched.Next(time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)).IsZero() {
		return Schedule{}, fmt.Errorf("schedule %q never runs", expr)
	}
	return sched, nil
}

// Timezone checks an IANA time zone name, such as Europe/Berlin; empty is
// UTC.
func Timezone(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || strings.EqualFold(name, "utc") {
		return "UTC", nil
	}
	if name == "Local" || len(name) > 64 {
		return "", fmt.Errorf("unknown time zone %q; use a name such as Europe/Berlin or UTC", name)
	}
	if _, err := time.LoadLocation(name); err != nil {
		return "", fmt.Errorf("unknown time zone %q; use a name such as Europe/Berlin or UTC", name)
	}
	return name, nil
}

// String is the expression, with its spacing tidied.
func (s Schedule) String() string { return s.expr }

// Location is the schedule's time zone.
func (s Schedule) Location() *time.Location { return s.loc }

// Next is the first time the schedule fires after t, in UTC, or the zero
// time if it never does. At a daylight-saving change, a schedule that names
// hours fires once at a wall-clock time the change repeats, and at the
// change itself for one it skips; one that fires every hour keeps firing
// every real hour, as cron does.
func (s Schedule) Next(t time.Time) time.Time {
	if s.s == nil {
		return time.Time{}
	}
	if s.hourly {
		// Every hour that passes, repeated or not, has its runs.
		return s.s.Next(t.In(s.loc)).UTC()
	}
	// Other schedules are read on the zone's wall clock, where every day
	// has each minute once, and each time they name is then found on the
	// zone's real clock.
	c := s.s.Next(wall(t.In(s.loc)))
	for i := 0; i < 1000 && !c.IsZero(); i++ {
		if at := s.instant(c); at.After(t) {
			return at.UTC()
		}
		c = s.s.Next(c)
	}
	return time.Time{}
}

// wall is a time's wall-clock reading as a UTC time.
func wall(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), t.Nanosecond(), time.UTC)
}

// instant is when the zone's clock first reads the wall-clock time c, or
// first passes it, if a change of clocks skips it.
func (s Schedule) instant(c time.Time) time.Time {
	at := time.Date(c.Year(), c.Month(), c.Day(), c.Hour(), c.Minute(), 0, 0, s.loc)
	if wall(at.In(s.loc)).Equal(c) {
		// A time the clocks go back over happens twice: take the first.
		for _, d := range []time.Duration{2 * time.Hour, time.Hour, 30 * time.Minute} {
			if earlier := at.Add(-d); wall(earlier.In(s.loc)).Equal(c) {
				return earlier
			}
		}
		return at
	}
	// Skipped: the first minute whose reading is past it.
	for m := at.Add(-3 * time.Hour).Truncate(time.Minute); m.Before(at.Add(3 * time.Hour)); m = m.Add(time.Minute) {
		if !wall(m.In(s.loc)).Before(c) {
			return m
		}
	}
	return at
}

// NextN is the next n times the schedule fires after t.
func (s Schedule) NextN(t time.Time, n int) []time.Time {
	out := make([]time.Time, 0, n)
	for len(out) < n {
		t = s.Next(t)
		if t.IsZero() {
			break
		}
		out = append(out, t)
	}
	return out
}

// shellSyntax are the characters that make a command need a shell.
const shellSyntax = "|&;<>()$`\\\"'*?[#~\n"

// Argv is what a container runs for a command: its words, when it is a
// plain program and arguments, or /bin/sh -c and the command when it uses
// shell syntax such as pipes, &&, quotes, globs or $VARIABLES. Running
// plain commands directly works in images that have no shell.
func Argv(command string) []string {
	command = strings.TrimSpace(command)
	if command == "" {
		return nil
	}
	words := strings.Fields(command)
	if strings.ContainsAny(command, shellSyntax) || strings.Contains(words[0], "=") {
		return []string{"/bin/sh", "-c", command}
	}
	return words
}
