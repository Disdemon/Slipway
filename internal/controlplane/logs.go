package controlplane

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	agentv1 "github.com/Disdemon/Slipway/gen/go/slipway/agent/v1"
	"github.com/Disdemon/Slipway/internal/logstore"
	"github.com/Disdemon/Slipway/internal/state"
)

// Stored logs and log drains. Each node keeps its own workloads' lines and
// posts them to the drains; slipd holds the settings and asks the nodes when
// someone searches. See docs/adr/0051-stored-logs.md.

const (
	// logSearchTimeout is how long a node has to answer a search of its
	// stored logs.
	logSearchTimeout = 25 * time.Second
	// logSearchBudget is how long it is told to spend searching, so that
	// what it found arrives in time and nothing searches for no one.
	logSearchBudget = 10 * time.Second
)

// serverName is what a node is called in search results and drained lines.
func serverName(n state.Node) string {
	if n.Hostname != "" {
		return n.Hostname
	}
	return n.ID
}

// ---- Settings ----

// LogSettingsView is how logs are stored, and what each server holds.
type LogSettingsView struct {
	state.LogSettings
	Servers []ServerLogs `json:"servers"`
}

// ServerLogs is what a server last reported of its stored logs.
type ServerLogs struct {
	Server    string     `json:"server"`
	Connected bool       `json:"connected"`
	Bytes     uint64     `json:"bytes"`
	Oldest    *time.Time `json:"oldest,omitempty"`
	// Dropped counts lines not stored since the agent started, as when the
	// disk was full.
	Dropped uint64 `json:"dropped"`
	Error   string `json:"error,omitempty"`
}

// LogSettings returns how servers store logs.
func (cp *ControlPlane) LogSettings(ctx context.Context) (LogSettingsView, error) {
	l, err := cp.store.LogSettings(ctx)
	if err != nil {
		return LogSettingsView{}, err
	}
	nodes, err := cp.store.ListNodes(ctx)
	if err != nil {
		return LogSettingsView{}, err
	}
	view := LogSettingsView{LogSettings: l, Servers: []ServerLogs{}}
	for _, n := range nodes {
		s := ServerLogs{Server: serverName(n), Connected: cp.requests.connected(n.ID)}
		if r := cp.reports.logs(n.ID); r != nil {
			s.Bytes, s.Dropped, s.Error = r.GetBytes(), r.GetDropped(), r.GetError()
			if t := r.GetOldest(); t > 0 {
				at := time.Unix(t, 0).UTC()
				s.Oldest = &at
			}
		}
		view.Servers = append(view.Servers, s)
	}
	return view, nil
}

// SetLogSettings changes how servers store logs, and tells them.
func (cp *ControlPlane) SetLogSettings(ctx context.Context, l state.LogSettings) (LogSettingsView, error) {
	if err := cp.store.SaveLogSettings(ctx, l, cp.now()); err != nil {
		return LogSettingsView{}, storeErr(err)
	}
	cp.tellEveryNode(ctx)
	cp.events.Publish(Event{Kind: EventSettings})
	cp.log.Info("log settings changed", "retention_days", l.RetentionDays, "max_mb", l.MaxMB, "http_logs", l.HTTPLogs)
	return cp.LogSettings(ctx)
}

// tellEveryNode has every node fetch its desired state again.
func (cp *ControlPlane) tellEveryNode(ctx context.Context) {
	ids, err := cp.store.BumpAllGenerations(ctx)
	if err != nil {
		cp.log.Error("tell the servers of a change", "err", err)
		return
	}
	cp.notify(state.Change{Nodes: ids})
}

// logState adds to a node's desired state how to store logs and where to
// send them.
func (cp *ControlPlane) logState(ctx context.Context, doc *agentv1.DesiredState, node state.Node, services []state.Service) error {
	l, err := cp.store.LogSettings(ctx)
	if err != nil {
		return err
	}
	out := &agentv1.LogSettings{
		RetentionDays: uint32(l.RetentionDays),
		MaxBytes:      uint64(l.MaxMB) << 20,
		HttpOff:       !l.HTTPLogs,
		ServerName:    serverName(node),
	}
	for _, svc := range services {
		env := svc.Environment
		if env == "" {
			env = state.DefaultEnvironment
		}
		out.Sources = append(out.Sources, &agentv1.LogSource{ServiceId: svc.ID,
			Workload: svc.WorkloadName(), Project: svc.Project, Environment: env, Service: svc.Name})
	}
	drains, err := cp.store.ListLogDrains(ctx)
	if err != nil {
		// Without the drains the node still serves and stores.
		cp.log.Warn("log drains are not sent to the server", "node_id", node.ID, "err", err)
	}
	for _, d := range drains {
		out.Drains = append(out.Drains, drainProto(d))
	}
	doc.Logs = out
	return nil
}

