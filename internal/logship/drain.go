package logship

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"google.golang.org/protobuf/proto"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/logstore"
	"github.com/Disdemon/DokForge/internal/netguard"
)

const (
	// The most a drain holds while its endpoint does not answer; the oldest
	// lines go first.
	drainQueueBytes = 8 << 20
	drainBatchLines = 500
	drainBatchBytes = 1 << 20
	drainEvery      = 2 * time.Second
	drainTimeout    = 10 * time.Second
	drainMaxBackoff = time.Minute
	// A batch the endpoint refuses as bad is given up on after this many
	// tries, so it does not stand in the way of the ones after it.
	drainRefusals = 3
)

// Record is one line as a drain gets it.
type Record struct {
	Time        time.Time      `json:"time"`
	Message     string         `json:"message"`
	Stream      string         `json:"stream"`
	Project     string         `json:"project,omitempty"`
	Environment string         `json:"environment,omitempty"`
	Service     string         `json:"service,omitempty"`
	Workload    string         `json:"workload,omitempty"`
	Server      string         `json:"server,omitempty"`
	Container   string         `json:"container,omitempty"`
	Fields      map[string]any `json:"fields,omitempty"` // of a JSON line
}

func (r Record) size() int { return 2*len(r.Message) + 200 }

// statusError is an endpoint's refusal.
type statusError struct {
	code int
	text string
}

func (e *statusError) Error() string { return e.text }

// permanent reports whether sending the same batch again cannot help.
func permanent(err error) bool {
	var se *statusError
	return errors.As(err, &se) && se.code >= 400 && se.code < 500 &&
		se.code != http.StatusRequestTimeout && se.code != http.StatusTooManyRequests
}

