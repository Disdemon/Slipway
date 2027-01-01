package agent

import (
	"context"
	"crypto"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"os"
	"path/filepath"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	agentv1 "github.com/Disdemon/Slipway/gen/go/slipway/agent/v1"
	"github.com/Disdemon/Slipway/internal/desiredstate"
	"github.com/Disdemon/Slipway/internal/fileutil"
	"github.com/Disdemon/Slipway/internal/pki"
	"github.com/Disdemon/Slipway/internal/uptime"
)

const (
	// renewBefore is how long before expiry the node renews its certificate.
	renewBefore = 120 * 24 * time.Hour
	// defaultRenewCheck is how often it looks while a connection lasts.
	defaultRenewCheck = 6 * time.Hour

	// reportRetry is the wait before a status report is sent again, and
	// every reportTries failures in a row the log says so.
	reportRetry = 5 * time.Second
	reportTries = 12

	minBackoff = time.Second
	maxBackoff = time.Minute
	// For fastRetryFor after losing a connection that worked, the agent
	// waits at most fastBackoff between tries: slipd restarting, as it does
	// when it upgrades itself, is back within seconds, and the upgrade then
	// waits for the servers to connect again.
	fastRetryFor = 2 * time.Minute
	fastBackoff  = 5 * time.Second
)

// ErrRejected is returned by Run when the control plane no longer accepts
// this node, for example because it was removed. The node must join again.
var ErrRejected = errors.New("the control plane rejected this node; join again with a new token")

// errRenewed ends a session that the control plane accepted only to renew an
// expired certificate.
var errRenewed = errors.New("the node certificate had expired and was renewed; connecting again with the new one")

// Agent keeps a node's desired state in step with the control plane.
type Agent struct {
	dataDir string
	info    *agentv1.NodeInfo
	log     *slog.Logger

	id *Identity

	certMu     sync.RWMutex // guards id.Cert
	renewCheck time.Duration

	stateMu sync.RWMutex
	current *agentv1.DesiredState
	// toldAt and toldHere are slipd's clock and this server's, when the
	// newest state arrived.
	toldAt, toldHere time.Time

	changed chan struct{} // closed and replaced on every accepted state
	updates chan struct{} // signalled on every accepted state, for the reconciler

	statusMu   sync.Mutex
	status     *agentv1.ReportStatusRequest
	statusWake chan struct{}

	clientMu sync.Mutex
	client   agentv1.AgentServiceClient // set while a session is open

	// OnRequest answers a request slipd makes outside the desired state,
	// such as for a workload's logs. Set it before Run; nil refuses them.
	OnRequest func(context.Context, *agentv1.WatchRequestsResponse) *agentv1.ReplyRequest

	// Dashboard is the domain this node's proxy serves the dashboard at, if
	// it does. Set it before Run.
	Dashboard string
}

// New loads the node identity and the cached desired state from dataDir.
// A missing, damaged or tampered cache is ignored with a warning.
func New(dataDir string, info *agentv1.NodeInfo, log *slog.Logger) (*Agent, error) {
	id, err := LoadIdentity(dataDir)
	if err != nil {
		return nil, err
	}
	a := &Agent{
		dataDir:    dataDir,
		info:       info,
		log:        log,
		id:         id,
		changed:    make(chan struct{}),
		updates:    make(chan struct{}, 1),
		statusWake: make(chan struct{}, 1),
		renewCheck: defaultRenewCheck,
	}
	if err := a.loadCache(); err != nil && !errors.Is(err, os.ErrNotExist) {
		log.Warn("ignoring cached desired state", "err", err)
	}
	return a, nil
}

// NodeID returns the node's ID.
func (a *Agent) NodeID() string { return a.id.NodeID }

// Current returns the newest accepted desired state, or nil if there is none.
func (a *Agent) Current() *agentv1.DesiredState {
	a.stateMu.RLock()
	defer a.stateMu.RUnlock()
	return a.current
}

// Changed returns a channel that is closed when a newer desired state is
// accepted.
func (a *Agent) Changed() <-chan struct{} {
	a.stateMu.RLock()
	defer a.stateMu.RUnlock()
	return a.changed
}

