// Package traceview writes one request and what was done for it as text, for
// the command line and for AI tools. See docs/adr/0122-following-a-request.md.
package traceview

import (
	"cmp"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"
	"unicode"
)

// Trace is slipd's answer to GET /projects/{project}/traces/{id}.
type Trace struct {
	ID       string    `json:"id"`
	Service  string    `json:"service"`
	Name     string    `json:"name"`
	Start    time.Time `json:"start"`
	Duration float64   `json:"duration_ms"`
	Status   int       `json:"status"`
	Failed   bool      `json:"failed"`
	Steps    []Step    `json:"steps"`
	Shares   []struct {
		Name     string  `json:"name"`
		Type     string  `json:"type"`
		Duration float64 `json:"duration_ms"`
		Percent  float64 `json:"percent"`
		Steps    int     `json:"steps"`
	} `json:"shares"`
	Finding *struct {
		Text string `json:"text"`
	} `json:"finding"`
	Cut         bool `json:"cut"`
	Unavailable []struct {
		Server string `json:"server"`
		Error  string `json:"error"`
	} `json:"unavailable"`
}

// Step is one thing that was done for it.
type Step struct {
	ID       string  `json:"id"`
	Parent   string  `json:"parent"`
	Service  string  `json:"service"`
	Type     string  `json:"type"`
	Label    string  `json:"label"`
	Target   string  `json:"target"`
	Start    float64 `json:"start_ms"`
	Duration float64 `json:"duration_ms"`
	Failed   bool    `json:"failed"`
	Message  string  `json:"message"`
	Minor    bool    `json:"minor"`
}

const (
	folded   = 5   // from how many times on the same step is one line
	maxLabel = 160 // characters
)

// numbers are what tells one address from the next like it.
var numbers = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f-]{27}|\d+`)

// Write writes a request, with at most so many lines of steps. The steps of
// the app's framework are left out unless all is set.
func Write(w io.Writer, t Trace, all bool, lines int) {
	status := ""
	if t.Status > 0 {
		status = fmt.Sprintf(", answered %d", t.Status)
	}
	if t.Failed {
		status += ", failed"
	}
	fmt.Fprintf(w, "%s to %s took %s%s, at %s\n", Line(t.Name), Line(t.Service), Spell(t.Duration), status, t.Start.UTC().Format("2006-01-02 15:04:05 UTC"))
	if t.Finding != nil {
		fmt.Fprintf(w, "%s\n", Line(t.Finding.Text))
	}
	for _, u := range t.Unavailable {
		fmt.Fprintf(w, "Steps on server %s may be missing: %s\n", u.Server, Line(u.Error))
	}
	if len(t.Shares) > 1 {
		fmt.Fprintln(w, "\nWhere the time went:")
		for _, s := range t.Shares {
			name, note := s.Name, ""
			switch s.Type {
			case "app":
				name += ", its own work"
			case "visit":
				name = "on the way to the app and back"
			case "database":
				note = count(s.Steps, "query", "queries")
			default:
				note = count(s.Steps, "call", "calls")
			}
			fmt.Fprintln(w, strings.TrimRight(fmt.Sprintf("  %9s  %3.0f%%  %s  %s", Spell(s.Duration), s.Percent, Line(name), note), " "))
		}
	}
	fmt.Fprintln(w, "\nStep by step, with when each began and how long it took:")
	writeSteps(w, t, all, lines)
	if t.Cut {
		fmt.Fprintln(w, "It had more steps than are kept. The longest are here.")
	}
}

type place struct {
	step  *Step
	depth int
	times int
	took  float64
}

func writeSteps(w io.Writer, t Trace, all bool, lines int) {
	byID := make(map[string]*Step, len(t.Steps))
	for i := range t.Steps {
		byID[t.Steps[i].ID] = &t.Steps[i]
	}
	shown := func(s *Step) bool { return all || !s.Minor || s.Failed || s.Parent == "" }
	under := map[string][]*Step{}
	hidden := 0
	for i := range t.Steps {
		s := &t.Steps[i]
		if !shown(s) {
			hidden++
			continue
		}
		p := byID[s.Parent]
		for n := 0; p != nil && !shown(p) && n < len(t.Steps); n++ {
			p = byID[p.Parent]
		}
		id := ""
		if p != nil {
			id = p.ID
		}
		under[id] = append(under[id], s)
	}
	// It walks without calling itself: an app may send steps of any depth.
	todo := reversed(places(under[""], 0))
	written := 0
	for len(todo) > 0 {
		p := todo[len(todo)-1]
		todo = todo[:len(todo)-1]
		if written == lines {
			fmt.Fprintf(w, "  … and more: %s in all\n", count(len(t.Steps), "step", "steps"))
			return
		}
		written++
		s := p.step
		what := Line(s.Label)
		switch s.Type {
		case "app":
			what = Line(s.Service) + ": " + what
		case "database", "queue":
			what = strings.TrimPrefix(Line(s.Target)+": ", ": ") + what
		case "call", "outside":
			what = Line(s.Service) + " asked " + what
		}
		if p.times > 1 {
			what = fmt.Sprintf("%d times %s", p.times, what)
		}
		if s.Failed {
			what += "  FAILED"
			if s.Message != "" {
				what += ": " + Line(s.Message)
			}
		}
		fmt.Fprintf(w, "  %9s %9s  %s%s\n", Spell(max(0, s.Start)), Spell(p.took), strings.Repeat("  ", min(p.depth, 20)), what)
		if p.times == 1 {
			todo = append(todo, reversed(places(under[s.ID], p.depth+1))...)
		}
	}
	if hidden > 0 {
		fmt.Fprintf(w, "Without %s of the app's framework.\n", count(hidden, "step", "steps"))
	}
}

// places puts what was done again and again under one step on one line. One
// that failed stays by itself, so that its message is seen.
func places(steps []*Step, depth int) []place {
	key := func(s *Step) string {
		label := s.Label
		if s.Type != "database" {
			label = numbers.ReplaceAllString(label, "…")
		}
		return s.Type + "\x00" + s.Target + "\x00" + label
	}
	times := map[string]int{}
	for _, s := range steps {
		if !s.Failed && (s.Type == "database" || s.Type == "call" || s.Type == "outside") {
			times[key(s)]++
		}
	}
	at := map[string]int{}
	var out []place
	for _, s := range steps {
		k := key(s)
		if s.Failed || times[k] < folded {
			out = append(out, place{s, depth, 1, s.Duration})
			continue
		}
		i, ok := at[k]
		if !ok {
			i = len(out)
			at[k] = i
			out = append(out, place{s, depth, 0, 0})
		}
		out[i].times++
		out[i].took += s.Duration
	}
	return out
}

func reversed(p []place) []place {
	for i, j := 0, len(p)-1; i < j; i, j = i+1, j-1 {
		p[i], p[j] = p[j], p[i]
	}
	return p
}

// Spell says how long something took.
func Spell(ms float64) string {
	switch {
	case ms >= 10_000:
		return fmt.Sprintf("%.1f s", ms/1000)
	case ms >= 1000:
		return fmt.Sprintf("%.2f s", ms/1000)
	case ms >= 10:
		return fmt.Sprintf("%.0f ms", ms)
	}
	return fmt.Sprintf("%.1f ms", ms)
}

func count(n int, one, more string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, more)
}

// Line is a text of an app's on one line, without what a terminal would obey.
func Line(s string) string {
	s = strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return ' '
		}
		return r
	}, s)), " ")
	if r := []rune(s); len(r) > maxLabel {
		s = string(r[:maxLabel]) + "…"
	}
	return cmp.Or(s, "?")
}