func drainProto(d state.LogDrain) *agentv1.LogDrain {
	return &agentv1.LogDrain{Id: d.ID, Url: d.URL, Headers: d.Headers, Format: d.Format,
		App: d.App, Http: d.HTTP, Projects: d.Projects}
}

// ---- Drains ----

// DrainRequest adds a log drain.
type DrainRequest struct {
	Name    string            `json:"name,omitempty"`
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers,omitempty"`
	// Format is "ndjson" (the default), one JSON object a line, or "json",
	// a JSON array.
	Format string `json:"format,omitempty"`
	// App and HTTP choose the lines; neither means both.
	App      bool     `json:"app,omitempty"`
	HTTP     bool     `json:"http,omitempty"`
	Projects []string `json:"projects,omitempty"`
}

// DrainView is a drain as shown: its URL without the path and query, and its
// headers' names, since either may hold a token.
type DrainView struct {
	ID        string        `json:"id"`
	Name      string        `json:"name"`
	URL       string        `json:"url"`
	Headers   []string      `json:"headers"`
	Format    string        `json:"format"`
	App       bool          `json:"app"`
	HTTP      bool          `json:"http"`
	Projects  []string      `json:"projects"`
	CreatedAt time.Time     `json:"created_at"`
	Servers   []DrainServer `json:"servers"`
}

// DrainServer is how a drain fares from one server.
type DrainServer struct {
	Server   string     `json:"server"`
	LastSent *time.Time `json:"last_sent,omitempty"`
	Error    string     `json:"error,omitempty"`
	Sent     uint64     `json:"sent"`
	Dropped  uint64     `json:"dropped"`
}

// shownDrainURL is a drain's URL without its path and query, which may hold
// a token.
func shownDrainURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "…"
	}
	out := u.Scheme + "://" + u.Host
	if (u.Path != "" && u.Path != "/") || u.RawQuery != "" {
		out += "/…"
	}
	return out
}

func (cp *ControlPlane) drainView(d state.LogDrain, nodes []state.Node) DrainView {
	v := DrainView{ID: d.ID, Name: d.Name, URL: shownDrainURL(d.URL), Headers: []string{}, Format: d.Format,
		App: d.App, HTTP: d.HTTP, Projects: d.Projects, CreatedAt: d.CreatedAt, Servers: []DrainServer{}}
	for name := range d.Headers {
		v.Headers = append(v.Headers, name)
	}
	slices.Sort(v.Headers)
	if v.Projects == nil {
		v.Projects = []string{}
	}
	for _, n := range nodes {
		for _, s := range cp.reports.logs(n.ID).GetDrains() {
			if s.GetId() != d.ID {
				continue
			}
			ds := DrainServer{Server: serverName(n), Error: s.GetError(), Sent: s.GetSent(), Dropped: s.GetDropped()}
			if t := s.GetLastSent(); t > 0 {
				at := time.Unix(t, 0).UTC()
				ds.LastSent = &at
			}
			v.Servers = append(v.Servers, ds)
		}
	}
	return v
}

// LogDrains lists the drains.
func (cp *ControlPlane) LogDrains(ctx context.Context) ([]DrainView, error) {
	drains, err := cp.store.ListLogDrains(ctx)
	if err != nil {
		return nil, err
	}
	nodes, err := cp.store.ListNodes(ctx)
	if err != nil {
		return nil, err
	}
	out := []DrainView{}
	for _, d := range drains {
		out = append(out, cp.drainView(d, nodes))
	}
	return out, nil
}

// metadataHost is a name a cloud answers with the server's own credentials.
// It ends in .internal, which is otherwise a private network's.
func metadataHost(host string) bool {
	switch strings.ToLower(strings.TrimSuffix(host, ".")) {
	case "metadata.google.internal", "metadata.goog":
		return true
	}
	return false
}

