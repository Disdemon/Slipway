package controlplane

import (
	"context"
	"crypto/ed25519"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"io"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"time"
	"unicode"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/desiredstate"
	"github.com/Disdemon/DokForge/internal/imageauth"
	"github.com/Disdemon/DokForge/internal/jointoken"
	"github.com/Disdemon/DokForge/internal/pki"
	"github.com/Disdemon/DokForge/internal/state"
)

// Keepalive settings shared with the agent: a dead link is noticed within
// about 40 seconds.
const (
	KeepaliveTime    = 30 * time.Second
	KeepaliveTimeout = 10 * time.Second
)

const (
	// certReconnect is how long before its certificate expires a connection
	// is ended, for the agent to come back with the one it has renewed by
	// then, and certReconnectWait how long it gets for that at least.
	certReconnect     = 30 * 24 * time.Hour
	certReconnectWait = 24 * time.Hour
)

// NewGRPCServer returns a gRPC server for the agent endpoint, with TLS,
// authentication and keepalives configured.
func (cp *ControlPlane) NewGRPCServer() *grpc.Server {
	srv := grpc.NewServer(
		grpc.Creds(credentials.NewTLS(cp.TLSConfig())),
		grpc.ChainUnaryInterceptor(cp.unaryPanics, cp.unaryAuth),
		grpc.ChainStreamInterceptor(cp.streamPanics, cp.streamAuth),
		grpc.KeepaliveParams(keepalive.ServerParameters{Time: KeepaliveTime, Timeout: KeepaliveTimeout}),
		grpc.KeepaliveEnforcementPolicy(keepalive.EnforcementPolicy{MinTime: KeepaliveTime / 2, PermitWithoutStream: true}),
	)
	agentv1.RegisterAgentServiceServer(srv, &agentService{cp: cp})
	return srv
}

type nodeIDKey struct{}

func nodeIDFrom(ctx context.Context) string {
	id, _ := ctx.Value(nodeIDKey{}).(string)
	return id
}

// authenticate requires a verified node certificate for every method except
// Enroll, and checks that the node it names still exists.
func (cp *ControlPlane) authenticate(ctx context.Context, method string) (context.Context, error) {
	if method == agentv1.AgentService_Enroll_FullMethodName {
		return ctx, nil
	}
	cert := nodeCertificate(ctx)
	if cert == nil {
		return nil, status.Error(codes.Unauthenticated, "a node certificate is required")
	}
	// Check again at the current time: a connection can outlive the
	// certificate it was opened with.
	nodeID, expired, err := pki.VerifyNodeLate(cp.ca.Cert, cert, cp.now(), pki.NodeCertGrace)
	if err != nil {
		return nil, status.Error(codes.Unauthenticated, "node certificate is not valid")
	}
	if expired && method != agentv1.AgentService_RenewCertificate_FullMethodName {
		return nil, status.Error(codes.Unauthenticated, "node certificate has expired")
	}
	if _, err := cp.store.GetNode(ctx, nodeID); err != nil {
		if errors.Is(err, state.ErrNotFound) {
			return nil, status.Error(codes.PermissionDenied, "node is not enrolled")
		}
		return nil, status.Error(codes.Internal, "look up node")
	}
	if expired {
		// The node is still a member, and only it has the key. But an old
		// copy of its files must not do: once it has used a newer
		// certificate, those before it are worth nothing.
		newest, err := cp.store.NodeCertificateExpiry(ctx, nodeID)
		if err != nil {
			return nil, status.Error(codes.Internal, "look up node")
		}
		if cert.NotAfter.Before(newest) {
			cp.log.Warn("a server's old certificate was refused", "node_id", nodeID, "expired_at", cert.NotAfter)
			return nil, status.Error(codes.Unauthenticated, "node certificate has expired, and the server has a newer one")
		}
	}
	return context.WithValue(ctx, nodeIDKey{}, nodeID), nil
}

// nodeCertificate is the certificate the caller connected with, or nil. TLS has
// checked that the caller holds its key.
func nodeCertificate(ctx context.Context) *x509.Certificate {
	p, ok := peer.FromContext(ctx)
	if !ok {
		return nil
	}
	info, ok := p.AuthInfo.(credentials.TLSInfo)
	if !ok || len(info.State.PeerCertificates) == 0 {
		return nil
	}
	return info.State.PeerCertificates[0]
}