var drainClient = &http.Client{
	Timeout:   drainTimeout,
	Transport: netguard.Transport(netguard.NoMetadata),
	// Lines go where the user said, not where the endpoint points.
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// Post sends records to a drain's endpoint.
func Post(ctx context.Context, client *http.Client, userAgent string, d *agentv1.LogDrain, records []Record) error {
	if client == nil {
		client = drainClient
	}
	var body bytes.Buffer
	enc := json.NewEncoder(&body)
	enc.SetEscapeHTML(false)
	contentType := "application/x-ndjson"
	if d.GetFormat() == "json" {
		contentType = "application/json"
		if err := enc.Encode(records); err != nil {
			return err
		}
	} else {
		for _, r := range records {
			if err := enc.Encode(r); err != nil {
				return err
			}
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.GetUrl(), &body)
	if err != nil {
		return errors.New("the drain's URL cannot be used")
	}
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("User-Agent", userAgent)
	for k, v := range d.GetHeaders() {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		// The URL may hold a token: leave it out of the message.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return errors.New(validUTF8(req.URL.Host + ": " + err.Error()))
	}
	defer resp.Body.Close()
	// Read so the connection can be used again. Neither the body nor the
	// endpoint's own words go into the error: a test-send must not be a way
	// to read what answers inside the server's network.
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
	if resp.StatusCode/100 != 2 {
		msg := fmt.Sprintf("%s answered %d %s", req.URL.Host, resp.StatusCode, http.StatusText(resp.StatusCode))
		return &statusError{code: resp.StatusCode, text: msg}
	}
	return nil
}

// drains are the node's drains and what each has yet to send.
type drains struct {
	log       *slog.Logger
	userAgent string
	// client and every are for tests.
	client *http.Client
	every  time.Duration

	mu       sync.Mutex
	ctx      context.Context
	wg       sync.WaitGroup
	list     map[string]*drain
	server   string
	sources  map[string]*agentv1.LogSource // by service ID, gone ones included
	settings *agentv1.LogSettings
}

type drain struct {
	cancel context.CancelFunc
	wake   chan struct{}

	// Under drains.mu.
	cfg           *agentv1.LogDrain
	queue         []Record
	bytes         int
	sent, dropped uint64
	lastSent      time.Time
	err           string
}

func (ds *drains) start(ctx context.Context) {
	ds.mu.Lock()
	defer ds.mu.Unlock()
	ds.ctx = ctx
}

func (ds *drains) wait() { ds.wg.Wait() }

// configure starts, changes and stops drains to match the settings.
func (ds *drains) configure(l *agentv1.LogSettings) {
	ds.mu.Lock()
	defer ds.mu.Unlock()
	if ds.ctx == nil || (l != nil && l == ds.settings) {
		return
	}
	ds.settings = l
	ds.server = l.GetServerName()
	if ds.sources == nil {
		ds.sources = map[string]*agentv1.LogSource{}
	}
	// A removed service's last lines still arrive: remember what it was.
	for _, s := range l.GetSources() {
		ds.sources[s.GetServiceId()] = s
	}
	if ds.list == nil {
		ds.list = map[string]*drain{}
	}
	wanted := map[string]bool{}
	for _, cfg := range l.GetDrains() {
		wanted[cfg.GetId()] = true
		if d := ds.list[cfg.GetId()]; d != nil {
			if !proto.Equal(d.cfg, cfg) {
				d.cfg, d.err = cfg, ""
			}
			continue
		}
		ctx, cancel := context.WithCancel(ds.ctx)
		d := &drain{cfg: cfg, cancel: cancel, wake: make(chan struct{}, 1)}
		ds.list[cfg.GetId()] = d
		ds.wg.Add(1)
		agent := ds.ctx
		go func() {
			defer ds.wg.Done()
			ds.run(ctx, agent, d)
		}()
	}
	for id, d := range ds.list {
		if !wanted[id] {
			d.cancel()
			delete(ds.list, id)
		}
	}
}

// offer queues a line for every drain that wants it.
func (ds *drains) offer(e logstore.Entry) {
	ds.mu.Lock()
	defer ds.mu.Unlock()
	if len(ds.list) == 0 {
		return
	}
	src := ds.sources[e.Owner]
	var record Record
	made := false
	for _, d := range ds.list {
		if e.Stream == logstore.HTTP && !d.cfg.GetHttp() || e.Stream != logstore.HTTP && !d.cfg.GetApp() {
			continue
		}
		if p := d.cfg.GetProjects(); len(p) > 0 && !slices.Contains(p, src.GetProject()) {
			continue
		}
		if !made {
			made = true
			record = Record{Time: e.Time.UTC(), Message: e.Line, Stream: e.Stream, Project: src.GetProject(),
				Environment: src.GetEnvironment(), Service: src.GetService(), Workload: e.Workload,
				Server: ds.server, Container: e.Container}
			if obj, ok := logstore.Object(e.Line); ok {
				record.Fields = obj
			}
		}
		d.queue = append(d.queue, record)
		d.bytes += record.size()
		for d.bytes > drainQueueBytes && len(d.queue) > 1 {
			d.bytes -= d.queue[0].size()
			d.queue = d.queue[1:]
			d.dropped++
		}
		if len(d.queue) == drainBatchLines {
			select {
			case d.wake <- struct{}{}:
			default:
			}
		}
	}
}

// take removes the next batch from a drain's queue.
func (ds *drains) take(d *drain) ([]Record, *agentv1.LogDrain) {
	ds.mu.Lock()
	defer ds.mu.Unlock()
	n, size := 0, 0
	for n < len(d.queue) && n < drainBatchLines && (n == 0 || size+d.queue[n].size() <= drainBatchBytes) {
		size += d.queue[n].size()
		n++
	}
	batch := slices.Clone(d.queue[:n])
	d.queue = d.queue[n:]
	d.bytes -= size
	return batch, d.cfg
}

// run sends a drain's lines until ctx ends. If the agent is stopping it then
// sends what is waiting, once; a drain that was removed gets nothing more.
func (ds *drains) run(ctx, agent context.Context, d *drain) {
	every := ds.every
	if every == 0 {
		every = drainEvery
	}
	tick := time.NewTicker(every)
	defer tick.Stop()
	var batch []Record
	var cfg *agentv1.LogDrain
	backoff, refused := time.Second, 0
	for {
		if ctx.Err() != nil && agent.Err() == nil {
			return
		}
		if len(batch) == 0 {
			batch, cfg = ds.take(d)
		} else {
			ds.mu.Lock()
			cfg = d.cfg
			ds.mu.Unlock()
		}
		if len(batch) > 0 {
			// Not ctx: a request under way when the agent stops finishes.
			sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), drainTimeout)
			err := Post(sctx, ds.client, ds.userAgent, cfg, batch)
			cancel()
			ds.mu.Lock()
			switch {
			case err == nil:
				d.sent += uint64(len(batch))
				d.lastSent, d.err = time.Now(), ""
				batch, backoff, refused = nil, time.Second, 0
			default:
				if d.err == "" {
					ds.log.Warn("log drain failed", "drain", d.cfg.GetId(), "err", err)
				}
				d.err = err.Error()
				if permanent(err) {
					if refused++; refused >= drainRefusals {
						d.dropped += uint64(len(batch))
						batch, refused = nil, 0
					}
				}
			}
			more := len(d.queue) >= drainBatchLines
			ds.mu.Unlock()
			if err != nil {
				select {
				case <-ctx.Done():
					return
				case <-time.After(backoff):
				}
				backoff = min(backoff*2, drainMaxBackoff)
				continue
			}
			if more && ctx.Err() == nil {
				continue
			}
		}
		if ctx.Err() != nil {
			return
		}
		select {
		case <-ctx.Done():
		case <-d.wake:
		case <-tick.C:
		}
	}
}

func (ds *drains) status() []*agentv1.DrainStatus {
	ds.mu.Lock()
	defer ds.mu.Unlock()
	var out []*agentv1.DrainStatus
	for id, d := range ds.list {
		st := &agentv1.DrainStatus{Id: id, Error: d.err, Sent: d.sent, Dropped: d.dropped}
		if !d.lastSent.IsZero() {
			st.LastSent = d.lastSent.Unix()
		}
		out = append(out, st)
	}
	slices.SortFunc(out, func(a, b *agentv1.DrainStatus) int { return strings.Compare(a.Id, b.Id) })
	return out
}