// privateHost reports whether a host is this machine or a private network's,
// where plain HTTP does not put log lines on the internet.
func privateHost(host string) bool {
	if ip := net.ParseIP(host); ip != nil {
		return ip.IsLoopback() || ip.IsPrivate()
	}
	host = strings.ToLower(host)
	return host == "localhost" || strings.HasSuffix(host, ".localhost") || strings.HasSuffix(host, ".internal")
}

func validHeaderName(s string) bool {
	if s == "" || len(s) > 100 {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("!#$%&'*+-.^_`|~", r)) {
			return false
		}
	}
	return true
}

// checkDrain validates a request and fills in its defaults.
func checkDrain(req DrainRequest) (state.LogDrain, error) {
	d := state.LogDrain{Name: strings.TrimSpace(req.Name), URL: strings.TrimSpace(req.URL), Headers: map[string]string{},
		Format: req.Format, App: req.App, HTTP: req.HTTP, Projects: req.Projects}
	u, err := url.Parse(d.URL)
	switch {
	case d.URL == "" || len(d.URL) > 2000 || err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http"):
		return d, errors.New("give the drain's URL, such as https://logs.example.com/ingest")
	case metadataHost(u.Hostname()):
		return d, errors.New("that is a cloud's metadata service, not a place for logs")
	case u.Scheme == "http" && !privateHost(u.Hostname()):
		return d, errors.New("use https: plain http is only for this server or a private network's address")
	}
	if d.Name == "" {
		d.Name = u.Hostname()
	}
	if len([]rune(d.Name)) > 60 {
		return d, errors.New("name a drain in at most 60 characters")
	}
	switch d.Format {
	case "":
		d.Format = "ndjson"
	case "ndjson", "json":
	default:
		return d, errors.New("the format is ndjson or json")
	}
	if len(req.Headers) > 20 {
		return d, errors.New("give at most 20 headers")
	}
	for name, value := range req.Headers {
		value = strings.TrimSpace(value)
		switch {
		case !validHeaderName(name):
			return d, fmt.Errorf("%q is not a header name", name)
		case strings.EqualFold(name, "Host") || strings.EqualFold(name, "Content-Length") ||
			strings.EqualFold(name, "Transfer-Encoding") || strings.EqualFold(name, "Connection"):
			return d, fmt.Errorf("the header %s cannot be set", name)
		case value == "" || len(value) > 4096 || strings.ContainsAny(value, "\r\n\x00"):
			return d, fmt.Errorf("the value of %s must be one line of at most 4096 characters", name)
		}
		d.Headers[name] = value
	}
	if !d.App && !d.HTTP {
		d.App, d.HTTP = true, true
	}
	return d, nil
}

// AddLogDrain adds a drain; servers send it the lines written from now on.
func (cp *ControlPlane) AddLogDrain(ctx context.Context, req DrainRequest) (DrainView, error) {
	d, err := checkDrain(req)
	if err != nil {
		return DrainView{}, &invalidArgError{err}
	}
	if len(d.Projects) > 0 {
		projects, err := cp.store.ListProjects(ctx)
		if err != nil {
			return DrainView{}, err
		}
		for _, name := range d.Projects {
			if !slices.ContainsFunc(projects, func(p state.Project) bool { return p.Name == name }) {
				return DrainView{}, &invalidArgError{fmt.Errorf("there is no project %q", name)}
			}
		}
	}
	d, err = cp.store.CreateLogDrain(ctx, d, cp.now())
	if err != nil {
		return DrainView{}, storeErr(err)
	}
	cp.tellEveryNode(ctx)
	cp.events.Publish(Event{Kind: EventSettings})
	cp.log.Info("log drain added", "drain", d.ID, "name", d.Name)
	return cp.drainView(d, nil), nil
}

// DeleteLogDrain removes a drain.
func (cp *ControlPlane) DeleteLogDrain(ctx context.Context, id string) error {
	if err := cp.store.DeleteLogDrain(ctx, id); err != nil {
		return storeErr(err)
	}
	cp.tellEveryNode(ctx)
	cp.events.Publish(Event{Kind: EventSettings})
	cp.log.Info("log drain removed", "drain", id)
	return nil
}

// DrainTest is how one server's test line fared.
type DrainTest struct {
	Server string `json:"server"`
	Error  string `json:"error,omitempty"`
}

