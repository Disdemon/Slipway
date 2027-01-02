// Package controlplane is dokd's side of the agent protocol: enrollment, the
// cluster CA, and the signed desired-state stream. See
// docs/adr/0002-agent-enrollment-and-desired-state.md.
package controlplane

import (
	"cmp"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Disdemon/DokForge/internal/ai"
	"github.com/Disdemon/DokForge/internal/desiredstate"
	"github.com/Disdemon/DokForge/internal/discover"
	"github.com/Disdemon/DokForge/internal/gitsource"
	"github.com/Disdemon/DokForge/internal/imageauth"
	"github.com/Disdemon/DokForge/internal/jointoken"
	"github.com/Disdemon/DokForge/internal/mesh"
	"github.com/Disdemon/DokForge/internal/pki"
	"github.com/Disdemon/DokForge/internal/registry"
	"github.com/Disdemon/DokForge/internal/secretstore"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/version"
)

const (
	// DefaultTokenTTL is how long a join token lasts unless told otherwise.
	DefaultTokenTTL = time.Hour
	// MaxTokenTTL caps how long a join token can last.
	MaxTokenTTL = 7 * 24 * time.Hour
	// MaxTokenUses caps how many nodes one join token can enroll.
	MaxTokenUses = 100

	// serverCertRenewBefore is how long before expiry the server certificate
	// is replaced.
	serverCertRenewBefore = 30 * 24 * time.Hour

	signingKeyFile = "state-signing.key"
)

// Config configures a control plane.
type Config struct {
	// DataDir holds the CA, the state signing key and other secrets.
	DataDir string
	// Hosts are the names and IP addresses agents use to reach dokd. They go
	// into the server certificate.
	Hosts []string
	// AgentEndpoint is the host:port agents dial, as shown in join commands.
	AgentEndpoint string
	// ACMEEmail is given to the certificate authority by every node's edge
	// proxy. A change reaches a node with its next desired-state change.
	ACMEEmail string
	// MeshCIDR is the address range of the WireGuard mesh between nodes;
	// empty means mesh.DefaultCIDR. See docs/adr/0016-mesh.md.
	MeshCIDR string
	// MeshPort is the UDP port WireGuard listens on, on every node; 0 means
	// mesh.DefaultPort.
	MeshPort int
	// PublicURL is the base URL GitHub reaches dokd's webhook listener at,
	// shown in webhook settings. Optional.
	PublicURL string
	// GitHTTP reaches git hosts; nil means gitsource.DefaultClient.
	GitHTTP *http.Client
	// S3HTTP reaches backup storage; nil means a client with a timeout.
	S3HTTP *http.Client
	// CatalogueHTTP fetches community template catalogues; nil means a
	// client with a timeout.
	CatalogueHTTP *http.Client
	// VerifyTested checks the signature of the templates published between
	// two releases; nil refuses them all.
	VerifyTested func(ctx context.Context, index, signature []byte) error
	// AIHTTP reaches the AI provider; nil means the SDK's default client.
	AIHTTP *http.Client
	// AlertHTTP sends alerts; nil means a client with a timeout that does
	// not follow redirects.
	AlertHTTP *http.Client
	// GitHubAPI is the GitHub API's base URL; empty means api.github.com.
	GitHubAPI string
	// ForgeAPI, for tests, is the API address of every git host but GitHub.
	ForgeAPI string
	// GitHubWeb is GitHub's address, for app links; empty means github.com.
	GitHubWeb string
	// ImageDigest looks up which version of an image its tag names now;
	// nil asks the image's registry.
	ImageDigest func(ctx context.Context, image string) (string, error)
	// RegistryHTTP, for tests, is the client that asks registries.
	RegistryHTTP *http.Client
	// ResolveBranch finds the commit at a branch's head; tests replace it.
	// Nil means gitsource.ResolveBranch over GitHTTP.
	ResolveBranch func(ctx context.Context, repo, branch, token string) (string, error)
	// Branches lists a repository's branches and says which one it starts
	// on; tests replace it. Nil means gitsource.Branches over GitHTTP.
	Branches func(ctx context.Context, repo, token string) (names []string, head string, err error)
	// DefaultBranch finds the branch a repository starts on; tests replace
	// it. Nil means gitsource.DefaultBranch over GitHTTP.
	DefaultBranch func(ctx context.Context, repo, token string) (string, error)
	// ReadRepoFile reads a file of a repository at a commit; tests replace
	// it. Nil means gitsource.ReadFile over GitHTTP.
	ReadRepoFile func(ctx context.Context, repo, commit, name, token string) ([]byte, error)
	// Upgrades is how dokd upgrades itself and the servers' agents.
	Upgrades UpgradeConfig
	// Backups is how dokd backs itself up.
	Backups ControlPlaneBackupConfig
	// CloudAPIs replaces cloud providers' API addresses, by provider, and
	// CloudflareAPI Cloudflare's; tests set them.
	CloudAPIs     map[string]string
	CloudflareAPI string
	// CloudHTTP is the client for cloud and DNS APIs; nil is a default.
	CloudHTTP *http.Client
	// ACMEDirectory is the certificate authority wildcard certificates come
	// from; empty is Let's Encrypt.
	ACMEDirectory string
	Logger        *slog.Logger
	// Now returns the current time. Tests set it; nil means time.Now.
	Now func() time.Time
}