// untilReconnect is how long a connection made with a certificate may last.
func untilReconnect(cert *x509.Certificate, now time.Time) time.Duration {
	left := cert.NotAfter.Sub(now)
	return max(left-certReconnect, min(certReconnectWait, left/2))
}

func (cp *ControlPlane) unaryAuth(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
	ctx, err := cp.authenticate(ctx, info.FullMethod)
	if err != nil {
		return nil, err
	}
	return handler(ctx, req)
}

func (cp *ControlPlane) streamAuth(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
	ctx, err := cp.authenticate(ss.Context(), info.FullMethod)
	if err != nil {
		return err
	}
	return handler(srv, &contextStream{ServerStream: ss, ctx: ctx})
}

type contextStream struct {
	grpc.ServerStream
	ctx context.Context
}

func (s *contextStream) Context() context.Context { return s.ctx }

type agentService struct {
	agentv1.UnimplementedAgentServiceServer
	cp *ControlPlane
}

func (s *agentService) Enroll(ctx context.Context, req *agentv1.EnrollRequest) (*agentv1.EnrollResponse, error) {
	cp := s.cp
	tok, err := jointoken.Parse(req.GetToken())
	if err != nil {
		return nil, status.Error(codes.Unauthenticated, "join token rejected")
	}
	if tok.CAFingerprint != cp.ca.Fingerprint() {
		return nil, status.Error(codes.Unauthenticated, "join token is for a different cluster")
	}

	nodeID, err := newNodeID()
	if err != nil {
		return nil, status.Error(codes.Internal, "generate node ID")
	}
	now := cp.now()
	cert, err := cp.ca.SignNodeCSR(req.GetCsrDer(), nodeID, now)
	if err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "certificate request: %v", err)
	}

	info := cleanInfo(req.GetInfo())
	node := state.Node{
		ID:           nodeID,
		Hostname:     info.Hostname,
		OS:           info.OS,
		Arch:         info.Arch,
		AgentVersion: info.AgentVersion,
		EnrolledAt:   now,
		Generation:   1,
	}
	change, err := cp.store.EnrollNode(ctx, tok.ID, tok.Secret, now, node)
	if err == nil {
		defer cp.emitNode(EventNode, node.ID)
	}
	if err != nil {
		if errors.Is(err, state.ErrTokenRejected) {
			cp.log.Warn("enrollment refused", "token_id", tok.ID, "hostname", info.Hostname)
			return nil, status.Error(codes.Unauthenticated, "join token rejected")
		}
		cp.log.Error("enroll node", "err", err)
		return nil, status.Error(codes.Internal, "store node")
	}
	cp.notify(change)
	cp.log.Info("node enrolled", "node_id", nodeID, "hostname", info.Hostname, "token_id", tok.ID,
		"services_placed", len(change.Nodes) > 0)

	return &agentv1.EnrollResponse{
		NodeId:                nodeID,
		CertificateDer:        cert.Raw,
		CaCertificateDer:      cp.ca.Cert.Raw,
		StateSigningPublicKey: cp.signingKey.Public().(ed25519.PublicKey),
	}, nil
}

func (s *agentService) RenewCertificate(ctx context.Context, req *agentv1.RenewCertificateRequest) (*agentv1.RenewCertificateResponse, error) {
	nodeID := nodeIDFrom(ctx)
	cert, err := s.cp.ca.SignNodeCSR(req.GetCsrDer(), nodeID, s.cp.now())
	if err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "certificate request: %v", err)
	}
	s.cp.log.Info("node certificate renewed", "node_id", nodeID, "expires_at", cert.NotAfter)
	return &agentv1.RenewCertificateResponse{CertificateDer: cert.Raw}, nil
}