// TestLogDrain has every connected server post one line to a drain: each
// reaches it over its own network.
func (cp *ControlPlane) TestLogDrain(ctx context.Context, id string) ([]DrainTest, error) {
	drains, err := cp.store.ListLogDrains(ctx)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(drains, func(d state.LogDrain) bool { return d.ID == id })
	if i < 0 {
		return nil, fmt.Errorf("%w: no log drain %q", state.ErrNotFound, id)
	}
	nodes, err := cp.store.ListNodes(ctx)
	if err != nil {
		return nil, err
	}
	nodes = slices.DeleteFunc(nodes, func(n state.Node) bool { return !cp.requests.connected(n.ID) })
	if len(nodes) == 0 {
		return nil, unavailableError{"no server is connected to send a test line from"}
	}
	out := make([]DrainTest, len(nodes))
	var wg sync.WaitGroup
	for i2, n := range nodes {
		wg.Go(func() {
			out[i2].Server = serverName(n)
			rep, err := cp.requests.ask(ctx, n.ID, &agentv1.WatchRequestsResponse{Request: &agentv1.WatchRequestsResponse_TestDrain{
				TestDrain: &agentv1.TestDrainRequest{Drain: drainProto(drains[i])}}})
			switch {
			case err != nil:
				out[i2].Error = err.Error()
			case rep.GetError() != "":
				out[i2].Error = cleanMessage(rep.GetError())
			}
		})
	}
	wg.Wait()
	return out, nil
}

// ---- Search ----

// LogSearchQuery chooses the stored lines SearchLogs returns.
type LogSearchQuery struct {
	Since, Until time.Time
	Search       string
	Fields       []logstore.Filter
	// Source is "app", "http" or "" for both.
	Source string
	// Level keeps lines at least that bad: "error", "warn" or "" for all.
	Level string
	Limit int
}

// LogLine is a stored line.
type LogLine struct {
	Time      time.Time `json:"time"`
	Stream    string    `json:"stream"` // stdout, stderr or http
	Server    string    `json:"server"`
	Workload  string    `json:"workload"`
	Container string    `json:"container,omitempty"`
	Line      string    `json:"line"`
	// Service is set when the search was of a whole environment.
	Service string `json:"service,omitempty"`
}

// LogSearch is what a search of a service's stored logs found.
type LogSearch struct {
	// Entries are oldest first.
	Entries []LogLine `json:"entries"`
	// MoreBefore is set when there may be older lines: searching with until
	// set to it goes on from there.
	MoreBefore *time.Time `json:"more_before,omitempty"`
	// Unavailable names the servers that could not be searched, and why.
	Unavailable []DrainTest `json:"unavailable,omitempty"`
	// Damaged names the servers that skipped files they could not read.
	Damaged []DrainTest `json:"damaged,omitempty"`
}

// SearchLogs searches a service's stored lines on every server: it may have
// run on any of them.
func (cp *ControlPlane) SearchLogs(ctx context.Context, project, env, name string, q LogSearchQuery) (LogSearch, error) {
	svc, err := cp.store.GetService(ctx, project, env, name)
	if err != nil {
		return LogSearch{}, err
	}
	req, err := q.request(svc.ID)
	if err != nil {
		return LogSearch{}, err
	}
	limit := q.Limit
	if limit <= 0 {
		limit = logstore.DefaultLimit
	}
	limit = min(limit, logstore.MaxLimit)
	req.Limit = uint32(limit)
	nodes, err := cp.store.ListNodes(ctx)
	if err != nil {
		return LogSearch{}, err
	}
	answers, problems := cp.askAll(ctx, nodes, &agentv1.WatchRequestsResponse{Request: &agentv1.WatchRequestsResponse_Search{Search: req}})
	replies := make([]*agentv1.LogSearchReply, len(nodes))
	for i, a := range answers {
		replies[i] = a.GetSearch()
		// An agent from before there were levels sends every line.
		if r := replies[i]; r != nil && q.Level != "" {
			r.Entries = slices.DeleteFunc(r.Entries, func(l *agentv1.LogEntry) bool {
				return !logstore.Entry{Stream: l.GetStream(), Line: l.GetLine()}.AtLeast(q.Level)
			})
		}
	}
	return mergeLogs(nodes, replies, problems, limit), nil
}