// ControlPlane serves the agent protocol and the operations the HTTP API
// exposes on nodes and join tokens.
type ControlPlane struct {
	store         state.Store
	ca            *pki.CA
	signingKey    ed25519.PrivateKey
	hosts         []string
	agentEndpoint string
	// outboundIP is this server's address on the internet; see nodeAddresses.
	outboundIP func() string
	// lookupHost finds the addresses a domain points at; see MoveDNS.
	lookupHost func(ctx context.Context, host string) ([]netip.Addr, error)
	acmeEmail  string
	log        *slog.Logger
	now        func() time.Time
	// started is when this dokd started: a node not seen since is
	// counted as offline from then.
	started  time.Time
	hub      *hub
	requests requests
	shells   shells
	moveIns  moveIns
	copies   dataCopies
	ports    portMoves
	oldMoves oldMoves
	// portsAfter is how long the answer to whoever asked for them gets.
	portsAfter time.Duration
	restics    restics
	seconds    copyMemory
	care       careMemory
	reports    *reports
	troubles   *nodeTroubles
	links      linkCounting
	events     *Broker
	// waits is what the servers were last told that pending deploys wait
	// for, by service.
	waitsMu  sync.Mutex
	scaler   autoscaler
	waits    map[string]string
	mesh     mesh.Plan
	meshPort int
	// publicURL is the dashboard's address as DokForge was installed; PublicURL
	// gives the one in use.
	publicURL string
	address   addressState
	// imageDigest looks up which version an image's tag names now.
	imageDigest   func(ctx context.Context, image string) (string, error)
	digests       *registry.Digests
	linkUses      linkLimiter
	resolveBranch func(ctx context.Context, repo, branch, token string) (string, error)
	defaultBranch func(ctx context.Context, repo, token string) (string, error)
	branches      func(ctx context.Context, repo, token string) ([]string, string, error)
	// imagePorts reads the ports an image names; tests replace it.
	imagePorts   func(ctx context.Context, image string, login *imageauth.Login) ([]string, error)
	readRepoFile func(ctx context.Context, repo, commit, name, token string) ([]byte, error)
	// sources keeps the source dok up uploads.
	sources   sourceStore
	github    *gitsource.StatusClient
	discover  *discover.Finder
	githubWeb string
	// gitHTTP reaches git hosts' APIs; forgeAPI, if set, replaces the API
	// address of every git host but GitHub, for tests.
	gitHTTP  *http.Client
	forgeAPI string
	gh       githubApp
	s3HTTP   *http.Client
	aiHTTP   *http.Client
	// catalogueHTTP fetches community catalogues; catalogues are the
	// templates they gave, by catalogue.
	catalogueHTTP *http.Client
	catalogues    catalogueCache
	verifyTested  func(ctx context.Context, index, signature []byte) error
	alertHTTP     *http.Client
	// telegramAPI is the Telegram Bot API's address; tests point it at a
	// fake one.
	telegramAPI string
	// pushoverAPI is Pushover's address, the same way.
	pushoverAPI string
	// ruleMu keeps two changes to the alert rules from losing each other.
	ruleMu sync.Mutex
	// smtpRoots, when set, are the CAs SMTP servers' certificates must
	// chain to, for tests; nil is the system's.
	smtpRoots *x509.CertPool
	alerts    alertState
	uptime    uptimeState
	sender    *alertSender
	// alertNow asks Run to check the alert rules before the next tick.
	alertNow chan struct{}
	scans    scanState
	stores   storeState
	// ciNow asks for the builds waiting for CI to be looked at before the
	// next tick, and ciMu lets one sweep of them run at a time.
	ciNow chan struct{}
	ciMu  sync.Mutex
	// ciHolds is, for each commit looked at lately, when a webhook delivery
	// may have it looked at again. ciHoldMu guards it.
	ciHoldMu sync.Mutex
	ciHolds  map[string]time.Time
	// newProvider replaces the AI provider, for tests.
	newProvider func(state.AISettings) ai.Provider
	// asks counts the questions being answered.
	asks atomic.Int32
	// investigated counts the investigations alerts started this hour;
	// planPollEvery, if set, is how often a plan's deploys are checked, for
	// tests.
	investigated investigations
	// autoPlans is held while a plan that runs without a person is counted
	// and started.
	autoPlans sync.Mutex
	// writers are the code fixes the AI is writing.
	writers       writers
	planPollEvery time.Duration
	// statusWG tracks commit statuses and comments being sent, for tests.
	statusWG sync.WaitGroup
	// telling sends what is told to git hosts about one build or commit in
	// order, so that the last of it is what stays.
	telling inOrder
	// repoTurns has one change from a repository handled at a time.
	repoTurns turns
	// commentMu keeps preview comments from being written at once.
	commentMu sync.Mutex

	certMu     sync.Mutex
	serverCert *tls.Certificate

	upgrades  *upgrades
	cpBackups *cpBackups

	cloud         cloudState
	cloudBusy     sync.Mutex
	cloudBase     map[string]string
	cloudHTTP     *http.Client
	cloudflareAPI string
	dns           dnsState
	cache         cacheState
	dnsBusy       sync.Mutex
	certs         certState
	acmeDirectory string
	// forceRenew holds the certificates asked to be issued again now.
	forceRenew sync.Map
	// propagated waits for a challenge record to be visible; nil polls
	// public resolvers. Tests replace it.
	propagated func(ctx context.Context, fqdn, value string) error
}