// IssueRegistryCertificate signs the certificate of a builder's registry for
// the builder's mesh address. See docs/adr/0017-registry.md.
func (s *agentService) IssueRegistryCertificate(ctx context.Context, req *agentv1.IssueRegistryCertificateRequest) (*agentv1.IssueRegistryCertificateResponse, error) {
	nodeID := nodeIDFrom(ctx)
	node, _, err := s.cp.store.NodeServices(ctx, nodeID)
	if errors.Is(err, state.ErrNotFound) {
		return nil, status.Error(codes.PermissionDenied, "node has been removed")
	}
	if err != nil {
		return nil, status.Error(codes.Internal, "look up node")
	}
	if node.Builder == nil {
		return nil, status.Error(codes.FailedPrecondition, "this server is not a builder")
	}
	view, bumped, err := s.cp.store.NodeMesh(ctx, nodeID)
	if err != nil {
		return nil, status.Error(codes.Internal, "look up the mesh")
	}
	for _, id := range bumped {
		s.cp.hub.notify(id)
	}
	if view.Self.Index < 0 {
		return nil, status.Error(codes.FailedPrecondition, "this server is not on the mesh")
	}
	addr := s.cp.mesh.NodeAddress(view.Self.Index)
	cert, err := s.cp.ca.SignRegistryCSR(req.GetCsrDer(), nodeID, net.ParseIP(addr), s.cp.now())
	if err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "certificate request: %v", err)
	}
	s.cp.log.Info("registry certificate issued", "node_id", nodeID, "address", addr, "expires_at", cert.NotAfter)
	return &agentv1.IssueRegistryCertificateResponse{CertificateDer: cert.Raw}, nil
}

