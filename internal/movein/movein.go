// Package movein reads what runs on a Dokploy or Coolify server, or at Railway,
// through its API and says how to make it again on DokForge. It only reads: the
// old place keeps running as it is. See docs/adr/0104-moving-in.md and
// docs/adr/0114-moving-in-from-railway.md.
package movein

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Disdemon/DokForge/internal/compose"
	"github.com/Disdemon/DokForge/internal/state"

	"github.com/Disdemon/DokForge/internal/netguard"
)

// The platforms it reads.
const (
	Dokploy = "dokploy"
	Coolify = "coolify"
	Railway = "railway"
)

// Kinds of an Item.
const (
	KindApp      = "app"
	KindDatabase = "database"
	KindCompose  = "compose"
	KindBucket   = "bucket" // never comes along
)

// Survey is what runs on the old server.
type Survey struct {
	Platform string `json:"platform"`
	Version  string `json:"version,omitempty"`
	// Host is the old server's, as far as its address tells.
	Host     string     `json:"host"`
	Projects []*Project `json:"projects"`
	// Notes say what of the old platform itself belongs to no item.
	Notes []string `json:"notes,omitempty"`
}

// Project is a project of the old server.
type Project struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Here is the name it gets.
	Here         string         `json:"here"`
	Environments []*Environment `json:"environments"`
}

// Environment is an environment of one.
type Environment struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Here is the name it gets.
	Here  string  `json:"here"`
	Items []*Item `json:"items"`
	// Shared are the variables its apps can refer to.
	Shared map[string]string `json:"-"`
}

// Item is an app, a database, a Compose file or a storage bucket.
type Item struct {
	ID   string `json:"id"`
	Kind string `json:"kind"`
	Name string `json:"name"`
	// Service is the name it gets here: of a service, or of a stack.
	Service string `json:"service"`
	// What is where it comes from: a repository, an image, an engine.
	What      string   `json:"what"`
	Domains   []string `json:"domains"`
	Variables int      `json:"variables"`
	CronJobs  int      `json:"cron_jobs"`
	// Data are the folders whose files stay on the old server.
	Data []string `json:"data"`
	// Engine is set for a database DokForge runs, and Port is where the old one
	// is open to other servers, if it is: its data is copied from there.
	Engine string `json:"engine,omitempty"`
	Port   int    `json:"port,omitempty"`
	// OpenAt is the server that port is on, when it is not the survey's host.
	OpenAt string `json:"open_at,omitempty"`
	// Sealed are the variables the old place shows to nobody: someone has to
	// type them in here.
	Sealed []string `json:"sealed,omitempty"`
	// Databases are those of a Compose file that DokForge runs, which start
	// empty too.
	Databases []StackDatabase `json:"databases,omitempty"`
	// Stopped is set for one that does not run there. Here it would start.
	Stopped bool `json:"stopped,omitempty"`
	// Elsewhere is the server it runs on, when that is another one of the old
	// platform's than the one that was read.
	Elsewhere string `json:"elsewhere,omitempty"`
	// Notes say what is different here, and Problem why it cannot be made.
	Notes   []string `json:"notes"`
	Problem string   `json:"problem,omitempty"`
	// Apart is the project it goes to instead, when its services have the
	// names of others.
	Apart string `json:"apart,omitempty"`

	// Server is the other server it runs on, if it does, and ServerIP where
	// that is.
	Server   string `json:"-"`
	ServerIP string `json:"-"`
	// Hosts are the names the other items reach it by, and PartSuffix what the
	// old platform adds to the names of a Compose file's services.
	Hosts      []string  `json:"-"`
	PartSuffix string    `json:"-"`
	Addresses  []Address `json:"-"`
	Jobs       []Job     `json:"-"`
	// Public is set for one that only had an address of the platform's own,
	// which stays there, and PublicPort is where it answers.
	Public     bool `json:"-"`
	PublicPort int  `json:"-"`

	app      *app
	database *database
	Compose  *Compose `json:"-"`
}

// StackDatabase is a service of a Compose file that DokForge runs as a
// database.
type StackDatabase struct {
	Service string `json:"service"`
	Engine  string `json:"engine"`
}