// New loads (or on first start creates) the CA and state signing key in
// cfg.DataDir and returns a control plane backed by store.
func New(cfg Config, store state.Store) (*ControlPlane, error) {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		return nil, err
	}
	ca, err := pki.LoadOrCreateCA(cfg.DataDir, cfg.Now())
	if err != nil {
		return nil, fmt.Errorf("cluster CA: %w", err)
	}
	key, err := desiredstate.LoadOrCreateSigningKey(filepath.Join(cfg.DataDir, signingKeyFile))
	if err != nil {
		return nil, err
	}
	plan, err := mesh.NewPlan(cmp.Or(cfg.MeshCIDR, mesh.DefaultCIDR))
	if err != nil {
		return nil, err
	}
	if cfg.MeshPort < 0 || cfg.MeshPort > 65535 {
		return nil, errors.New("the port of the mesh is a number from 1 to 65535")
	}
	resolve := cfg.ResolveBranch
	if resolve == nil {
		hc := cfg.GitHTTP
		resolve = func(ctx context.Context, repo, branch, token string) (string, error) {
			return gitsource.ResolveBranch(ctx, hc, repo, branch, token)
		}
	}
	readFile := cfg.ReadRepoFile
	if readFile == nil {
		hc, api := cfg.GitHTTP, cfg.GitHubAPI
		readFile = func(ctx context.Context, repo, commit, name, token string) ([]byte, error) {
			return gitsource.ReadFile(ctx, hc, api, repo, commit, name, token)
		}
	}
	defaultBranch := cfg.DefaultBranch
	if defaultBranch == nil {
		hc := cfg.GitHTTP
		defaultBranch = func(ctx context.Context, repo, token string) (string, error) {
			return gitsource.DefaultBranch(ctx, hc, repo, token)
		}
	}
	branches := cfg.Branches
	if branches == nil {
		hc := cfg.GitHTTP
		branches = func(ctx context.Context, repo, token string) ([]string, string, error) {
			return gitsource.Branches(ctx, hc, repo, token)
		}
	}
	cp := &ControlPlane{
		defaultBranch: defaultBranch,
		branches:      branches,
		alertNow:      make(chan struct{}, 1),
		sender:        newAlertSender(),
		ciNow:         make(chan struct{}, 1),
		ciHolds:       map[string]time.Time{},
		readRepoFile:  readFile,
		stores:        storeState{client: secretstore.New()},
		sources:       sourceStore{dir: filepath.Join(cfg.DataDir, "sources")},
		publicURL:     strings.TrimSuffix(cfg.PublicURL, "/"),
		mesh:          plan,
		meshPort:      cmp.Or(cfg.MeshPort, mesh.DefaultPort),
		imageDigest:   cfg.ImageDigest,
		digests:       registry.NewDigests(cfg.RegistryHTTP),
		resolveBranch: resolve,
		github:        &gitsource.StatusClient{API: cfg.GitHubAPI, HTTP: cfg.GitHTTP},
		discover:      &discover.Finder{GitHubAPI: strings.TrimSuffix(cfg.GitHubAPI, "/"), HTTP: cfg.GitHTTP, Now: cfg.Now},
		gitHTTP:       cfg.GitHTTP,
		forgeAPI:      cfg.ForgeAPI,
		s3HTTP:        cfg.S3HTTP,
		catalogueHTTP: cmp.Or(cfg.CatalogueHTTP, &http.Client{Timeout: CatalogueTimeout, Transport: noMetadata, CheckRedirect: httpsRedirectsOnly}),
		verifyTested:  cfg.VerifyTested,
		aiHTTP:        cfg.AIHTTP,
		alertHTTP:     cfg.AlertHTTP,
		telegramAPI:   telegramAPI,
		pushoverAPI:   pushoverAPI,
		githubWeb:     cfg.GitHubWeb,
		gh:            githubApp{tokens: map[int64]appToken{}, states: map[string]time.Time{}},
		store:         store,
		ca:            ca,
		signingKey:    key,
		hosts:         cfg.Hosts,
		agentEndpoint: cfg.AgentEndpoint,
		outboundIP:    outboundIP,
		portsAfter:    time.Second,
		lookupHost:    lookupHost,
		acmeEmail:     cfg.ACMEEmail,
		log:           cfg.Logger,
		now:           cfg.Now,
		started:       cfg.Now(),
		hub:           newHub(),
		reports:       newReports(),
		troubles:      newNodeTroubles(),
		events:        NewBroker(),
		upgrades:      newUpgrades(cfg.Upgrades, cfg.DataDir),
		cpBackups:     newCPBackups(cfg.Backups, cfg.DataDir),
		cloud:         cloudState{options: map[string]cachedOptions{}, moving: map[string][]serviceKey{}, kick: make(chan struct{}, 1)},
		cloudBase:     cfg.CloudAPIs,
		cloudHTTP:     cfg.CloudHTTP,
		cloudflareAPI: cfg.CloudflareAPI,
		dns:           dnsState{kick: make(chan struct{}, 1)},
		cache:         cacheState{kick: make(chan struct{}, 1), errs: map[string]string{}},
		certs:         certState{kick: make(chan struct{}, 1)},
		address: addressState{kick: make(chan struct{}, 1), looks: map[string]addressLook{}, asked: map[string]bool{},
			lookup: lookupPublic, client: addressClient},
		acmeDirectory: cfg.ACMEDirectory,
	}
	cp.imagePorts = cp.digests.Ports
	if cp.imageDigest == nil {
		cp.imageDigest = cp.lookupDigest
	}
	// Before any agent asks: a server told of no addresses would forget how
	// to reach what runs on the others.
	if store != nil {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		known, err := store.Addresses(ctx)
		if err != nil {
			return nil, fmt.Errorf("where workloads are reached: %w", err)
		}
		cp.reports.addresses = known
		if err := cp.loadAddresses(ctx); err != nil {
			return nil, fmt.Errorf("the dashboard's addresses: %w", err)
		}
	}
	return cp, nil
}