func (s *agentService) WatchDesiredState(req *agentv1.WatchDesiredStateRequest, stream grpc.ServerStreamingServer[agentv1.WatchDesiredStateResponse]) error {
	cp := s.cp
	ctx := stream.Context()
	nodeID := nodeIDFrom(ctx)

	if req.GetInfo() != nil {
		if err := cp.store.UpdateNodeInfo(ctx, nodeID, cleanInfo(req.GetInfo())); err != nil {
			cp.log.Warn("update node info", "node_id", nodeID, "err", err)
		}
		cp.meshInfo(ctx, nodeID, cleanMeshInfo(req.GetInfo()))
	}

	// Subscribe before the first read so a change between the read and the
	// wait is not missed.
	sub := cp.hub.subscribe(nodeID, cp.now(), req.GetPreDeploy(), req.GetCronHold(), req.GetEdgeRules(), req.GetFiles(), req.GetReservations(), req.GetMoves(), req.GetSleep(), req.GetRegistryLogins(), req.GetEntrypoint(), req.GetOnce())
	cp.hub.servesPaths(nodeID, req.GetPaths())
	cp.hub.appliesContainer(nodeID, req.GetContainer())
	cp.hub.runsTunnel(nodeID, req.GetTunnel())
	cp.hub.runsCopies(nodeID, req.GetDatabaseCopies())
	cp.hub.stopsFirst(nodeID, req.GetStopFirst())
	cp.hub.restarts(nodeID, req.GetRestarts())
	cp.hub.servesSites(nodeID, req.GetSites())
	cp.hub.recordsTraces(nodeID, req.GetTraces())
	if err := cp.store.SetNodeRestic(ctx, nodeID, req.GetRestic()); err != nil {
		cp.log.Warn("record how a node backs up volumes", "node_id", nodeID, "err", err)
	}
	var reconnect <-chan time.Time
	if cert := nodeCertificate(ctx); cert != nil {
		if err := cp.store.UseNodeCertificate(ctx, nodeID, cert.NotAfter); err != nil {
			cp.log.Warn("record a node's certificate", "node_id", nodeID, "err", err)
		}
		t := time.NewTimer(untilReconnect(cert, cp.now()))
		defer t.Stop()
		reconnect = t.C
	}
	// Only the agent on dokd's own machine serves the dashboard. Were
	// another one believed, it could have the domain led to itself.
	dashboard := ""
	if fromHere(ctx) {
		dashboard = strings.ToLower(clean(req.GetDashboard()))
	}
	if err := cp.store.SetNodeDashboard(ctx, nodeID, dashboard); err != nil {
		cp.log.Warn("update where the dashboard is", "node_id", nodeID, "err", err)
	}
	cp.emitNode(EventNode, nodeID)
	defer func() {
		cp.hub.unsubscribe(sub, cp.now())
		cp.emitNode(EventNode, nodeID)
	}()
	cp.log.Info("node connected", "node_id", nodeID)
	defer cp.log.Info("node disconnected", "node_id", nodeID)

	known := req.GetKnownGeneration()
	for {
		node, services, err := cp.store.NodeServices(ctx, nodeID)
		if errors.Is(err, state.ErrNotFound) {
			return status.Error(codes.PermissionDenied, "node has been removed")
		}
		if err != nil {
			return status.Error(codes.Internal, "look up node")
		}
		if cp.refuseOldAgents(ctx, services) {
			continue // read what the failed deploys rolled back to
		}
		var builds []state.BuildJob
		if node.Builder != nil {
			if builds, err = cp.store.ActiveBuilds(ctx, nodeID); err != nil {
				return status.Error(codes.Internal, "look up builds")
			}
		}
		backups, err := cp.store.ActiveBackups(ctx, nodeID)
		if err != nil {
			return status.Error(codes.Internal, "look up backups")
		}
		crons, err := cp.store.ActiveCronRuns(ctx, nodeID)
		if err != nil {
			return status.Error(codes.Internal, "look up cron runs")
		}
		if node.Generation > known {
			doc, services := cp.placedState(ctx, node, services, builds, backups)
			doc.CronRuns = cp.cronState(ctx, services, crons)
			if doc.StatusDomains, err = cp.dokforgeDomains(ctx); err != nil {
				return status.Error(codes.Internal, "look up status pages")
			}
			passing, err := cp.moveState(ctx, doc, services)
			if err != nil {
				cp.log.Error("move state", "node_id", nodeID, "err", err)
				return status.Error(codes.Internal, "look up moves")
			}
			if err := cp.pathState(ctx, doc, services, passing); err != nil {
				cp.log.Error("path state", "node_id", nodeID, "err", err)
				return status.Error(codes.Internal, "look up who answers the domains' paths")
			}
			drainRoutes(doc, services)
			if err := cp.meshState(ctx, doc, services, passing); err != nil {
				cp.log.Error("mesh state", "node_id", nodeID, "err", err)
				return status.Error(codes.Internal, "look up the mesh")
			}
			if err := cp.imageState(ctx, doc, services); err != nil {
				cp.log.Error("image state", "node_id", nodeID, "err", err)
				return status.Error(codes.Internal, "look up deployed images")
			}
			if err := cp.loginState(ctx, doc); err != nil {
				cp.log.Error("registry sign-ins", "node_id", nodeID, "err", err)
				return status.Error(codes.Internal, "look up registry sign-ins")
			}
			if err := cp.certificateState(ctx, doc); err != nil {
				cp.log.Error("certificate state", "node_id", nodeID, "err", err)
				return status.Error(codes.Internal, "look up certificates")
			}
			if err := cp.tunnelState(ctx, doc); err != nil {
				cp.log.Error("tunnel state", "node_id", nodeID, "err", err)
				return status.Error(codes.Internal, "look up tunnels")
			}
			// Logs never hold up what a node runs.
			if err := cp.logState(ctx, doc, node, services); err != nil {
				cp.log.Warn("log settings are not sent to the server", "node_id", nodeID, "err", err)
			}
			limit := stateLimit(req)
			if proto.Size(doc) > limit && doc.GetImages() != nil {
				// It then deletes fewer old images, which can wait.
				doc.Images.Known = nil
			}
			if size := proto.Size(doc); size > limit {
				if cp.refuseTooLarge(ctx, nodeID, services, size, limit) {
					continue
				}
				// The agent would drop the connection, again and again. This
				// way it still reports, and can be updated.
				cp.log.Error("the settings of a server's services are too large to send; it gets no changes until they are smaller",
					"node_id", nodeID, "bytes", size, "limit", limit)
				if cp.troubles.setLarge(nodeID, int64(size)) {
					cp.emitNode(EventNode, nodeID)
				}
			} else {
				if cp.troubles.setLarge(nodeID, 0) {
					cp.emitNode(EventNode, nodeID)
				}
				doc.IssuedAt = timestamppb.New(cp.now())
				signed, err := desiredstate.Sign(cp.signingKey, doc)
				if err != nil {
					return status.Error(codes.Internal, "sign desired state")
				}
				if err := stream.Send(&agentv1.WatchDesiredStateResponse{State: signed}); err != nil {
					return err
				}
			}
			known = node.Generation
		}

		select {
		case <-ctx.Done():
			return status.FromContextError(ctx.Err()).Err()
		case <-sub.wake:
		case <-reconnect:
			return status.Error(codes.Unavailable, "the certificate this connection was made with expires soon; connect again")
		}
	}
}