// Address is a domain, or a path of one, an item answers at.
type Address struct {
	Host, Path string
	Strip      bool
	Port       int
	// Service is the one of a Compose file that answers.
	Service string
	// Users must sign in first.
	Users []state.BasicAuthUser
	// Guard is what keeps visitors out there and does not come along, so that
	// the address does not either.
	Guard string
}

// Job is a command run on a schedule.
type Job struct {
	Name, Schedule, Timezone, Command string
	TimeoutSeconds                    int
	// Service is the one of a Compose file it runs in.
	Service string
}

// Compose is a Compose file: its content, or where it is.
type Compose struct {
	Content   string
	Git       *state.StackGit
	Variables map[string]string
}

func (it *Item) note(format string, args ...any) {
	if n := fmt.Sprintf(format, args...); !slices.Contains(it.Notes, n) {
		it.Notes = append(it.Notes, n)
	}
}

// Error is why the old server could not be read, in words for whoever asked.
type Error struct{ Message string }

func (e *Error) Error() string { return e.Message }

func errorf(format string, args ...any) error { return &Error{fmt.Sprintf(format, args...)} }

const (
	requestTimeout = 20 * time.Second
	maxAnswer      = 16 << 20
	// atOnce is how many requests run at the same time: the old server is
	// busy with its apps.
	atOnce = 5
	// maxItems is far more than one server runs.
	maxItems = 2000
)

// Read asks the platform at address what runs there, with an API key.
func Read(ctx context.Context, platform, address, key string, transport http.RoundTripper) (*Survey, error) {
	title := map[string]string{Dokploy: "Dokploy", Coolify: "Coolify", Railway: "Railway"}[platform]
	if title == "" {
		return nil, errorf("%q is not a platform DokForge can read: choose dokploy, coolify or railway", platform)
	}
	if platform == Railway {
		address = cmp.Or(strings.TrimSpace(address), railwayAPI)
	}
	base, err := baseURL(title, address)
	if err != nil {
		return nil, err
	}
	key = strings.TrimSpace(key)
	if key == "" || strings.ContainsAny(key, "\r\n") {
		return nil, errorf("Give an API key of %s.", title)
	}
	if transport == nil {
		transport = netguard.Transport(netguard.NoMetadata)
	}
	c := &client{title: title, base: base, header: http.Header{}, slots: make(chan struct{}, atOnce),
		http: &http.Client{Transport: transport, Timeout: requestTimeout,
			// The key goes to the server it was given for and no other.
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if len(via) > 3 || req.URL.Host != via[0].URL.Host || req.URL.Scheme != via[0].URL.Scheme {
					return errRedirect
				}
				return nil
			}}}
	var s *Survey
	switch platform {
	case Dokploy:
		c.header.Set("x-api-key", key)
		s, err = readDokploy(ctx, c)
	case Railway:
		c.header.Set("Authorization", "Bearer "+key)
		c.slots = make(chan struct{}, 2) // it counts requests by the second too
		s, err = readRailway(ctx, c)
	default:
		c.header.Set("Authorization", "Bearer "+key)
		s, err = readCoolify(ctx, c)
	}
	if err != nil {
		return nil, err
	}
	s.Platform = platform
	if u, err := url.Parse(base); err == nil {
		s.Host = u.Hostname()
	}
	if platform == Railway {
		s.Host = "railway.com"
	}
	s.finish()
	return s, nil
}

func baseURL(title, address string) (string, error) {
	address = strings.TrimSpace(address)
	if !strings.Contains(address, "://") {
		// A bare IP address or a port has no certificate.
		host := strings.Split(address, "/")[0]
		h, port, err := net.SplitHostPort(host)
		if err != nil {
			h = host
		}
		if address = "https://" + address; net.ParseIP(h) != nil || port != "" && port != "443" {
			address = "http" + strings.TrimPrefix(address, "https")
		}
	}
	u, err := url.Parse(address)
	if err != nil || u.Host == "" || u.Scheme != "https" && u.Scheme != "http" || u.User != nil {
		return "", errorf("Give the address %s opens at, such as https://panel.example.com or http://203.0.113.10:3000.", title)
	}
	return u.Scheme + "://" + u.Host, nil
}