// CAFingerprint returns the hex SHA-256 of the cluster CA certificate.
func (cp *ControlPlane) CAFingerprint() string { return cp.ca.Fingerprint() }

// TLSConfig returns the TLS configuration for the agent endpoint. Client
// certificates are optional at this layer so Enroll can work without one; the
// gRPC interceptors require one for every other call.
func (cp *ControlPlane) TLSConfig() *tls.Config {
	return &tls.Config{
		MinVersion: tls.VersionTLS13,
		// Checked below rather than by the library, which would turn away a
		// server whose certificate has expired before it can ask for a new one.
		// That it holds the certificate's key is proven either way.
		ClientAuth: tls.RequestClientCert,
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 {
				return nil
			}
			_, _, err := pki.VerifyNodeLate(cp.ca.Cert, cs.PeerCertificates[0], cp.now(), pki.NodeCertGrace)
			return err
		},
		GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return cp.currentServerCert() },
	}
}

func (cp *ControlPlane) currentServerCert() (*tls.Certificate, error) {
	cp.certMu.Lock()
	defer cp.certMu.Unlock()
	now := cp.now()
	if cp.serverCert == nil || now.After(cp.serverCert.Leaf.NotAfter.Add(-serverCertRenewBefore)) {
		cert, err := cp.ca.IssueServerCert(cp.hosts, now)
		if err != nil {
			return nil, err
		}
		cp.serverCert = &cert
	}
	return cp.serverCert, nil
}