func (s *agentService) ReportStatus(ctx context.Context, req *agentv1.ReportStatusRequest) (*agentv1.ReportStatusResponse, error) {
	const maxWorkloads = 1000
	if len(req.GetWorkloads()) > maxWorkloads {
		return nil, status.Error(codes.InvalidArgument, "too many workloads in report")
	}
	for _, w := range req.GetWorkloads() {
		w.Name = clean(w.GetName())
		w.ContainerId = clean(w.GetContainerId())
		w.Message = cleanMessage(w.GetMessage())
		w.SpecHash = clean(w.GetSpecHash())
	}
	if p := req.GetProxy(); p != nil {
		p.Message = cleanMessage(p.GetMessage())
		p.TunnelMessage = cleanMessage(p.GetTunnelMessage())
		cleanBeside(p.GetBeside())
	}
	for _, w := range req.GetWorkloads() {
		if a, err := netip.ParseAddr(w.GetAddress()); err != nil || !a.Is4() {
			w.Address = ""
		}
		w.FailedSpecHash = clean(w.GetFailedSpecHash())
		w.FailedMessage = cleanMessage(w.GetFailedMessage())
		w.FailedOutput = state.TrimOutput(cleanLog(w.GetFailedOutput()))
		if t := w.GetTrouble(); t != nil {
			t.UnansweredError = cleanMessage(t.GetUnansweredError())
		}
		cleanCopy(w.GetCopy())
		if p := w.GetPreDeploy(); p != nil {
			p.Message = cleanMessage(p.GetMessage())
			p.Output = state.TrimOutput(cleanLog(p.GetOutput()))
		}
	}
	// What is over is left out, not the whole report refused: then nothing
	// in it would settle, and the next one would be no shorter.
	nodeID := nodeIDFrom(ctx)
	req.Builds = atMost(s.cp, nodeID, "builds", req.GetBuilds())
	req.Backups = atMost(s.cp, nodeID, "backups", req.GetBackups())
	req.CronRuns = atMost(s.cp, nodeID, "cron runs", req.GetCronRuns())
	req.Moves = atMost(s.cp, nodeID, "moves", req.GetMoves())
	for _, b := range req.GetBuilds() {
		b.Workload = clean(b.GetWorkload())
		b.Message = cleanMessage(b.GetMessage())
		b.LogTail = cleanLog(b.GetLogTail())
	}
	for _, b := range req.GetBackups() {
		b.Workload = clean(b.GetWorkload())
		b.Message = cleanMessage(b.GetMessage())
		if !objectName.MatchString(b.GetSnapshot()) {
			b.Snapshot = ""
		}
	}
	for _, c := range req.GetCronRuns() {
		c.JobId = clean(c.GetJobId())
		c.Message = cleanMessage(c.GetMessage())
		c.Output = state.TrimOutput(cleanLog(c.GetOutput()))
	}
	for _, m := range req.GetMoves() {
		m.Workload = clean(m.GetWorkload())
		m.Message = cleanMessage(m.GetMessage())
	}
	cleanPrune(req.GetLastPrune())
	cleanSystem(req.GetSystem())
	cleanLogsStatus(req.GetLogs())
	if last := s.cp.reports.last(nodeID); last != nil && withoutWorkloads(req) {
		// It has not looked at them yet, which is not that none run.
		req.Generation, req.Workloads = last.GetGeneration(), last.GetWorkloads()
	}
	// Builds first: if one cannot be recorded, the agent sends the report
	// again.
	if err := s.cp.settleBuilds(ctx, nodeID, s.cp.reports.builds(nodeID), req); err != nil {
		s.cp.log.Warn("record build status", "node_id", nodeID, "err", err)
		return nil, status.Error(codes.Unavailable, "could not record build status; send it again")
	}
	if err := s.cp.settleBackups(ctx, nodeID, s.cp.reports.backups(nodeID), req); err != nil {
		s.cp.log.Warn("record backup status", "node_id", nodeID, "err", err)
		return nil, status.Error(codes.Unavailable, "could not record backup status; send it again")
	}
	if err := s.cp.settleCronRuns(ctx, nodeID, s.cp.reports.cronRuns(nodeID), req); err != nil {
		s.cp.log.Warn("record cron run status", "node_id", nodeID, "err", err)
		return nil, status.Error(codes.Unavailable, "could not record cron run status; send it again")
	}
	before, addresses := s.cp.reports.workloads(nodeID), s.cp.reports.addressesOf(nodeID)
	prunedBefore, systemBefore := s.cp.reports.lastPrune(nodeID), s.cp.reports.system(nodeID)
	changed := s.cp.reports.set(nodeID, req, s.cp.now())
	s.cp.meshAddressesChanged(ctx, nodeID, addresses)
	if changed {
		s.cp.events.Publish(Event{Kind: EventService, Node: nodeID})
	}
	if !proto.Equal(prunedBefore, req.GetLastPrune()) || !proto.Equal(systemBefore, req.GetSystem()) {
		s.cp.emitNode(EventNode, nodeID)
	}
	// Moves first: a service that will not start where it moved to goes back
	// rather than fail its deploy.
	s.cp.settleMoves(ctx, nodeID)
	s.cp.failoverReport(before, req)
	if err := s.cp.settleDeploys(ctx, nodeID, changed); err != nil {
		return nil, status.Error(codes.Unavailable, "could not record the pre-deploy command; send it again")
	}
	return &agentv1.ReportStatusResponse{}, nil
}