// Updates receives a signal whenever a newer desired state is accepted. It
// has one consumer: the reconcile loop.
func (a *Agent) Updates() <-chan struct{} { return a.updates }

// SetStatus records the latest reconcile status. It is sent to the control
// plane when it differs from what was last sent.
func (a *Agent) SetStatus(st *agentv1.ReportStatusRequest) {
	a.statusMu.Lock()
	a.status = st
	a.statusMu.Unlock()
	signal(a.statusWake)
}

func (a *Agent) latestStatus() *agentv1.ReportStatusRequest {
	a.statusMu.Lock()
	defer a.statusMu.Unlock()
	return a.status
}

func signal(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

// Run connects to the control plane and receives desired state until ctx is
// done, reconnecting with backoff when the connection drops. It returns nil
// when ctx is done, and ErrRejected if the control plane refuses the node.
func (a *Agent) Run(ctx context.Context) error {
	backoff := minBackoff
	var lost time.Time // when a connection that worked last ended
	for {
		received, err := a.session(ctx)
		if ctx.Err() != nil {
			return nil
		}
		if code := status.Code(err); code == codes.Unauthenticated || code == codes.PermissionDenied {
			a.log.Error("control plane rejected this node", "err", err)
			return ErrRejected
		}
		if received {
			backoff, lost = minBackoff, time.Now()
		}
		// Full jitter, so many nodes don't reconnect in step after an outage.
		wait := rand.N(backoff) + time.Millisecond
		a.log.Warn("lost connection to control plane; retrying", "err", err, "retry_in", wait.Round(time.Millisecond))
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(wait):
		}
		backoff = nextBackoff(backoff, time.Since(lost))
	}
}

// nextBackoff doubles the wait between tries up to maxBackoff, or up to
// fastBackoff while a connection that worked was lost less than
// fastRetryFor ago.
func nextBackoff(backoff, sinceLost time.Duration) time.Duration {
	limit := maxBackoff
	if sinceLost < fastRetryFor {
		limit = fastBackoff
	}
	return min(backoff*2, limit)
}

// session holds one connection open until it fails. It reports whether any
// state arrived, so Run can reset its backoff.
func (a *Agent) session(ctx context.Context) (received bool, err error) {
	conn, err := dial(a.id.Server, a.tlsConfig())
	if err != nil {
		return false, err
	}
	defer conn.Close()
	client := agentv1.NewAgentServiceClient(conn)
	a.setClient(client)
	defer a.setClient(nil)

	expired := a.certExpired()
	switch err := a.renewIfDue(ctx, client); {
	case err != nil && expired:
		return false, fmt.Errorf("renew the expired node certificate: %w", err)
	case err != nil:
		// Keep going on the current certificate; it is tried again.
		a.log.Warn("certificate renewal failed", "err", err)
	case expired:
		return false, errRenewed
	}

	var known uint64
	if cur := a.Current(); cur != nil {
		known = cur.GetGeneration()
	}
	stream, err := client.WatchDesiredState(ctx, &agentv1.WatchDesiredStateRequest{
		KnownGeneration: known,
		Info:            a.info,
		PreDeploy:       true,
		CronHold:        true,
		EdgeRules:       true,
		Files:           true,
		Reservations:    true,
		Moves:           true,
		RegistryLogins:  true,
		Sleep:           true,
		Entrypoint:      true,
		Once:            true,
		Paths:           true,
		Container:       true,
		Tunnel:          true,
		Restic:          true,
		DatabaseCopies:  true,
		StopFirst:       true,
		Sites:           true,
		Traces:          true,
		Restarts:        true,
		Dashboard:       a.Dashboard,
		MaxStateBytes:   maxStateBytes,
	})
	if err != nil {
		return false, err
	}
	a.log.Info("connected to control plane", "server", a.id.Server, "known_generation", known)

	reportCtx, stopReports := context.WithCancel(ctx)
	defer stopReports()
	go a.reportStatus(reportCtx, client)
	go a.serveRequests(reportCtx, client)
	go a.keepRenewed(reportCtx, client)

	for {
		msg, err := stream.Recv()
		if err != nil {
			if !received && status.Code(err) == codes.Unauthenticated && a.renew(ctx, client) == nil {
				// By slipd's clock it had expired, though not by this one.
				return false, errRenewed
			}
			return received, err
		}
		if err := a.accept(msg.GetState()); err != nil {
			// A document that fails checks means something is wrong upstream.
			// Drop the connection rather than act on it.
			return received, fmt.Errorf("refused desired state: %w", err)
		}
		received = true
	}
}

