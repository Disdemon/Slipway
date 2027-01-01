// Package cloud creates and deletes servers at cloud providers: Hetzner Cloud
// and DigitalOcean. A server Slipway creates boots with a cloud-init script
// that installs slip-agent and joins it. See
// docs/adr/0044-cloud-servers-dns-and-wildcards.md.
package cloud

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"
)

// The providers.
const (
	Hetzner      = "hetzner"
	DigitalOcean = "digitalocean"
)

// Providers lists the providers, in the order they are shown.
var Providers = []string{Hetzner, DigitalOcean}

// Title is a provider's name as people write it.
func Title(provider string) string {
	switch provider {
	case Hetzner:
		return "Hetzner"
	case DigitalOcean:
		return "DigitalOcean"
	}
	return provider
}

// Provider is a cloud's API, with a token.
type Provider interface {
	// Check confirms the token works and may create servers.
	Check(ctx context.Context) error
	// Options lists where, how big and from which image servers can be made.
	Options(ctx context.Context) (Options, error)
	Create(ctx context.Context, req CreateRequest) (Server, error)
	// Find returns the server that was created with a marker; ErrGone if there
	// is none.
	Find(ctx context.Context, marker string) (Server, error)
	// Get returns a server; ErrGone if it no longer exists.
	Get(ctx context.Context, id string) (Server, error)
	// Delete destroys a server. A server that is already gone is not an
	// error.
	Delete(ctx context.Context, id string) error
}

// ErrGone is returned for a server the provider no longer has.
var ErrGone = errors.New("the server no longer exists at the provider")

// Options are a provider's regions, sizes and images.
type Options struct {
	Regions []Region `json:"regions"`
	Sizes   []Size   `json:"sizes"`
	Images  []Image  `json:"images"`
}

// Region is a place servers can be made.
type Region struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Size is a server type.
type Size struct {
	ID       string  `json:"id"`
	CPUs     int     `json:"cpus"`
	MemoryMB int     `json:"memory_mb"`
	DiskGB   int     `json:"disk_gb"`
	Arch     string  `json:"arch"` // amd64 or arm64
	Monthly  float64 `json:"monthly"`
	Currency string  `json:"currency"` // EUR or USD
	// Regions are where the size can be made, each with its own price if
	// the provider prices by region.
	Regions []string           `json:"regions"`
	Prices  map[string]float64 `json:"prices,omitempty"`
}

// Image is an operating system servers can start from. Only the systems
// the installer supports are offered.
type Image struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// CreateRequest is a server to make.
type CreateRequest struct {
	Name   string
	Region string
	Size   string
	Image  string
	// UserData is the cloud-init script it boots with.
	UserData string
	// Marker is put on the server, to find it by: letters, digits and
	// underscores.
	Marker string
}

// Server is a server at a provider.
type Server struct {
	ID     string
	Name   string
	Status string // the provider's own word: initializing, running, new, active…
	IPv4   string
	IPv6   string
}

// New returns a provider's client. base, if not empty, replaces its API's
// address, for tests.
func New(provider, token, base string, client *http.Client) (Provider, error) {
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	token = strings.TrimSpace(token)
	if token == "" {
		return nil, fmt.Errorf("a %s API token is empty", Title(provider))
	}
	switch provider {
	case Hetzner:
		if base == "" {
			base = "https://api.hetzner.cloud/v1"
		}
		return &hetzner{api{base: base, token: token, http: client, name: "Hetzner"}}, nil
	case DigitalOcean:
		if base == "" {
			base = "https://api.digitalocean.com/v2"
		}
		return &digitalOcean{api{base: base, token: token, http: client, name: "DigitalOcean"}}, nil
	}
	return nil, fmt.Errorf("unknown cloud provider %q; it is one of %s", provider, strings.Join(Providers, ", "))
}

// ValidName reports whether a server name suits both providers: letters,
// digits and hyphens, up to 63, starting and ending with a letter or digit.
func ValidName(name string) error {
	if name == "" || len(name) > 63 || strings.HasPrefix(name, "-") || strings.HasSuffix(name, "-") {
		return fmt.Errorf("a server name is 1 to 63 letters, digits and hyphens, not starting or ending with a hyphen; %q is not", name)
	}
	for _, r := range name {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-') {
			return fmt.Errorf("a server name is lowercase letters, digits and hyphens; %q is not", name)
		}
	}
	return nil
}

// api is a JSON API with a bearer token.
type api struct {
	base, token, name string
	http              *http.Client
}

// apiError is an error response, with the provider's message.
type apiError struct {
	Status  int
	Message string
}

func (e *apiError) Error() string { return e.Message }

func (a *api) do(ctx context.Context, method, path string, body, out any) error {
	var r io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		r = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, a.base+path, r)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+a.token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := a.http.Do(req)
	if err != nil {
		return fmt.Errorf("reach %s: %w", a.name, err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 8<<20))
	if err != nil {
		return fmt.Errorf("read %s's answer: %w", a.name, err)
	}
	if res.StatusCode >= 300 {
		return &apiError{Status: res.StatusCode, Message: fmt.Sprintf("%s: %s", a.name, errorMessage(res.StatusCode, raw))}
	}
	if out == nil || len(raw) == 0 {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("read %s's answer: %w", a.name, err)
	}
	return nil
}

// errorMessage finds the message in either provider's error body.
func errorMessage(status int, raw []byte) string {
	var body struct {
		Message string `json:"message"` // DigitalOcean
		Error   struct {
			Message string `json:"message"`
			Code    string `json:"code"`
		} `json:"error"` // Hetzner
	}
	_ = json.Unmarshal(raw, &body)
	msg := body.Error.Message
	if msg == "" {
		msg = body.Message
	}
	switch {
	case status == http.StatusUnauthorized:
		return "the API token was refused; check it is correct and not revoked" + suffix(msg)
	case status == http.StatusForbidden:
		return "the API token may only read; make one that can read and write" + suffix(msg)
	case msg != "":
		return msg
	}
	return http.StatusText(status)
}

func suffix(msg string) string {
	if msg == "" {
		return ""
	}
	return " (" + msg + ")"
}

// Refused reports whether a provider said no to a request, so that it did
// nothing. Any other error leaves that open.
func Refused(err error) bool {
	var e *apiError
	return errors.As(err, &e) && e.Status >= 400 && e.Status < 500 && e.Status != http.StatusRequestTimeout
}

func isNotFound(err error) bool {
	var e *apiError
	return errors.As(err, &e) && e.Status == http.StatusNotFound
}

// sortSizes orders sizes by price, then memory.
func sortSizes(sizes []Size) {
	slices.SortStableFunc(sizes, func(a, b Size) int {
		switch {
		case a.Monthly != b.Monthly:
			if a.Monthly < b.Monthly {
				return -1
			}
			return 1
		case a.MemoryMB != b.MemoryMB:
			return a.MemoryMB - b.MemoryMB
		case a.Arch != b.Arch:
			// At the same price, the more common amd64 first.
			return strings.Compare(a.Arch, b.Arch)
		}
		return strings.Compare(a.ID, b.ID)
	})
}