// maxReported is how many builds, backups, cron runs or moves dokd takes from
// one report.
const maxReported = 1000

func atMost[T any](cp *ControlPlane, nodeID, what string, list []T) []T {
	if len(list) <= maxReported {
		return list
	}
	cp.log.Warn("a server reported more than dokd takes at once", "node_id", nodeID, "what", what, "count", len(list))
	return list[:maxReported]
}

func (s *agentService) GetBuildSecrets(ctx context.Context, req *agentv1.GetBuildSecretsRequest) (*agentv1.GetBuildSecretsResponse, error) {
	nodeID := nodeIDFrom(ctx)
	token, repo, err := s.cp.store.BuildToken(ctx, nodeID, req.GetWorkload(), int(req.GetNumber()))
	if errors.Is(err, state.ErrNotFound) {
		return nil, status.Error(codes.NotFound, "this node has no such build to run")
	}
	if err != nil {
		return nil, status.Error(codes.Internal, "look up build")
	}
	if token == "" {
		if token, err = s.cp.gitToken(ctx, "", state.GitSource{Repository: repo}); err != nil {
			return nil, status.Error(codes.Internal, "look up the git token")
		}
	}
	values, err := s.cp.store.BuildValues(ctx, nodeID, req.GetWorkload(), int(req.GetNumber()))
	if errors.Is(err, state.ErrNotFound) {
		return nil, status.Error(codes.NotFound, "this node has no such build to run")
	}
	if err != nil {
		s.cp.log.Error("read build variables", "workload", req.GetWorkload(), "build", req.GetNumber(), "err", err)
		return nil, status.Error(codes.Internal, "read the build's variables")
	}
	resp := &agentv1.GetBuildSecretsResponse{GitToken: token, VariablesKey: values.VariablesKey,
		SecretsKey: values.SecretsKey, Missing: values.Missing, Mask: values.Mask}
	for _, v := range values.Variables {
		resp.Variables = append(resp.Variables, &agentv1.BuildVariable{Name: v.Name, Value: v.Value, Secret: v.Secret})
	}
	// By registry only, as that is how BuildKit signs in.
	logins, err := s.cp.registryLogins(ctx)
	if err != nil {
		s.cp.log.Error("registry sign-ins", "workload", req.GetWorkload(), "build", req.GetNumber(), "err", err)
		return nil, status.Error(codes.Internal, "look up registry sign-ins")
	}
	for _, l := range imageauth.PerHost(logins, repo) {
		resp.RegistryLogins = append(resp.RegistryLogins, l.Proto())
	}
	s.cp.log.Info("build secrets sent", "node_id", nodeID, "workload", req.GetWorkload(), "build", req.GetNumber(),
		"variables", len(resp.Variables), "registry_logins", len(resp.RegistryLogins))
	return resp, nil
}