// IssuedToken is a join token just created, with the command that uses it.
type IssuedToken struct {
	Token       string    `json:"token"`
	ExpiresAt   time.Time `json:"expires_at"`
	Uses        int       `json:"uses"`
	JoinCommand string    `json:"join_command"`
	// InstallCommand installs Docker and dok-agent on a fresh Ubuntu or
	// Debian server and joins it (docs/adr/0015-install.md).
	InstallCommand string `json:"install_command"`
}

// installScript is where servers get the installer: the one of this
// release, or main's for a development build.
func installScript() (url, versionFlag string) {
	v := version.Version
	if strings.HasPrefix(v, "v") && !strings.Contains(v, "-") {
		return "https://raw.githubusercontent.com/Disdemon/DokForge/" + v + "/deploy/install.sh", " --version " + v
	}
	return "https://raw.githubusercontent.com/Disdemon/DokForge/main/deploy/install.sh", ""
}

// CreateJoinToken creates a join token that lasts ttl and can enroll uses
// nodes. Zero values mean the defaults: one hour, one node.
func (cp *ControlPlane) CreateJoinToken(ctx context.Context, ttl time.Duration, uses int) (IssuedToken, error) {
	if ttl == 0 {
		ttl = DefaultTokenTTL
	}
	if uses == 0 {
		uses = 1
	}
	if ttl < time.Minute || ttl > MaxTokenTTL {
		return IssuedToken{}, fmt.Errorf("%w: ttl must be between 1m and %s", ErrInvalidArgument, MaxTokenTTL)
	}
	if uses < 1 || uses > MaxTokenUses {
		return IssuedToken{}, fmt.Errorf("%w: uses must be between 1 and %d", ErrInvalidArgument, MaxTokenUses)
	}

	tok, err := jointoken.Generate(cp.ca.Fingerprint())
	if err != nil {
		return IssuedToken{}, err
	}
	now := cp.now()
	stored := state.JoinToken{
		ID:         tok.ID,
		SecretHash: jointoken.HashSecret(tok.Secret),
		CreatedAt:  now,
		ExpiresAt:  now.Add(ttl),
		UsesLeft:   uses,
	}
	if err := cp.store.AddJoinToken(ctx, stored); err != nil {
		return IssuedToken{}, err
	}
	cp.log.Info("join token created", "token_id", tok.ID, "expires_at", stored.ExpiresAt, "uses", uses)
	return IssuedToken{
		Token:       tok.String(),
		ExpiresAt:   stored.ExpiresAt,
		Uses:        uses,
		JoinCommand: fmt.Sprintf("dok-agent join --server %s --token %s", cp.agentEndpoint, tok.String()),
		InstallCommand: func() string {
			script, v := installScript()
			return fmt.Sprintf("curl -fsSL %s | sudo sh -s -- join --server %s --token %s%s", script, cp.agentEndpoint, tok.String(), v)
		}(),
	}, nil
}