// serveRequests answers slipd's requests until ctx ends or the stream drops;
// the next session opens it again.
func (a *Agent) serveRequests(ctx context.Context, client agentv1.AgentServiceClient) {
	stream, err := client.WatchRequests(ctx, &agentv1.WatchRequestsRequest{})
	if err != nil {
		a.log.Warn("watch requests", "err", err)
		return
	}
	for {
		req, err := stream.Recv()
		if err != nil {
			if ctx.Err() == nil && status.Code(err) != codes.Unimplemented {
				a.log.Warn("request stream ended", "err", err)
			}
			return
		}
		go func() {
			reply := &agentv1.ReplyRequest{Error: "the node does not take this request"}
			if a.OnRequest != nil {
				reply = a.OnRequest(ctx, req)
			}
			reply.Id = req.GetId()
			rctx, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			if _, err := client.Reply(rctx, reply); err != nil {
				a.log.Warn("reply to request", "err", err)
			}
		}()
	}
}

func (a *Agent) setClient(c agentv1.AgentServiceClient) {
	a.clientMu.Lock()
	defer a.clientMu.Unlock()
	a.client = c
}

// ErrNotConnected is returned by calls that need the control plane while
// the agent is not connected to it.
var ErrNotConnected = errors.New("not connected to the control plane")

