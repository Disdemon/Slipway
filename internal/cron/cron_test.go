package cron

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func TestParseAndNext(t *testing.T) {
	from := time.Date(2026, 12, 12, 10, 7, 30, 0, time.UTC)
	for _, c := range []struct {
		expr, tz string
		want     []string
	}{
		{"*/5 * * * *", "", []string{"2026-12-12T10:10:00Z", "2026-12-12T10:15:00Z"}},
		{"0 3 * * *", "UTC", []string{"2026-12-13T03:00:00Z", "2026-12-14T03:00:00Z"}},
		// 03:00 in Berlin is 02:00 UTC in winter.
		{"0 3 * * *", "Europe/Berlin", []string{"2026-12-13T02:00:00Z", "2026-12-14T02:00:00Z"}},
		{"0 9 * * MON-FRI", "", []string{"2026-12-14T09:00:00Z", "2026-12-15T09:00:00Z"}},
		{"@daily", "", []string{"2026-12-13T00:00:00Z", "2026-12-14T00:00:00Z"}},
		{"  0   *  * * * ", "", []string{"2026-12-12T11:00:00Z", "2026-12-12T12:00:00Z"}},
	} {
		s, err := Parse(c.expr, c.tz)
		if err != nil {
			t.Fatalf("Parse(%q, %q): %v", c.expr, c.tz, err)
		}
		var got []string
		for _, n := range s.NextN(from, 2) {
			got = append(got, n.Format(time.RFC3339))
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%q in %q: got %v, want %v", c.expr, c.tz, got, c.want)
		}
	}
}

func TestParseRejects(t *testing.T) {
	for _, c := range []struct{ expr, tz, want string }{
		{"", "", "give a schedule"},
		{"* * * *", "", "a schedule is minute hour"},
		{"* * * * * *", "", "a schedule is minute hour"},
		{"61 * * * *", "", "a schedule is minute hour"},
		{"@every 5m", "", "@every"},
		{"CRON_TZ=UTC * * * * *", "", "time zone on its own"},
		{"0 0 30 2 *", "", "never runs"},
		{"* * * * *", "Mars/Olympus", "unknown time zone"},
		{"* * * * *", "Local", "unknown time zone"},
	} {
		_, err := Parse(c.expr, c.tz)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("Parse(%q, %q) = %v, want an error with %q", c.expr, c.tz, err, c.want)
		}
	}
}

func TestDaylightSaving(t *testing.T) {
	// In New York, 2:30 does not exist on 8 March 2026 and 1:30 happens
	// twice on 1 November 2026.
	s, err := Parse("30 2 * * *", "America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	got := s.NextN(time.Date(2026, 3, 7, 12, 0, 0, 0, time.UTC), 2)
	// The skipped 2:30 runs at 3:00 EDT, when the clocks change.
	if want := time.Date(2026, 3, 8, 7, 0, 0, 0, time.UTC); len(got) != 2 || !got[0].Equal(want) {
		t.Errorf("spring forward: got %v, want %v first", got, want)
	}
	s, err = Parse("30 1 * * *", "America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	got = s.NextN(time.Date(2026, 10, 31, 12, 0, 0, 0, time.UTC), 3)
	// The first 1:30, in daylight time, and not the second.
	if want := time.Date(2026, 11, 1, 5, 30, 0, 0, time.UTC); !got[0].Equal(want) || got[1].Sub(got[0]) != 25*time.Hour {
		t.Errorf("fall back runs twice: %v", got)
	}
}

func TestDaylightSavingHourly(t *testing.T) {
	s, err := Parse("0 * * * *", "America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	// Clocks go back at 2:00 EDT (6:00 UTC): 1:00 comes twice, and each
	// real hour runs.
	got := s.NextN(time.Date(2026, 11, 1, 3, 30, 0, 0, time.UTC), 4)
	for i := 1; i < len(got); i++ {
		if d := got[i].Sub(got[i-1]); d != time.Hour {
			t.Fatalf("hourly across fall back: %v", got)
		}
	}
}

func TestTimezone(t *testing.T) {
	for in, want := range map[string]string{"": "UTC", "utc": "UTC", " Europe/Berlin ": "Europe/Berlin"} {
		if got, err := Timezone(in); err != nil || got != want {
			t.Errorf("Timezone(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
}

func TestArgv(t *testing.T) {
	for in, want := range map[string][]string{
		"":                            nil,
		"php artisan schedule:run":    {"php", "artisan", "schedule:run"},
		"  /app/report  --since=1d ":  {"/app/report", "--since=1d"},
		"node dist/jobs/cleanup.js":   {"node", "dist/jobs/cleanup.js"},
		"echo $HOME":                  {"/bin/sh", "-c", "echo $HOME"},
		"make a && make b":            {"/bin/sh", "-c", "make a && make b"},
		"psql -c 'select 1'":          {"/bin/sh", "-c", "psql -c 'select 1'"},
		"rm /tmp/*.log":               {"/bin/sh", "-c", "rm /tmp/*.log"},
		"LEVEL=debug ./run":           {"/bin/sh", "-c", "LEVEL=debug ./run"},
		"curl -fsS http://web:8080/x": {"curl", "-fsS", "http://web:8080/x"},
	} {
		if got := Argv(in); !slices.Equal(got, want) {
			t.Errorf("Argv(%q) = %q, want %q", in, got, want)
		}
	}
}