// ErrInvalidArgument marks errors caused by bad input from the caller.
var ErrInvalidArgument = errors.New("invalid argument")

// ErrNotFound is returned for an unknown node, project or service.
var ErrNotFound = state.ErrNotFound

// ErrConflict is returned when something already exists, or cannot be
// removed while others depend on it.
var ErrConflict = state.ErrConflict

// storeErr turns store errors caused by the caller's input into
// ErrInvalidArgument.
func storeErr(err error) error {
	if errors.Is(err, state.ErrInvalid) {
		return &invalidArgError{err}
	}
	return err
}

// invalidArgError marks a store error as the caller's fault without
// changing its message.
type invalidArgError struct{ err error }

func (e *invalidArgError) Error() string        { return e.err.Error() }
func (e *invalidArgError) Is(target error) bool { return target == ErrInvalidArgument }
func (e *invalidArgError) Unwrap() error        { return e.err }

// ErrForbidden means the caller may not do this, whatever their role.
var ErrForbidden = errors.New("forbidden")

// forbiddenError is an ErrForbidden with a message for the user.
type forbiddenError struct{ err error }

func (e *forbiddenError) Error() string        { return e.err.Error() }
func (e *forbiddenError) Is(target error) bool { return target == ErrForbidden }

// ErrUnavailable means something dokd depends on, such as a node or the
// AI provider, could not be reached or did not answer.
var ErrUnavailable = errors.New("unavailable")

// unavailableError is an ErrUnavailable with a message for the user.
type unavailableError struct{ msg string }

func (e unavailableError) Error() string        { return e.msg }
func (e unavailableError) Is(target error) bool { return target == ErrUnavailable }

// NodeStatus is a node as the API shows it.
type NodeStatus struct {
	state.Node
	// Cloud is set when DokForge made the server at a provider; removing
	// the node destroys it there.
	Cloud     *NodeCloud `json:"cloud,omitempty"`
	Connected bool       `json:"connected"`
	LastSeen  *time.Time `json:"last_seen,omitempty"`
	// Proxy is what the node last reported about its edge proxy.
	Proxy *ProxyStatus `json:"proxy,omitempty"`
	// LastCleanup is the node's last image cleanup, if it has reported one.
	LastCleanup *Cleanup `json:"last_cleanup,omitempty"`
	// System is nil until the node has said what it runs.
	System *NodeSystem `json:"system,omitempty"`
	// Capacity is nil until the node has sent metrics.
	Capacity *NodeCapacity `json:"capacity,omitempty"`
	// Tunnel is set when visitors come to the node through Cloudflare.
	Tunnel *NodeTunnel `json:"tunnel,omitempty"`
	// Beside is the other platform on the server, if it is shared.
	Beside *NodeBeside `json:"beside,omitempty"`
	// Former is the one that was there and was deleted.
	Former *NodeFormer `json:"former,omitempty"`
	// ClockAheadSeconds is how far the node's clock is ahead of dokd's,
	// negative when it is behind; absent when it is right, or not known.
	ClockAheadSeconds int64 `json:"clock_ahead_seconds,omitempty"`
	// StateTooLarge is the size in bytes of all its settings, when they are
	// too large to send: the node gets no changes until they are smaller.
	StateTooLarge int64 `json:"state_too_large,omitempty"`
}