// BuildSecrets asks the control plane for a build's git token and
// variables. They are never cached.
func (a *Agent) BuildSecrets(ctx context.Context, workload string, number uint64) (*agentv1.GetBuildSecretsResponse, error) {
	a.clientMu.Lock()
	client := a.client
	a.clientMu.Unlock()
	if client == nil {
		return nil, ErrNotConnected
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return client.GetBuildSecrets(ctx, &agentv1.GetBuildSecretsRequest{Workload: workload, Number: number})
}

// BuildSource writes the source uploaded for a build to w, as the control
// plane streams it.
func (a *Agent) BuildSource(ctx context.Context, workload string, number uint64, w io.Writer) error {
	a.clientMu.Lock()
	client := a.client
	a.clientMu.Unlock()
	if client == nil {
		return ErrNotConnected
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	stream, err := client.GetBuildSource(ctx, &agentv1.GetBuildSourceRequest{Workload: workload, Number: number})
	if err != nil {
		return err
	}
	for {
		resp, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if _, err := w.Write(resp.GetChunk()); err != nil {
			return err
		}
	}
}

// AgentBinary downloads the slip-agent binary of a release from the
// control plane into w.
func (a *Agent) AgentBinary(ctx context.Context, version, arch string, w io.Writer) error {
	a.clientMu.Lock()
	client := a.client
	a.clientMu.Unlock()
	if client == nil {
		return ErrNotConnected
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	stream, err := client.GetAgentBinary(ctx, &agentv1.GetAgentBinaryRequest{Version: version, Arch: arch})
	if err != nil {
		return err
	}
	for {
		resp, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if _, err := w.Write(resp.GetChunk()); err != nil {
			return err
		}
	}
}

// SendMetrics sends metrics samples to the control plane.
func (a *Agent) SendMetrics(ctx context.Context, req *agentv1.ReportMetricsRequest) error {
	a.clientMu.Lock()
	client := a.client
	a.clientMu.Unlock()
	if client == nil {
		return ErrNotConnected
	}
	req.SentAt = timestamppb.Now()
	_, err := client.ReportMetrics(ctx, req)
	return err
}

// Connected reports whether slipd can be asked.
func (a *Agent) Connected() bool {
	a.clientMu.Lock()
	defer a.clientMu.Unlock()
	return a.client != nil
}

// BackupFiles returns where a point-in-time restore downloads its base
// backup from, and the log segments it replays.
func (a *Agent) BackupFiles(ctx context.Context, workload string, number uint64) (string, []*agentv1.WALFile, error) {
	a.clientMu.Lock()
	client := a.client
	a.clientMu.Unlock()
	if client == nil {
		return "", nil, ErrNotConnected
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	resp, err := client.GetBackupURL(ctx, &agentv1.GetBackupURLRequest{Workload: workload, Number: number, EveryDatabase: true})
	if err != nil {
		return "", nil, err
	}
	return resp.GetUrl(), resp.GetWal(), nil
}

// ShipWAL calls slipd's ShipWAL, for the log shipper.
func (a *Agent) ShipWAL(ctx context.Context, req *agentv1.ShipWALRequest) (*agentv1.ShipWALResponse, error) {
	a.clientMu.Lock()
	client := a.client
	a.clientMu.Unlock()
	if client == nil {
		return nil, ErrNotConnected
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return client.ShipWAL(ctx, req)
}

// BackupURL asks the control plane where a restore downloads from. The URL is
// never cached.
func (a *Agent) BackupURL(ctx context.Context, workload string, number uint64) (string, error) {
	resp, err := a.BackupUpload(ctx, workload, number, 0)
	return resp.GetUrl(), err
}

// BackupUpload asks the control plane where a backup of size bytes uploads to:
// one URL, or one for each of its parts. They are never cached.
func (a *Agent) BackupUpload(ctx context.Context, workload string, number uint64, size int64) (*agentv1.GetBackupURLResponse, error) {
	a.clientMu.Lock()
	client := a.client
	a.clientMu.Unlock()
	if client == nil {
		return nil, ErrNotConnected
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	return client.GetBackupURL(ctx, &agentv1.GetBackupURLRequest{Workload: workload, Number: number, Size: uint64(size), EveryDatabase: true})
}

// ResticJob asks the control plane what a restic backup or restore needs,
// such as its repository's password. It is never cached.
func (a *Agent) ResticJob(ctx context.Context, req *agentv1.ResticJobRequest) (*agentv1.ResticJobResponse, error) {
	client, err := a.connected()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return client.ResticJob(ctx, req)
}

// BackupObject asks the control plane about one object of a backup
// repository.
func (a *Agent) BackupObject(ctx context.Context, req *agentv1.BackupObjectRequest) (*agentv1.BackupObjectResponse, error) {
	client, err := a.connected()
	if err != nil {
		return nil, err
	}
	// A list of a large repository takes a while, and is large.
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	return client.BackupObject(ctx, req, grpc.MaxCallRecvMsgSize(64<<20))
}

// SendDump opens the stream a download's archive goes to slipd on.
func (a *Agent) SendDump(ctx context.Context) (agentv1.AgentService_SendDumpClient, error) {
	client, err := a.connected()
	if err != nil {
		return nil, err
	}
	return client.SendDump(ctx)
}

func (a *Agent) connected() (agentv1.AgentServiceClient, error) {
	a.clientMu.Lock()
	defer a.clientMu.Unlock()
	if a.client == nil {
		return nil, ErrNotConnected
	}
	return a.client, nil
}

// accept verifies a signed document, caches it and makes it current.
func (a *Agent) accept(signed *agentv1.SignedDesiredState) error {
	ds, err := a.verify(signed)
	if err != nil {
		return err
	}
	raw, err := proto.Marshal(signed)
	if err != nil {
		return err
	}

	a.stateMu.Lock()
	defer a.stateMu.Unlock()
	if a.current != nil && ds.GetGeneration() < a.current.GetGeneration() {
		return fmt.Errorf("generation %d is older than %d", ds.GetGeneration(), a.current.GetGeneration())
	}
	if err := fileutil.WriteAtomic(filepath.Join(a.dataDir, stateCacheFile), raw, 0o600); err != nil {
		return fmt.Errorf("cache desired state: %w", err)
	}
	a.current = ds
	if at := ds.GetIssuedAt(); at != nil {
		a.toldAt, a.toldHere = at.AsTime(), time.Now()
	}
	close(a.changed)
	a.changed = make(chan struct{})
	signal(a.updates)
	a.log.Info("desired state accepted", "generation", ds.GetGeneration())
	return nil
}

// Now is the time by slipd's clock, going by when it signed the newest state
// that arrived, or this server's own before one has. What slipd plans, such as
// when a cron run may start, goes by slipd's clock, and a server's own may be
// wrong, or be put right meanwhile.
func (a *Agent) Now() time.Time {
	a.stateMu.RLock()
	defer a.stateMu.RUnlock()
	if a.toldAt.IsZero() {
		return time.Now()
	}
	return a.toldAt.Add(time.Since(a.toldHere))
}

// reportStatus sends each new status to the control plane for as long as the
// session lasts. A failed send is retried after a short wait.
func (a *Agent) reportStatus(ctx context.Context, client agentv1.AgentServiceClient) {
	var sent *agentv1.ReportStatusRequest
	failed := 0
	for {
		var retryC <-chan time.Time
		if st := a.latestStatus(); st != nil && !proto.Equal(st, sent) {
			if _, err := client.ReportStatus(ctx, fitReport(st, maxReportBytes)); err != nil {
				if ctx.Err() != nil {
					return
				}
				// slipd may only be busy; but while it takes no reports, no
				// deploy, build or backup here ends.
				if failed++; failed%reportTries == 0 {
					a.log.Warn("the control plane does not take this server's status reports", "tries", failed, "err", err)
				} else {
					a.log.Debug("status report failed", "err", err)
				}
				retryC = time.After(reportRetry)
			} else {
				if failed >= reportTries {
					a.log.Info("the control plane takes status reports again", "tries", failed)
				}
				sent, failed = st, 0
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-a.statusWake:
		case <-retryC:
		}
	}
}

func (a *Agent) verify(signed *agentv1.SignedDesiredState) (*agentv1.DesiredState, error) {
	ds, err := desiredstate.Verify(a.id.StateKey, signed)
	if err != nil {
		return nil, err
	}
	if ds.GetNodeId() != a.id.NodeID {
		return nil, fmt.Errorf("document is for node %q, not %q", ds.GetNodeId(), a.id.NodeID)
	}
	return ds, nil
}

func (a *Agent) loadCache() error {
	raw, err := os.ReadFile(filepath.Join(a.dataDir, stateCacheFile))
	if err != nil {
		return err
	}
	var signed agentv1.SignedDesiredState
	if err := proto.Unmarshal(raw, &signed); err != nil {
		return err
	}
	ds, err := a.verify(&signed)
	if err != nil {
		return err
	}
	a.current = ds
	a.log.Info("loaded cached desired state", "generation", ds.GetGeneration())
	return nil
}

// tlsConfig trusts only a server certificate from the cluster CA, and
// presents whatever node certificate is current, so a renewal takes effect on
// the next connection.
func (a *Agent) tlsConfig() *tls.Config {
	return &tls.Config{
		MinVersion:         tls.VersionTLS13,
		InsecureSkipVerify: true, // replaced by VerifyConnection below
		VerifyConnection: func(cs tls.ConnectionState) error {
			return pki.VerifyServer(a.id.CA, cs.PeerCertificates, time.Now())
		},
		GetClientCertificate: func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
			a.certMu.RLock()
			defer a.certMu.RUnlock()
			cert := a.id.Cert
			return &cert, nil
		},
	}
}

func (a *Agent) certExpires() time.Time {
	a.certMu.RLock()
	defer a.certMu.RUnlock()
	return a.id.Cert.Leaf.NotAfter
}

func (a *Agent) certExpired() bool { return time.Now().After(a.certExpires()) }

// keepRenewed renews the certificate when it is due while a session lasts,
// which can be longer than a certificate does. slipd ends the connection in
// time for the new one to be used.
func (a *Agent) keepRenewed(ctx context.Context, client agentv1.AgentServiceClient) {
	t := time.NewTicker(a.renewCheck)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if err := a.renewIfDue(ctx, client); err != nil && ctx.Err() == nil {
			a.log.Warn("certificate renewal failed", "err", err, "expires_at", a.certExpires())
		}
	}
}

func (a *Agent) renewIfDue(ctx context.Context, client agentv1.AgentServiceClient) error {
	if time.Until(a.certExpires()) > renewBefore {
		return nil
	}
	return a.renew(ctx, client)
}

func (a *Agent) renew(ctx context.Context, client agentv1.AgentServiceClient) error {
	key, csr, err := pki.NewNodeKey()
	if err != nil {
		return err
	}
	resp, err := client.RenewCertificate(ctx, &agentv1.RenewCertificateRequest{CsrDer: csr})
	if err != nil {
		return err
	}
	cert, err := nodeCert(resp.GetCertificateDer(), key, a.id.CA, a.id.NodeID)
	if err != nil {
		return err
	}
	if err := saveCert(a.dataDir, cert); err != nil {
		return err
	}
	a.certMu.Lock()
	a.id.Cert = cert
	a.certMu.Unlock()
	a.log.Info("node certificate renewed", "expires_at", cert.Leaf.NotAfter)
	return nil
}

// RegistryCertificate asks the control plane to sign the certificate of this
// node's image registry. See docs/adr/0017-registry.md.
func (a *Agent) RegistryCertificate(ctx context.Context, csrDER []byte) ([]byte, error) {
	a.clientMu.Lock()
	client := a.client
	a.clientMu.Unlock()
	if client == nil {
		return nil, ErrNotConnected
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	resp, err := client.IssueRegistryCertificate(ctx, &agentv1.IssueRegistryCertificateRequest{CsrDer: csrDER})
	if err != nil {
		return nil, err
	}
	return resp.GetCertificateDer(), nil
}

// TLSFiles returns the cluster CA and the node's current certificate and
// key, as PEM, for Docker to reach the registries with.
func (a *Agent) TLSFiles() (caPEM, certPEM, keyPEM []byte, err error) {
	a.certMu.RLock()
	cert := a.id.Cert
	a.certMu.RUnlock()
	signer, ok := cert.PrivateKey.(crypto.Signer)
	if !ok || cert.Leaf == nil {
		return nil, nil, nil, errors.New("the node certificate has no usable key")
	}
	keyPEM, err = pki.EncodePrivateKeyPEM(signer)
	if err != nil {
		return nil, nil, nil, err
	}
	return pki.EncodeCertPEM(a.id.CA), pki.EncodeCertPEM(cert.Leaf), keyPEM, nil
}

// ExchangeUptime sends uptime check results to the control plane and
// returns the checks this node should run (docs/adr/0041-uptime.md).
func (a *Agent) ExchangeUptime(ctx context.Context, results []uptime.Result) ([]uptime.Check, error) {
	a.clientMu.Lock()
	client := a.client
	a.clientMu.Unlock()
	if client == nil {
		return nil, ErrNotConnected
	}
	req := &agentv1.UptimeRequest{}
	for _, r := range results {
		pr := &agentv1.UptimeResult{CheckId: r.CheckID, Time: r.At.Unix(), Ok: r.OK, StatusCode: uint32(max(r.StatusCode, 0)),
			LatencyMs: uint32(max(r.LatencyMS, 0)), Error: r.Error}
		if !r.CertExpires.IsZero() {
			pr.CertExpires = r.CertExpires.Unix()
		}
		req.Results = append(req.Results, pr)
	}
	resp, err := client.Uptime(ctx, req)
	if err != nil {
		return nil, err
	}
	var checks []uptime.Check
	for _, c := range resp.GetChecks() {
		checks = append(checks, uptime.Check{ID: c.GetId(), Kind: c.GetKind(), Target: c.GetTarget(), ExpectedStatus: int(c.GetExpectedStatus()),
			Keyword: c.GetKeyword(), Interval: int(c.GetIntervalSeconds()), Timeout: int(c.GetTimeoutSeconds())})
	}
	return checks, nil
}
