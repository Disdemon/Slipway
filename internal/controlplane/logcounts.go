package controlplane

import (
	"context"
	"errors"
	"slices"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/version"
)

// How many lines a search has over time, for the bars above it. See
// docs/adr/0101-readable-logs.md.

// logSteps are the widths a bar may have, so that they start on the hour.
var logSteps = []time.Duration{time.Second, 2 * time.Second, 5 * time.Second, 10 * time.Second, 15 * time.Second, 30 * time.Second,
	time.Minute, 2 * time.Minute, 5 * time.Minute, 10 * time.Minute, 15 * time.Minute, 30 * time.Minute,
	time.Hour, 2 * time.Hour, 3 * time.Hour, 6 * time.Hour, 12 * time.Hour, 24 * time.Hour}

const maxLogBars = 72

// LogCounts is how many lines a search has in each step, from From on.
type LogCounts struct {
	From     time.Time `json:"from"`
	Step     int       `json:"step_seconds"`
	Lines    []int64   `json:"lines"`
	Warnings []int64   `json:"warnings"`
	Errors   []int64   `json:"errors"`
	// MoreBefore is set when lines before it were not all counted.
	MoreBefore *time.Time `json:"more_before,omitempty"`
	// Unavailable names the servers whose lines are not in it, and why.
	Unavailable []DrainTest `json:"unavailable,omitempty"`
}

// logSpan fills in the ends of a search that has none, and chooses the step.
func (cp *ControlPlane) logSpan(ctx context.Context, q *LogSearchQuery) (LogCounts, error) {
	now := cp.now().UTC()
	if q.Until.IsZero() || q.Until.After(now) {
		q.Until = now
	}
	if q.Since.IsZero() {
		l, err := cp.store.LogSettings(ctx)
		if err != nil {
			return LogCounts{}, err
		}
		q.Since = now.AddDate(0, 0, -l.RetentionDays)
	}
	span := q.Until.Sub(q.Since)
	if span <= 0 {
		return LogCounts{}, &invalidArgError{errors.New("since is before until")}
	}
	i := slices.IndexFunc(logSteps, func(s time.Duration) bool { return span <= s*(maxLogBars-1) })
	step := logSteps[max(i, 0)]
	if i < 0 {
		step = (span/(maxLogBars-1)/(24*time.Hour) + 1) * 24 * time.Hour
	}
	from := q.Since.UTC().Truncate(step)
	n := int((q.Until.Sub(from)-1)/step) + 1
	return LogCounts{From: from, Step: int(step.Seconds()), Lines: make([]int64, n), Warnings: make([]int64, n), Errors: make([]int64, n)}, nil
}

// LogCounts counts a service's stored lines over time, on every server.
func (cp *ControlPlane) LogCounts(ctx context.Context, project, env, name string, q LogSearchQuery) (LogCounts, error) {
	svc, err := cp.store.GetService(ctx, project, env, name)
	if err != nil {
		return LogCounts{}, err
	}
	return cp.logCounts(ctx, []state.Service{svc}, q)
}

// EnvironmentLogCounts counts those of an environment's services together.
func (cp *ControlPlane) EnvironmentLogCounts(ctx context.Context, project, env string, services []string, q LogSearchQuery) (LogCounts, error) {
	list, err := cp.envServices(ctx, project, env, services)
	if err != nil {
		return LogCounts{}, err
	}
	return cp.logCounts(ctx, list, q)
}

func (cp *ControlPlane) logCounts(ctx context.Context, list []state.Service, q LogSearchQuery) (LogCounts, error) {
	out, err := cp.logSpan(ctx, &q)
	if err != nil {
		return out, err
	}
	nodes, err := cp.store.ListNodes(ctx)
	if err != nil {
		return out, err
	}
	reqs := make([]*agentv1.LogCountsRequest, len(list))
	for i, s := range list {
		r, err := q.request(s.ID)
		if err != nil {
			return out, err
		}
		// The first bar is counted whole: half of one would look quieter.
		reqs[i] = &agentv1.LogCountsRequest{Search: r, StepNanos: int64(out.Step) * int64(time.Second)}
		r.SinceNanos = out.From.UnixNano()
	}
	replies, problems := make([][]*agentv1.ReplyRequest, len(list)), make([][]string, len(list))
	each(list, envSearchesAtOnce, func(i int, _ state.Service) {
		replies[i], problems[i] = cp.askAll(ctx, nodes, &agentv1.WatchRequestsResponse{Request: &agentv1.WatchRequestsResponse_LogCounts{LogCounts: reqs[i]}})
	})
	var more int64
	for i := range list {
		for j, n := range nodes {
			c := replies[i][j].GetLogCounts()
			if c == nil && problems[i][j] == "" || problems[i][j] != "" && n.AgentVersion != version.Version && problems[i][j] != "not connected" {
				problems[i][j] = "its agent is of another version than DokForge: update the server to count its lines"
			}
			if p := problems[i][j]; p != "" {
				if !slices.ContainsFunc(out.Unavailable, func(d DrainTest) bool { return d.Server == serverName(n) }) {
					out.Unavailable = append(out.Unavailable, DrainTest{Server: serverName(n), Error: p})
				}
				continue
			}
			more = max(more, c.GetMoreBeforeNanos())
			for to, from := range map[*[]int64][]uint32{&out.Lines: c.GetLines(), &out.Warnings: c.GetWarnings(), &out.Errors: c.GetErrors()} {
				for k := range min(len(from), len(*to)) {
					(*to)[k] += int64(from[k])
				}
			}
		}
	}
	if more != 0 {
		at := time.Unix(0, more).UTC()
		out.MoreBefore = &at
	}
	return out, nil
}