// nodeStatus adds what dokd knows of a node's connection and reports.
func (cp *ControlPlane) nodeStatus(n state.Node) NodeStatus {
	connected, lastSeen := cp.hub.status(n.ID)
	return NodeStatus{Node: n, Connected: connected, LastSeen: lastSeen, Proxy: cp.reports.proxy(n.ID), LastCleanup: cleanupFrom(cp.reports.lastPrune(n.ID)),
		System: systemFrom(cp.reports.system(n.ID)), Beside: cp.ports.on(n.ID, nodeBeside(cp.reports.last(n.ID).GetProxy(), n.Switched)),
		Former:            nodeFormer(cp.reports.last(n.ID).GetProxy()),
		ClockAheadSeconds: int64(cp.troubles.clockAhead(n.ID, cp.now()) / time.Second),
		StateTooLarge:     cp.troubles.tooLarge(n.ID)}
}

// ProxyStatus is the state of a node's edge proxy.
type ProxyStatus struct {
	State   string `json:"state"` // starting, running, stopped, failed
	Message string `json:"message,omitempty"`
	// TunnelMessage is why the node's tunnel does not run, if it should.
	TunnelMessage string `json:"-"`
}

// ListNodes returns every node with its connection status.
func (cp *ControlPlane) ListNodes(ctx context.Context) ([]NodeStatus, error) {
	nodes, err := cp.store.ListNodes(ctx)
	if err != nil {
		return nil, err
	}
	clouds, err := cp.store.CloudServers(ctx)
	if err != nil {
		return nil, err
	}
	capacity, err := cp.store.NodeCapacities(ctx)
	if err != nil {
		return nil, err
	}
	tunnels, err := cp.nodeTunnels(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]NodeStatus, len(nodes))
	for i, n := range nodes {
		out[i] = cp.nodeStatus(n)
		out[i].Tunnel = tunnels[n.ID]
		out[i].Capacity = nodeCapacity(capacity[n.ID])
		for _, c := range clouds {
			if c.NodeID == n.ID {
				out[i].Cloud = &NodeCloud{ID: c.ID, Provider: c.Provider, Name: c.Name, Region: c.Region, Size: c.Size,
					Monthly: c.Monthly, Currency: c.Currency, IPv4: c.IPv4, IPv6: c.IPv6}
			}
		}
	}
	return out, nil
}

// NodeCloud is the cloud server a node runs on.
type NodeCloud struct {
	ID       string  `json:"id"`
	Provider string  `json:"provider"`
	Name     string  `json:"name"`
	Region   string  `json:"region"`
	Size     string  `json:"size"`
	Monthly  float64 `json:"monthly"`
	Currency string  `json:"currency"`
	IPv4     string  `json:"ipv4,omitempty"`
	IPv6     string  `json:"ipv6,omitempty"`
}

// RemoveNode deletes a node. Its open stream ends and its certificate is
// refused from then on.
// A server DokForge made at a cloud provider is destroyed there once its
// services run elsewhere. Those with files on it do not move: it is refused
// unless losing names each of them.
func (cp *ControlPlane) RemoveNode(ctx context.Context, id string, losing []string) error {
	return cp.removeNode(ctx, id, losing, false)
}