// request is what a node is asked for the lines of a service. By ID, not by
// workload name: another project's service can have had a workload of this
// one's name (ADR-010).
func (q LogSearchQuery) request(service string) (*agentv1.LogSearchRequest, error) {
	if len(q.Search) > 200 {
		return nil, &invalidArgError{errors.New("search for at most 200 characters")}
	}
	if len(q.Fields) > 10 {
		return nil, &invalidArgError{errors.New("give at most 10 field filters")}
	}
	if !slices.Contains([]string{"", logstore.SourceApp, logstore.SourceHTTP}, q.Source) {
		return nil, &invalidArgError{errors.New("the source is app, http or all")}
	}
	if !slices.Contains([]string{"", logstore.LevelError, logstore.LevelWarn}, q.Level) {
		return nil, &invalidArgError{errors.New("the level is error or warn")}
	}
	req := &agentv1.LogSearchRequest{ServiceId: service, Query: q.Search, Source: q.Source, Level: q.Level,
		BudgetMillis: uint32(logSearchBudget.Milliseconds())}
	if !q.Since.IsZero() {
		req.SinceNanos = q.Since.UnixNano()
	}
	if !q.Until.IsZero() {
		req.UntilNanos = q.Until.UnixNano()
	}
	for _, f := range q.Fields {
		if err := f.Check(); err != nil {
			return nil, &invalidArgError{err}
		}
		req.Fields = append(req.Fields, &agentv1.LogFieldFilter{Field: f.Field, Op: f.Op, Value: f.Value})
	}
	return req, nil
}

// askAll asks every node to look through its stored lines. Those that could
// not have a problem in place of an answer.
func (cp *ControlPlane) askAll(ctx context.Context, nodes []state.Node, req *agentv1.WatchRequestsResponse) ([]*agentv1.ReplyRequest, []string) {
	replies, problems := make([]*agentv1.ReplyRequest, len(nodes)), make([]string, len(nodes))
	var wg sync.WaitGroup
	for i, n := range nodes {
		wg.Go(func() {
			rep, err := cp.requests.askWithin(ctx, n.ID, &agentv1.WatchRequestsResponse{Request: req.Request}, logSearchTimeout)
			switch {
			case errors.Is(err, ErrNodeOffline):
				problems[i] = "not connected"
			case err != nil:
				problems[i] = err.Error()
			case rep.GetError() != "":
				problems[i] = cleanMessage(rep.GetError())
			default:
				replies[i] = rep
			}
		})
	}
	wg.Wait()
	return replies, problems
}

// mergeLogs combines the servers' answers. Where one looked no further back
// than a time, the others' older lines are left for the next search, so the
// result has no holes.
func mergeLogs(nodes []state.Node, replies []*agentv1.LogSearchReply, problems []string, limit int) LogSearch {
	out := LogSearch{Entries: []LogLine{}}
	var boundary int64
	for _, r := range replies {
		boundary = max(boundary, r.GetMoreBeforeNanos())
	}
	for i, r := range replies {
		if problems[i] != "" {
			out.Unavailable = append(out.Unavailable, DrainTest{Server: serverName(nodes[i]), Error: problems[i]})
		}
		if n := r.GetDamaged(); n > 0 {
			msg := fmt.Sprintf("%d files of stored lines are damaged and were skipped", n)
			if n == 1 {
				msg = "a file of stored lines is damaged and was skipped"
			}
			out.Damaged = append(out.Damaged, DrainTest{Server: serverName(nodes[i]), Error: msg})
		}
		for _, e := range r.GetEntries() {
			if e.GetTimeNanos() < boundary {
				continue
			}
			out.Entries = append(out.Entries, LogLine{Time: time.Unix(0, e.GetTimeNanos()).UTC(), Stream: clean(e.GetStream()),
				Server: serverName(nodes[i]), Workload: clean(e.GetWorkload()), Container: clean(e.GetContainer()), Line: cleanLine(e.GetLine())})
		}
	}
	slices.SortStableFunc(out.Entries, func(a, b LogLine) int { return a.Time.Compare(b.Time) })
	if len(out.Entries) > limit {
		out.Entries = out.Entries[len(out.Entries)-limit:]
		boundary = out.Entries[0].Time.UnixNano()
	}
	if boundary != 0 {
		at := time.Unix(0, boundary).UTC()
		out.MoreBefore = &at
	}
	return out
}

// cleanLine keeps a line's tabs and drops other control characters, such as
// a terminal's colour codes' escapes.
func cleanLine(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 && r != '\t' || r == 0x7f {
			return -1
		}
		return r
	}, strings.ToValidUTF8(s, ""))
}