var (
	errRedirect = errors.New("sent on to another address")
	errNotFound = errors.New("not found")
)

type client struct {
	title, base string
	header      http.Header
	http        *http.Client
	slots       chan struct{}
}

// get reads one answer of the API.
func (c *client) get(ctx context.Context, path string, out any) error {
	return c.send(ctx, path, nil, out)
}

// send asks the API, with a body if there is one.
func (c *client) send(ctx context.Context, path string, body []byte, out any) error {
	select {
	case c.slots <- struct{}{}:
		defer func() { <-c.slots }()
	case <-ctx.Done():
		return ctx.Err()
	}
	for try := 0; ; try++ {
		wait, err := c.once(ctx, path, body, out)
		if wait == 0 || try == 2 {
			return err
		}
		select {
		case <-time.After(wait):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// once asks once. A wait is how long the server wants to be left alone.
func (c *client) once(ctx context.Context, path string, ask []byte, out any) (time.Duration, error) {
	method := http.MethodGet
	if ask != nil {
		method = http.MethodPost
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, bytes.NewReader(ask))
	if err != nil {
		return 0, err
	}
	req.Header = c.header.Clone()
	if ask != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "dokforge")
	resp, err := c.http.Do(req)
	if err != nil {
		switch {
		case errors.Is(err, context.Canceled):
			return 0, err
		case errors.Is(err, errRedirect):
			return 0, errorf("%s sends visitors on to another address. Give the address it ends up at.", c.base)
		}
		var cert interface{ Unwrap() error }
		if strings.Contains(err.Error(), "certificate") && errors.As(err, &cert) {
			return 0, errorf("%s has no valid certificate, so DokForge did not send the key there.", c.base)
		}
		return 0, errorf("%s does not answer. Check the address, and that its firewall lets this server in.", c.base)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer+1))
	if err != nil {
		return 0, errorf("%s stopped answering halfway.", c.base)
	}
	var said struct {
		Message string `json:"message"`
	}
	_ = json.Unmarshal(body, &said)
	switch code := resp.StatusCode; {
	case code == http.StatusNotFound:
		return 0, errNotFound
	case code == http.StatusTooManyRequests && ask != nil:
		// Its limits are by the second and by the hour.
		if s, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && s <= 10 {
			return time.Duration(max(s, 1)) * time.Second, errorf("%s is busy. Try again in a minute.", c.title)
		}
		return 0, errorf("%s allows only so many requests an hour, and its cheapest plans the fewest. Try again in an hour.", c.title)
	case code == http.StatusTooManyRequests && c.title == "Dokploy":
		// A limit that belongs to the key, and may be by the day.
		return 10 * time.Second, errorf("Dokploy limits how often this key may ask. Make a new key there with rate limiting off, and use that one.")
	case code == http.StatusTooManyRequests:
		return 10 * time.Second, errorf("%s allows only so many requests a minute. Try again in a few minutes.", c.title)
	case strings.Contains(said.Message, "API is disabled"):
		return 0, errorf("Coolify's API is off. Turn it on there under Settings, Advanced, API access.")
	case code == http.StatusUnauthorized || strings.Contains(said.Message, "Invalid token"):
		return 0, errorf("%s does not accept this key.", c.title)
	case code == http.StatusForbidden:
		return 0, errorf("%s does not let this key read everything: %s", c.title, cmp.Or(short(said.Message), "make one that may"))
	case code == http.StatusBadRequest && ask != nil:
		return 0, errorf("%s does not understand DokForge any more: its API has changed. Look for a newer version of DokForge. (%s)", c.title, short(string(body)))
	case code >= 300:
		return 0, errorf("%s has a problem right now (%d).", c.title, code)
	case len(body) > maxAnswer:
		return 0, errorf("%s gave a longer answer than DokForge reads.", c.title)
	}
	if err := json.Unmarshal(body, out); err != nil {
		return 0, errorf("%s did not answer as %s does. Check the address.", c.base, c.title)
	}
	return 0, nil
}

func short(s string) string {
	r := []rune(strings.Join(strings.Fields(s), " "))
	return string(r[:min(len(r), 200)])
}

// each runs do for every one of n, some at the same time, and returns the
// first error.
func each(n int, do func(i int) error) error {
	var wg sync.WaitGroup
	errs := make([]error, n)
	for i := range n {
		wg.Go(func() { errs[i] = do(i) })
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

// name makes a name DokForge allows of any, at most length long.
func name(s, or string, length int) string {
	s = compose.ServiceName(s)
	if len(s) > length {
		s = strings.TrimRight(s[:length], "-")
	}
	return cmp.Or(s, or)
}

// fresh is name, or with a number, one that is not taken yet.
func fresh(taken map[string]bool, s string, length int) string {
	out := s
	for i := 2; taken[out]; i++ {
		tail := fmt.Sprintf("-%d", i)
		out = strings.TrimRight(s[:min(len(s), length-len(tail))], "-") + tail
	}
	taken[out] = true
	return out
}

const (
	maxProject     = 30
	maxEnvironment = 20
	maxService     = 32
)

// Seen says from which server the old platform is looked at: the one with
// this address, if it is one of the platform's other servers, or else the
// platform's own. With own it is known to be that one, and may be listed as
// another one too. What runs elsewhere has its data there.
func (s *Survey) Seen(ip string, own bool) {
	var all []*Item
	for _, p := range s.Projects {
		for _, e := range p.Environments {
			all = append(all, e.Items...)
		}
	}
	on := func(it *Item) bool { return ip != "" && it.ServerIP == ip }
	own = own || !slices.ContainsFunc(all, on)
	title := strings.ToUpper(s.Platform[:1]) + s.Platform[1:]
	for _, it := range all {
		switch {
		case on(it), own && it.Server == "":
			continue
		case it.Server == "":
			it.Elsewhere = title + "'s own server"
			it.note("It runs on %s.", it.Elsewhere)
		default:
			it.Elsewhere = it.Server
			if it.Port > 0 && it.OpenAt == "" {
				it.OpenAt = it.ServerIP
			}
			it.note("It runs on another server of %s, %s.", title, it.Server)
		}
	}
}

// stopped notes that an item does not run there.
func (it *Item) stopped() {
	it.Stopped = true
	it.note("It does not run there. Here it would start.")
}

// finish gives everything the name it gets here, and leaves out what is
// empty.
func (s *Survey) finish() {
	projects := map[string]bool{}
	kept := []*Project{}
	for _, p := range s.Projects {
		p.Environments = slices.DeleteFunc(p.Environments, func(e *Environment) bool { return len(e.Items) == 0 })
		if len(p.Environments) == 0 {
			continue
		}
		kept = append(kept, p)
		p.Here = fresh(projects, name(p.Name, "project", maxProject), maxProject)
		environments := map[string]bool{}
		for _, e := range p.Environments {
			e.Here = name(e.Name, "environment", maxEnvironment)
			if len(p.Environments) == 1 || e.Here == "prod" {
				e.Here = state.DefaultEnvironment
			}
			if strings.HasPrefix(e.Here, "pr-") {
				e.Here = name("env-"+e.Here, "", maxEnvironment) // those are previews
			}
			e.Here = fresh(environments, e.Here, maxEnvironment)
			// "shared" is what references to shared variables start with.
			services := map[string]bool{state.SharedName: true}
			for _, it := range e.Items {
				it.Service = fresh(services, name(it.Name, it.Kind, maxService), maxService)
				it.Domains = []string{}
				for _, a := range it.Addresses {
					if d := a.Host + a.Path; !slices.Contains(it.Domains, d) {
						it.Domains = append(it.Domains, d)
					}
				}
				it.CronJobs = len(it.Jobs)
				if it.CronJobs > 0 && s.Platform != Railway {
					it.note("Its scheduled commands come along turned off, so that they do not run in two places.")
				}
				it.Data, it.Notes = orEmpty(it.Data), orEmpty(it.Notes)
			}
			order := map[string]int{KindDatabase: 0, KindApp: 1, KindCompose: 2, KindBucket: 3}
			slices.SortStableFunc(e.Items, func(a, b *Item) int { return cmp.Compare(order[a.Kind], order[b.Kind]) })
		}
	}
	s.Projects = kept
}

func orEmpty(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