// DetachNode removes a node like RemoveNode, but keeps a cloud server
// running at its provider: DokForge forgets it.
func (cp *ControlPlane) DetachNode(ctx context.Context, id string, losing []string) error {
	return cp.removeNode(ctx, id, losing, true)
}

// NodeRemoval is what removing a server would do to the files on it.
type NodeRemoval struct {
	// Destroys is set when the server and its disk go too, unless it is kept.
	Destroys bool `json:"destroys"`
	// Files are the services whose files are only there.
	Files []state.StayingFiles `json:"files"`
}

// NodeRemoval says what removing a node would do.
func (cp *ControlPlane) NodeRemoval(ctx context.Context, id string) (NodeRemoval, error) {
	if _, _, err := cp.store.NodeServices(ctx, id); err != nil {
		return NodeRemoval{}, err
	}
	server, _, err := cp.beforeRemoveNode(ctx, id)
	if err != nil {
		return NodeRemoval{}, err
	}
	files, err := cp.store.NodeFiles(ctx, id)
	return NodeRemoval{Destroys: server != nil, Files: files}, err
}

func (cp *ControlPlane) removeNode(ctx context.Context, id string, losing []string, keep bool) error {
	// Halfway, an old app would stay stopped. A server that is gone for good
	// can go here too.
	if cp.connected(id) {
		if err := cp.oldMoves.busy(id); err != nil {
			return err
		}
	}
	server, moving, err := cp.beforeRemoveNode(ctx, id)
	if err != nil {
		return err
	}
	change, err := cp.store.DeleteNode(ctx, id, state.NodeRemoval{Losing: losing, Destroyed: server != nil && !keep})
	if err != nil {
		return err
	}
	cp.afterRemoveNode(ctx, server, moving, keep)
	cp.kickDNS()
	cp.hub.notify(id)
	cp.reports.forget(id)
	cp.troubles.forget(id)
	cp.notify(change)
	cp.emitNode(EventNode, id)
	cp.emit(EventService, "", "", "")
	cp.log.Info("node removed", "node_id", id, "services_moved_to", change.Nodes)
	return nil
}

// notify tells the nodes a store change affected to fetch their new desired
// state.
func (cp *ControlPlane) notify(change state.Change) {
	for _, e := range change.Ended {
		cp.buildEnded(e.Service, e.Build)
	}
	for _, svc := range change.Rebuilt {
		if svc.Build.Status == state.BuildWaiting {
			cp.buildHeld(svc, svc.Build.Number, svc.Build.Commit)
		} else {
			cp.buildQueued(svc, svc.Build.Number, svc.Build.Commit, state.TriggerChange)
		}
	}
	for _, n := range change.NotRebuilt {
		cp.log.Info("not built with changed build variables", "service", n.Service.Label(), "reason", n.Reason)
	}
	ids := slices.Clone(change.Nodes)
	if len(ids) > 0 {
		// The store raised the generation of the nodes that run replicas of
		// the services on these nodes too: wake them.
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		peers, err := cp.store.ReplicaPeers(ctx, change.Nodes)
		cancel()
		if err != nil {
			cp.log.Warn("look up replica nodes to tell", "err", err)
		}
		for _, id := range peers {
			if !slices.Contains(ids, id) {
				ids = append(ids, id)
			}
		}
	}
	for _, id := range ids {
		cp.hub.notify(id)
	}
	if len(ids) > 0 {
		// Servers or domains may have changed: check the DNS records, and
		// what Cloudflare stores of them.
		cp.kickDNS()
		cp.kickCache()
	}
}

// UpdateDesiredState raises a node's desired-state generation and pushes the
// new document to the node if it is connected.
func (cp *ControlPlane) UpdateDesiredState(ctx context.Context, id string) (uint64, error) {
	gen, err := cp.store.BumpGeneration(ctx, id)
	if err != nil {
		return 0, err
	}
	cp.hub.notify(id)
	return gen, nil
}

func newNodeID() (string, error) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return "node-" + hex.EncodeToString(b), nil
}