func (s *agentService) GetBuildSource(req *agentv1.GetBuildSourceRequest, stream agentv1.AgentService_GetBuildSourceServer) error {
	ctx := stream.Context()
	nodeID := nodeIDFrom(ctx)
	digest, err := s.cp.store.BuildUpload(ctx, nodeID, req.GetWorkload(), int(req.GetNumber()))
	if errors.Is(err, state.ErrNotFound) {
		return status.Error(codes.NotFound, "this node has no such build of uploaded source to run")
	}
	if err != nil {
		return status.Error(codes.Internal, "look up build")
	}
	f, err := s.cp.sources.Open(digest)
	if err != nil {
		return status.Error(codes.NotFound, "the uploaded source is gone; upload it again with dok up")
	}
	defer f.Close()
	buf := make([]byte, 1<<20)
	for {
		n, err := f.Read(buf)
		if n > 0 {
			if err := stream.Send(&agentv1.GetBuildSourceResponse{Chunk: buf[:n]}); err != nil {
				return err
			}
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return status.Error(codes.Internal, "read the uploaded source")
		}
	}
	s.cp.log.Info("build source sent", "node_id", nodeID, "workload", req.GetWorkload(), "build", req.GetNumber())
	return nil
}

// cleanLogsStatus bounds what a node says of its stored logs.
func cleanLogsStatus(l *agentv1.LogsStatus) {
	if l == nil {
		return
	}
	l.Error = cleanMessage(l.GetError())
	l.Drains = l.Drains[:min(len(l.Drains), state.MaxLogDrains)]
	for _, d := range l.Drains {
		d.Id = clean(d.GetId())
		d.Error = cleanMessage(d.GetError())
	}
}

// cleanLog keeps a build log's lines and tabs, drops colours and other control
// characters, and bounds it.
func cleanLog(s string) string {
	s = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, unescape(strings.ToValidUTF8(s, "")))
	const maxBytes = 64 << 10
	if len(s) > maxBytes {
		s = strings.ToValidUTF8(s[len(s)-maxBytes:], "")
	}
	return s
}

// cleanMessage keeps an error message readable and bounded.
func cleanMessage(s string) string {
	s = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return ' '
		}
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, unescape(s))
	const maxRunes = 1000
	if r := []rune(s); len(r) > maxRunes {
		s = string(r[:maxRunes]) + "…"
	}
	return s
}

// cleanInfo bounds and strips control characters from what an agent reports,
// since it is shown in the dashboard and logs.
// cleanMeshInfo keeps the mesh fields of a node's info that are well formed:
// a WireGuard key, and a host:port.
func cleanMeshInfo(in *agentv1.NodeInfo) *agentv1.NodeInfo {
	out := &agentv1.NodeInfo{}
	if key, err := base64.StdEncoding.DecodeString(in.GetMeshPublicKey()); err == nil && len(key) == 32 {
		out.MeshPublicKey = in.GetMeshPublicKey()
	}
	if host, port, err := net.SplitHostPort(in.GetMeshEndpoint()); err == nil && host != "" && len(in.GetMeshEndpoint()) <= 255 {
		if n, err := strconv.Atoi(port); err == nil && n > 0 && n < 65536 && clean(host) == host {
			out.MeshEndpoint = in.GetMeshEndpoint()
		}
	}
	return out
}

func cleanInfo(in *agentv1.NodeInfo) state.NodeInfo {
	return state.NodeInfo{
		Hostname:     clean(in.GetHostname()),
		OS:           clean(in.GetOs()),
		Arch:         clean(in.GetArch()),
		AgentVersion: clean(in.GetAgentVersion()),
	}
}

func clean(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, unescape(s))
	const maxRunes = 253
	if r := []rune(s); len(r) > maxRunes {
		s = string(r[:maxRunes])
	}
	return s
}
